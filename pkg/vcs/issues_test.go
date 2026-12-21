package vcs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseIssueURL(t *testing.T) {
	for raw, want := range map[string]Ref{
		"https://github.com/o/r/issues/42":                  {Platform: GitHub, Host: "github.com", Repo: "o/r", Number: 42},
		"https://gitlab.example.com/grp/sub/app/-/issues/7": {Platform: GitLab, Host: "gitlab.example.com", Repo: "grp/sub/app", Number: 7},
		"https://gitlab.com/grp/app/-/work_items/9":         {Platform: GitLab, Host: "gitlab.com", Repo: "grp/app", Number: 9},
		"https://ghe.example.com/o/r/issues/3/":             {Platform: GitHub, Host: "ghe.example.com", Repo: "o/r", Number: 3},
	} {
		got, err := ParseIssueURL(raw)
		if err != nil || got != want {
			t.Errorf("%s: %+v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"https://github.com/o/r/pull/4", "https://gitlab.com/g/p/-/merge_requests/2", "https://bitbucket.org/w/r/issues/1", "nope"} {
		if _, err := ParseIssueURL(raw); err == nil {
			t.Errorf("%s: want an error", raw)
		}
	}
}

func TestGitLabIssueLabeler(t *testing.T) {
	var edited, posted map[string]string
	var putNote string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()
		switch {
		case r.Method == "GET" && p == "/api/v4/user":
			_, _ = io.WriteString(w, `{"id":5,"username":"bot"}`)
		case r.Method == "GET" && p == "/api/v4/projects/grp%2Fapp/issues/7":
			_, _ = io.WriteString(w, `{"title":"T","description":"D","state":"opened","web_url":"u","labels":["backend"],"author":{"username":"dev"}}`)
		case r.Method == "GET" && p == "/api/v4/projects/grp%2Fapp":
			_, _ = io.WriteString(w, `{"default_branch":"trunk"}`)
		case r.Method == "GET" && p == "/api/v4/projects/grp%2Fapp/issues/7/notes":
			_, _ = io.WriteString(w, `[{"id":1,"author":{"id":9},"body":"`+IssueLabelsMarker+` forged"},{"id":2,"author":{"id":5},"body":"`+IssueLabelsMarker+`\n<!-- codereview:state=e30= -->"},{"id":3,"author":{"id":5},"body":"other","system":false}]`)
		case r.Method == "PUT" && p == "/api/v4/projects/grp%2Fapp/issues/7/notes/2":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			putNote = b["body"]
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "POST" && p == "/api/v4/projects/grp%2Fapp/issues/7/notes":
			_ = json.NewDecoder(r.Body).Decode(&posted)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "PUT" && p == "/api/v4/projects/grp%2Fapp/issues/7":
			_ = json.NewDecoder(r.Body).Decode(&edited)
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	g := NewGitLab(srv.URL, "t", false)
	ref := Ref{Platform: GitLab, Host: "g", Repo: "grp/app", Number: 7}
	ctx := context.Background()
	is, err := g.GetIssue(ctx, ref)
	if err != nil || is.Title != "T" || is.State != StateOpen || is.DefaultBranch != "trunk" || strings.Join(is.Labels, ",") != "backend" {
		t.Fatalf("issue: %+v %v", is, err)
	}
	st, err := g.IssueBotState(ctx, ref)
	if err != nil || st.CommentID != "2" || string(st.State) != "{}" {
		t.Fatalf("state (only the bot's own note): %+v %v", st, err)
	}
	if err := g.UpsertIssueComment(ctx, ref, st, IssueLabelsMarker+"\n/close"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(putNote, "\\/close") {
		t.Errorf("quick action not neutralised: %q", putNote)
	}
	if err := g.UpsertIssueComment(ctx, ref, &IssueBotState{}, IssueLabelsMarker+"\nnew"); err != nil || posted["body"] == "" {
		t.Errorf("post: %v %v", posted, err)
	}
	if err := g.EditIssueLabels(ctx, ref, []string{"type::bug"}, []string{"type::feature"}); err != nil {
		t.Fatal(err)
	}
	if edited["add_labels"] != "type::bug" || edited["remove_labels"] != "type::feature" {
		t.Errorf("edit: %v", edited)
	}
	var _ IssueLabeler = g
	var _ IssueLabeler = NewGitHub("https://api.github.com", StaticToken("t"))
}

func TestGitHubIssueIsPR(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"title":"T","pull_request":{"url":"x"}}`)
	}))
	defer srv.Close()
	_, err := NewGitHub(srv.URL, StaticToken("t")).GetIssue(context.Background(), Ref{Platform: GitHub, Repo: "o/r", Number: 1})
	if !errors.Is(err, ErrNotAnIssue) {
		t.Errorf("err = %v", err)
	}
}

// TestIssueCommentSigned: with a state key, the issue comment is signed
// for its own issue only, and a summary signature doesn't carry over.
func TestIssueCommentSigned(t *testing.T) {
	k := stateKey{key: []byte("k")}
	ref := Ref{Repo: "o/r", Number: 3}
	body := k.sign(ref, IssueLabelsMarker+"\n"+StateTag([]byte(`{"bot_added":["x"]}`))+"\n")
	if !k.signed(ref, body) {
		t.Fatal("not signed")
	}
	if k.signed(Ref{Repo: "o/r", Number: 4}, body) {
		t.Error("signature valid on another issue")
	}
	tampered := strings.Replace(body, StateTag([]byte(`{"bot_added":["x"]}`)), StateTag([]byte(`{"bot_added":["y"]}`)), 1)
	if k.signed(ref, tampered) {
		t.Error("tampered state accepted")
	}
}
