package vcs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	fbBefore = "package app\n\nfunc A() {\n\treturn nil\n}\n\nfunc B() {\n\tx := 1\n}\n"
	// A is fixed (its body changed); B moved down but is unchanged.
	fbAfter = "package app\n\n// added\n\nfunc A() {\n\treturn errors.New(\"x\")\n}\n\nfunc B() {\n    x := 1\n}\n"
)

func fbBody(fp string) string {
	return "_⚠️ Potential issue_ | _🟠 Major_\n\n**Title " + fp + "**\n\n" + FingerprintTag(fp)
}

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func changedOf(f Feedback) string {
	if f.Changed == nil {
		return "unknown"
	}
	if *f.Changed {
		return "changed"
	}
	return "same"
}

func TestGitHubFeedback(t *testing.T) {
	var graphql int
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/user":
			w.WriteHeader(403)
		case r.URL.Path == "/graphql":
			graphql++
			var in struct {
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Variables["owner"] != "o" || in.Variables["name"] != "r" {
				t.Errorf("graphql variables = %v", in.Variables)
			}
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[
				{"isResolved":true,"comments":{"nodes":[{"databaseId":11}]}},
				{"isResolved":false,"comments":{"nodes":[{"databaseId":12}]}}],"pageInfo":{"hasNextPage":false}}}}}}`)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/contents/"):
			switch r.URL.Query().Get("ref") {
			case "old":
				_, _ = io.WriteString(w, fbBefore)
			case "head":
				_, _ = io.WriteString(w, fbAfter)
			default:
				w.WriteHeader(404)
			}
		case r.URL.Path == "/repos/o/r/pulls/1/comments":
			bot := `"user":{"login":"app[bot]","type":"Bot"}`
			_, _ = io.WriteString(w, `[
				{"id":11,"body":`+jsonStr(fbBody("fa"))+`,"path":"a.go","original_line":4,"original_commit_id":"old","html_url":"https://x/11",`+bot+`,"reactions":{"+1":0,"-1":2}},
				{"id":12,"body":`+jsonStr(fbBody("fb"))+`,"path":"a.go","original_line":8,"original_start_line":7,"original_commit_id":"old",`+bot+`,"reactions":{"+1":1,"-1":0}},
				{"id":13,"in_reply_to_id":11,"body":"I disagree","user":{"login":"dev","type":"User"}},
				{"id":14,"in_reply_to_id":11,"body":"answer","user":{"login":"app[bot]","type":"Bot"}},
				{"id":15,"body":`+jsonStr(fbBody("fake"))+`,"path":"a.go","original_line":4,"user":{"login":"mallory","type":"User"}}]`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer gh.Close()
	fbs, err := NewGitHub(gh.URL, StaticToken("t")).Feedback(context.Background(), &PR{Ref: Ref{Repo: "o/r", Number: 1}, HeadSHA: "head"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fbs) != 2 || graphql != 1 {
		t.Fatalf("feedback = %+v (graphql calls %d)", fbs, graphql)
	}
	a, b := fbs[0], fbs[1]
	if a.Fingerprint != "fa" || !a.Resolved || !a.ResolvedKnown || a.Replies != 1 || a.ThumbsDown != 2 || a.URL != "https://x/11" || changedOf(a) != "changed" {
		t.Errorf("a = %+v (%s)", a, changedOf(a))
	}
	if b.Fingerprint != "fb" || b.Resolved || b.StartLine != 7 || b.ThumbsUp != 1 || b.Replies != 0 || changedOf(b) != "same" {
		t.Errorf("b = %+v (%s)", b, changedOf(b))
	}
}

func TestGitHubGraphQLURL(t *testing.T) {
	for base, want := range map[string]string{
		"https://api.github.com":      "https://api.github.com/graphql",
		"https://ghe.example/api/v3/": "https://ghe.example/api/graphql",
	} {
		if got := NewGitHub(base, StaticToken("t")).graphqlURL(); got != want {
			t.Errorf("%s: %s, want %s", base, got, want)
		}
	}
}

func TestGitLabFeedback(t *testing.T) {
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()
		switch {
		case p == "/api/v4/user":
			_, _ = io.WriteString(w, `{"id":42}`)
		case strings.HasSuffix(p, "/discussions"):
			if r.URL.Query().Get("page") != "1" {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[
				{"notes":[{"id":1,"author":{"id":42},"body":`+jsonStr(fbBody("fa"))+`,"resolvable":true,"resolved":true,"position":{"new_path":"a.go","new_line":4,"head_sha":"old"}},
					{"id":2,"author":{"id":7},"body":"nope"},{"id":3,"system":true,"author":{"id":7},"body":"resolved all threads"}]},
				{"notes":[{"id":4,"author":{"id":42},"body":`+jsonStr(fbBody("fb"))+`,"resolvable":true,"position":{"new_path":"a.go","new_line":8,"head_sha":"gone","line_range":{"start":{"new_line":7}}}}]},
				{"notes":[{"id":5,"author":{"id":7},"body":`+jsonStr(fbBody("fake"))+`,"position":{"new_path":"a.go","new_line":4}}]}]`)
		case strings.HasSuffix(p, "/notes/1/award_emoji"):
			_, _ = io.WriteString(w, `[{"name":"thumbsdown"},{"name":"tada"}]`)
		case strings.HasSuffix(p, "/notes/4/award_emoji"):
			w.WriteHeader(500)
		case strings.Contains(p, "/repository/files/"):
			switch r.URL.Query().Get("ref") {
			case "old":
				_, _ = io.WriteString(w, fbBefore)
			case "head":
				_, _ = io.WriteString(w, fbAfter)
			default:
				w.WriteHeader(404)
			}
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			w.WriteHeader(404)
		}
	}))
	defer gl.Close()
	c := NewGitLab(gl.URL, "t", false)
	c.r.hc.Transport = noRetry{c.r.hc.Transport}
	fbs, err := c.Feedback(context.Background(), &PR{Ref: Ref{Repo: "g/p", Number: 1}, HeadSHA: "head", URL: "https://gl/g/p/-/merge_requests/1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fbs) != 2 {
		t.Fatalf("feedback = %+v", fbs)
	}
	a, b := fbs[0], fbs[1]
	if !a.Resolved || a.Replies != 1 || a.ThumbsDown != 1 || !a.ReactionsKnown || a.URL != "https://gl/g/p/-/merge_requests/1#note_1" || changedOf(a) != "changed" {
		t.Errorf("a = %+v (%s)", a, changedOf(a))
	}
	// Reactions failed and the commit's file can't be read: unknown.
	if b.Resolved || !b.ResolvedKnown || b.StartLine != 7 || b.ReactionsKnown || changedOf(b) != "unknown" {
		t.Errorf("b = %+v (%s)", b, changedOf(b))
	}
}

// noRetry answers 5xx at once instead of the client's backoff.
type noRetry struct{ rt http.RoundTripper }

func (n noRetry) RoundTrip(r *http.Request) (*http.Response, error) {
	if n.rt == nil {
		n.rt = http.DefaultTransport
	}
	resp, err := n.rt.RoundTrip(r)
	if err == nil && resp.StatusCode >= 500 {
		resp.StatusCode = 400
	}
	return resp, err
}

func TestBitbucketFeedback(t *testing.T) {
	bb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/2.0")
		switch {
		case p == "/user":
			w.WriteHeader(403)
		case p == "/repositories/acme/web/pullrequests/7/comments":
			tagged := toBitbucketMarkdown(fbBody("fa") + "\n\n" + CommitTag("0dd0dd0"))
			_, _ = io.WriteString(w, `{"values":[
				{"id":1,"user":{"type":"app_user"},"content":{"raw":`+jsonStr(tagged)+`},"inline":{"path":"a.go","to":4},"resolution":{"type":"comment_resolution"},"links":{"html":{"href":"https://bb/1"}}},
				{"id":2,"user":{"type":"user"},"content":{"raw":"why?"},"parent":{"id":1}},
				{"id":3,"user":{"type":"app_user"},"content":{"raw":`+jsonStr(toBitbucketMarkdown(fbBody("fb")))+`},"inline":{"path":"a.go","to":8},"resolution":null}]}`)
		case strings.HasPrefix(p, "/repositories/acme/web/src/0dd0dd0/"):
			_, _ = io.WriteString(w, fbBefore)
		case strings.HasPrefix(p, "/repositories/acme/web/src/head/"):
			_, _ = io.WriteString(w, fbAfter)
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			w.WriteHeader(404)
		}
	}))
	defer bb.Close()
	fbs, err := NewBitbucket(bb.URL+"/2.0", BitbucketAuth{Token: "t"}).Feedback(context.Background(), &PR{Ref: Ref{Repo: "acme/web", Number: 7}, HeadSHA: "head"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fbs) != 2 {
		t.Fatalf("feedback = %+v", fbs)
	}
	a, b := fbs[0], fbs[1]
	if a.Commit != "0dd0dd0" || !a.Resolved || a.Replies != 1 || a.ReactionsKnown || a.URL != "https://bb/1" || changedOf(a) != "changed" {
		t.Errorf("a = %+v (%s)", a, changedOf(a))
	}
	// Posted before the commit tag: whether it changed is unknown.
	if b.Resolved || !b.ResolvedKnown || b.Commit != "" || changedOf(b) != "unknown" {
		t.Errorf("b = %+v (%s)", b, changedOf(b))
	}
}

func TestMarkChangedEdges(t *testing.T) {
	if !containsBlock([]string{"a", "b", "c"}, []string{"b", "c"}) || containsBlock([]string{"a", "b"}, []string{"b", "c"}) {
		t.Error("containsBlock")
	}
	if !blank(trimmedRange([]string{"x", "  ", ""}, 2, 9)) || trimmedRange([]string{"x"}, 3, 4) != nil {
		t.Error("trimmedRange")
	}
}
