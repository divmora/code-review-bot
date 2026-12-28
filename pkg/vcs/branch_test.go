package vcs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
)

func TestBranchHead(t *testing.T) {
	pr := &PR{Ref: Ref{Repo: "o/r", Number: 3}}
	for name, tc := range map[string]struct {
		path, body string
		client     func(url string) BranchReader
	}{
		"github": {"/repos/o/r/git/ref/heads/release/1%23x", `{"ref":"refs/heads/release/1#x","object":{"sha":"abc"}}`,
			func(u string) BranchReader { return NewGitHub(u, StaticToken("t")) }},
		"gitlab": {"/api/v4/projects/o%2Fr/repository/branches/release%2F1%23x", `{"name":"release/1#x","commit":{"id":"abc"}}`,
			func(u string) BranchReader { return NewGitLab(u, "t", false) }},
		"bitbucket": {"/repositories/o/r/refs/branches/release/1%23x", `{"name":"release/1#x","target":{"hash":"abc"}}`,
			func(u string) BranchReader { return NewBitbucket(u, BitbucketAuth{Token: "t"}) }},
	} {
		t.Run(name, func(t *testing.T) {
			empty := false
			f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
				switch {
				case empty:
					_, _ = io.WriteString(w, `{}`)
				case r.URL.EscapedPath() == tc.path:
					_, _ = io.WriteString(w, tc.body)
				default:
					w.WriteHeader(404)
				}
			})
			c := tc.client(f.srv.URL)
			if got, err := c.BranchHead(context.Background(), pr, "release/1#x"); err != nil || got != "abc" {
				t.Errorf("head = %q, %v (calls %v)", got, err, f.calls)
			}
			if _, err := c.BranchHead(context.Background(), pr, "gone"); !errors.Is(err, ErrNotFound) {
				t.Errorf("a missing branch: %v", err)
			}
			empty = true
			if got, err := c.BranchHead(context.Background(), pr, "main"); err == nil {
				t.Errorf("no commit in the answer must be an error, got %q", got)
			}
		})
	}
}
