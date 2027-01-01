package app

import (
	"context"
	"encoding/json"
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

// Issue #174: a change of more than 200 KB is read over several reviews of
// the same commit, and can be approved once all of it was.
func TestLargeWithheldChangeApprovedOnceRead(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[],"comments":[]}`)
	content := strings.Repeat("$some = 'code that makes the new file large';\n", 20000)
	approved, summary := false, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "POST" && strings.HasSuffix(p, "/approve"):
			approved = true
			_, _ = io.WriteString(w, `{}`)
		case r.Method != "GET":
			var in struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if strings.Contains(in.Body, vcs.SummaryMarker) {
				summary = in.Body
			}
			_, _ = io.WriteString(w, `{"id":5}`)
		case strings.HasSuffix(p, "/merge_requests/7"):
			_, _ = io.WriteString(w, `{"title":"fix: x","state":"opened","sha":"head1","changes_count":"1","diff_refs":{"base_sha":"base1","head_sha":"head1","start_sha":"base1"}}`)
		case strings.HasSuffix(p, "/diffs"):
			_, _ = io.WriteString(w, `[{"old_path":"big.php","new_path":"big.php","new_file":true,"diff":"","too_large":true}]`)
		case strings.HasSuffix(p, "/files/big.php/raw"):
			_, _ = io.WriteString(w, content)
		case strings.HasSuffix(p, "/user"):
			_, _ = io.WriteString(w, `{"id":1,"username":"review-bot"}`)
		case strings.Contains(p, "/repository/files/"):
			w.WriteHeader(404)
		case strings.HasSuffix(p, "/approvals"):
			_, _ = io.WriteString(w, `{"approved_by":[]}`)
		case strings.HasSuffix(p, "/discussions") && summary != "":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"notes": []map[string]any{{"id": 5, "body": summary, "author": map[string]any{"id": 1, "username": "review-bot"}}}}})
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	defer srv.Close()
	run := func() *Outcome {
		t.Helper()
		out, err := newRunner(t, llmSrv.URL).Review(context.Background(), vcs.NewGitLab(srv.URL, "t", false), vcs.Ref{Platform: vcs.GitLab, Host: "gitlab.example.com", Repo: "g/p", Number: 7},
			Options{Post: true, Approval: &Approval{Block: review.Major}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := run()
	if approved || !strings.Contains(out.ApprovalReason, "big.php (change too large for one review; read up to line ") || !strings.Contains(summary, "the next review continues") {
		t.Fatalf("first review: %s (%s)", out.Approval, out.ApprovalReason)
	}
	for range 5 {
		if out = run(); approved {
			break
		}
	}
	if !approved || len(out.Result.Reviewed) != 1 || len(out.Result.Skipped) != 0 {
		t.Errorf("approval %s (%s), skipped %v", out.Approval, out.ApprovalReason, out.Result.Skipped)
	}
}
