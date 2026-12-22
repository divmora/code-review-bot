package vcs

import (
	"context"
	"io"
	"net/http"
	"testing"
)

func TestCommits(t *testing.T) {
	pr := &PR{Ref: Ref{Repo: "o/r", Number: 3}}
	for name, tc := range map[string]struct {
		body   string
		client func(url string) CommitLister
	}{
		"github": {`[{"sha":"a","commit":{"message":"one\n\nwhy"},"parents":[{}]},{"sha":"b","commit":{"message":"Merge x"},"parents":[{},{}]}]`,
			func(u string) CommitLister { return NewGitHub(u, StaticToken("t")) }},
		"gitlab": {`[{"id":"b","message":"Merge branch 'main' into x","parent_ids":[]},{"id":"a","message":"one\n\nwhy","parent_ids":[]}]`,
			func(u string) CommitLister { return NewGitLab(u, "t", false) }},
		"bitbucket": {`{"values":[{"hash":"b","message":"Merged x","parents":[{},{}]},{"hash":"a","message":"one\n\nwhy","parents":[{}]}]}`,
			func(u string) CommitLister { return NewBitbucket(u, BitbucketAuth{Token: "t"}) }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHost(t, func(w http.ResponseWriter, r *http.Request, _ []byte) { _, _ = io.WriteString(w, tc.body) })
			got, err := tc.client(f.srv.URL).Commits(context.Background(), pr)
			if err != nil || len(got) != 2 {
				t.Fatalf("%+v, %v", got, err)
			}
			if got[0] != (Commit{SHA: "a", Message: "one\n\nwhy"}) || got[1].SHA != "b" || !got[1].Merge {
				t.Errorf("oldest first, merges marked: %+v", got)
			}
		})
	}
}
