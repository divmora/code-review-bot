package app

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

const deletedAuthFile = `[{"filename":"auth/check.go","status":"removed","changes":3,"patch":"@@ -1,3 +0,0 @@\n-package auth\n-\n-func Check() error { return nil }"}]`

func reviewDeletion(t *testing.T, gh *fakeGitHub, reviewJSON string) func(Options) *Outcome {
	t.Helper()
	llmSrv, _ := fakeLLM(t, reviewJSON)
	srv := httptest.NewServer(gh.handler(t))
	t.Cleanup(srv.Close)
	r := newRunner(t, llmSrv.URL)
	c := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
	return func(o Options) *Outcome {
		t.Helper()
		o.Post, o.Approval = true, &Approval{Block: review.Major, Withdraw: true}
		out, err := r.Review(context.Background(), c, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}, o)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

const cleanDeletion = `{"files":[{"path":"auth/check.go","summary":"Removed."}],"comments":[]}`

// Issue #104: a PR that only deletes a file can be approved once reviewed.
func TestDeletedFileApproved(t *testing.T) {
	gh := &fakeGitHub{head: "h1", files: deletedAuthFile}
	run := reviewDeletion(t, gh, cleanDeletion)
	if out := run(Options{}); out.Approval != ApprovalApproved || len(out.Result.Reviewed) != 1 {
		t.Fatalf("approval = %s (%s), reviewed %v", out.Approval, out.ApprovalReason, out.Result.Reviewed)
	}
	// An unrelated push: the deletion was reviewed, so it is unchanged.
	gh.head, gh.compare = "h2", []string{"other.md"}
	if out := run(Options{}); len(out.Result.Unchanged) != 1 || len(out.Result.Reviewed) != 0 {
		t.Errorf("reviewed deletion after an unrelated push: %+v", out.Result)
	}
}

func TestDeletedFileFindingBlocks(t *testing.T) {
	gh := &fakeGitHub{head: "h1", files: deletedAuthFile}
	run := reviewDeletion(t, gh, `{"files":[],"comments":[{"path":"auth/check.go","start_line":3,"end_line":3,"severity":"critical","category":"security","title":"Auth check removed","body":"Nothing checks access now.","confidence":0.9}]}`)
	if out := run(Options{}); out.Approval != ApprovalNotApproved || gh.approvals != 0 {
		t.Fatalf("approval = %s (%s)", out.Approval, out.ApprovalReason)
	}
	c := gh.reviews[0]["comments"].([]any)[0].(map[string]any)
	if c["side"] != "LEFT" || c["line"].(float64) != 3 {
		t.Errorf("comment not on the removed line: %v", c)
	}
	// An unrelated push doesn't make the open finding go away.
	gh.head, gh.compare = "h2", []string{"other.md"}
	if out := run(Options{}); gh.approvals != 0 || len(out.Result.Repeated) != 1 {
		t.Errorf("after an unrelated push: approval = %s, repeated %v", out.Approval, out.Result.Repeated)
	}
}

// A summary written before deletions were reviewed (or one that skipped
// this deletion) must not let it pass as unchanged.
func TestUnreviewedDeletionIsNotUnchanged(t *testing.T) {
	gh := &fakeGitHub{head: "h1", files: deletedAuthFile}
	run := reviewDeletion(t, gh, cleanDeletion)
	gh.summary, gh.summaryID = vcs.SummaryMarker+"\n"+vcs.ReviewedSHATag("h0")+"\n"+vcs.StateTag([]byte(`{"file_summaries":{}}`)), 99
	gh.compare = []string{"other.md"}
	out := run(Options{})
	if out.Result.IncrementalOf != "h0" || len(out.Result.Reviewed) != 1 || len(out.Result.Unchanged) != 0 {
		t.Errorf("incremental of %q: reviewed %v, unchanged %v", out.Result.IncrementalOf, out.Result.Reviewed, out.Result.Unchanged)
	}
}

func TestExcludedDeletionDoesNotBlock(t *testing.T) {
	files := strings.TrimSuffix(deletedAuthFile, "]") + `,{"filename":"docs/old.md","status":"removed","changes":1,"patch":"@@ -1 +0,0 @@\n-old"}]`
	gh := &fakeGitHub{head: "h1", files: files, repoConfig: "path_filters: [\"!docs/**\"]\n"}
	if out := reviewDeletion(t, gh, cleanDeletion)(Options{}); out.Approval != ApprovalApproved {
		t.Errorf("approval = %s (%s)", out.Approval, out.ApprovalReason)
	}
}

// Issue #149: a large deleted file is read over several reviews, and blocks
// approval until all of it was.
func TestLargeDeletionApprovedOnceRead(t *testing.T) {
	patch := `@@ -1,20000 +0,0 @@` + strings.Repeat(`\n-some old line of code`, 20000)
	gh := &fakeGitHub{head: "h1", files: `[{"filename":"auth/check.go","status":"removed","changes":20000,"patch":"` + patch + `"}]`}
	run := reviewDeletion(t, gh, cleanDeletion)
	out := run(Options{})
	if gh.approvals != 0 || !strings.Contains(out.ApprovalReason, "auth/check.go (deletion too large to review in full; ") {
		t.Fatalf("approval = %s (%s)", out.Approval, out.ApprovalReason)
	}
	if out = run(Options{}); out.Approval != ApprovalApproved { // the same commit again
		t.Errorf("approval = %s (%s)", out.Approval, out.ApprovalReason)
	}
}

// Issue #149: a PR that only deletes an unused library is approved, when the
// operator allows it.
func TestUnusedLibraryDeletionApproved(t *testing.T) {
	const deleted = `[{"filename":"public/oldlib/logo.png","status":"removed","changes":0},
		{"filename":"public/oldlib/old.min.css","status":"removed","changes":1,"patch":"@@ -1 +0,0 @@\n-a{}"}]`
	on, off := true, false
	for _, c := range []struct {
		name, page string
		setting    *bool
		checkout   bool
		want       string // in the reason, unless approved
	}{
		{"unused", "<p>hi</p>", &on, true, ""},
		{"still used", "<p>\n<img src='/oldlib/logo.png'>", &on, true, "still named in page.html:2"},
		{"no checkout", "<p>hi</p>", &on, false, "can't tell whether something still uses it"},
		{"off", "<p>hi</p>", &off, true, "ignored by default"},
		{"off by default", "<p>hi</p>", nil, true, "ignored by default"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			git := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			git("init", "-q")
			if err := os.WriteFile("page.html", []byte(c.page), 0o600); err != nil {
				t.Fatal(err)
			}
			git("add", ".")
			git("commit", "-qm", "x")
			gh := &fakeGitHub{head: git("rev-parse", "HEAD"), files: deleted}
			if !c.checkout {
				gh.head = "0123456789abcdef0123456789abcdef01234567"
			}
			llmSrv, _ := fakeLLM(t, cleanDeletion)
			srv := httptest.NewServer(gh.handler(t))
			defer srv.Close()
			r := newRunner(t, llmSrv.URL)
			r.Cfg.Review.Approve.UnusedDeletions = c.setting
			out, err := r.Review(context.Background(), vcs.NewGitHub(srv.URL, vcs.StaticToken("t")), vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
				Options{Post: true, Approval: &Approval{Block: review.Major, MinSecurity: 50, Withdraw: true}})
			if err != nil {
				t.Fatal(err)
			}
			if (out.Approval == ApprovalApproved) != (c.want == "") || !strings.Contains(out.ApprovalReason, c.want) {
				t.Errorf("approval = %s (%s)", out.Approval, out.ApprovalReason)
			}
		})
	}
}

// A finding on removed code is fixed when the file changed or the code is
// back, and still open while the file is just missing.
func TestPreviousFindingOnRemovedCode(t *testing.T) {
	gh := &fakeGitHub{head: "h2", compare: []string{"other.md"}}
	srv := httptest.NewServer(gh.handler(t))
	defer srv.Close()
	c := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
	pr := &vcs.PR{Ref: vcs.Ref{Repo: "o/r", Number: 7}, HeadSHA: "h2"}
	check := func(path, code string) bool {
		st := `{"findings":[{"path":"` + path + `","end":1,"sev":"major","cat":"bug","title":"t","code":"` + review.HashCode(code) + `","lines":1,"removed":true}]}`
		return (&Runner{Logger: quiet}).previousFindings(context.Background(), c, pr, &vcs.BotState{ReviewedSHA: "h1", State: []byte(st)})[0].Changed
	}
	if check("gone.go", "x") {
		t.Error("a file that is still deleted counted as fixed")
	}
	gh.compare = []string{"app.go"}
	if !check("app.go", "x") {
		t.Error("the file changed: the finding was looked at again")
	}
}
