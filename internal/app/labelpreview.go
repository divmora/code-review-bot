package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// LabelPreview is what the label settings would pick for a pull request.
type LabelPreview struct {
	PR          *vcs.PR
	Labels      *review.LabelResult
	LabelsUsage llm.Usage
	Model       string
	// SkipReason is set when nothing was picked (labels off).
	SkipReason string
	Errors     []string
}

// PreviewLabels picks labels for a PR without reviewing it again and
// without writing anything, to try label settings out: from its title and
// description, and the file summaries and open findings the last review
// stored. Unlike a review it doesn't keep that review's labels.
func (r *Runner) PreviewLabels(ctx context.Context, c vcs.Client, ref vcs.Ref, ov *config.Overrides) (*LabelPreview, error) {
	r.useStateKey(c)
	pr, err := c.GetPR(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("get pull request: %w", err)
	}
	out := &LabelPreview{PR: pr}
	rc, err := r.RepoConfig(ctx, c, pr, ov)
	if err != nil {
		// A review goes on with the defaults too, but the person trying
		// settings out should know.
		out.Errors = append(out.Errors, "repository config: "+err.Error())
	}
	if m := rc.Labels.Mode; m != config.LabelsSuggest && m != config.LabelsApply {
		out.SkipReason = "labels.mode is off"
		return out, nil
	}
	state, err := c.BotState(ctx, pr)
	if err != nil {
		return nil, fmt.Errorf("read previous review state: %w", err)
	}
	var prev review.State
	if len(state.State) == 0 || json.Unmarshal(state.State, &prev) != nil || len(prev.FileSummaries) == 0 {
		return nil, errors.New("no review to pick labels from yet: review the pull request first")
	}
	li := &review.LabelInput{}
	if prev.Labels != nil {
		li.BotAdded = prev.Labels.BotAdded
	}
	if lab, ok := c.(vcs.Labeler); ok {
		if li.Available, err = lab.AvailableLabels(ctx, pr); err != nil {
			return nil, fmt.Errorf("list the project's labels: %w", err)
		}
		if li.Current, err = lab.PRLabels(ctx, pr); err != nil {
			return nil, fmt.Errorf("read the pull request's labels: %w", err)
		}
		li.CanApply = true
		r.warnLabels(rc.Labels, li.Available)
	} else {
		li.Available = review.LiteralLabels(rc.Labels)
	}
	model, err := r.LLM(rc.Model, ov != nil && ov.Model != nil && *ov.Model != "")
	if err != nil {
		return nil, err
	}
	out.Model = model.Name()
	eng := &review.Engine{LLM: model, Limits: r.Cfg.Review, Logger: r.Logger.With("pr", ref.String())}
	lr, usage, warning, err := eng.LabelsOnly(ctx, pr, rc, li, prev.FileSummaries, prev.Findings)
	out.Labels, out.LabelsUsage = lr, usage
	if warning != nil {
		out.Errors = append(out.Errors, "labels: "+warning.Error())
	}
	if err != nil {
		return out, fmt.Errorf("labels: %w", err)
	}
	return out, nil
}
