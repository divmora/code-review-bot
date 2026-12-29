package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Approval decides whether the bot approves a reviewed PR (with Post).
type Approval struct {
	// Block is the lowest severity that blocks approval: any finding at
	// or above it (new, beyond max_comments, or still present from an
	// earlier review, whether this one looked at its code again or not)
	// means no approval. Empty approves whatever the
	// review found. Questions never block.
	Block review.Severity
	// MinScore, when above 0, also needs every score at least this high.
	MinScore int
	// MinSecurity, when above 0, also needs the security score at least
	// this high (issue #70).
	MinSecurity int
	// Withdraw removes the bot's earlier approval when a review doesn't
	// pass, and when it can't decide (files not reviewed, part of it failed) about
	// a head it hadn't reviewed before: an approval must not outlive the
	// code it was given for. Without it, an earlier approval is left as is.
	Withdraw bool
}

// Approval outcomes, reported in the CLI's JSON output.
const (
	ApprovalApproved        = "approved"         // approved now
	ApprovalAlreadyApproved = "already_approved" // passes; the bot had approved this head
	ApprovalWithdrawn       = "withdrawn"        // doesn't pass (or a new head can't be judged); the bot's approval was removed
	ApprovalNotApproved     = "not_approved"     // doesn't pass; no approval to remove (or Withdraw is off)
	ApprovalUnchanged       = "unchanged"        // not enough to decide (partial, files not reviewed, nothing reviewed)
	ApprovalFailed          = "failed"           // the code host refused (see the logs)
	ApprovalStale           = "stale"            // the head moved during the review: left for the new head's review
	ApprovalNotNeeded       = "not_needed"       // the PR was merged or closed: nothing to approve (issue #84)
)

// Verdicts of Decide.
const (
	verdictPass    = "pass"
	verdictBlock   = "block"
	verdictUnknown = "unknown"
)

// Decide applies the rule to a review result. reason says why, for the
// approval message and the logs.
func (a Approval) Decide(res *review.Result) (verdict, reason string) {
	if res == nil {
		return verdictUnknown, "nothing was reviewed"
	}
	n, names := unreviewed(res.Skipped)
	unused := 0 // deletions checked by name
	for _, s := range res.Skipped {
		if s.Reason == review.SkipDeletedUnused {
			unused++
		}
	}
	if len(res.Reviewed) == 0 && n == 0 && unused == 0 && res.FilesIncomplete == "" {
		return verdictUnknown, "nothing was reviewed"
	}
	if a.Block != "" {
		n := 0
		for _, list := range [][]review.Finding{res.Findings, res.Overflow, res.Repeated, res.Carried} {
			for _, f := range list {
				if f.Kind != review.KindQuestion && f.Severity.AtLeast(a.Block) {
					n++
				}
			}
		}
		if n > 0 {
			return verdictBlock, fmt.Sprintf("%d finding(s) at %s or above", n, a.Block)
		}
	}
	if len(res.Errors) > 0 { // part of the change wasn't reviewed
		return verdictUnknown, "part of the review failed"
	}
	// Files nobody knows of can't be excluded: path_filters don't count here
	// (issue #155).
	if res.FilesIncomplete != "" {
		return verdictUnknown, "the list of changed files is incomplete: " + res.FilesIncomplete
	}
	// Files the review skipped that the target branch's path_filters didn't
	// exclude (generated, too large, ignored by default...) can
	// hide a change: no approval for code nobody looked at.
	if n > 0 {
		return verdictUnknown, fmt.Sprintf("%d changed file(s) weren't reviewed: %s; exclude files you accept unreviewed in the target branch's path_filters",
			n, strings.Join(names, ", "))
	}
	scores := res.Scores
	if len(res.Reviewed) == 0 && scores == nil {
		scores = res.StandingScores()
	}
	// A PR of nothing but unused files has no code to score.
	noCode := len(res.Reviewed) == 0 && len(res.Unchanged) == 0
	if (a.MinScore > 0 || a.MinSecurity > 0) && !noCode {
		if scores == nil {
			return verdictUnknown, "the review gave no scores"
		}
		for _, n := range review.ScoreNames {
			if v := scores.Get(n); v < a.MinScore {
				return verdictBlock, fmt.Sprintf("%s score %d is below %d", n, v, a.MinScore)
			}
		}
		// The scores leave out problems older than the change. A rule that
		// goes by scores must still not approve over a serious one.
		for _, list := range [][]review.Finding{res.Findings, res.Overflow, res.Repeated, res.Carried} {
			for _, f := range list {
				if f.Preexisting && f.Severity.AtLeast(review.Major) {
					return verdictBlock, fmt.Sprintf("a %s problem from before this change is still open: %s", f.Severity, f.Title)
				}
			}
		}
		if v := scores.Security; v < a.MinSecurity {
			return verdictBlock, fmt.Sprintf("Security score %d is below %d", v, a.MinSecurity)
		}
	}
	if noCode {
		return verdictPass, "it only deletes files that nothing left in the repository names"
	}
	var parts []string
	if a.Block != "" {
		parts = append(parts, "no findings at "+string(a.Block)+" or above")
	}
	if a.MinScore > 0 {
		parts = append(parts, fmt.Sprintf("every score at least %d", a.MinScore))
	}
	if a.MinSecurity > a.MinScore {
		parts = append(parts, fmt.Sprintf("security score at least %d", a.MinSecurity))
	}
	if len(parts) == 0 {
		parts = append(parts, "reviewed")
	}
	if unused > 0 {
		parts = append(parts, fmt.Sprintf("%d deleted file(s) not read but no longer named anywhere", unused))
	}
	return verdictPass, strings.Join(parts, ", ")
}

// unreviewed counts the skipped files that keep the bot from approving,
// and names them with why (at most 5, then how many more).
func unreviewed(skipped []review.SkippedFile) (n int, out []string) {
	for _, s := range skipped {
		if !s.Unreviewed() {
			continue
		}
		if n++; n <= 5 {
			out = append(out, s.Path+" ("+s.Reason+")")
		}
	}
	if n > 5 {
		out = append(out, fmt.Sprintf("and %d more", n-5))
	}
	return n, out
}

// approve applies the rule on the code host. Failures are logged and
// reported, not fatal: the review is already posted. sameHead says the
// previous review was of this same head (so an approval then was for it).
func (r *Runner) approve(ctx context.Context, c vcs.Client, pr *vcs.PR, res *review.Result, a Approval, bot string, sameHead bool) (outcome, reason string) {
	verdict, reason := a.Decide(res)
	if verdict == verdictUnknown && (!a.Withdraw || sameHead) {
		// Not enough to decide. An approval of this same head (from a
		// complete review of it) stays; so does any, without Withdraw.
		r.Logger.Info("approval unchanged", "reason", reason)
		return ApprovalUnchanged, reason
	}
	ap, ok := c.(vcs.Approver)
	if !ok {
		return ApprovalFailed, "this code host can't approve"
	}
	if verdict == verdictPass {
		changed, err := ap.Approve(ctx, pr, fmt.Sprintf("Approved by @%s: %s.", bot, reason))
		switch {
		case err != nil:
			r.Logger.Warn("could not approve", "error", err)
			return ApprovalFailed, err.Error()
		case !changed:
			return ApprovalAlreadyApproved, reason
		}
		r.Logger.Info("approved", "reason", reason)
		return ApprovalApproved, reason
	}
	if !a.Withdraw {
		return ApprovalNotApproved, reason
	}
	if verdict == verdictUnknown {
		// A new head the review couldn't judge: no approval carries over to it.
		reason = "this commit wasn't fully reviewed (" + reason + ")"
	}
	changed, err := ap.Unapprove(ctx, pr, fmt.Sprintf("@%s withdrew its approval: %s.", bot, reason))
	switch {
	case err != nil:
		r.Logger.Warn("could not withdraw the approval", "error", err)
		return ApprovalFailed, err.Error()
	case changed:
		r.Logger.Info("approval withdrawn", "reason", reason)
		return ApprovalWithdrawn, reason
	case verdict == verdictUnknown:
		return ApprovalUnchanged, reason // there was no approval to remove
	}
	return ApprovalNotApproved, reason
}
