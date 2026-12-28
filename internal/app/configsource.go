package app

import (
	"context"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// configSource picks the one commit that a run reads .codereview.yaml and
// the guideline files from: the target branch's current head, so a change
// merged there applies to pull requests opened before it (issue #152). The
// base commit of the PR can be much older: on GitLab it is the merge base.
// It stays the base of the diff and of comment positions.
//
// A merged PR's own changes are on the target branch, so there the base
// commit is used: a PR must not set the rules it is reviewed under. It is
// also the fallback when the branch can't be read. Local reviews read the
// working tree, whatever the commit.
func (r *Runner) configSource(ctx context.Context, c vcs.Client, pr *vcs.PR) *review.ConfigSource {
	src := &review.ConfigSource{Branch: pr.BaseBranch, SHA: pr.BaseSHA}
	br, ok := c.(vcs.BranchReader)
	switch {
	case !ok:
		return src
	case pr.State == vcs.StateMerged:
		src.Fallback = "the pull request is already merged"
		return src
	case pr.BaseBranch == "":
		src.Fallback = "the target branch is unknown"
		return src
	}
	sha, err := br.BranchHead(ctx, pr, pr.BaseBranch)
	if err != nil {
		// The error can quote the host's answer: for the log only.
		r.Logger.Warn("could not read the target branch's head; reading the repository config from the base commit", "branch", pr.BaseBranch, "base", pr.BaseSHA, "error", err)
		src.Fallback = "the target branch's head could not be read"
		return src
	}
	src.SHA = sha
	return src
}
