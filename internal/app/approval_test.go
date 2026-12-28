package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func TestUnreviewedReason(t *testing.T) {
	var skipped []review.SkippedFile
	for _, p := range []string{"a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go"} {
		skipped = append(skipped, review.SkippedFile{Path: p, Reason: review.SkipDeletionTooLarge})
	}
	skipped = append(skipped, review.SkippedFile{Path: "keep.lock", Reason: review.SkipPathFilters})
	_, reason := Approval{Block: review.Major}.Decide(&review.Result{Reviewed: []string{"x.go"}, Skipped: skipped})
	if !strings.HasPrefix(reason, "7 changed file(s) weren't reviewed: a.go (deletion too large to review in full), b.go (") || !strings.Contains(reason, "and 2 more") ||
		strings.Contains(reason, "keep.lock") || !strings.Contains(reason, "path_filters") {
		t.Errorf("reason: %q", reason)
	}
}

func TestApprovalDecide(t *testing.T) {
	f := func(sev review.Severity, kind string) review.Finding {
		return review.Finding{Severity: sev, Kind: kind}
	}
	reviewed := func(r review.Result) *review.Result {
		r.Reviewed = []string{"app.go"}
		return &r
	}
	scores := &review.Scores{Quality: 85, Security: 90, Maintainability: 70}
	for _, c := range []struct {
		name string
		a    Approval
		res  *review.Result
		want string
	}{
		{"clean", Approval{Block: review.Major}, reviewed(review.Result{}), verdictPass},
		{"minor only", Approval{Block: review.Major}, reviewed(review.Result{Findings: []review.Finding{f(review.Minor, ""), f(review.Nitpick, "")}}), verdictPass},
		{"a major blocks", Approval{Block: review.Major}, reviewed(review.Result{Findings: []review.Finding{f(review.Major, "")}}), verdictBlock},
		{"a critical blocks", Approval{Block: review.Major}, reviewed(review.Result{Findings: []review.Finding{f(review.Critical, "")}}), verdictBlock},
		{"beyond max_comments blocks", Approval{Block: review.Major}, reviewed(review.Result{Overflow: []review.Finding{f(review.Major, "")}}), verdictBlock},
		{"still present from before blocks", Approval{Block: review.Major}, reviewed(review.Result{Repeated: []review.Finding{f(review.Critical, "")}}), verdictBlock},
		{"questions never block", Approval{Block: review.Nitpick}, reviewed(review.Result{Findings: []review.Finding{f(review.Critical, review.KindQuestion)}}), verdictPass},
		{"nitpick blocks everything", Approval{Block: review.Nitpick}, reviewed(review.Result{Findings: []review.Finding{f(review.Nitpick, "")}}), verdictBlock},
		{"none approves anyway", Approval{}, reviewed(review.Result{Findings: []review.Finding{f(review.Critical, "")}}), verdictPass},
		{"score below the minimum", Approval{Block: review.Major, MinScore: 75}, reviewed(review.Result{Scores: scores}), verdictBlock},
		{"scores high enough", Approval{Block: review.Major, MinScore: 70}, reviewed(review.Result{Scores: scores}), verdictPass},
		{"an old serious problem the scores leave out", Approval{MinSecurity: 10}, reviewed(review.Result{Scores: scores, Findings: []review.Finding{{Severity: review.Critical, Preexisting: true}}}), verdictBlock},
		{"no scores to check", Approval{Block: review.Major, MinScore: 70}, reviewed(review.Result{}), verdictUnknown},
		// Issue #70: no blocking finding, but a low security score.
		{"security score below the minimum", Approval{Block: review.Major, MinSecurity: 95}, reviewed(review.Result{Scores: scores}), verdictBlock},
		{"security score high enough", Approval{Block: review.Major, MinSecurity: 50}, reviewed(review.Result{Scores: scores}), verdictPass},
		{"block none still needs the security score", Approval{MinSecurity: 95}, reviewed(review.Result{Scores: scores}), verdictBlock},
		{"no scores for the security check", Approval{Block: review.Major, MinSecurity: 50}, reviewed(review.Result{}), verdictUnknown},
		{"partial review", Approval{Block: review.Major}, reviewed(review.Result{Errors: []string{"batch 2 failed"}}), verdictUnknown},
		{"partial, but a blocker found", Approval{Block: review.Major}, reviewed(review.Result{Errors: []string{"x"}, Findings: []review.Finding{f(review.Major, "")}}), verdictBlock},
		{"more files than max_files", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipOverLimit}}}), verdictUnknown},
		{"nothing reviewed", Approval{Block: review.Major}, &review.Result{}, verdictUnknown},
		// Issue #20: a change can hide in a file the review skips.
		{"a deletion too large to judge", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "auth/check.go", Reason: review.SkipDeletionTooLarge}}}), verdictUnknown},
		{"only a deletion too large to judge", Approval{}, &review.Result{Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipDeletionTooLarge}}}, verdictUnknown},
		{"a finding in a deletion too large to judge", Approval{Block: review.Major}, &review.Result{Findings: []review.Finding{f(review.Major, "")}, Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipDeletionTooLarge}}}, verdictBlock},
		{"deleted content not shown", Approval{}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipDeletedNoContent}}}), verdictUnknown},
		{"too many deletions", Approval{}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipTooManyDeletions}}}), verdictUnknown},
		{"generated header", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "a.go", Reason: "generated file"}}}), verdictUnknown},
		{"too large for the API", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "a.go", Reason: "diff too large for the code host API"}}}), verdictUnknown},
		{"ignored by default", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "x_generated.go", Reason: "ignored by default (lockfile, generated, vendored or asset)"}}}), verdictUnknown},
		{"excluded by the target branch's path_filters", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "yarn.lock", Reason: review.SkipPathFilters}}}), verdictPass},
		{"unused files deleted, not a review of the rest", Approval{MinSecurity: 50}, &review.Result{Unchanged: []string{"a.go"}, Skipped: []review.SkippedFile{{Path: "a.png", Reason: review.SkipDeletedUnused}}}, verdictUnknown},
		{"only unused files deleted", Approval{MinSecurity: 50}, &review.Result{Skipped: []review.SkippedFile{{Path: "a.png", Reason: review.SkipDeletedUnused}}}, verdictPass},
		{"an open finding with unused files deleted", Approval{Block: review.Major}, &review.Result{Carried: []review.Finding{f(review.Major, "")}, Skipped: []review.SkippedFile{{Path: "a.png", Reason: review.SkipDeletedUnused}}}, verdictBlock},
		{"a pure rename", Approval{Block: review.Major}, reviewed(review.Result{Skipped: []review.SkippedFile{{Path: "b.go", Reason: review.SkipNoTextChanges}}}), verdictPass},
		{"a blocker beats unreviewed files", Approval{Block: review.Major}, reviewed(review.Result{Findings: []review.Finding{f(review.Major, "")}, Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipDeletionTooLarge}}}), verdictBlock},
	} {
		if got, reason := c.a.Decide(c.res); got != c.want || reason == "" {
			t.Errorf("%s: %s (%q), want %s", c.name, got, reason, c.want)
		}
	}
}

// stubApprover is a code host that records approvals.
type stubApprover struct {
	vcs.Client
	approved bool
	fail     error
	messages []string
}

func (s *stubApprover) Approve(_ context.Context, _ *vcs.PR, body string) (bool, error) {
	if s.fail != nil {
		return false, s.fail
	}
	s.messages = append(s.messages, body)
	was := s.approved
	s.approved = true
	return !was, nil
}

func (s *stubApprover) Unapprove(_ context.Context, _ *vcs.PR, reason string) (bool, error) {
	s.messages = append(s.messages, reason)
	was := s.approved
	s.approved = false
	return was, nil
}

func TestRunnerApprove(t *testing.T) {
	ctx := context.Background()
	r := &Runner{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	pr := &vcs.PR{}
	clean := &review.Result{Reviewed: []string{"a.go"}}
	blocked := &review.Result{Reviewed: []string{"a.go"}, Findings: []review.Finding{{Severity: review.Critical}}}
	partial := &review.Result{Reviewed: []string{"a.go"}, Errors: []string{"x"}}
	rule := Approval{Block: review.Major, Withdraw: true}
	host := &stubApprover{}

	if got, _ := r.approve(ctx, host, pr, clean, rule, "codereview", false); got != ApprovalApproved || !host.approved || host.messages[0] != "Approved by @codereview: no findings at major or above." {
		t.Fatalf("approve: %s %+v", got, host)
	}
	if got, _ := r.approve(ctx, host, pr, clean, rule, "codereview", false); got != ApprovalAlreadyApproved {
		t.Errorf("already approved: %s", got)
	}
	if got, _ := r.approve(ctx, host, pr, partial, rule, "codereview", true); got != ApprovalUnchanged || !host.approved {
		t.Errorf("a partial re-review of the approved head leaves the approval: %s", got)
	}
	if got, reason := r.approve(ctx, host, pr, blocked, rule, "codereview", false); got != ApprovalWithdrawn || host.approved || reason != "1 finding(s) at major or above" {
		t.Errorf("withdraw: %s %q", got, reason)
	}
	if got, _ := r.approve(ctx, host, pr, blocked, rule, "codereview", false); got != ApprovalNotApproved {
		t.Errorf("nothing to withdraw: %s", got)
	}

	// Withdraw off: an earlier approval stays.
	host = &stubApprover{approved: true}
	if got, _ := r.approve(ctx, host, pr, blocked, Approval{Block: review.Major}, "codereview", false); got != ApprovalNotApproved || !host.approved {
		t.Errorf("withdraw off: %s %+v", got, host)
	}
	// Issue #22: after an approval, a new head the review can't judge (too
	// large, a batch failed) loses it, so it can't carry unreviewed code.
	tooLarge := &review.Result{Reviewed: []string{"a.go"}, Skipped: []review.SkippedFile{{Path: "b.go", Reason: review.SkipOverLimit}}}
	host = &stubApprover{approved: true}
	if got, reason := r.approve(ctx, host, pr, tooLarge, rule, "codereview", false); got != ApprovalWithdrawn || host.approved ||
		!strings.Contains(reason, "wasn't fully reviewed") || !strings.Contains(host.messages[0], "withdrew its approval") {
		t.Errorf("too large after an approval: %s %q %+v", got, reason, host)
	}
	host = &stubApprover{approved: true}
	if got, _ := r.approve(ctx, host, pr, partial, rule, "codereview", false); got != ApprovalWithdrawn || host.approved {
		t.Errorf("partly failed new head: %s %+v", got, host)
	}
	host = &stubApprover{}
	if got, _ := r.approve(ctx, host, pr, partial, rule, "codereview", false); got != ApprovalUnchanged || len(host.messages) != 1 {
		t.Errorf("nothing to withdraw on an undecided head: %s %+v", got, host)
	}
	host = &stubApprover{approved: true}
	if got, _ := r.approve(ctx, host, pr, tooLarge, Approval{Block: review.Major}, "codereview", false); got != ApprovalUnchanged || !host.approved {
		t.Errorf("withdraw off: an undecided review leaves it: %s %+v", got, host)
	}

	// A refusal from the code host is reported, not fatal.
	host = &stubApprover{fail: errors.New("403 you can't approve your own merge request")}
	if got, reason := r.approve(ctx, host, pr, clean, rule, "codereview", false); got != ApprovalFailed || reason == "" {
		t.Errorf("refused: %s %q", got, reason)
	}
}
