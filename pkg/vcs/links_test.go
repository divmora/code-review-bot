package vcs

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// PostInline links each posted comment (code-review-console issue 186), so
// a review's findings can point to their discussion.
func TestPostInlineLinks(t *testing.T) {
	ctx := context.Background()
	comments := func() []Comment {
		return []Comment{
			{Path: "a.go", Line: 3, Body: "**A**\n\n" + FingerprintTag("aa11"), Fingerprint: "aa11"},
			{Path: "b.go", Line: 5, Body: "**B**\n\n" + FingerprintTag("bb22"), Fingerprint: "bb22"},
		}
	}

	t.Run("github review", func(t *testing.T) {
		f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			switch {
			case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/pulls/3/reviews"):
				_, _ = io.WriteString(w, `{"id": 42}`)
			case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/pulls/3/reviews/42/comments"):
				_, _ = io.WriteString(w, `[{"body":"**B** <!-- codereview:fp=bb22 -->","html_url":"https://gh/pr/3#discussion_r2"},
					{"body":"**A** <!-- codereview:fp=aa11 -->","html_url":"https://gh/pr/3#discussion_r1"}]`)
			default:
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			}
		})
		c := NewGitHub(f.srv.URL, StaticToken("t"))
		cs := comments()
		if _, err := c.PostInline(ctx, &PR{Ref: Ref{Platform: GitHub, Repo: "o/r", Number: 3}, HeadSHA: "h"}, "", cs); err != nil {
			t.Fatal(err)
		}
		if cs[0].URL != "https://gh/pr/3#discussion_r1" || cs[1].URL != "https://gh/pr/3#discussion_r2" {
			t.Errorf("links = %q %q", cs[0].URL, cs[1].URL)
		}
	})

	t.Run("github one by one", func(t *testing.T) {
		n := 0
		f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/pulls/3/reviews"):
				w.WriteHeader(http.StatusUnprocessableEntity)
			case strings.HasSuffix(r.URL.Path, "/pulls/3/comments"):
				n++
				if n == 2 {
					w.WriteHeader(http.StatusUnprocessableEntity)
					return
				}
				_, _ = io.WriteString(w, `{"html_url":"https://gh/pr/3#discussion_r9"}`)
			}
		})
		c := NewGitHub(f.srv.URL, StaticToken("t"))
		cs := comments()
		rejected, err := c.PostInline(ctx, &PR{Ref: Ref{Platform: GitHub, Repo: "o/r", Number: 3}, HeadSHA: "h"}, "", cs)
		if err != nil || len(rejected) != 1 {
			t.Fatal(rejected, err)
		}
		if cs[0].URL != "https://gh/pr/3#discussion_r9" || cs[1].URL != "" {
			t.Errorf("links = %q %q", cs[0].URL, cs[1].URL)
		}
	})

	t.Run("gitlab", func(t *testing.T) {
		id := 100
		f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			id++
			_, _ = io.WriteString(w, `{"id":"d","notes":[{"id":`+strconv.Itoa(id)+`}]}`)
		})
		c := NewGitLab(f.srv.URL, "t", false)
		cs := comments()
		pr := &PR{Ref: Ref{Platform: GitLab, Repo: "g/p", Number: 7}, HeadSHA: "h", URL: "https://gl/g/p/-/merge_requests/7"}
		if _, err := c.PostInline(ctx, pr, "", cs); err != nil {
			t.Fatal(err)
		}
		if cs[0].URL != pr.URL+"#note_101" || cs[1].URL != pr.URL+"#note_102" {
			t.Errorf("links = %q %q", cs[0].URL, cs[1].URL)
		}
	})

	t.Run("bitbucket", func(t *testing.T) {
		f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			_, _ = io.WriteString(w, `{"id":5,"links":{"html":{"href":"https://bb/pr/7#comment-5"}}}`)
		})
		c := NewBitbucket(f.srv.URL, BitbucketAuth{Token: "t"})
		cs := comments()[:1]
		if _, err := c.PostInline(ctx, &PR{Ref: Ref{Platform: Bitbucket, Repo: "acme/web", Number: 7}, HeadSHA: "h"}, "", cs); err != nil {
			t.Fatal(err)
		}
		if cs[0].URL != "https://bb/pr/7#comment-5" {
			t.Errorf("link = %q", cs[0].URL)
		}
	})
}
