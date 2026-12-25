package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Issue #138: a small change to a file whose diff GitLab withholds is
// reviewed, and can be approved.
func TestWithheldDiffIsReviewed(t *testing.T) {
	llmSrv, prompts := fakeLLM(t, `{"files":[],"comments":[]}`)
	old := strings.Repeat("$x = 1;\n", 25000)
	approved := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "POST" && strings.HasSuffix(p, "/approve"):
			approved = true
			_, _ = io.WriteString(w, `{}`)
		case r.Method != "GET":
			_, _ = io.WriteString(w, `{}`)
		case strings.HasSuffix(p, "/merge_requests/7"):
			_, _ = io.WriteString(w, `{"title":"fix: x","state":"opened","sha":"head1","diff_refs":{"base_sha":"base1","head_sha":"head1","start_sha":"base1"}}`)
		case strings.HasSuffix(p, "/diffs"):
			_, _ = io.WriteString(w, `[{"old_path":"big.php","new_path":"big.php","diff":"","too_large":true}]`)
		case strings.HasSuffix(p, "/files/big.php/raw") && r.URL.Query().Get("ref") == "base1":
			_, _ = io.WriteString(w, old)
		case strings.HasSuffix(p, "/files/big.php/raw"):
			_, _ = io.WriteString(w, old+"$added = 2;\n")
		case strings.HasSuffix(p, "/user"):
			_, _ = io.WriteString(w, `{"id":1,"username":"review-bot"}`)
		case strings.Contains(p, "/repository/files/"):
			w.WriteHeader(404)
		case strings.HasSuffix(p, "/approvals"):
			_, _ = io.WriteString(w, `{"approved_by":[]}`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	defer srv.Close()
	out, err := newRunner(t, llmSrv.URL).Review(context.Background(), vcs.NewGitLab(srv.URL, "t", false), vcs.Ref{Platform: vcs.GitLab, Host: "gitlab.example.com", Repo: "g/p", Number: 7},
		Options{Post: true, Approval: &Approval{Block: review.Major}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Result.Reviewed) != 1 || len(out.Result.Skipped) != 0 || out.Approval != ApprovalApproved || !approved {
		t.Errorf("reviewed %v, skipped %v, approval %s (%s)", out.Result.Reviewed, out.Result.Skipped, out.Approval, out.ApprovalReason)
	}
	if !strings.Contains((*prompts)[0], "25001 + | $added = 2;") {
		t.Error("the change isn't in the prompt")
	}
}
