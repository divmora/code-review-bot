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

// Issue #155: GitLab lists a part of the changed files only. The bot
// reviews the others too when it can find them, and doesn't approve when it
// can't, whatever path_filters exclude.
func TestCutFileList(t *testing.T) {
	for _, c := range []struct {
		name     string
		trees    bool
		approval string
		prompt   bool // the missing file is reviewed
	}{
		{"found in the folders", true, ApprovalApproved, true},
		{"not found", false, ApprovalWithdrawn, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			llmSrv, prompts := fakeLLM(t, `{"files":[],"comments":[]}`)
			summary, calls := "", ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p, ref := r.URL.Path, r.URL.Query().Get("ref")
				out := `[]`
				switch {
				case r.Method != "GET":
					if strings.HasSuffix(p, "/notes") {
						b, _ := io.ReadAll(r.Body)
						summary = string(b)
					}
					calls += p[strings.LastIndex(p, "/"):] + " "
					out = `{}`
				case strings.HasSuffix(p, "/merge_requests/7"):
					out = `{"title":"fix: x","state":"opened","sha":"head1","changes_count":"2+","target_branch":"main","diff_refs":{"base_sha":"base1","head_sha":"head1","start_sha":"base1"}}`
				case strings.HasSuffix(p, "/diffs"):
					out = `[{"old_path":"a.php","new_path":"a.php","diff":"@@ -1 +1 @@\n-a\n+b\n"},{"old_path":"lib/x.min.js","new_path":"lib/x.min.js","deleted_file":true,"diff":"@@ -1 +0,0 @@\n-a\n"}]`
				case strings.HasSuffix(p, "/repository/tree") && !c.trees:
					w.WriteHeader(403)
				case strings.HasSuffix(p, "/repository/tree") && ref == "base1":
					out = `[{"id":"1","type":"blob","path":"a.php"},{"id":"2","type":"blob","path":"login.php"}]`
				case strings.HasSuffix(p, "/repository/tree"):
					out = `[{"id":"3","type":"blob","path":"a.php"},{"id":"4","type":"blob","path":"login.php"}]`
				case strings.HasSuffix(p, "/files/login.php/raw") && ref == "base1":
					out = "check();\n"
				case strings.HasSuffix(p, "/files/login.php/raw"):
					out = "skip_the_check();\n"
				case strings.HasSuffix(p, "/files/.codereview.yaml/raw"):
					out = "path_filters: ['!lib/**']\n"
				case strings.HasSuffix(p, "/user"):
					out = `{"id":1,"username":"review-bot"}`
				case strings.Contains(p, "/repository/files/"):
					w.WriteHeader(404)
				case strings.HasSuffix(p, "/approvals"):
					out = `{"approved_by":[]}`
					if !c.trees { // of an earlier commit
						out = `{"approved_by":[{"user":{"id":1,"username":"review-bot"}}]}`
					}
				}
				_, _ = io.WriteString(w, out)
			}))
			defer srv.Close()
			out, err := newRunner(t, llmSrv.URL).Review(context.Background(), vcs.NewGitLab(srv.URL, "t", false), vcs.Ref{Platform: vcs.GitLab, Host: "gitlab.example.com", Repo: "g/p", Number: 7},
				Options{Post: true, Approval: &Approval{Block: review.Major, Withdraw: true}})
			if err != nil {
				t.Fatal(err)
			}
			if out.Approval != c.approval {
				t.Errorf("approval %s (%s), calls %s", out.Approval, out.ApprovalReason, calls)
			}
			if got := strings.Contains(strings.Join(*prompts, "\n"), "skip_the_check"); got != c.prompt {
				t.Errorf("missing file in a prompt: %v", got)
			}
			for _, s := range []string{"The list of changed files is incomplete", "1 of at least 2 changed files reviewed", "Not approved by this review"} {
				if strings.Contains(summary, s) == c.trees {
					t.Errorf("walkthrough, %q:\n%s", s, summary)
				}
			}
			if (out.Result.FilesIncomplete == "") != c.trees || out.Result.Coverage.Incomplete == c.trees {
				t.Errorf("result: %q, %+v", out.Result.FilesIncomplete, out.Result.Coverage)
			}
		})
	}
}
