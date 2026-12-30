// Package app wires config, code hosts, models and the review engine
// into the operations shared by the CLI and the server.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Runner runs reviews and chat replies.
type Runner struct {
	Cfg    *config.Config
	Logger *slog.Logger
	// ModelOverride forces a model (CLI --model); repo config is ignored then.
	ModelOverride string
	// Override adjusts the repo config after loading (CLI flags).
	Override func(*config.RepoConfig)
	// VerifyModelOverride forces the verification model (CLI --verify-model).
	VerifyModelOverride string

	mu       sync.Mutex
	clients  map[string]llm.Client
	botNames map[string]string // per host: the token's user
}

// botName is the mention handle shown in summaries (@<bot> review) and used
// for placeholders: bot_name from the config, else the user the token
// belongs to (so the hint mentions the real bot account and the code host
// autocompletes it), else "codereview". GitHub App tokens cannot read
// /user; set bot_name to the App's slug there.
func (r *Runner) botName(ctx context.Context, c vcs.Client, host string) string {
	if r.Cfg.BotName != "" {
		return r.Cfg.BotName
	}
	r.mu.Lock()
	if n, ok := r.botNames[host]; ok {
		r.mu.Unlock()
		return n
	}
	r.mu.Unlock()
	name := "codereview"
	if u, ok := c.(interface {
		CurrentUser(context.Context) (string, error)
	}); ok {
		if login, err := u.CurrentUser(ctx); err == nil && login != "" {
			name = login
		} else if err != nil {
			r.Logger.Debug("could not read the token user; using @codereview", "error", err)
		}
	}
	r.mu.Lock()
	if r.botNames == nil {
		r.botNames = map[string]string{}
	}
	r.botNames[host] = name
	r.mu.Unlock()
	return name
}

// Options for one review.
type Options struct {
	// Auto is a push-triggered review; repo auto_review rules apply.
	Auto bool
	// Full ignores incremental state and re-reviews every file.
	Full bool
	// Post publishes comments and the summary. Without it nothing is written.
	Post bool
	// Overrides are admin-panel settings for this repository; they win over
	// .codereview.yaml, and their model choice is trusted.
	Overrides *config.Overrides
	// ScoreLabels sets Quality/Security/Maintainability score labels on the
	// PR (with Post only). Nil follows the config's score_labels.
	ScoreLabels *bool
	// CommitStatus sets a "codereview" status on the reviewed commit:
	// running during the review, then success or failed (with Post only).
	// Nil follows the config's commit_status.
	CommitStatus *bool
	// FailOn is --fail-on when given; nil follows the config's fail_on.
	// The result is Outcome.FailOn: the caller decides the exit code.
	FailOn *string
	// Approval approves the PR when the review passes its rule, and may
	// withdraw an earlier approval (with Post only). Nil leaves approvals
	// alone.
	Approval *Approval
}

// Outcome of a review.
type Outcome struct {
	PR         *vcs.PR
	Result     *review.Result
	SkipReason string // set when the review did not run
	Posted     int
	Rejected   []review.Finding
	// Approval is what happened to the bot's approval (see the Approval*
	// constants; empty without Options.Approval), and ApprovalReason why.
	Approval       string
	ApprovalReason string
	// FailOn is the severity that fails the run (--fail-on, else the
	// config's fail_on); "" or "none" never fails.
	FailOn string
	// Stale says the PR's head moved while the review ran (with Post): the
	// review was of an outdated commit, so it was not posted, or (when
	// the head moved after the comments went out) the approval was left
	// alone. CurrentHead is the head the code host reported then.
	Stale       bool
	CurrentHead string
	// EndedDuringReview is the PR's state (vcs.StateMerged or
	// vcs.StateClosed) when it was open as the review started and merged
	// or closed before the bot approved (issue #84): the findings are
	// still posted, the approval is ApprovalNotNeeded. "" otherwise.
	EndedDuringReview string
}

// flagOr is a flag's value when given, else the config's (default false).
func flagOr(flag, cfg *bool) bool {
	if flag != nil {
		return *flag
	}
	return cfg != nil && *cfg
}

// LLM returns a (cached) client for the model chain. repoModel is a model
// profile requested by the repository (honoured only with allow_repo_model)
// or by an admin (trusted).
func (r *Runner) LLM(repoModel string, trusted bool) (llm.Client, error) {
	ref := r.ModelOverride
	if ref == "" && repoModel != "" && (trusted || r.Cfg.AllowRepoModel) {
		if _, ok := r.Cfg.Models[repoModel]; ok {
			ref = repoModel
		} else {
			r.Logger.Warn("unknown model profile requested; using the default", "model", repoModel)
		}
	}
	chain, err := r.Cfg.ModelChain(ref)
	if err != nil {
		return nil, err
	}
	key := ""
	for _, c := range chain {
		key += c.String() + "|"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.clients[key]; ok {
		return c, nil
	}
	c, err := llm.NewChain(chain, r.Logger)
	if err != nil {
		return nil, err
	}
	if r.clients == nil {
		r.clients = map[string]llm.Client{}
	}
	r.clients[key] = c
	return c, nil
}

func (r *Runner) setStatus(ctx context.Context, c vcs.Client, pr *vcs.PR, state, desc string) {
	if err := c.SetCommitStatus(ctx, pr, pr.HeadSHA, vcs.CommitStatus{State: state, Description: desc, TargetURL: pr.URL}); err != nil {
		r.Logger.Warn("could not set commit status", "state", state, "error", err)
	}
}

// statusLine is the commit status text, e.g.
// "Reviewed: 2 comments · Quality 60 · Security 100 · Maintainability 72".
func statusLine(res *review.Result, posted int) string {
	s := "Reviewed"
	if c := res.Coverage; c != nil && c.Incomplete {
		s = fmt.Sprintf("Reviewed %d of at least %d files", c.Reviewed, c.Files)
	} else if c != nil && c.OverLimit > 0 {
		s = fmt.Sprintf("Reviewed %d of %d files", c.Reviewed, c.Files)
	}
	s += fmt.Sprintf(": %d comment", posted)
	if posted != 1 {
		s += "s"
	}
	if res.IncrementalOf != "" && res.IncrementalOf != res.HeadSHA {
		s += " (new commits)"
	}
	if sc := res.Scores; sc != nil {
		s += fmt.Sprintf(" · Quality %d · Security %d · Maintainability %d", sc.Quality, sc.Security, sc.Maintainability)
	}
	return s
}

// placeholders returns the summary and title placeholders, following the
// bot's name when the repo kept the defaults.
func placeholders(rc config.RepoConfig, bot string) (summary, title string) {
	summary, title = rc.HighLevelSummaryPlaceholder, rc.AutoTitlePlaceholder
	if bot != "" && bot != "codereview" {
		if summary == "@codereview summary" {
			summary = "@" + bot + " summary"
		}
		if title == "@codereview" {
			title = "@" + bot
		}
	}
	return summary, title
}

// applyTitle replaces the PR's title where the author's placeholder or
// title.mode apply says so (review.NewTitle), like labels before the summary,
// which records it. fresh is the PR read after the review; nil when that
// failed. A failure to set it is a warning.
func (r *Runner) applyTitle(ctx context.Context, c vcs.Client, pr, fresh *vcs.PR, res *review.Result, rc config.RepoConfig, titlePH string) {
	if fresh == nil {
		return
	}
	ch := review.NewTitle(res, pr, fresh, rc, titlePH, res.TitleSet)
	if ch == nil {
		return
	}
	if err := c.UpdatePR(ctx, fresh, &ch.To, nil); err != nil {
		res.Errors = append(res.Errors, "title: could not change it on the pull request: "+err.Error())
		return
	}
	r.Logger.Info("changed the pull request's title", "from", ch.From, "to", ch.To, "placeholder", ch.Placeholder)
	res.TitleChange, res.TitleSet = ch, ch.To
}

// updatePR writes the summary block into the PR description, like
// CodeRabbit. The PR is read again first so edits made during the review are
// not lost. Failures are logged: the review itself is already posted.
func (r *Runner) updatePR(ctx context.Context, c vcs.Client, ref vcs.Ref, res *review.Result, bot, summaryPH string, autoAppend bool) {
	if len(res.Reviewed) == 0 {
		// Nothing was reviewed: the summary comment explains why, and a
		// description block saying so helps nobody.
		return
	}
	fresh, err := c.GetPR(ctx, ref)
	if err != nil {
		r.Logger.Warn("could not re-read the PR to update its description", "error", err)
		return
	}
	desc, changed := review.ApplyDescription(fresh.Body, review.DescriptionBlock(res, bot), summaryPH, autoAppend)
	if !changed {
		return
	}
	if err := c.UpdatePR(ctx, fresh, nil, &desc); err != nil {
		r.Logger.Warn("could not update the PR description", "error", err)
	}
}

// VerifyLLM returns the (cached) client for the verification pass, or nil to
// use the review model. Retries apply; fallbacks are not used, so a failing
// verifier simply leaves the findings unverified.
func (r *Runner) VerifyLLM() (llm.Client, error) {
	ref := firstNonEmpty(r.VerifyModelOverride, r.Cfg.Review.VerifyModel)
	if ref == "" {
		return nil, nil
	}
	m, err := r.Cfg.ResolveModel(ref)
	if err != nil {
		return nil, fmt.Errorf("verify_model: %w", err)
	}
	key := "verify|" + m.String() + "|" + m.BaseURL + "|" + m.Region
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.clients[key]; ok {
		return c, nil
	}
	c, err := llm.New(m, r.Logger)
	if err != nil {
		return nil, fmt.Errorf("verify_model: %w", err)
	}
	if r.clients == nil {
		r.clients = map[string]llm.Client{}
	}
	r.clients[key] = c
	return c, nil
}

// RepoConfig loads .codereview.yaml. It is read from the target branch
// (configSource), not the PR head, so a PR cannot weaken the rules it is
// reviewed under. Local reviews read the working tree.
//
// The result is in precedence order, lowest first: the operator's
// review.defaults, .codereview.yaml, the admin overrides (ov), then the
// CLI flags (Override), so a flag wins over an override (issue #45).
func (r *Runner) RepoConfig(ctx context.Context, c vcs.Client, pr *vcs.PR, ov *config.Overrides) (config.RepoConfig, error) {
	return r.repoConfigAt(ctx, c, pr, r.configSource(ctx, c, pr).SHA, ov)
}

// repoConfigAt is RepoConfig with .codereview.yaml read at sha (a branch
// or commit).
func (r *Runner) repoConfigAt(ctx context.Context, c vcs.Client, pr *vcs.PR, sha string, ov *config.Overrides) (config.RepoConfig, error) {
	rc, err := r.loadRepoConfigAt(ctx, c, pr, sha)
	ov.Apply(&rc)
	if r.Override != nil {
		r.Override(&rc)
	}
	return rc, err
}

func (r *Runner) loadRepoConfigAt(ctx context.Context, c vcs.Client, pr *vcs.PR, ref string) (config.RepoConfig, error) {
	data, err := c.FileContent(ctx, pr, r.Cfg.Review.RepoConfigFile, ref)
	if err != nil {
		if errors.Is(err, vcs.ErrNotFound) {
			return r.Cfg.Review.Defaults, nil
		}
		r.Logger.Warn("could not read repo config; using defaults", "error", err)
		return r.Cfg.Review.Defaults, nil
	}
	rc, err := config.ParseRepoConfig(data, r.Cfg.Review.Defaults)
	if err != nil {
		return r.Cfg.Review.Defaults, fmt.Errorf("%s: %w", r.Cfg.Review.RepoConfigFile, err)
	}
	for _, why := range rc.Ignored {
		r.Logger.Warn("ignored a repository setting", "file", r.Cfg.Review.RepoConfigFile, "setting", why)
	}
	return rc, nil
}

// tooLargeText marks a summary of a version that reviewed nothing of a PR
// above max_files, yet recorded its head as reviewed: there is nothing to
// build on.
const tooLargeText = "so it was not reviewed automatically"

// maxComment is the longest comment a code host takes, less some room for
// the signature, in bytes (the hosts count characters).
var maxComment = map[string]int{vcs.GitHub: 65000, vcs.GitLab: 990000, vcs.Bitbucket: 32000}

// Review runs one review end to end.
func (r *Runner) Review(ctx context.Context, c vcs.Client, ref vcs.Ref, opts Options) (*Outcome, error) {
	r.useStateKey(c)
	pr, err := c.GetPR(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("get pull request: %w", err)
	}
	out := &Outcome{PR: pr}
	src := r.configSource(ctx, c, pr)
	rc, cfgErr := r.repoConfigAt(ctx, c, pr, src.SHA, opts.Overrides)
	out.FailOn = config.NormSeverity(rc.FailOn)
	if opts.FailOn != nil {
		out.FailOn = config.NormSeverity(*opts.FailOn)
	}
	scoreLabels, commitStatus := flagOr(opts.ScoreLabels, rc.ScoreLabels), flagOr(opts.CommitStatus, rc.CommitStatus)
	if pr.State == vcs.StateClosed || pr.State == vcs.StateMerged {
		if opts.Auto {
			// A pipeline can run for an MR that was closed or merged in the
			// meantime; nobody reads a review of it.
			out.SkipReason = "pull request is " + pr.State
			return out, nil
		}
		r.Logger.Warn("reviewing a pull request that is not open", "state", pr.State)
	}
	if opts.Auto {
		if reason := rc.AutoReviewSkipReason(pr.Title, pr.BaseBranch, pr.Draft); reason != "" {
			out.SkipReason = reason
			return out, nil
		}
	}

	state, err := c.BotState(ctx, pr)
	if err != nil {
		return nil, fmt.Errorf("read previous review state: %w", err)
	}
	notReviewed := strings.Contains(state.SummaryBody, tooLargeText)
	if opts.Auto && state.ReviewedSHA == pr.HeadSHA && pr.HeadSHA != "" && !notReviewed {
		out.SkipReason = "commit " + pr.HeadSHA + " was already reviewed"
		return out, nil
	}

	statusDone := true
	if opts.Post && commitStatus && pr.HeadSHA != "" {
		statusDone = false
		r.setStatus(ctx, c, pr, vcs.StatusRunning, "Review in progress")
		// Any return before the final success status (an error, a failed
		// post, cancellation) leaves the commit marked failed, never running.
		defer func() {
			if !statusDone {
				r.setStatus(context.WithoutCancel(ctx), c, pr, vcs.StatusFailed, "Review failed")
			}
		}()
	}

	list, err := vcs.ListFiles(ctx, c, pr)
	if err != nil {
		return nil, fmt.Errorf("list changed files: %w", err)
	}
	files := list.Files
	if list.Incomplete != "" {
		r.Logger.Warn("the list of changed files is incomplete; the PR can't be approved", "reason", list.Incomplete)
	} else if list.Found > 0 {
		r.Logger.Info("the code host's list of changed files was cut short; found the other files", "listed", len(files)-list.Found, "found", list.Found)
	}

	in := review.Input{PR: pr, Files: files, FilesIncomplete: list.Incomplete, Repo: rc, Known: state.Fingerprints, Existing: state.Comments}
	in.Content = func(ctx context.Context, path string) ([]byte, error) {
		return c.FileContent(ctx, pr, path, pr.HeadSHA)
	}
	if rc.Guidelines.Enabled == nil || *rc.Guidelines.Enabled {
		names := rc.Guidelines.Files
		if names == nil {
			names = review.DefaultGuidelineFiles
		}
		changed := make([]string, 0, len(files))
		for _, f := range files {
			changed = append(changed, f.Path)
		}
		// From the same commit as .codereview.yaml: a PR cannot
		// rewrite the guidelines it is reviewed against.
		in.Guidelines = review.LoadGuidelines(ctx, names, changed, func(ctx context.Context, p string) ([]byte, error) {
			return c.FileContent(ctx, pr, p, src.SHA)
		})
		if len(in.Guidelines) > 0 {
			r.Logger.Info("using repository guidelines", "files", len(in.Guidelines))
		}
	}
	if cl, ok := c.(vcs.CommitLister); ok {
		// Only context for the reviewer: a review without it is still good.
		if in.Commits, err = cl.Commits(ctx, pr); err != nil {
			r.Logger.Warn("could not read the commit messages; reviewing without them", "error", err)
		}
	}
	if r.Cfg.Review.CrossFile.On() {
		r.codeSearch(ctx, c, pr, &in)
	}
	var prev review.State
	hasPrev := len(state.State) > 0 && json.Unmarshal(state.State, &prev) == nil
	covered, covErr := prev.CoveredFiles()
	if hasPrev && covered == nil && covErr == nil {
		// A summary from before this was kept. Only a file with a summary is
		// known to have been read: a PR above max_files was recorded as
		// reviewed without reading any.
		covered = map[string]string{}
		for p := range prev.FileSummaries {
			covered[p] = state.ReviewedSHA
		}
	}
	if covErr != nil {
		r.Logger.Warn("can't tell what was reviewed before; doing a full review", "error", covErr)
	}
	// The same commit is reviewed again, unless the last review left files
	// for this one.
	sameHead := state.ReviewedSHA == pr.HeadSHA
	if !opts.Full && *rc.AutoReview.Incremental && state.ReviewedSHA != "" && !notReviewed && covErr == nil && (!sameHead || prev.Pending > 0) {
		var paths []string
		var err error
		if !sameHead {
			paths, err = c.ChangedPaths(ctx, pr, state.ReviewedSHA, pr.HeadSHA)
		}
		if err != nil {
			// Force-pushes drop the old commit; review everything.
			r.Logger.Info("incremental range unavailable; doing a full review", "from", state.ReviewedSHA, "error", err)
		} else {
			in.OnlyPaths = map[string]bool{}
			for _, p := range paths {
				in.OnlyPaths[p] = true
			}
			in.IncrementalFrom = state.ReviewedSHA
			if hasPrev {
				in.PrevDiagram = prev.Diagram
			}
		}
	}
	if hasPrev {
		if in.PrevUpgrades, err = prev.UndoneUpgrades(); err != nil {
			r.Logger.Warn("can't read the upgrade lookups the last review left; they are not done", "error", err)
		}
	}
	// What earlier reviews read counts when this one builds on them, and
	// for the files that don't fit in another review of the same commit.
	if hasPrev && !opts.Full && !notReviewed && covErr == nil && (in.OnlyPaths != nil || sameHead) {
		in.PrevCovered = covered
		in.PrevFileSummaries = prev.FileSummaries
		in.PrevDeletions = map[string]bool{}
		for _, p := range prev.Deletions {
			in.PrevDeletions[p] = true
		}
		in.PrevDeletionParts = prev.DeletionParts
	}

	if !opts.Full && (r.Cfg.Review.AnchorScores == nil || *r.Cfg.Review.AnchorScores) {
		anchorTo(&in, state)
	}
	if !opts.Full {
		in.PrevFindings = r.previousFindings(ctx, c, pr, state)
	}

	prevLabels := labelState(state)
	if m := rc.Labels.Mode; m == config.LabelsSuggest || m == config.LabelsApply {
		in.Labels = r.labelInput(ctx, c, pr, rc, prevLabels)
	}

	model, err := r.LLM(rc.Model, opts.Overrides != nil && opts.Overrides.Model != nil && *opts.Overrides.Model != "")
	if err != nil {
		return nil, err
	}
	verifier, err := r.VerifyLLM()
	if err != nil {
		return nil, err
	}
	eng := &review.Engine{LLM: model, VerifyLLM: verifier, Limits: r.Cfg.Review, Logger: r.Logger.With("pr", ref.String())}
	res, err := eng.Run(ctx, in)
	if err != nil {
		if opts.Post && scoreLabels && state.ReviewedSHA != "" && !sameHead && ctx.Err() == nil {
			r.setScoreLabels(ctx, c, pr, nil) // they rate an older commit
		}
		return nil, err
	}
	if _, local := c.(*vcs.LocalClient); !local {
		res.Config = src
	}
	if cfgErr != nil {
		res.Errors = append(res.Errors, cfgErr.Error()+" (defaults were used)")
	}
	{
		names := rc.Guidelines.Files
		if names == nil {
			names = review.DefaultGuidelineFiles
		}
		changed := make([]string, 0, len(files))
		for _, f := range files {
			changed = append(changed, f.Path)
		}
		res.ConfigChanges = review.ConfigChanges(changed, r.Cfg.Review.RepoConfigFile, names)
	}
	out.Result = res
	if hasPrev {
		res.TitleSet = prev.TitleSet
	}
	var fresh *vcs.PR
	if opts.Post {
		// The review took a while; a push may have landed meanwhile.
		// Comments, labels and an approval for an outdated commit would
		// land on the new head (or next to a review of it), so write none.
		fresh = r.reread(ctx, c, ref, pr)
		r.noteEnded(out, pr, fresh)
		if head, moved := headMoved(pr, fresh); moved {
			out.Stale, out.CurrentHead = true, head
			r.Logger.Info("pull request head moved during the review; not posting it", "reviewed", pr.HeadSHA, "head", head)
			if !statusDone {
				r.setStatus(ctx, c, pr, vcs.StatusCanceled, "Not posted: a newer commit was pushed")
				statusDone = true
			}
			if opts.Approval != nil {
				out.Approval, out.ApprovalReason = ApprovalStale, staleReason(head)
			}
			opts.Post = false
		}
	}
	res.LabelState = prevLabels // labels off: keep what the bot set, for later
	if in.Labels != nil {
		r.applyLabels(ctx, c, pr, res, in.Labels, opts.Post)
	}

	var bot, summaryPH, titlePH string
	if opts.Post {
		bot = r.botName(ctx, c, ref.Host)
		summaryPH, titlePH = placeholders(rc, bot)
		r.applyTitle(ctx, c, pr, fresh, res, rc, titlePH)
	}
	if rc.Title.ModeFor(pr.BaseBranch) == config.TitleOff && res.TitleChange == nil {
		res.SuggestedTitle = ""
	}
	if !opts.Post {
		return out, nil
	}
	if len(res.Findings) > 0 {
		comments := review.ToComments(res.Findings, c.Platform())
		rejected, err := c.PostInline(ctx, pr, review.ReviewHeader(len(comments)), comments)
		if err != nil {
			return out, fmt.Errorf("post inline comments: %w", err)
		}
		rej := map[string]bool{}
		for _, rc := range rejected {
			rej[rc.Fingerprint] = true
		}
		links := map[string]string{}
		for _, c := range comments {
			if c.URL != "" {
				links[c.Fingerprint] = c.URL
			}
		}
		for i, f := range res.Findings {
			if rej[f.Fingerprint] {
				out.Rejected = append(out.Rejected, f)
				continue
			}
			res.Findings[i].URL = links[f.Fingerprint]
		}
		out.Posted = len(comments) - len(rejected)
	}
	body := review.SummaryMarkdown(res, review.SummaryOptions{BotName: bot, Rejected: out.Rejected, Posted: out.Posted, Commands: r.Cfg.Review.Commands, TitlePlaceholder: titlePH, MaxBytes: maxComment[c.Platform()],
		Ended: endedNote(out.EndedDuringReview, opts.Approval != nil), NotApproved: notApproved(opts.Approval, res, out.EndedDuringReview != "" || ended(pr))})
	if err := c.UpsertSummary(ctx, pr, state, body); err != nil {
		return out, fmt.Errorf("post summary: %w", err)
	}
	r.updatePR(ctx, c, ref, res, bot, summaryPH, rc.HighLevelSummary == nil || *rc.HighLevelSummary)
	if !statusDone {
		r.setStatus(ctx, c, pr, vcs.StatusSuccess, statusLine(res, out.Posted))
		statusDone = true
	}
	if scoreLabels && (res.Scores != nil || res.ScoresOutdated) {
		r.setScoreLabels(ctx, c, pr, res.Scores)
	}
	if opts.Approval != nil {
		fresh := r.reread(ctx, c, ref, pr)
		if head, moved := headMoved(pr, fresh); moved {
			// Posting took long enough for a push: an approval (or its
			// withdrawal) is for the new head's own review to decide.
			out.Stale, out.CurrentHead = true, head
			out.Approval, out.ApprovalReason = ApprovalStale, staleReason(head)
			r.Logger.Info("head moved before approving; approval left alone", "reviewed", pr.HeadSHA, "head", head)
			return out, nil
		}
		r.noteEnded(out, pr, fresh)
		if ended(fresh) || ended(pr) {
			// Merged or closed: GitLab answers 401 to an approval of a
			// merged MR, which reads like a bad token (issue #84).
			out.Approval, out.ApprovalReason = r.notNeeded(out, pr, fresh)
			return out, nil
		}
		// The last review was of this same head: an approval then was for it.
		out.Approval, out.ApprovalReason = r.approve(ctx, c, pr, res, *opts.Approval, bot, sameHead && pr.HeadSHA != "")
		if out.Approval == ApprovalFailed {
			// It may have been merged between the check and the call.
			if fresh := r.reread(ctx, c, ref, pr); ended(fresh) {
				r.noteEnded(out, pr, fresh)
				out.Approval, out.ApprovalReason = r.notNeeded(out, pr, fresh)
			}
		}
	}
	return out, nil
}

// setScoreLabels shows the scores as labels on the PR; nil removes the
// labels of an earlier review. Labels are a convenience: a failure (e.g.
// missing permission) is logged, not fatal.
func (r *Runner) setScoreLabels(ctx context.Context, c vcs.Client, pr *vcs.PR, scores *review.Scores) {
	colors := map[string]string{"green": "2da44e", "orange": "fb8c00", "red": "d73a49"}
	var labels []vcs.ScoreLabel
	if scores != nil {
		for _, n := range review.ScoreNames {
			v := scores.Get(n)
			labels = append(labels, vcs.ScoreLabel{Name: n, Value: v, Color: colors[review.ScoreBand(v)]})
		}
	}
	if err := c.SetScoreLabels(ctx, pr, labels); err != nil {
		r.Logger.Warn("could not set score labels", "error", err)
	}
}

// reread fetches the PR again (its head and state may have changed during
// the review). Local reviews have no remote PR, and a failed re-read is
// logged and returns nil (treated as unchanged, as before these checks),
// so a flaky API call doesn't lose a finished review.
func (r *Runner) reread(ctx context.Context, c vcs.Client, ref vcs.Ref, pr *vcs.PR) *vcs.PR {
	if c.Platform() == vcs.Local {
		return nil
	}
	fresh, err := c.GetPR(ctx, ref)
	if err != nil {
		r.Logger.Warn("could not re-read the pull request", "error", err)
		return nil
	}
	return fresh
}

// headMoved reports fresh's head when it is no longer the commit that
// was reviewed (pr's).
func headMoved(pr, fresh *vcs.PR) (string, bool) {
	if fresh == nil || pr.HeadSHA == "" || fresh.HeadSHA == "" || fresh.HeadSHA == pr.HeadSHA {
		return "", false
	}
	return fresh.HeadSHA, true
}

// ended says the PR is merged or closed (false for nil).
func ended(pr *vcs.PR) bool {
	return pr != nil && (pr.State == vcs.StateMerged || pr.State == vcs.StateClosed)
}

// noteEnded records that a PR that was open when the review started is
// merged or closed now.
func (r *Runner) noteEnded(out *Outcome, pr, fresh *vcs.PR) {
	if out.EndedDuringReview == "" && !ended(pr) && ended(fresh) {
		out.EndedDuringReview = fresh.State
		r.Logger.Info("pull request "+fresh.State+" during the review", "pr", pr.URL)
	}
}

// notNeeded is the approval outcome for a merged or closed PR.
func (r *Runner) notNeeded(out *Outcome, pr, fresh *vcs.PR) (string, string) {
	state := pr.State
	if ended(fresh) {
		state = fresh.State
	}
	reason := "the pull request is " + state
	if out.EndedDuringReview != "" {
		reason = state + " before the review finished"
	}
	r.Logger.Info("approval not needed", "reason", reason)
	return ApprovalNotNeeded, reason
}

// endedNote is the summary's line for a PR merged or closed while it was
// reviewed ("" otherwise).
func endedNote(state string, approval bool) string {
	if state == "" {
		return ""
	}
	note := "This pull request was " + state + " before this review finished."
	if approval {
		note += " The bot doesn't approve a " + state + " pull request."
	}
	return note
}

// notApproved is the summary's reason why the review doesn't approve ("" when
// it does, approvals are off, or the PR is merged or closed). The summary is
// posted before the approval, so this is the rule's verdict: an approval the
// code host then refuses is only in the logs and the JSON output.
func notApproved(a *Approval, res *review.Result, ended bool) string {
	if a == nil || ended {
		return ""
	}
	verdict, reason := a.Decide(res)
	if verdict == verdictPass {
		return ""
	}
	return reason
}

// staleReason says why a review of an outdated head was not acted on.
func staleReason(head string) string {
	return "a newer commit (" + shortSHA(head) + ") was pushed during the review"
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// labelState is the label part of the last summary's state (nil without).
func labelState(state *vcs.BotState) *review.LabelState {
	var prev review.State
	if state == nil || len(state.State) == 0 || json.Unmarshal(state.State, &prev) != nil {
		return nil
	}
	return prev.Labels
}

// labelInput reads what label picking needs (issue #35): the labels the PR
// may use, its current labels, and what the last review picked and set.
// On Bitbucket (no PR labels) the candidates are the exact names in the
// patterns, suggested only.
func (r *Runner) labelInput(ctx context.Context, c vcs.Client, pr *vcs.PR, rc config.RepoConfig, prev *review.LabelState) *review.LabelInput {
	li := &review.LabelInput{}
	if prev != nil {
		li.Prev, li.PrevSHA, li.PrevLeftOut, li.BotAdded = prev.Picks, prev.SHA, prev.LeftOut, prev.BotAdded
	}
	lab, ok := c.(vcs.Labeler)
	if !ok || c.Platform() == vcs.Local {
		li.Available = review.LiteralLabels(rc.Labels)
		return li
	}
	avail, err := lab.AvailableLabels(ctx, pr)
	if err != nil {
		r.Logger.Warn("could not list the project's labels", "error", err)
		return li
	}
	current, err := lab.PRLabels(ctx, pr)
	if err != nil {
		r.Logger.Warn("could not read the pull request's labels", "error", err)
		return li
	}
	li.Available, li.Current, li.CanApply = avail, current, true
	r.warnLabels(rc.Labels, avail)
	return li
}

// applyLabels sets the picked labels in apply mode (with post): adds the
// ones the PR lacks and removes only the bot's own that no longer fit. A
// failure (a token without the permission) is a warning. It records the
// state the summary keeps.
func (r *Runner) applyLabels(ctx context.Context, c vcs.Client, pr *vcs.PR, res *review.Result, li *review.LabelInput, post bool) {
	if res.Labels == nil {
		res.LabelState = &review.LabelState{BotAdded: li.BotAdded}
		return
	}
	var added, removed []string
	if add, remove := review.LabelChanges(res.Labels, li); post && len(add)+len(remove) > 0 {
		if lab, ok := c.(vcs.Labeler); ok {
			if err := lab.EditLabels(ctx, pr, add, remove); err != nil {
				res.Errors = append(res.Errors, "labels: could not set them on the pull request: "+err.Error())
			} else {
				added, removed = add, remove
				res.Labels.Applied, res.Labels.Removed = add, remove
			}
		}
	}
	res.LabelState = &review.LabelState{Picks: res.Labels.Suggested, LeftOut: review.LeftOutPairs(res.Labels), SHA: pr.HeadSHA, BotAdded: review.BotLabelsAfter(li, added, removed)}
}

// DiagramOutcome is what a diagram-only run did.
type DiagramOutcome struct {
	PR      *vcs.PR
	Diagram *review.Diagram
	Usage   llm.Usage
	Model   string
	// Note says why no diagram was drawn.
	Note string
}

// ErrDiagramOff is returned when the admin turned flow diagrams off for
// the repository: "@bot diagram" can't override that.
var ErrDiagramOff = errors.New("flow diagrams are turned off for this repository")

// Diagram draws the flow diagram for the PR's head without reviewing it
// again (the "@bot diagram" command), from the file summaries and open
// findings the last review stored, and with post replaces the diagram in
// the summary comment. It works whatever the repository's diagram mode,
// unless the admin's overrides set it to off.
func (r *Runner) Diagram(ctx context.Context, c vcs.Client, ref vcs.Ref, post bool, ov *config.Overrides) (*DiagramOutcome, error) {
	r.useStateKey(c)
	if ov != nil && ov.Diagram != nil && *ov.Diagram == review.DiagramOff {
		return nil, ErrDiagramOff
	}
	pr, err := c.GetPR(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("get pull request: %w", err)
	}
	out := &DiagramOutcome{PR: pr}
	rc, _ := r.RepoConfig(ctx, c, pr, ov)
	state, err := c.BotState(ctx, pr)
	if err != nil {
		return nil, fmt.Errorf("read previous review state: %w", err)
	}
	var prev review.State
	if len(state.State) == 0 || json.Unmarshal(state.State, &prev) != nil || len(prev.FileSummaries) == 0 {
		return nil, errors.New("no review to draw from yet: review the pull request first")
	}
	files, err := c.Files(ctx, pr)
	if err != nil {
		return nil, fmt.Errorf("list changed files: %w", err)
	}
	kept := files[:0:0]
	for _, f := range files {
		if rc.IncludePath(f.Path) {
			kept = append(kept, f)
		}
	}
	model, err := r.LLM(rc.Model, ov != nil && ov.Model != nil && *ov.Model != "")
	if err != nil {
		return nil, err
	}
	out.Model = model.Name()
	eng := &review.Engine{LLM: model, Limits: r.Cfg.Review, Logger: r.Logger.With("pr", ref.String())}
	d, usage, err := eng.DiagramOnly(ctx, pr, kept, prev.FileSummaries, prev.Findings)
	out.Usage = usage
	if err != nil {
		return out, err
	}
	if d == nil {
		out.Note = "the model found no flow to draw"
		return out, nil
	}
	out.Diagram = d
	if !post {
		return out, nil
	}
	if state.SummaryID == "" {
		return out, errors.New("no summary comment to add the diagram to")
	}
	prev.Diagram = d
	st, _ := json.Marshal(prev)
	body := review.ReplaceDiagram(state.SummaryBody, review.DiagramSection(d))
	body = vcs.ReplaceStateTag(body, st)
	if err := c.UpsertSummary(ctx, pr, state, body); err != nil {
		return out, fmt.Errorf("post summary: %w", err)
	}
	return out, nil
}

// Answer replies to a question on a PR and posts the reply when post is set.
func (r *Runner) Answer(ctx context.Context, c vcs.Client, ref vcs.Ref, question string, post bool, ov *config.Overrides) (string, error) {
	r.useStateKey(c)
	pr, err := c.GetPR(ctx, ref)
	if err != nil {
		return "", err
	}
	rc, _ := r.RepoConfig(ctx, c, pr, ov)
	files, err := c.Files(ctx, pr)
	if err != nil {
		return "", err
	}
	model, err := r.LLM(rc.Model, ov != nil && ov.Model != nil && *ov.Model != "")
	if err != nil {
		return "", err
	}
	eng := &review.Engine{LLM: model, Limits: r.Cfg.Review, Logger: r.Logger}
	ans, err := eng.Answer(ctx, pr, files, rc, question)
	if err != nil {
		return "", err
	}
	if post {
		quoted := "> " + strings.ReplaceAll(truncate(strings.TrimSpace(question), 300), "\n", "\n> ")
		if err := c.PostComment(ctx, pr, quoted+"\n\n"+ans+"\n\n<!-- codereview:reply -->"); err != nil {
			return ans, err
		}
	}
	return ans, nil
}

// useStateKey gives the client the key that signs the bot's markers
// (CODEREVIEW_STATE_KEY), when one is set.
func (r *Runner) useStateKey(c vcs.Client) {
	if r.Cfg == nil || r.Cfg.StateKey == "" {
		return
	}
	if k, ok := c.(vcs.StateKeyer); ok {
		k.SetStateKey([]byte(r.Cfg.StateKey))
	}
}

// githubWebHost is the web host whose PRs an API URL serves:
// api.github.com serves github.com and api.<name>.ghe.com <name>.ghe.com
// (GitHub Enterprise Cloud with data residency); Enterprise Server's
// https://<host>/api/v3 serves <host>.
func githubWebHost(api string) string {
	u, err := url.Parse(api)
	if err != nil || u.Host == "" {
		return ""
	}
	h := strings.ToLower(u.Host)
	if h == "api.github.com" || strings.HasPrefix(h, "api.") && strings.HasSuffix(h, ".ghe.com") {
		return strings.TrimPrefix(h, "api.")
	}
	return h
}

// ClientFor returns a code host client for a ref using static credentials
// (CLI and token-based servers).
func (r *Runner) ClientFor(ref vcs.Ref) (vcs.Client, error) {
	switch ref.Platform {
	case vcs.GitHub:
		// The token only goes to the configured API (github.api_url or
		// GITHUB_API_URL, set in GitHub Actions), never to a host taken
		// from the PR URL (issue #23).
		api := r.Cfg.GitHub.APIURL
		want := r.Cfg.GitHub.Host
		if want == "" {
			want = githubWebHost(api)
		}
		if !strings.EqualFold(ref.Host, want) {
			return nil, fmt.Errorf("%s isn't the configured GitHub (%s): set GITHUB_API_URL (or github.api_url) to https://%s/api/v3 for GitHub Enterprise Server, or github.host when the API is reached under another name", ref.Host, want, ref.Host)
		}
		return vcs.NewGitHub(api, vcs.StaticToken(r.Cfg.GitHub.Token)), nil
	case vcs.Bitbucket:
		b := r.Cfg.Bitbucket
		return vcs.NewBitbucket(b.APIURL, vcs.BitbucketAuth{Token: b.Token, Email: b.Email, APIToken: b.APIToken}), nil
	case vcs.GitLab:
		// A token only goes to its own host: GITLAB_TOKEN to GITLAB_URL,
		// CI_SERVER_URL or gitlab.com, never to a host taken from the MR
		// URL (issue #23).
		gl, ok := r.Cfg.GitLabFor(ref.Host)
		if !ok {
			return nil, fmt.Errorf("no GitLab config for host %s: add it under gitlab: in the config (with host: %s when base_url is an internal name), or set GITLAB_URL=https://%s (GITLAB_TOKEN is only sent to GITLAB_URL, CI_SERVER_URL or gitlab.com)", ref.Host, ref.Host, ref.Host)
		}
		return vcs.NewGitLab(gl.BaseURL, gl.Token, gl.SkipTLSVerify), nil
	}
	return nil, fmt.Errorf("unsupported platform %q", ref.Platform)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// maxPrevFileChecks bounds the files fetched to check earlier findings.
const maxPrevFileChecks = 40

// previousFindings are the findings open at the last review, each marked
// Changed when the code it pointed at has changed since (or its file is
// gone): those count as fixed unless reported again (issue #15). One whose
// code is as it was, in a function that did change, gets that change in Near
// for the engine to check (issue #169). nil for
// summaries written before findings were kept.
func (r *Runner) previousFindings(ctx context.Context, c vcs.Client, pr *vcs.PR, state *vcs.BotState) []review.PrevFinding {
	if state == nil || len(state.State) == 0 {
		return nil
	}
	var prev review.State
	if json.Unmarshal(state.State, &prev) != nil || prev.Findings == nil {
		return nil
	}
	out := append([]review.PrevFinding{}, prev.Findings...)
	from := state.ReviewedSHA
	unchecked := slices.ContainsFunc(out, func(p review.PrevFinding) bool { return p.CheckFrom != "" })
	if from == "" || from == pr.HeadSHA && !unchecked {
		return out // nothing changed since
	}
	var changed map[string]bool // nil: unknown (a force-push dropped the old commit)
	if from == pr.HeadSHA {
		changed = map[string]bool{}
	} else if paths, err := c.ChangedPaths(ctx, pr, from, pr.HeadSHA); err == nil {
		changed = map[string]bool{}
		for _, p := range paths {
			changed[p] = true
		}
	}
	contents := map[string][]byte{}
	gone := map[string]bool{}
	checked := 0
	type oldFile struct {
		content []byte
		err     error
	}
	olds := map[[2]string]oldFile{}
	before := func(path, sha string) ([]byte, error) { // the file at an earlier commit
		key := [2]string{path, sha}
		o, ok := olds[key]
		if !ok {
			if o.content, o.err = c.FileContent(ctx, pr, path, sha); o.err != nil {
				r.Logger.Info("could not read a file as last reviewed", "path", path, "error", o.err)
			}
			olds[key] = o
		}
		return o.content, o.err
	}
	for i := range out {
		p := &out[i]
		if changed != nil && !changed[p.Path] && p.CheckFrom == "" {
			continue // the file didn't change
		}
		since := p.CheckFrom
		if since == "" {
			since = from
		}
		if p.CodeHash != "" && !p.Removed {
			p.CheckFrom = since // until the check below, and the engine's, are done
		}
		if _, ok := contents[p.Path]; !ok && !gone[p.Path] {
			if checked >= maxPrevFileChecks {
				continue
			}
			checked++
			b, err := c.FileContent(ctx, pr, p.Path, pr.HeadSHA)
			switch {
			case errors.Is(err, vcs.ErrNotFound):
				gone[p.Path] = true
			case err != nil:
				r.Logger.Info("could not check an earlier finding", "path", p.Path, "error", err)
				continue
			default:
				contents[p.Path] = b
			}
		}
		switch {
		case p.Removed:
			// About removed code: a missing file is still removed. It was
			// dealt with if the file changed since or the code is back.
			p.Changed = changed != nil || !gone[p.Path] && review.CodeStillThere(contents[p.Path], *p)
		case gone[p.Path]:
			p.Changed = true
		case p.CodeHash != "":
			p.Changed = !review.CodeStillThere(contents[p.Path], *p)
			if p.Changed {
				break
			}
			old, err := before(p.Path, since)
			if err == nil && changed != nil { // one of several copies may have been deleted
				p.Changed = review.CopyRemoved(old, contents[p.Path], *p)
			}
			if err == nil && !p.Changed {
				p.Near = review.NearChange(old, contents[p.Path], *p)
			}
			if p.Near == "" && (err == nil || errors.Is(err, vcs.ErrNotFound)) {
				p.CheckFrom = "" // nothing to check, now or later
			}
		default: // the code wasn't kept: the file changing is all we know
			p.Changed = changed != nil
		}
	}
	return out
}

// anchorTo gives the review the previous scores to start from: those kept
// in the summary's state, or (older summaries) the scores table in it.
func anchorTo(in *review.Input, state *vcs.BotState) {
	if state == nil {
		return
	}
	var prev review.State
	if len(state.State) > 0 && json.Unmarshal(state.State, &prev) == nil && prev.Scores != nil {
		in.PrevScores, in.PrevScoresSHA, in.PrevOpen = prev.Scores, prev.ScoresSHA, prev.OpenFindings
		return
	}
	if sc, ok := review.SummaryScores(state.SummaryBody); ok {
		in.PrevScores, in.PrevScoresSHA = sc, state.ReviewedSHA
	}
}

// codeSearch sets where cross-file context comes from (issue #69): the
// working tree of a local review, otherwise a git checkout in the working
// directory that holds the PR's head (or base) commit, as CI jobs on
// GitLab and Bitbucket have.
func (r *Runner) codeSearch(ctx context.Context, c vcs.Client, pr *vcs.PR, in *review.Input) {
	if l, ok := c.(*vcs.LocalClient); ok {
		in.Search, in.SearchSource = &review.GitSearch{Dir: l.Dir}, "working tree"
		in.SearchBase = review.GitSearchAt(ctx, l.Dir, pr.BaseSHA)
		return
	}
	s, atBase, note := review.FindGitSearch(ctx, ".", pr.HeadSHA, pr.BaseSHA)
	if s == nil {
		in.SearchNote = note
		r.Logger.Info("no cross-file context", "reason", note)
		return
	}
	in.Search, in.SearchAtBase, in.SearchSource = s, atBase, "git "+s.Rev
	in.SearchBase = review.GitSearchAt(ctx, ".", pr.BaseSHA)
	if atBase {
		in.SearchSource += " (base commit)"
	}
}
