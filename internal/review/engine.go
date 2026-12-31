// Package review turns a set of changed files into validated review
// findings and a walkthrough, using any llm.Client.
package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Severity of a finding.
type Severity string

const (
	Critical Severity = "critical"
	Major    Severity = "major"
	Minor    Severity = "minor"
	Nitpick  Severity = "nitpick"
)

var severityRank = map[Severity]int{Critical: 4, Major: 3, Minor: 2, Nitpick: 1}

// ParseSeverity normalises a severity string; unknown values become minor.
func ParseSeverity(s string) Severity {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "blocker", "high-critical":
		return Critical
	case "major", "high", "error":
		return Major
	case "minor", "medium", "warning":
		return Minor
	case "nitpick", "nit", "low", "info", "trivial":
		return Nitpick
	}
	return Minor
}

// AtLeast reports whether s is at least as severe as min.
func (s Severity) AtLeast(min Severity) bool { return severityRank[s] >= severityRank[min] }

// Finding is one validated review comment.
type Finding struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	OldLine   int    `json:"-"`
	// Side is SideOld when the lines are the old file's: a finding on a
	// deleted file, which has no new lines. Empty is the new side.
	Side        string   `json:"side,omitempty"`
	Severity    Severity `json:"severity"`
	Category    string   `json:"category"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Suggestion  string   `json:"suggestion,omitempty"`
	Confidence  float64  `json:"confidence"`
	Source      string   `json:"source"` // llm, verifier, secret-scan
	Fingerprint string   `json:"fingerprint"`
	// Kind is "issue" (default) or "question" (depends on data, config or
	// intent the code does not show; asked, not asserted).
	Kind string `json:"kind,omitempty"`
	// Verdict is what the verification pass said of this finding
	// (confirmed, question, false_positive or speculative; the last two
	// only when the finding was kept as a question), and VerdictReason why.
	// Empty when verification did not run or did not judge it.
	Verdict       string `json:"verdict,omitempty"`
	VerdictReason string `json:"verdict_reason,omitempty"`
	// Preexisting: the problem was there before the change, which only
	// edited its lines in passing. It is still posted and still blocks an
	// approval, but doesn't lower the scores.
	Preexisting bool `json:"preexisting,omitempty"`
	// URL links to the inline comment posted for this finding (empty when
	// not posted, or when the code host did not say where it is).
	URL string `json:"url,omitempty"`

	lineText string
	// removal: the finding is on a file the change only removes lines from.
	removal bool
	// carried is the earlier finding this one stands for (Result.Carried).
	carried *PrevFinding
	// repeat marks a finding already posted on the PR while it goes
	// through verification with the new ones.
	repeat bool
}

// SideOld marks a finding whose line numbers are the old file's.
const SideOld = "old"

// KindQuestion marks a finding posted as a question to the author.
const KindQuestion = "question"

// Highlight is a group of release-notes bullets.
type Highlight struct {
	Type  string   `json:"type"`
	Items []string `json:"items"`
}

// Cohort groups related files in the walkthrough.
type Cohort struct {
	Label   string   `json:"label"`
	Files   []string `json:"files"`
	Summary string   `json:"summary"`
}

// SkippedFile is a changed file that was not reviewed.
type SkippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	// used: a deleted file that something still names.
	used bool
}

// Result of a review run.
type Result struct {
	Summary       string            `json:"summary"`
	Cohorts       []Cohort          `json:"cohorts"`
	Effort        int               `json:"effort"`
	Poem          string            `json:"poem,omitempty"`
	FileSummaries map[string]string `json:"file_summaries"`
	// Findings are the comments to post inline (sorted, capped).
	Findings []Finding `json:"findings"`
	// Overflow are valid findings beyond max_comments.
	Overflow []Finding `json:"overflow,omitempty"`
	// Repeated are findings already posted on the PR that are still present.
	// They are not posted again but count towards the scores.
	Repeated []Finding `json:"repeated,omitempty"`
	// AlreadyPosted counts findings that match comments from earlier runs.
	AlreadyPosted int           `json:"already_posted"`
	Dropped       int           `json:"dropped"` // invalid lines, low confidence, below min severity
	Reviewed      []string      `json:"reviewed"`
	Unchanged     []string      `json:"unchanged,omitempty"` // skipped by incremental review
	Skipped       []SkippedFile `json:"skipped,omitempty"`
	// FilesIncomplete: the code host's list of changed files was cut short,
	// with why (issue #155). The PR has files that are in none of the lists
	// here, so it can't be approved. "" when every file is known.
	FilesIncomplete string   `json:"files_incomplete,omitempty"`
	Errors          []string `json:"errors,omitempty"` // failed batches (partial review)
	// Truncated lists the model calls whose answer was cut off at
	// max_tokens and what was done about it (a retry with a higher limit,
	// a split batch), so operators can tune max_tokens and batch_tokens.
	Truncated []string `json:"truncated,omitempty"`
	// LLMCalls are the review's model calls with their stop reasons.
	LLMCalls []LLMCall `json:"llm_calls,omitempty"`
	// PromptLayout is how the prompts were laid out: "shared" (one system
	// prompt, the PR and diff first in every step, read from the prompt
	// cache after the first call) or "per_step" (review.prompt_layout).
	PromptLayout string   `json:"prompt_layout,omitempty"`
	Guidelines   []string `json:"guidelines,omitempty"` // guideline files used
	// ConfigChanges lists review config / guideline files this PR edits.
	// Their new versions apply only after merge (rules come from the target).
	ConfigChanges []string `json:"config_changes,omitempty"`
	// Highlights are release-notes bullets for the PR description.
	Highlights []Highlight `json:"highlights,omitempty"`
	// SuggestedTitle is a generated Conventional Commits title; TitleAccurate
	// tells whether the current title already fits. SuggestedTitle keeps the
	// current one's draft marker and ticket keys; it is empty with title.mode off.
	SuggestedTitle string `json:"suggested_title,omitempty"`
	TitleAccurate  bool   `json:"title_accurate"`
	// TitleChange is the title set on the PR by this review (nil for none),
	// and TitleSet the last one the bot set, kept in the summary's state.
	TitleChange *TitleChange `json:"title_change,omitempty"`
	TitleSet    string       `json:"-"`
	// DescriptionCheck names what the PR description gets wrong or omits.
	DescriptionCheck string `json:"description_check,omitempty"`
	// Scores rate the change 1-100 (quality, security, maintainability).
	Scores *Scores `json:"scores,omitempty"`
	// ScoreChanges are the scores that moved from the previous review,
	// with why (empty without a previous review to anchor to).
	ScoreChanges []ScoreChange `json:"score_changes,omitempty"`
	// ScoreBasis says which findings each score rests on (issue #70).
	ScoreBasis []ScoreBasis `json:"score_basis,omitempty"`
	// SeverityMix counts this review's new findings (inline and overflow)
	// by severity, and questions apart, so operators can spot a model that
	// inflates severities.
	SeverityMix map[string]int `json:"severity_mix"`
	// ScoresNote says why Scores is empty when the review gave none (for
	// example, the walkthrough failed). No scores are made up then.
	ScoresNote string `json:"scores_note,omitempty"`
	// ScoresOutdated: there are no scores because nothing of the new code
	// was reviewed, so earlier scores (on labels) don't fit it either.
	ScoresOutdated bool `json:"scores_outdated,omitempty"`
	// CrossFile reports the related code from other files the review used
	// (issue #69; nil when off).
	CrossFile *CrossFileStats `json:"cross_file,omitempty"`
	// Upgrades are the libraries the change raises to a new major version,
	// and what still uses the functions that removes.
	Upgrades []UpgradeCheck `json:"upgrades,omitempty"`
	// Verification reports the second-pass check of the findings.
	Verification *Verification `json:"verification,omitempty"`
	// CrossChecked counts findings that said something was missing
	// although another changed file adds it, and that verification did not
	// judge: they are posted as questions (issue #79).
	CrossChecked int `json:"cross_checked,omitempty"`
	// Coverage is how much of the PR has been reviewed so far. Files over
	// max_files are in Skipped (issue #137).
	Coverage *Coverage `json:"coverage,omitempty"`
	// ChangedLinesOnly are the reviewed files of a large PR of which the
	// model saw just the changed lines: at least minSameEdit files make the
	// same edit.
	ChangedLinesOnly []string `json:"changed_lines_only,omitempty"`
	// LongLines are the changed lines too long for a prompt of which only
	// the changed parts were read (issue #174).
	LongLines []LongLine `json:"long_lines,omitempty"`
	// Diagram is the flow diagram (issue #34; nil when none was drawn),
	// DiagramNote why none was, and DiagramUsage its tokens (also counted
	// in Usage).
	Diagram      *Diagram  `json:"diagram,omitempty"`
	DiagramNote  string    `json:"diagram_note,omitempty"`
	DiagramUsage llm.Usage `json:"diagram_usage"`
	// Labels are the labels picked for the PR (issue #35; nil when off),
	// and LabelsUsage their tokens (also counted in Usage).
	Labels      *LabelResult `json:"labels,omitempty"`
	LabelsUsage llm.Usage    `json:"labels_usage"`
	// LabelState is what the summary keeps about labels (set by the runner
	// once it has applied them).
	LabelState *LabelState `json:"-"`
	Model      string      `json:"model"`
	// Profile is the review profile used (chill, balanced, assertive).
	Profile  string        `json:"profile,omitempty"`
	Usage    llm.Usage     `json:"usage"`
	Duration time.Duration `json:"duration"`

	// carry are the previous review's scores, kept in the summary's state
	// when this review gave none, so the next review still anchors to them.
	carry   *carriedScores
	HeadSHA string `json:"head_sha"`
	BaseSHA string `json:"base_sha"`
	// Config is the commit the repository's settings were read from (nil
	// for a local review, which reads the working tree).
	Config        *ConfigSource `json:"config_source,omitempty"`
	IncrementalOf string        `json:"incremental_of,omitempty"`
	// Previous says what became of the previous review's open findings:
	// fixed, dismissed (thread resolved, code unchanged) or still open.
	Previous *PreviousFindings `json:"previous_findings,omitempty"`
	// Replies are the open findings whose replies were checked against the
	// code; the accepted ones were dropped.
	Replies []ReplyCheck `json:"reply_checks,omitempty"`
	// FixChecks are the open findings whose own lines didn't change while
	// the code near them did, checked for a fix.
	FixChecks []FixCheck `json:"fix_checks,omitempty"`
	// Carried are earlier findings not reported again whose code didn't
	// change: not posted, but they count towards the scores and block an
	// approval like any open finding.
	Carried []Finding `json:"-"`
	// open is what the summary's state keeps for the next review.
	open []PrevFinding
	// deletions is State.Deletions for the next review.
	deletions []string
	// parts is State.DeletionParts for the next review.
	parts map[string]ReadPart
	// left are the files over max_files, and earlier the ones in Unchanged.
	left, earlier []*diff.File
	// covered and pending are State.Covered and State.Pending.
	covered map[string]string
	pending int
	// maxFiles is the limit the review ran with; continues says that the
	// next review takes the files this one left out.
	maxFiles  int
	continues bool
	// undone is State.Upgrades, and lateUses the uses found by lookups that
	// the last review didn't finish.
	undone   []UndoneLookups
	lateUses []lateUse
}

// allFindings are the new, overflow and repeated findings: everything still
// wrong with the change.
func (r *Result) allFindings() []Finding {
	out := append(append([]Finding{}, r.Findings...), r.Overflow...)
	return append(out, r.Repeated...)
}

// Input to a review run.
type Input struct {
	PR *vcs.PR
	// Commits are the PR's commits, oldest first (nil when unknown).
	Commits []vcs.Commit
	Files   []diff.File
	// FilesIncomplete says why files are missing from Files ("" when it has
	// all of the PR's files).
	FilesIncomplete string
	Repo            config.RepoConfig
	// Content returns a file's new-side content for context; may be nil.
	Content func(ctx context.Context, path string) ([]byte, error)
	// OnlyPaths restricts review to these paths (incremental); nil = all.
	OnlyPaths map[string]bool
	// IncrementalFrom is the previously reviewed SHA, for reporting.
	IncrementalFrom string
	// PrevFileSummaries carries summaries of files not re-reviewed.
	PrevFileSummaries map[string]string
	// PrevDeletions are the deletion-only files an earlier review read in
	// full; the others are reviewed even when OnlyPaths leaves them out.
	PrevDeletions map[string]bool
	// PrevDeletionParts are the large deletions, and other large changes,
	// read in part so far.
	PrevDeletionParts map[string]ReadPart
	// PrevCovered are the files earlier reviews read, with the commit each
	// was read at, still as it was then unless OnlyPaths has it. A file
	// missing here is reviewed even when OnlyPaths leaves it out. nil:
	// unknown (older summaries), all of them were read.
	PrevCovered map[string]string
	// PrevUpgrades are the major-upgrade lookups the last review didn't
	// finish.
	PrevUpgrades []UndoneLookups
	// Known fingerprints of comments already on the PR.
	Known map[string]bool
	// Guidelines are repository guideline files (AGENTS.md and similar).
	Guidelines []Guideline
	// Existing are the bot's inline comments already on the PR; a finding
	// about the same code and topic counts as already posted.
	Existing []vcs.PostedComment
	// PrevScores are the previous review's scores, at PrevScoresSHA, to
	// anchor this review's scores to (nil scores from scratch). PrevOpen
	// is how many findings were open per score then (nil when unknown).
	PrevScores    *Scores
	PrevScoresSHA string
	PrevOpen      map[string]int
	// PrevFindings are the previous review's open findings, with Changed
	// set by the caller (nil when unknown: older summaries, --full).
	PrevFindings []PrevFinding
	// PrevDiagram is the previous review's flow diagram, kept by an
	// incremental review whose changes don't touch it.
	PrevDiagram *Diagram
	// Labels is what the runner read about labels (nil when off).
	Labels *LabelInput
	// Search finds code in other files for cross-file context (nil: none).
	// SearchSource names it for the result; SearchAtBase says it searches
	// the base commit, where the files the PR changes are out of date.
	// SearchNote says why there is no Search, for the result.
	Search       CodeSearch
	SearchSource string
	SearchAtBase bool
	SearchNote   string
	// SearchBase reads the base commit, for what the change replaces; nil
	// when the checkout doesn't have it.
	SearchBase CodeSearch
}

// Engine runs reviews.
type Engine struct {
	LLM llm.Client
	// VerifyLLM runs the verification pass; nil uses LLM. A different model
	// catches more of the first model's mistakes.
	VerifyLLM llm.Client
	Limits    config.Review
	Logger    *slog.Logger
	// FindingsOnly skips the walkthrough call (and the diagram and labels,
	// which build on it): review, verification and filters only. Used by
	// codereview eval, which scores findings and nothing else.
	FindingsOnly bool
}

type unit struct {
	file   *diff.File
	text   string
	tokens int
	hunks  []diff.Hunk // the file's hunks in this unit
	vis    visible     // the lines of the new file that text shows
}

func estimateTokens(s string) int { return len(s)/4 + 1 }

// Run reviews the input. It returns an error only when nothing could be
// reviewed; partial failures are listed in Result.Errors.
func (e *Engine) Run(ctx context.Context, in Input) (*Result, error) {
	start := time.Now()
	log := e.Logger
	if log == nil {
		log = slog.Default()
	}
	res := &Result{FileSummaries: map[string]string{}, Model: e.LLM.Name(), Profile: profileName(in.Repo), maxFiles: e.Limits.MaxFiles,
		continues: in.Repo.AutoReview.Incremental == nil || *in.Repo.AutoReview.Incremental}
	calls := &callLog{}
	ctx = withCallLog(ctx, calls)
	defer func() {
		calls.mu.Lock()
		defer calls.mu.Unlock()
		res.LLMCalls, res.Truncated = calls.calls, calls.truncated
	}()
	if in.PR != nil {
		res.HeadSHA, res.BaseSHA = in.PR.HeadSHA, in.PR.BaseSHA
	}
	res.IncrementalOf, res.FilesIncomplete = in.IncrementalFrom, in.FilesIncomplete
	for _, g := range in.Guidelines {
		res.Guidelines = append(res.Guidelines, g.Path)
	}

	ups := e.findUpgrades(ctx, in)
	in.reviewUpgrades(ups)
	lateNotes := e.finishUpgrades(ctx, &in, res, ups)

	var files, removals, all []*diff.File // all: the reviewable files that don't only remove lines
	byPath := map[string]*diff.File{}
	var unread []*diff.File // deletions to check by name
	for i := range in.Files {
		f := &in.Files[i]
		if r := skipReason(f, &in.Repo); r != "" {
			res.Skipped = append(res.Skipped, SkippedFile{Path: f.Path, Reason: r})
			if checkedByName(f, r) {
				unread = append(unread, f)
			}
			continue
		}
		removal := onlyRemoves(f)
		settled := in.PrevCovered == nil || in.PrevCovered[f.Path] != ""
		if removal {
			settled = in.deletionSettled(f.Path)
		} else {
			all = append(all, f)
		}
		if in.OnlyPaths != nil && !in.OnlyPaths[f.Path] && settled {
			res.keepReviewed(in, f)
			continue
		}
		if removal {
			removals = append(removals, f)
			continue
		}
		files = append(files, f)
	}
	if on := e.Limits.Approve.UnusedDeletions; on != nil && *on {
		checkUnused(ctx, in, res, unread)
	}
	// Above max_files the riskiest files are reviewed now and the others are
	// left for the next review; until then they keep the bot from approving.
	picked := selectFiles(files, all, in.OnlyPaths, ups, e.Limits.MaxFiles)
	files = picked.files
	for _, f := range picked.left {
		if in.PrevCovered[f.Path] != "" && !in.OnlyPaths[f.Path] {
			// The same commit again: what an earlier review read of it counts.
			res.keepReviewed(in, f)
			continue
		}
		res.left = append(res.left, f)
		res.Skipped = append(res.Skipped, SkippedFile{Path: f.Path, Reason: SkipOverLimit})
		res.keepPart(f.Path, in.PrevDeletionParts[f.Path])
	}
	// Deletions get what is left of max_files and a token budget of their
	// own, so a mass deletion doesn't cost the rest of the PR its review.
	whole := slices.Clone(files)
	removed, parts, tooMany := e.admitRemovals(in, removals, e.Limits.MaxFiles-len(files))
	for _, s := range tooMany {
		i := slices.IndexFunc(removals, func(f *diff.File) bool { return f.Path == s.Path })
		if !in.OnlyPaths[s.Path] && in.deletionSettled(s.Path) {
			res.keepReviewed(in, removals[i])
			continue
		}
		if s.Reason == SkipOverLimit {
			res.left = append(res.left, removals[i])
		}
		res.Skipped = append(res.Skipped, s)
		if p, ok := in.PrevDeletionParts[s.Path]; ok {
			res.keepPart(s.Path, p)
		}
	}
	for _, f := range removed {
		whole = append(whole, f)
		if p := parts[f.Path]; p != nil {
			f = p.file
		}
		files = append(files, f)
	}
	// shown is files as the prompts have them: very long lines in pieces, and
	// of a change too large for one review only the part to read now.
	shown := make([]*diff.File, len(files))
	longLines := map[string][]LongLine{}
	for i, f := range files {
		byPath[f.Path] = f
		shown[i], longLines[f.Path] = cutLongLines(f, e.longLine())
	}
	e.readInParts(in, shown, parts)
	for i, f := range shown {
		if p := parts[f.Path]; p != nil && !f.RemovedOnly() {
			shown[i] = p.file
		}
	}
	everything := slices.Concat(files, res.left)
	upNotes := e.checkUpgrades(ctx, in, res, in.upgradesOf(ups, everything))
	for p, n := range lateNotes {
		if upNotes == nil {
			upNotes = map[string]string{}
		}
		upNotes[p] += n
	}
	// Files that aren't reviewed but hold the only place of an upgrade that
	// breaks something: a finding needs a line to be on.
	anchors := in.upgradeAnchors(res.Upgrades, upNotes)
	for _, f := range anchors {
		byPath[f.Path] = f
	}
	if len(files)+len(anchors) == 0 {
		res.Summary = "No reviewable changes."
		if len(res.Unchanged) > 0 {
			res.Summary = "No new reviewable changes since the last review."
		}
		if unusedDeletions(res.Skipped) > 0 && len(res.Unchanged) == 0 {
			res.Summary = "Nothing to review but deleted files, which were checked by name."
		}
		res.cover(in, nil)
		e.checkFixes(ctx, res, &in)
		e.checkReplies(ctx, res, &in)
		e.keepOpen(res, in)
		if res.Scores == nil {
			e.nothingToScore(res, in)
		}
		res.Duration = time.Since(start)
		return res, nil
	}

	// Deterministic secret scan first, also of the files over max_files.
	var findings []Finding
	for _, f := range everything {
		findings = append(findings, scanSecrets(f)...)
	}

	contents := e.fetchContents(ctx, in, files)
	xf := e.newCrossFile(ctx, in, whole, contents)
	if xf != nil {
		res.CrossFile = xf.stats
	}
	notes := removalNotes(whole, parts, xf)
	for p, n := range upNotes {
		notes[p] += n
	}
	res.findLateUses(in)
	for p, n := range e.constantNotes(ctx, in, files, contents) {
		notes[p] += n
	}
	for i, f := range files {
		if inPieces(shown[i]) {
			notes[f.Path] += longLineNote
		}
		if p := parts[f.Path]; p != nil && !f.RemovedOnly() {
			notes[f.Path] += changePartNote(p)
			if s := in.PrevFileSummaries[f.Path]; p.from > 0 && s != "" {
				res.FileSummaries[f.Path] = s // of the parts read before
			}
		}
	}
	// Looked up above in full, shown without the length of very long lines.
	for p, c := range contents {
		contents[p] = clipLines(c, e.longLine())
	}
	units := e.buildUnits(in, slices.Concat(shown, anchors), contents, notes, picked.compact)
	batches := pack(units, e.Limits.BatchTokens-xf.reserve(e.Limits.BatchTokens), linkGroups(files))
	for _, b := range batches {
		seen := map[string]bool{}
		for i := range b {
			b[i].text = dropRepeatedConstants(b[i].text, seen)
		}
	}
	log.Info("reviewing", "files", len(files), "batches", len(batches), "model", e.LLM.Name())

	system := buildSystem(in.Repo, in.Guidelines)
	prHeader := changeContext(in, res)
	if len(batches) > 1 || len(res.left)+len(res.earlier) > 0 {
		// Each batch sees only some files: list them all, so a batch does
		// not report as missing what another file adds (issue #79), or one
		// that an earlier review read (issue #163). The
		// list is the same in every batch, which keeps prompt caching.
		prHeader += res.manifest(files, batchManifestNote, max(4000, e.Limits.BatchTokens*4/10))
	}
	// With the shared layout every step starts with the same system prompt
	// and its batch's PR and diff text (the prefix), so a model that caches
	// prompts reads them back instead of writing them again (issue #86).
	// Not for a model that gets its JSON schema apart from the prompt: a
	// step with another schema can't read that cache, and the provider holds
	// the answers to the schema only when it gets it (issue #134).
	var sh *sharedLayout
	layout := e.Limits.PromptLayout
	if layout == "shared" || ((layout == "" || layout == "auto") && llm.CachesPrompts(e.LLM) && !llm.SchemaOutsidePrompt(e.LLM)) {
		system = buildSharedSystem(in.Repo, in.Guidelines)
		sh = &sharedLayout{system: system, batches: batches}
		for _, b := range batches {
			sh.prefixes = append(sh.prefixes, batchPrefix(prHeader, xf, b, e.Limits.BatchTokens))
		}
		res.PromptLayout = "shared"
	} else {
		res.PromptLayout = "per_step"
	}

	// With review.passes > 1 each batch is reviewed several times
	// independently; the findings are merged (and deduplicated) below.
	passes := min(max(e.Limits.Passes, 1), 3)
	results := make([]batchResult, len(batches)*passes)
	label := func(i, pass int) string {
		l := fmt.Sprintf("batch %d", i+1)
		if passes > 1 {
			l += fmt.Sprintf(" pass %d", pass+1)
		}
		return l
	}
	run := func(jobs []int) {
		sem := make(chan struct{}, max(e.Limits.Concurrency, 1))
		var wg sync.WaitGroup
		for _, j := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				i, pass := j/passes, j%passes
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					results[j].fails = []batchFail{{units: batches[i], err: ctx.Err()}}
					return
				}
				defer func() { <-sem }()
				results[j] = e.reviewUnits(ctx, system, prHeader, xf, sh, batches[i], pass, label(i, pass))
			}()
		}
		wg.Wait()
	}
	if sh == nil {
		jobs := make([]int, len(results))
		for j := range jobs {
			jobs[j] = j
		}
		run(jobs)
	} else {
		// The first call writes the prefix to the cache; started together,
		// the others would each write it too. For the same reason a batch's
		// second pass waits for its first: it then reads the whole batch
		// from the cache.
		run([]int{0})
		for pass := range passes {
			var jobs []int
			for i := range batches {
				if j := i*passes + pass; j > 0 {
					jobs = append(jobs, j)
				}
			}
			run(jobs)
		}
	}
	if sh != nil && (layout == "" || layout == "auto") && e.LLM != nil {
		// The model said it caches, but the first call shows no cache use:
		// later steps would repeat the diff at the full price.
		if u := results[0].usage; len(results[0].outs) > 0 && u.CachedInputTokens == 0 && u.CacheWriteInputTokens == 0 {
			sh.noReuse = true
			log.Info("prompt cache unused by the first batch: verification uses the per-step layout")
		}
	}

	failed := 0 // batches where every pass failed
	incomplete := map[string]bool{}
	failedPasses := map[string]map[int]bool{} // per path, the passes that didn't read all of it
	for j, r := range results {
		i := j / passes
		if len(r.fails) > 0 {
			batchFailed := true
			for k := i * passes; k < (i+1)*passes; k++ {
				batchFailed = batchFailed && len(results[k].outs) == 0
			}
			if batchFailed && j%passes == passes-1 {
				failed++
			}
			label := fmt.Sprintf("batch %d", i+1)
			if passes > 1 {
				label += fmt.Sprintf(" pass %d", j%passes+1)
			}
			for _, fe := range r.fails {
				for _, p := range unitPaths(fe.units) {
					incomplete[p] = true
					if failedPasses[p] == nil {
						failedPasses[p] = map[int]bool{}
					}
					failedPasses[p][j%passes] = true
				}
				res.Errors = append(res.Errors, fmt.Sprintf("%s (%s): %v", firstNonEmpty(fe.label, label), strings.Join(unitPaths(fe.units), ", "), fe.err))
				log.Error("review batch failed", "batch", firstNonEmpty(fe.label, label), "error", fe.err)
			}
		}
		res.Usage = res.Usage.Add(r.usage)
		for _, out := range r.outs {
			for _, fs := range out.Files {
				p := normPath(fs.Path)
				if _, ok := byPath[p]; !ok || strings.TrimSpace(fs.Summary) == "" {
					continue
				}
				if prev := res.FileSummaries[p]; prev != "" && !strings.Contains(prev, fs.Summary) {
					res.FileSummaries[p] = prev + " " + strings.TrimSpace(fs.Summary)
				} else {
					res.FileSummaries[p] = strings.TrimSpace(fs.Summary)
				}
			}
			for _, c := range out.Comments {
				f, ok := byPath[normPath(c.Path)]
				if !ok {
					res.Dropped++
					continue
				}
				fd, ok := validate(f, rawComment{int(c.StartLine), int(c.EndLine), c.Severity, c.Category, c.Title, c.Body, c.Suggestion, float64(c.Confidence), c.Kind})
				if !ok {
					res.Dropped++
					continue
				}
				findings = append(findings, fd)
			}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if failed == len(batches) {
		return nil, fmt.Errorf("all %d review batches failed: %s", failed, strings.Join(res.Errors, "; "))
	}
	for i, f := range files {
		for _, l := range longLines[f.Path] {
			if shown[i].HunkFor(l.Line) != nil {
				res.LongLines = append(res.LongLines, l)
			}
		}
		if p := parts[f.Path]; p != nil {
			if incomplete[f.Path] {
				p.to = p.from // read it again
			}
			if !p.done() {
				// Findings on it count, but nobody read all of it.
				res.keepPart(f.Path, ReadPart{Lines: p.to, Hash: p.hash})
				res.Skipped = append(res.Skipped, SkippedFile{Path: f.Path, Reason: p.skipReason(res.continues)})
				continue
			}
		}
		res.Reviewed = append(res.Reviewed, f.Path)
		if onlyRemoves(f) && !incomplete[f.Path] {
			res.deletions = append(res.deletions, f.Path)
		}
		if picked.compact[f.Path] {
			res.ChangedLinesOnly = append(res.ChangedLinesOnly, f.Path)
		}
	}
	failedFiles := map[string]bool{}
	for p, ps := range failedPasses {
		if len(ps) == passes && parts[p] == nil {
			failedFiles[p] = true
		}
	}
	res.cover(in, failedFiles)

	kept := e.filter(res, in, findings)
	if e.Limits.Verify == nil || *e.Limits.Verify {
		// Findings already posted on the PR are verified too: they count
		// towards the scores, so a speculative one must not slip through
		// just because an earlier run posted it.
		repeats := res.Repeated
		res.Repeated = nil
		for i := range repeats {
			repeats[i].repeat = true
		}
		verified := e.verify(ctx, res, in, byPath, contents, notes, xf, sh.reuse(e.VerifyLLM), append(kept, repeats...))
		kept = kept[:0:0]
		for _, f := range verified {
			if f.repeat {
				res.Repeated = append(res.Repeated, f)
			} else {
				kept = append(kept, f)
			}
		}
		kept = e.filter(res, in, kept) // fingerprints and dedupes findings the verifier added
	}
	changed := res.wholeChange(files)
	crossCheckMissing(res, kept, changed, xf)
	crossCheckMissing(res, res.Repeated, changed, xf)
	e.rankAndCap(res, in, kept)
	res.SeverityMix = severityMix(append(append([]Finding{}, res.Findings...), res.Overflow...))
	e.checkFixes(ctx, res, &in)
	e.checkReplies(ctx, res, &in)
	e.reconcile(res, in)
	if !e.FindingsOnly {
		e.walkthrough(ctx, res, in, files)
		e.diagram(ctx, res, in)
		e.labels(ctx, res, in)
	}
	for _, u := range []llm.Usage{res.DiagramUsage, res.LabelsUsage} {
		res.Usage = res.Usage.Add(u)
	}
	res.open = res.openState(in.Files)
	res.Duration = time.Since(start)
	return res, nil
}

func (e *Engine) fetchContents(ctx context.Context, in Input, files []*diff.File) map[string]string {
	out := map[string]string{}
	if in.Content == nil {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, f := range files {
		if f.Status == diff.Deleted {
			continue // there is no new content
		}
		wg.Add(1)
		go func(f *diff.File) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			data, err := in.Content(ctx, f.Path)
			if err != nil || bytes.IndexByte(data, 0) >= 0 {
				return
			}
			if len(data) > 8<<20 { // context only; skip huge files
				return
			}
			mu.Lock()
			out[f.Path] = string(data)
			mu.Unlock()
		}(f)
	}
	wg.Wait()
	return out
}

// buildUnits renders the files for the prompt; of the ones in compact only
// the changed lines.
func (e *Engine) buildUnits(in Input, files []*diff.File, contents, notes map[string]string, compact map[string]bool) []unit {
	budget := e.Limits.BatchTokens
	var units []unit
	for _, f := range files {
		instr := append(in.Repo.InstructionsFor(f.Path), nestedFor(in.Guidelines, f.Path)...)
		if compact[f.Path] {
			txt := fileBlock(f, changedLines(f.Hunks), instr, notes[f.Path]+sameEditNote, "")
			if t := estimateTokens(txt); t <= budget {
				units = append(units, unit{f, txt, t, f.Hunks, visible{}})
				continue
			}
		}
		full := fileBlock(f, f.Hunks, instr, notes[f.Path]+e.fileContext(f, contents[f.Path]), "")
		if t := estimateTokens(full); t <= budget {
			units = append(units, unit{f, full, t, f.Hunks, e.shown(f, contents[f.Path])})
			continue
		}
		// Too big: drop full content, then split by hunks.
		parts := splitHunks(f.Hunks, budget*4*3/4)
		for i, hs := range parts {
			label := ""
			if len(parts) > 1 {
				label = fmt.Sprintf("part %d of %d", i+1, len(parts))
			}
			// Keep a small window around this part's hunks if it fits.
			n := 15
			txt := fileBlock(f, hs, instr, notes[f.Path]+excerptBlock(contents[f.Path], hs, n), label)
			if estimateTokens(txt) > budget {
				n = 0
				txt = fileBlock(f, hs, instr, notes[f.Path], label)
			}
			units = append(units, unit{f, txt, estimateTokens(txt), hs, visible{spans: spansAround(lineCount(contents[f.Path]), hs, n)}})
		}
	}
	return units
}

// splitHunks groups hunks so each group renders under maxChars. A single
// oversized hunk is cut into line ranges.
func splitHunks(hunks []diff.Hunk, maxChars int) [][]diff.Hunk {
	var out [][]diff.Hunk
	var cur []diff.Hunk
	size := 0
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
			cur, size = nil, 0
		}
	}
	for _, h := range hunks {
		for _, piece := range cutHunk(h, maxChars) {
			ps := hunkChars(piece)
			if size+ps > maxChars {
				flush()
			}
			cur = append(cur, piece)
			size += ps
		}
	}
	flush()
	return out
}

func hunkChars(h diff.Hunk) int {
	n := 40
	for _, l := range h.Lines {
		n += len(l.Text) + 10
	}
	return n
}

func cutHunk(h diff.Hunk, maxChars int) []diff.Hunk {
	if hunkChars(h) <= maxChars {
		return []diff.Hunk{h}
	}
	var out []diff.Hunk
	cur := diff.Hunk{Section: h.Section}
	size := 40
	for _, l := range h.Lines {
		if size+len(l.Text)+10 > maxChars && len(cur.Lines) > 0 {
			out = append(out, finishPiece(cur))
			cur, size = diff.Hunk{Section: h.Section}, 40
		}
		cur.Lines = append(cur.Lines, l)
		size += len(l.Text) + 10
	}
	if len(cur.Lines) > 0 {
		out = append(out, finishPiece(cur))
	}
	return out
}

func finishPiece(h diff.Hunk) diff.Hunk {
	lastNew, lastOld := 0, 0 // a long line has several pieces
	for _, l := range h.Lines {
		if l.NewNo > 0 && h.NewStart == 0 {
			h.NewStart = l.NewNo
		}
		if l.OldNo > 0 && h.OldStart == 0 {
			h.OldStart = l.OldNo
		}
		if l.Kind != diff.Del && l.NewNo != lastNew {
			h.NewLines++
			lastNew = l.NewNo
		}
		if l.Kind != diff.Add && l.OldNo != lastOld {
			h.OldLines++
			lastOld = l.OldNo
		}
	}
	return h
}

// addedWhole reports whether f is a new file whose diff is its whole
// content: showing the content too would send every line twice.
func addedWhole(f *diff.File, content string) bool {
	return f.Status == diff.Added && content != "" && f.AddedCount() == lineCount(content)
}

func lineCount(content string) int {
	if content == "" {
		return 0
	}
	return strings.Count(strings.TrimSuffix(content, "\n"), "\n") + 1
}

// fileContext is the context shown with a file's diff.
func (e *Engine) fileContext(f *diff.File, content string) string {
	if addedWhole(f, content) {
		return ""
	}
	return e.contextBlock(content, f.Hunks)
}

// shown is the part of the new file that fileContext and the diff show.
func (e *Engine) shown(f *diff.File, content string) visible {
	n := lineCount(content)
	if addedWhole(f, content) || n > 0 && n <= e.Limits.FullFileMaxLines {
		return visible{all: true}
	}
	return visible{spans: spansAround(n, f.Hunks, e.Limits.ContextLines)}
}

// contextBlock renders the new file for context: whole when it is small,
// otherwise numbered excerpts around the hunks.
func (e *Engine) contextBlock(content string, hunks []diff.Hunk) string {
	if content == "" {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	if len(lines) <= e.Limits.FullFileMaxLines {
		var b strings.Builder
		fmt.Fprintf(&b, "<full_content lines=\"%d\">\n", len(lines))
		for i, l := range lines {
			fmt.Fprintf(&b, "%5d | %s\n", i+1, l)
		}
		b.WriteString("</full_content>\n")
		return b.String()
	}
	return excerptBlock(content, hunks, e.Limits.ContextLines)
}

// excerptBlock renders numbered windows of n lines around each hunk's new
// range, merging overlapping windows.
func excerptBlock(content string, hunks []diff.Hunk, n int) string {
	if content == "" || n <= 0 || len(hunks) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	spans := spansAround(len(lines), hunks, n)
	if len(spans) == 0 {
		return ""
	}
	var b strings.Builder
	ranges := make([]string, len(spans))
	for i, sp := range spans {
		ranges[i] = fmt.Sprintf("%d-%d", sp[0], sp[1])
	}
	fmt.Fprintf(&b, "<context_excerpt total_lines=\"%d\" ranges=\"%s\">\n", len(lines), strings.Join(ranges, ","))
	for i, sp := range spans {
		if i > 0 {
			b.WriteString("  ... |\n")
		}
		for ln := sp[0]; ln <= sp[1]; ln++ {
			fmt.Fprintf(&b, "%5d | %s\n", ln, lines[ln-1])
		}
	}
	b.WriteString("</context_excerpt>\n")
	return b.String()
}

// spansAround are the line ranges (1-based, inclusive) within n lines of the
// hunks' new sides, overlapping ones merged, in a file of total lines.
func spansAround(total int, hunks []diff.Hunk, n int) [][2]int {
	var spans [][2]int
	for _, h := range hunks {
		from := max(1, h.NewStart-n)
		to := min(total, h.NewStart+max(h.NewLines, 1)-1+n)
		if from > to {
			continue
		}
		if k := len(spans) - 1; k >= 0 && from <= spans[k][1]+1 {
			spans[k][1] = max(spans[k][1], to)
			continue
		}
		spans = append(spans, [2]int{from, to})
	}
	return spans
}

func fileBlock(f *diff.File, hunks []diff.Hunk, instr []string, content, part string) string {
	var b strings.Builder
	attrs := fmt.Sprintf(`path=%q status=%q`, f.Path, f.Status)
	if f.Status == diff.Renamed {
		attrs += fmt.Sprintf(` old_path=%q`, f.OldPath)
	}
	if part != "" {
		attrs += fmt.Sprintf(` part=%q`, part)
	}
	fmt.Fprintf(&b, "\n<file %s>\n", attrs)
	if len(instr) > 0 {
		b.WriteString("<instructions>\n" + strings.Join(instr, "\n") + "\n</instructions>\n")
	}
	b.WriteString(content) // pre-rendered <full_content> or <context_excerpt>
	b.WriteString("<diff>\n" + annotated(f, hunks) + "</diff>\n</file>\n")
	return b.String()
}

// pack groups units into batches under the token budget, keeping files
// from the same directory together, and files that reference each other
// (groups maps a path to its group's key, see linkGroups) in one batch
// when the group fits the budget.
func pack(units []unit, budget int, groups map[string]string) [][]unit {
	key := func(u unit) string {
		if g, ok := groups[u.file.Path]; ok {
			return g
		}
		return u.file.Path
	}
	sort.SliceStable(units, func(i, j int) bool {
		if ki, kj := key(units[i]), key(units[j]); ki != kj {
			return ki < kj
		}
		return units[i].file.Path < units[j].file.Path
	})
	var out [][]unit
	var cur []unit
	size := 0
	for i := 0; i < len(units); {
		j, gsize := i, 0
		for j < len(units) && key(units[j]) == key(units[i]) {
			gsize += units[j].tokens
			j++
		}
		// Start a new batch for a group that fits on its own but not in
		// what is left of this one.
		if gsize <= budget && size+gsize > budget && len(cur) > 0 {
			out = append(out, cur)
			cur, size = nil, 0
		}
		for _, u := range units[i:j] {
			if size+u.tokens > budget && len(cur) > 0 {
				out = append(out, cur)
				cur, size = nil, 0
			}
			cur = append(cur, u)
			size += u.tokens
		}
		i = j
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func prContext(pr *vcs.PR) string {
	if pr == nil {
		return ""
	}
	// The bot's own summary block is not the author's description.
	body := StripDescriptionBlock(pr.Body)
	if len(body) > 4000 {
		body = body[:4000] + "\n[truncated]"
	}
	return fmt.Sprintf("<pull_request>\n<title>%s</title>\n<description>\n%s\n</description>\n</pull_request>\n", pr.Title, body)
}

type rawComment struct {
	start, end           int
	severity, category   string
	title, body, suggest string
	confidence           float64
	kind                 string // "question" or "issue"
}

// validate maps a model comment onto the diff. The range must sit inside
// one hunk and touch an added line (or a pure-deletion hunk), so the bot
// never comments on code the change did not touch.
func validate(f *diff.File, c rawComment) (Finding, bool) {
	if onlyRemoves(f) {
		return validateRemoval(f, c)
	}
	return validateLines(f, c)
}

func validateLines(f *diff.File, c rawComment) (Finding, bool) {
	end, start := c.end, c.start
	if end <= 0 {
		end = start
	}
	if start <= 0 || start > end {
		start = end
	}
	h := f.HunkFor(end)
	if h == nil || h.LineAt(end) == nil {
		return Finding{}, false
	}
	keepSuggestion := true
	if start != end && (f.HunkFor(start) != h || h.LineAt(start) == nil) {
		start = end
		keepSuggestion = false
	}
	added := f.AddedLines()
	touches := false
	hunkHasAdds := false
	for _, l := range h.Lines {
		if l.Kind == diff.Add {
			hunkHasAdds = true
		}
	}
	for n := start; n <= end; n++ {
		if added[n] {
			touches = true
			break
		}
	}
	if !touches && hunkHasAdds {
		return Finding{}, false
	}
	title := strings.TrimSpace(c.title)
	body := strings.TrimSpace(c.body)
	if title == "" && body == "" {
		return Finding{}, false
	}
	endLine := h.LineAt(end)
	fd := Finding{
		Path: f.Path, OldPath: f.OldPath, StartLine: start, EndLine: end,
		Severity: ParseSeverity(c.severity), Category: normCategory(c.category),
		Title: title, Body: body, Confidence: clamp01(c.confidence), Source: "llm",
		lineText: endLine.Text,
	}
	if endLine.Kind == diff.Context {
		fd.OldLine = endLine.OldNo
	}
	if strings.EqualFold(strings.TrimSpace(c.kind), KindQuestion) {
		fd.Kind = KindQuestion
		if severityRank[fd.Severity] > severityRank[Minor] {
			fd.Severity = Minor // a question is not a defect until answered
		}
	}
	if keepSuggestion {
		fd.Suggestion = cleanSuggestion(c.suggest)
		// A suggestion identical to the current code is noise.
		// One for a very long line was written without seeing all of it.
		cur := currentText(h, start, end)
		if fd.Suggestion == cur || slices.ContainsFunc(strings.Split(cur, "\n"), func(l string) bool { return len(l) > minLongLine }) {
			fd.Suggestion = ""
		}
	}
	return fd, true
}

func currentText(h *diff.Hunk, start, end int) string {
	var lines []string
	for n := start; n <= end; n++ {
		if l := h.LineAt(n); l != nil {
			lines = append(lines, l.Text)
		}
	}
	return strings.Join(lines, "\n")
}

func cleanSuggestion(s string) string {
	s = strings.TrimRight(s, " \n\t")
	if strings.HasPrefix(strings.TrimSpace(s), "```") {
		t := strings.TrimSpace(s)
		if nl := strings.IndexByte(t, '\n'); nl >= 0 {
			t = t[nl+1:]
		} else {
			return ""
		}
		t = strings.TrimSuffix(strings.TrimRight(t, " \n"), "```")
		s = strings.TrimRight(t, "\n")
	}
	if strings.Contains(s, "```") {
		return "" // would break the fence
	}
	return s
}

func normCategory(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	switch c {
	case "bug", "security", "performance", "reliability", "maintainability", "style", "docs", "tests":
		return c
	case "":
		return "bug"
	}
	return "maintainability"
}

func clamp01(v float64) float64 {
	if v <= 0 {
		return 0.6 // models that omit confidence
	}
	if v > 1 {
		return 1
	}
	return v
}

func normPath(p string) string {
	p = strings.TrimSpace(p)
	p = strings.TrimPrefix(p, "./")
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		return p[2:]
	}
	return p
}

func fingerprint(f Finding) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", f.Path, f.Category, strings.ToLower(f.Title), strings.TrimSpace(f.lineText))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// profileName is the profile minimums applies ("" is balanced).
func profileName(rc config.RepoConfig) string {
	if rc.Profile == "" {
		return string(config.Balanced)
	}
	return string(rc.Profile)
}

// thresholds per profile.
func minimums(rc config.RepoConfig) (Severity, float64) {
	sev, conf := Minor, 0.5
	switch rc.Profile {
	case config.Chill:
		sev, conf = Minor, 0.7
	case config.Assertive:
		sev, conf = Nitpick, 0.4
	}
	if rc.MinSeverity != "" {
		sev = ParseSeverity(rc.MinSeverity)
	}
	return sev, conf
}

// filter applies the profile thresholds, fingerprints findings, merges
// duplicates (keeping the most severe) and drops findings already posted.
func (e *Engine) filter(res *Result, in Input, findings []Finding) []Finding {
	minSev, minConf := minimums(in.Repo)
	best := map[string]Finding{}
	var order []string
	for _, f := range findings {
		if f.Source != "secret-scan" && f.Fingerprint == "" && (!f.Severity.AtLeast(minSev) || f.Confidence < minConf) {
			res.Dropped++
			continue
		}
		if f.Fingerprint == "" {
			f.Fingerprint = fingerprint(f)
		}
		if prev, ok := best[f.Fingerprint]; ok {
			if severityRank[f.Severity] > severityRank[prev.Severity] {
				best[f.Fingerprint] = f
			}
			continue
		}
		best[f.Fingerprint] = f
		order = append(order, f.Fingerprint)
	}
	var kept []Finding
	for _, fp := range order {
		f := best[fp]
		if (in.Known[fp] || postedBefore(f, in.Existing)) && !res.namesLateUse(f) {
			res.AlreadyPosted++
			// Still present: not posted again, but it counts for the scores.
			res.Repeated = append(res.Repeated, f)
			continue
		}
		kept = append(kept, f)
	}
	return mergeOverlapping(res, kept)
}

// postedBefore reports whether an earlier bot comment covers the finding:
// same file, within 2 lines, same topic (titles are worded differently from
// run to run, so the exact fingerprint is not enough).
func postedBefore(f Finding, existing []vcs.PostedComment) bool {
	for _, e := range existing {
		if e.Path != f.Path {
			continue
		}
		start := f.StartLine
		if start <= 0 {
			start = f.EndLine
		}
		if e.Line < start-2 || e.Line > f.EndLine+2 {
			continue
		}
		kind := ""
		if e.Question {
			kind = KindQuestion
		}
		if sameTopic(f, Finding{Path: e.Path, StartLine: e.Line, EndLine: e.Line, Title: e.Title, Kind: kind}) {
			return true
		}
	}
	return false
}

// mergeOverlapping folds findings that point at the same code (same file,
// line ranges within 2 lines) into one: an issue beats a question, then the
// higher severity, then the higher confidence. Two phrasings of one problem
// would otherwise be posted twice.
func mergeOverlapping(res *Result, fs []Finding) []Finding {
	near := func(a, b Finding) bool {
		as, bs := max(a.StartLine, 1), max(b.StartLine, 1)
		if a.StartLine == 0 {
			as = a.EndLine
		}
		if b.StartLine == 0 {
			bs = b.EndLine
		}
		return a.Path == b.Path && as <= b.EndLine+2 && bs <= a.EndLine+2
	}
	better := func(a, b Finding) bool {
		if (a.Kind == KindQuestion) != (b.Kind == KindQuestion) {
			return b.Kind == KindQuestion
		}
		if severityRank[a.Severity] != severityRank[b.Severity] {
			return severityRank[a.Severity] > severityRank[b.Severity]
		}
		return a.Confidence >= b.Confidence
	}
	var out []Finding
	for _, f := range fs {
		merged := false
		for i := range out {
			// Secret-scan hits and model findings about different things on
			// one line both stay; merge only same-source-type duplicates.
			if near(out[i], f) && (out[i].Source == "secret-scan") == (f.Source == "secret-scan") && sameTopic(out[i], f) {
				if better(f, out[i]) {
					out[i] = f
				}
				res.Dropped++
				merged = true
				break
			}
		}
		if !merged {
			out = append(out, f)
		}
	}
	return out
}

// sameTopic reports whether two nearby findings are about the same problem:
// their titles share two significant word stems (one if either is a
// question), or they share category and line.
// Distinct bugs on adjacent lines must stay separate.
func sameTopic(a, b Finding) bool {
	if a.Category != "" && a.Category == b.Category && a.EndLine == b.EndLine {
		return true
	}
	stems := map[string]bool{}
	for _, w := range titleStems(a.Title) {
		stems[w] = true
	}
	shared := 0
	for _, w := range titleStems(b.Title) {
		if stems[w] {
			shared++
		}
	}
	// A question that restates a nearby issue needs only one shared stem.
	if a.Kind == KindQuestion || b.Kind == KindQuestion {
		return shared >= 1
	}
	return shared >= 2
}

var stopWords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "from": true, "into": true, "when": true, "this": true, "that": true, "before": true, "after": true, "does": true, "missing": true}

// titleStems returns crude stems: lower-cased words of 4+ letters, cut to 6
// letters ("overwritten", "overwrite" -> "overwr").
func titleStems(t string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(t), func(r rune) bool { return r < 'a' || r > 'z' }) {
		if len(w) < 4 || stopWords[w] {
			continue
		}
		if len(w) > 6 {
			w = w[:6]
		}
		out = append(out, w)
	}
	return out
}

// rankAndCap orders findings (issues before questions, most severe and most
// confident first) and splits them at max_comments.
func (e *Engine) rankAndCap(res *Result, in Input, kept []Finding) {
	// Most severe and most confident first, so the cap keeps the best.
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if (a.Kind == KindQuestion) != (b.Kind == KindQuestion) {
			return b.Kind == KindQuestion
		}
		if severityRank[a.Severity] != severityRank[b.Severity] {
			return severityRank[a.Severity] > severityRank[b.Severity]
		}
		if a.Confidence != b.Confidence {
			return a.Confidence > b.Confidence
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.StartLine < b.StartLine
	})
	limit := in.Repo.MaxComments
	if limit <= 0 {
		limit = len(kept)
	}
	if len(kept) > limit {
		res.Findings, res.Overflow = kept[:limit], kept[limit:]
	} else {
		res.Findings = kept
	}
}

func (e *Engine) walkthrough(ctx context.Context, res *Result, in Input, files []*diff.File) {
	var b strings.Builder
	b.WriteString(prContext(in.PR))
	b.WriteString("\n<files>\n")
	paths := make([]string, 0, len(res.FileSummaries))
	for p := range res.FileSummaries {
		paths = append(paths, p)
	}
	for _, f := range files {
		if _, ok := res.FileSummaries[f.Path]; !ok {
			paths = append(paths, f.Path)
		}
	}
	sort.Strings(paths)
	stats := map[string]string{}
	for i := range in.Files {
		f := &in.Files[i]
		stats[f.Path] = fmt.Sprintf("+%d/-%d", f.AddedCount(), f.DeletedCount())
	}
	for _, p := range uniq(paths) {
		fmt.Fprintf(&b, "- %s (%s): %s\n", p, stats[p], res.FileSummaries[p])
	}
	b.WriteString("</files>\n")
	if n := len(res.left); n > 0 {
		fmt.Fprintf(&b, "<not_reviewed>%s more changed, but this review is limited in size and didn't look at them. Say nothing about what they hold, "+
			"and don't call something the description mentions missing: it may be there.</not_reviewed>\n", plural(n, "file", "files"))
	}
	b.WriteString("<findings>\n")
	for _, f := range res.allFindings() {
		kind := f.Category
		if f.Kind == KindQuestion {
			kind = "question"
		}
		fmt.Fprintf(&b, "- [%s/%s] %s:%d %s%s\n", f.Severity, kind, f.Path, f.EndLine, f.Title, preexistingNote(f))
	}
	for _, f := range res.Carried {
		fmt.Fprintf(&b, "- [%s/%s] %s:%d %s (from an earlier review, not fixed: its code is unchanged)%s\n", f.Severity, f.Category, f.Path, f.EndLine, f.Title, preexistingNote(f))
	}
	b.WriteString("</findings>\n")
	if s := strings.TrimSpace(in.Repo.HighLevelSummaryInstructions); s != "" {
		b.WriteString("\nInstructions for the summary and highlights (from the repository config): " + s + "\n")
	}
	if s := strings.TrimSpace(in.Repo.AutoTitleInstructions); s != "" {
		b.WriteString("\nInstructions for the title (from the repository config): " + s + "\n")
	}
	if in.PR != nil && in.PR.Title != "" {
		b.WriteString("\nCurrent PR title: " + in.PR.Title + "\n")
	}
	if p := in.PrevScores; p != nil {
		fmt.Fprintf(&b, "\nPrevious scores (at %s): quality %d, security %d, maintainability %d. Keep each score unless this update changes it; "+
			"when you change a score, say why in score_reasons in a few words.\n", shortSHA(in.PrevScoresSHA), p.Quality, p.Security, p.Maintainability)
	}
	for _, c := range res.Replies {
		if c.Accepted {
			fmt.Fprintf(&b, "Dropped since the previous scores, because a reply showed it was wrong; don't count it: [%s/%s] %s:%d %s\n", c.Severity, c.Category, c.Path, c.Line, c.Title)
		}
	}
	if in.Repo.Poem != nil && *in.Repo.Poem {
		b.WriteString("\nInclude a poem.")
	} else {
		b.WriteString("\nDo not include a poem (empty string).")
	}
	system := summarySystem
	if in.Repo.Language != "" && !strings.EqualFold(in.Repo.Language, "english") {
		system += "\nWrite in " + in.Repo.Language + "."
	}
	// The model's max_tokens (not a fixed 4096): on large changes the
	// summary, cohorts and highlights are long, and reasoning models spend
	// output tokens before they answer.
	// Always the per-step layout: the walkthrough's own prompt (summaries
	// and findings, no diff) is smaller than what reading a batch's prefix
	// back from the cache would cost (issue #86).
	var out summaryOutput
	var dropped []string
	resp, err := completeWith(ctx, e.LLM, "walkthrough", llm.Request{
		System:   system,
		Messages: []llm.Message{{Role: llm.User, Content: b.String()}},
		Schema:   summarySchema,
	}, func(raw []byte) (err error) {
		out, dropped, err = decodeSummary(raw)
		return err
	})
	if resp != nil {
		res.Usage = res.Usage.Add(resp.Usage)
	}
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			res.Errors = append(res.Errors, "walkthrough: "+err.Error())
		}
		res.Summary = fmt.Sprintf("Reviewed %d file(s).", len(res.Reviewed))
		res.Cohorts = defaultCohorts(paths, res.FileSummaries)
		e.noScores(res, in, "the walkthrough failed")
		return
	}
	if len(dropped) > 0 {
		log := e.Logger
		if log == nil {
			log = slog.Default()
		}
		log.Warn("walkthrough: ignored fields the model got wrong", "fields", dropped)
	}
	res.Summary = strings.TrimSpace(out.Summary)
	res.Cohorts = fixCohorts(out.Cohorts, paths, res.FileSummaries)
	res.Effort = max(1, min(5, int(out.Effort)))
	res.Poem = strings.TrimSpace(out.Poem)
	res.SuggestedTitle = cutRunes(strings.TrimSpace(strings.SplitN(strings.TrimSpace(out.Title), "\n", 2)[0]), maxGeneratedTitle)
	if in.PR != nil {
		res.SuggestedTitle = KeepTitleParts(in.PR.Title, res.SuggestedTitle, in.PR.HeadBranch, in.Repo.Title)
	}
	res.TitleAccurate = out.TitleOK == nil || *out.TitleOK
	res.DescriptionCheck = strings.TrimSpace(out.DescriptionCheck)
	for _, h := range out.Highlights {
		var items []string
		for _, it := range h.Items {
			if it = strings.TrimSpace(it); it != "" {
				items = append(items, it)
			}
		}
		if len(items) > 0 {
			res.Highlights = append(res.Highlights, Highlight{Type: h.Type, Items: items})
		}
	}
	if out.Scores.Quality < 1 || out.Scores.Security < 1 || out.Scores.Maintainability < 1 {
		e.noScores(res, in, "the walkthrough gave no scores")
		return
	}
	sc := finalScores(Scores{Quality: int(out.Scores.Quality), Security: int(out.Scores.Security), Maintainability: int(out.Scores.Maintainability)}, res.scoreFindings())
	res.Scores = &sc
	reasons := map[string]string{"quality": out.ScoreReasons.Quality, "security": out.ScoreReasons.Security, "maintainability": out.ScoreReasons.Maintainability}
	e.anchor(res, in, reasons)
	res.ScoreBasis = scoreBasis(res, reasons)
}

// severityMix counts findings by severity; questions are counted apart.
func severityMix(fs []Finding) map[string]int {
	out := map[string]int{string(Critical): 0, string(Major): 0, string(Minor): 0, string(Nitpick): 0, "question": 0}
	for _, f := range fs {
		if f.Kind == KindQuestion {
			out["question"]++
			continue
		}
		out[string(f.Severity)]++
	}
	return out
}

// noScores leaves the review without scores rather than guessing them
// from the findings (a guess dragged quality to 1 on large changes). The
// previous review's scores are kept in the state for the next review.
func (e *Engine) noScores(res *Result, in Input, why string) {
	res.Scores, res.ScoresNote = nil, why
	if in.PrevScores != nil {
		res.ScoresNote += "; scores are unchanged from the last review"
		res.carry = &carriedScores{Scores: *in.PrevScores, SHA: in.PrevScoresSHA, Open: in.PrevOpen}
	}
}

// nothingToScore explains the missing scores of a review that read no file.
// The last review's still stand when all the push changed needs no review;
// not when it changed something the bot couldn't read, or when nothing of
// the PR has been reviewed (issue #140).
func (e *Engine) nothingToScore(res *Result, in Input) {
	unread := res.FilesIncomplete != "" || slices.ContainsFunc(res.Skipped, func(s SkippedFile) bool {
		return s.Unreviewed() && (in.OnlyPaths == nil || in.OnlyPaths[s.Path])
	})
	if !unread && res.Coverage.Reviewed > 0 {
		if in.PrevScores != nil {
			e.noScores(res, in, "nothing new to review")
		}
		return
	}
	res.ScoresOutdated = true
	if !unread && unusedDeletions(res.Skipped) > 0 {
		res.ScoresNote = "there is no code to score"
		return
	}
	e.noScores(res, in, "")
	res.ScoresNote = "the changes couldn't be reviewed"
}

// anchor moves res.Scores from the previous review's scores only as far
// as the change supports (see anchorScores). The same commit reviewed
// again keeps the previous scores.
func (e *Engine) anchor(res *Result, in Input, reasons map[string]string) {
	prev := in.PrevScores
	if prev == nil || res.Scores == nil {
		return
	}
	cleared := map[string]int{} // findings a check of this review cleared
	if res.Previous != nil {
		for _, m := range []map[string]int{res.Previous.answeredBy, res.Previous.fixedNearBy} {
			for k, n := range m {
				cleared[k] += n
			}
		}
	}
	// A review that goes on with files the last one left out has new code to
	// score, though the commit is the same.
	sameCommit := in.PR != nil && in.PrevScoresSHA != "" && in.PrevScoresSHA == in.PR.HeadSHA && in.IncrementalFrom != in.PR.HeadSHA
	if sameCommit && len(cleared) == 0 {
		sc := *prev
		res.Scores = &sc
		return
	}
	prevOpen := in.PrevOpen
	if in.PrevFindings != nil { // counted the same way as now
		var fs []Finding
		for _, p := range in.PrevFindings {
			fs = append(fs, Finding{Severity: p.Severity, Category: p.Category})
		}
		prevOpen = OpenFindings(fs)
	}
	sc, changes := anchorScores(*prev, *res.Scores, res.scoreFindings(), prevOpen, reasons, res.Previous)
	if sameCommit { // only a finding a check cleared raises a score
		for _, d := range scoreDimensions {
			if k := d[0]; cleared[k] == 0 || sc.getKey(k) < prev.getKey(k) {
				sc.setKey(k, prev.getKey(k))
			}
		}
		changes = slices.DeleteFunc(changes, func(c ScoreChange) bool { return sc.Get(c.Name) != c.To })
	}
	res.Scores, res.ScoreChanges = &sc, changes
}

func shortSHA(s string) string {
	if s == "" {
		return "the last review"
	}
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// fixCohorts drops unknown files and adds files the model left out.
func fixCohorts(cs []Cohort, paths []string, sums map[string]string) []Cohort {
	known := map[string]bool{}
	for _, p := range paths {
		known[p] = true
	}
	seen := map[string]bool{}
	var out []Cohort
	for _, c := range cs {
		var fs []string
		for _, f := range c.Files {
			f = normPath(f)
			if known[f] && !seen[f] {
				seen[f] = true
				fs = append(fs, f)
			}
		}
		if len(fs) > 0 {
			c.Files = fs
			out = append(out, c)
		}
	}
	var rest []string
	for _, p := range paths {
		if !seen[p] {
			rest = append(rest, p)
		}
	}
	return append(out, defaultCohorts(rest, sums)...)
}

func defaultCohorts(paths []string, sums map[string]string) []Cohort {
	var out []Cohort
	for _, p := range paths {
		out = append(out, Cohort{Label: p, Files: []string{p}, Summary: sums[p]})
	}
	return out
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// batchResult is what one review batch (one pass) produced. A batch whose
// output was cut off at max_tokens is split, so it can have answers from
// some parts and failures from others.
type batchResult struct {
	outs  []*reviewOutput
	usage llm.Usage
	fails []batchFail
}

type batchFail struct {
	label string // part label ("batch 2.1") when the batch was split
	units []unit
	err   error
}

// reviewUnits reviews one batch. When the model's answer is cut off at
// max_tokens (after the client's own retries with a higher limit), the
// batch is split in two and each half is reviewed on its own, down to
// single units: fewer files per call means fewer findings to write.
func (e *Engine) reviewUnits(ctx context.Context, system, prHeader string, xf *crossFile, sh *sharedLayout, b []unit, pass int, label string) batchResult {
	prefix := batchPrefix(prHeader, xf, b, e.Limits.BatchTokens)
	instruction := "\nReview the files above and submit your findings."
	if pass > 0 {
		instruction = "\nReview the files above independently and submit your findings. Another reviewer looked at them too; " +
			"assume they missed something: check every changed line for bugs, edge cases, error handling and security issues."
	}
	req := llm.Request{
		System:   system,
		Messages: []llm.Message{{Role: llm.User, Content: prefix + instruction}},
		Schema:   reviewSchema,
	}
	if sh != nil {
		req = sh.request(prefix, reviewSystem+"\n"+instruction, reviewSchema)
	}
	var out reviewOutput
	resp, err := completeJSON(ctx, e.LLM, "review "+label, req, &out)
	var usage llm.Usage
	if resp != nil {
		usage = resp.Usage
	}
	if errors.Is(err, llm.ErrTruncated) && len(b) > 1 && ctx.Err() == nil {
		mid := len(b) / 2
		callLogFrom(ctx).note(fmt.Sprintf("review %s: split into %s.1 (%d unit(s)) and %s.2 (%d unit(s)) and reviewed again", label, label, mid, label, len(b)-mid))
		r1 := e.reviewUnits(ctx, system, prHeader, xf, sh, b[:mid], pass, label+".1")
		r2 := e.reviewUnits(ctx, system, prHeader, xf, sh, b[mid:], pass, label+".2")
		return batchResult{
			outs:  append(r1.outs, r2.outs...),
			usage: usage.Add(r1.usage).Add(r2.usage),
			fails: append(r1.fails, r2.fails...),
		}
	}
	if err != nil {
		return batchResult{usage: usage, fails: []batchFail{{label: label, units: b, err: err}}}
	}
	return batchResult{outs: []*reviewOutput{&out}, usage: usage}
}

func unitPaths(us []unit) []string {
	paths := make([]string, 0, len(us))
	for _, u := range us {
		paths = append(paths, u.file.Path)
	}
	return uniq(paths)
}
