package app

import (
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
)

func TestNotApprovedNote(t *testing.T) {
	a := &Approval{Block: review.Major}
	skipped := &review.Result{Reviewed: []string{"x.go"}, Skipped: []review.SkippedFile{{Path: "dist/jquery.js", Reason: "generated file"}}}
	blocked := &review.Result{Reviewed: []string{"x.go"}, Findings: []review.Finding{{Severity: review.Major}}}
	clean := &review.Result{Reviewed: []string{"x.go"}}
	for _, c := range []struct {
		name  string
		a     *Approval
		res   *review.Result
		ended bool
		want  string
	}{
		{"unreviewed file", a, skipped, false, "1 changed file(s) weren't reviewed: dist/jquery.js (generated file)"},
		{"finding", a, blocked, false, "1 finding(s) at major or above"},
		{"approves", a, clean, false, ""},
		{"approvals off", nil, blocked, false, ""},
		{"merged meanwhile", a, blocked, true, ""},
	} {
		got := notApproved(c.a, c.res, c.ended)
		if (got == "") != (c.want == "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q", c.name, got)
		}
		md := review.SummaryMarkdown(c.res, review.SummaryOptions{NotApproved: got})
		if strings.Contains(md, "Not approved by this review") != (c.want != "") {
			t.Errorf("%s: walkthrough:\n%s", c.name, md)
		}
	}
}
