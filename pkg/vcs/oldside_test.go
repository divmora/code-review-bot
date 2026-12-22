package vcs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// Comments on removed lines (a deleted file) go to the old side of the
// diff, each code host in its own way (issue #104).
func TestPostInlineOldSide(t *testing.T) {
	ctx := context.Background()
	pr := &PR{Ref: Ref{Repo: "o/r", Number: 3}, HeadSHA: "h", BaseSHA: "b", StartSHA: "s"}
	cs := func() []Comment { return []Comment{{Path: "gone.go", StartLine: 2, Line: 4, OldSide: true, Body: "x"}} }
	var bodies []map[string]any
	reject := false
	f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if r.Method == "POST" {
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			bodies = append(bodies, m)
			if reject && strings.HasSuffix(r.URL.Path, "/reviews") {
				w.WriteHeader(422)
				return
			}
		}
		_, _ = io.WriteString(w, `{}`)
	})

	gh := NewGitHub(f.srv.URL, StaticToken("t"))
	for _, reject = range []bool{false, true} {
		bodies = nil
		if rej, err := gh.PostInline(ctx, pr, "", cs()); err != nil || len(rej) != 0 {
			t.Fatal(rej, err)
		}
		got := bodies[len(bodies)-1]
		if !reject {
			got = got["comments"].([]any)[0].(map[string]any)
		}
		if got["side"] != "LEFT" || got["start_side"] != "LEFT" || got["line"] != 4.0 || got["start_line"] != 2.0 {
			t.Errorf("github (one by one: %v): %v", reject, got)
		}
	}
	bodies = nil
	if _, err := NewGitLab(f.srv.URL, "t", false).PostInline(ctx, pr, "", cs()); err != nil {
		t.Fatal(err)
	}
	pos := bodies[0]["position"].(map[string]any)
	if _, ok := pos["new_line"]; ok || pos["old_line"] != 4.0 || pos["new_path"] != "gone.go" || pos["old_path"] != "gone.go" {
		t.Errorf("gitlab position: %v", pos)
	}
	bodies = nil
	if _, err := NewBitbucket(f.srv.URL, BitbucketAuth{Token: "t"}).PostInline(ctx, pr, "", cs()); err != nil {
		t.Fatal(err)
	}
	in := bodies[0]["inline"].(map[string]any)
	if _, ok := in["to"]; ok || in["from"] != 4.0 {
		t.Errorf("bitbucket inline: %v", in)
	}
}

// The bot recognises its own comments on removed lines on GitLab, which
// reports them with an old_line only.
func TestGitLabReadsOldSideComments(t *testing.T) {
	f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/user"):
			_, _ = io.WriteString(w, `{"id":42}`)
		case strings.HasSuffix(r.URL.Path, "/discussions"):
			_, _ = io.WriteString(w, `[{"notes":[{"id":1,"author":{"id":42},"body":`+jsonStr(fbBody("fa"))+`,"position":{"new_path":"gone.go","new_line":null,"old_line":4,"head_sha":"h"}}]}]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	})
	c := NewGitLab(f.srv.URL, "t", false)
	pr := &PR{Ref: Ref{Repo: "g/p", Number: 1}, HeadSHA: "h"}
	st, err := c.BotState(context.Background(), pr)
	if err != nil || len(st.Comments) != 1 || st.Comments[0].Line != 4 {
		t.Fatalf("comments = %+v, %v", st, err)
	}
	fbs, err := c.Feedback(context.Background(), pr)
	if err != nil || len(fbs) != 1 || fbs[0].Line != 4 {
		t.Fatalf("feedback = %+v, %v", fbs, err)
	}
}
