package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// IssueLabelOutcome is what labelling an issue did (issue #88).
type IssueLabelOutcome struct {
	Issue       *vcs.Issue
	Labels      *review.LabelResult
	LabelsUsage llm.Usage
	Model       string
	// SkipReason is set when nothing was picked (labels off).
	SkipReason string
	// Covered: every scope the patterns cover already has a label.
	Covered bool
	// Posted: the bot's comment was written (with post).
	Posted bool
	Errors []string
}

// LabelIssue picks the project's own labels for an issue, with the same
// settings and rules as a pull request's labels. Without post it only
// reports them; with post it writes (or edits) one comment listing them
// and, in apply mode, sets them. The repository config is read from the
// default branch.
func (r *Runner) LabelIssue(ctx context.Context, c vcs.Client, ref vcs.Ref, post bool, ov *config.Overrides) (*IssueLabelOutcome, error) {
	r.useStateKey(c)
	il, ok := c.(vcs.IssueLabeler)
	if !ok {
		return nil, fmt.Errorf("%s issues can't be labelled", c.Platform())
	}
	is, err := il.GetIssue(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("get issue: %w", err)
	}
	out := &IssueLabelOutcome{Issue: is}
	pr := &vcs.PR{Ref: ref, Title: is.Title, Body: is.Body, BaseBranch: is.DefaultBranch, URL: is.URL}
	var rc config.RepoConfig
	if is.DefaultBranch == "" {
		rc = r.Cfg.Review.Defaults
		ov.Apply(&rc)
		if r.Override != nil {
			r.Override(&rc)
		}
	} else if rc, err = r.repoConfigAt(ctx, c, pr, is.DefaultBranch, ov); err != nil {
		return nil, err
	}
	if m := rc.Labels.Mode; m != config.LabelsSuggest && m != config.LabelsApply {
		out.SkipReason = "labels.mode is off"
		return out, nil
	}
	state, err := il.IssueBotState(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("read the bot's earlier labels: %w", err)
	}
	var prev review.IssueLabelState
	if len(state.State) > 0 {
		_ = json.Unmarshal(state.State, &prev)
	}
	avail, err := il.AvailableLabels(ctx, pr)
	if err != nil {
		return nil, fmt.Errorf("list the project's labels: %w", err)
	}
	in := review.IssueLabelInput{Issue: is, Labels: rc.Labels, LabelInput: review.LabelInput{
		Available: avail, Current: is.Labels, BotAdded: prev.BotAdded,
		Prev: prev.Picks, PrevSHA: prev.Input, PrevLeftOut: prev.LeftOut, CanApply: true,
	}}
	r.warnLabels(rc.Labels, avail)
	model, err := r.LLM(rc.Model, ov != nil && ov.Model != nil && *ov.Model != "")
	if err != nil {
		return nil, err
	}
	out.Model = model.Name()
	eng := &review.Engine{LLM: model, Limits: r.Cfg.Review, Logger: r.Logger.With("issue", ref.String())}
	res, err := eng.IssueLabels(ctx, in)
	if res != nil {
		out.Labels, out.LabelsUsage, out.Covered = res.Labels, res.Usage, res.Covered
		if res.Warning != nil {
			out.Errors = append(out.Errors, "labels: "+res.Warning.Error())
		}
	}
	if err != nil {
		return out, err
	}
	if !post || out.Covered || len(avail) == 0 || res.Input == "" {
		// Nothing to write (or a dry run).
		return out, nil
	}
	lr := out.Labels
	declined := declinedLabels(prev, is.Labels)
	var added, removed []string
	add, remove := review.LabelChanges(lr, &in.LabelInput)
	add = review.KeepPairs(rc.Labels, lr, &in.LabelInput, dropDeclined(add, declined, lr))
	if len(add)+len(remove) > 0 {
		if err := il.EditIssueLabels(ctx, ref, add, remove); err != nil {
			out.Errors = append(out.Errors, "labels: could not set them on the issue: "+err.Error())
		} else {
			added, removed = add, remove
			lr.Applied, lr.Removed = add, remove
		}
	}
	if len(lr.Suggested) == 0 && len(review.LeftOutPairs(lr)) == 0 && state.CommentID == "" && len(state.Body) == 0 && len(added)+len(removed) == 0 {
		// Nothing fits and nothing was said before: no comment, no noise.
		return out, nil
	}
	st := review.IssueLabelState{Picks: lr.Suggested, LeftOut: review.LeftOutPairs(lr), BotAdded: review.BotLabelsAfter(&in.LabelInput, added, removed), Input: res.Input, Declined: declined}
	if err := il.UpsertIssueComment(ctx, ref, state, review.IssueLabelsComment(lr, st)); err != nil {
		return out, fmt.Errorf("post the labels comment: %w", err)
	}
	out.Posted = true
	return out, nil
}

// warnLabels logs deny and require rules that can't work with the labels
// the project has.
func (r *Runner) warnLabels(lc config.Labels, avail []vcs.Label) {
	if len(avail) == 0 {
		return
	}
	for _, w := range lc.Warnings(labelNames(avail)) {
		r.Logger.Warn("label settings", "problem", w)
	}
}

// labelNames are the names of the labels that aren't the bot's own scores.
func labelNames(labels []vcs.Label) []string {
	out := []string{}
	for _, l := range labels {
		if !vcs.IsScoreLabel(l.Name) {
			out = append(out, l.Name)
		}
	}
	return out
}

// CheckLabels checks the label settings of the repository that a pull
// request or issue (its web URL) belongs to against the labels it has. The
// settings are the ones a run would use: the operator's defaults, the
// repository's file and the overrides.
func (r *Runner) CheckLabels(ctx context.Context, link string, ov *config.Overrides) (warnings []string, cfgErr, err error) {
	ref, err := vcs.ParseIssueURL(link)
	issue := err == nil
	if !issue {
		if ref, err = vcs.ParseURL(link); err != nil {
			return nil, nil, fmt.Errorf("%q isn't a pull request or issue URL", link)
		}
	}
	c, err := r.ClientFor(ref)
	if err != nil {
		return nil, nil, err
	}
	lab, ok := c.(vcs.Labeler)
	if !ok {
		return nil, nil, fmt.Errorf("%s has no project labels to check", c.Platform())
	}
	pr := &vcs.PR{Ref: ref}
	at := ""
	if issue {
		is, err := c.(vcs.IssueLabeler).GetIssue(ctx, ref)
		if err != nil {
			return nil, nil, fmt.Errorf("get issue: %w", err)
		}
		at = is.DefaultBranch
	} else {
		if pr, err = c.GetPR(ctx, ref); err != nil {
			return nil, nil, fmt.Errorf("get pull request: %w", err)
		}
		at = pr.BaseSHA
	}
	rc, cfgErr := r.repoConfigAt(ctx, c, pr, at, ov)
	avail, err := lab.AvailableLabels(ctx, pr)
	if err != nil {
		return nil, cfgErr, fmt.Errorf("list the project's labels: %w", err)
	}
	return rc.Labels.Warnings(labelNames(avail)), cfgErr, nil
}

// declinedLabels are the labels the bot set on the issue that a person
// has since removed (and not put back).
func declinedLabels(prev review.IssueLabelState, current []string) []string {
	cur := map[string]bool{}
	for _, l := range current {
		cur[l] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, l := range append(append([]string{}, prev.Declined...), prev.BotAdded...) {
		if !cur[l] && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

// dropDeclined leaves out of add the labels a person removed, noting them
// as skipped.
func dropDeclined(add, declined []string, lr *review.LabelResult) []string {
	if len(declined) == 0 {
		return add
	}
	no := map[string]bool{}
	for _, l := range declined {
		no[l] = true
	}
	var out []string
	for _, l := range add {
		if no[l] {
			lr.Skipped = append(lr.Skipped, review.LabelSkip{Label: l, Rule: review.LabelRemovedByPerson, Reason: "a person removed it"})
			for i := range lr.Suggested {
				if lr.Suggested[i].Name == l {
					lr.Suggested[i].SuggestOnly = true // shown, not set
				}
			}
			continue
		}
		out = append(out, l)
	}
	return out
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
