package review

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func TestCommitsBlock(t *testing.T) {
	if got := commitsBlock([]vcs.Commit{{Message: "Merge branch 'main'", Merge: true}, {Message: " \n"}}); got != "" {
		t.Errorf("nothing to show: %q", got)
	}
	got := commitsBlock([]vcs.Commit{
		{Message: "fix: skip blank names\n\nBanks send none.\n\nCo-authored-by: A <a@b.c>\nSigned-off-by: A <a@b.c>"},
		{Message: "Merge branch 'main'", Merge: true},
		{Message: "chore: rotate AKIA" + strings.Repeat("Q", 16)},
	})
	want := "<commits total=\"2\">\n- fix: skip blank names\n  Banks send none.\n- [line hidden: looks like a credential]\n</commits>\n"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}

	var many []vcs.Commit
	for i := range 60 {
		many = append(many, vcs.Commit{Message: fmt.Sprintf("commit %d", i)})
	}
	got = commitsBlock(many)
	if !strings.Contains(got, "[20 older commits not shown]\n- commit 20\n") || !strings.Contains(got, "- commit 59\n</commits>") {
		t.Errorf("newest are kept, in order: %s", got)
	}
	long := commitsBlock([]vcs.Commit{{Message: "old"}, {Message: strings.Repeat("é", 5000)}})
	if len(long) > 2*maxCommitChars || !strings.Contains(long, "é [truncated]") {
		t.Errorf("a long message is cut on a character: %d bytes", len(long))
	}
	var big []vcs.Commit
	for range 30 {
		big = append(big, vcs.Commit{Message: strings.Repeat("x", 500)})
	}
	if got := commitsBlock(big); len(got) > maxCommitsChars+200 || !strings.Contains(got, "older commits not shown") {
		t.Errorf("total is capped: %d bytes", len(got))
	}
}

// Review and verification see the commit messages and the files left out
// of the review, in both prompt layouts.
func TestCommitsReachReviewAndVerify(t *testing.T) {
	for _, layout := range []string{"per_step", "shared"} {
		fake := &scripted{review: func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }}
		lim := limits()
		lim.PromptLayout, lim.VerifyCanAdd = layout, true
		in := Input{
			PR:      &vcs.PR{Title: "fix"},
			Commits: []vcs.Commit{{Message: "accept blank names on purpose"}},
			Files:   append(testFiles(t)[:1:1], diff.File{Path: "composer.lock", Status: diff.Modified, Hunks: []diff.Hunk{{}}}),
			Repo:    defaults(),
		}
		if _, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in); err != nil {
			t.Fatal(err)
		}
		if len(fake.requests) < 2 {
			t.Fatalf("%s: want a review and a verification, got %d calls", layout, len(fake.requests))
		}
		for i, r := range fake.requests {
			text := r.Prefix + r.Messages[0].Content
			if !strings.Contains(text, "- accept blank names on purpose\n") || !strings.Contains(text, "- composer.lock (") {
				t.Errorf("%s: call %d lacks the commits or the lock file:\n%s", layout, i+1, text)
			}
		}
	}
}
