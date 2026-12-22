package app

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// A finding still open from an earlier review blocks approval when a later
// push doesn't touch its code, so the review doesn't report it again.
func TestOpenFindingBlocksAfterUnrelatedPush(t *testing.T) {
	const (
		app  = `{"filename":"app.go","status":"modified","changes":4,"patch":"@@ -1,3 +1,6 @@\n package app\n \n-func A() {}\n+func A() {\n+\tpanic(\"todo\")\n+}\n+// trailing"}`
		lock = `{"filename":"go.sum","status":"modified","changes":2,"patch":"@@ -1 +1 @@\n-a\n+b"}`
		b    = `{"filename":"b.go","status":"modified","changes":1,"patch":"@@ -1 +1,2 @@\n package b\n+var x = 1"}`
	)
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"s"}],"comments":[{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"Panics","body":"b","confidence":0.9}]}`)
	gh := &fakeGitHub{head: "h1", files: "[" + app + "]", repoConfig: "path_filters: [\"!go.sum\"]\n"}
	srv := httptest.NewServer(gh.handler(t))
	defer srv.Close()
	r := newRunner(t, llmSrv.URL)
	c := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
	run := func() *Outcome {
		t.Helper()
		out, err := r.Review(context.Background(), c, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
			Options{Post: true, Approval: &Approval{Block: review.Major, Withdraw: true}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := run(); out.Approval != ApprovalNotApproved {
		t.Fatalf("first review: %s (%s)", out.Approval, out.ApprovalReason)
	}
	// A push with nothing to review must not lose track of the finding.
	gh.head, gh.files, gh.compare = "h2", "["+app+","+lock+"]", []string{"go.sum"}
	if out := run(); gh.approvals != 0 {
		t.Fatalf("nothing to review: %s (%s)", out.Approval, out.ApprovalReason)
	}
	gh.head, gh.files, gh.compare = "h3", "["+app+","+lock+","+b+"]", []string{"b.go"}
	if out := run(); out.Approval != ApprovalNotApproved || gh.approvals != 0 {
		t.Errorf("unrelated push: %s (%s)", out.Approval, out.ApprovalReason)
	}
	// The code at the finding changed and it is not reported again: fixed.
	gh.head, gh.compare = "h4", []string{"app.go", "b.go"}
	gh.files = `[{"filename":"app.go","status":"modified","changes":1,"patch":"@@ -1 +1,2 @@\n package app\n+var y = 1"}]`
	gh.appContent = "package app\nvar y = 1\n"
	if out := run(); out.Approval != ApprovalApproved {
		t.Errorf("fixed: %s (%s)", out.Approval, out.ApprovalReason)
	}
}
