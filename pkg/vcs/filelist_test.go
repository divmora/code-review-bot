package vcs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// gitLabRepo serves a real git repository's folders and files the way
// GitLab does, in pages of two entries.
type gitLabRepo struct {
	dir                  string
	base, head           string
	diffs, count         string
	compare              string
	treeStatus           int
	treeCalls, fileCalls atomic.Int32
}

func (g *gitLabRepo) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", g.dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.quotepath=off"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func (g *gitLabRepo) commit(t *testing.T, files map[string]string) string {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(g.dir, p)
		if c == "" {
			if err := os.Remove(full); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g.git(t, "add", "-A")
	g.git(t, "commit", "-q", "-m", "x")
	return strings.TrimSpace(g.git(t, "rev-parse", "HEAD"))
}

func (g *gitLabRepo) client(t *testing.T) *GitLabClient {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, q := r.URL.Path, r.URL.Query()
		switch {
		case strings.HasSuffix(p, "/diffs"):
			_, _ = io.WriteString(w, g.diffs)
		case strings.HasSuffix(p, "/merge_requests/7"):
			_, _ = fmt.Fprintf(w, `{"changes_count":%q}`, g.count)
		case strings.HasSuffix(p, "/repository/compare"):
			_, _ = io.WriteString(w, g.compare)
		case strings.HasSuffix(p, "/repository/tree"):
			g.treeCalls.Add(1)
			if g.treeStatus != 0 {
				w.WriteHeader(g.treeStatus)
				return
			}
			args := []string{"ls-tree", "-z"}
			if q.Get("recursive") == "true" {
				args = append(args, "-r", "-t")
			}
			args = append(args, q.Get("ref"))
			if d := q.Get("path"); d != "" {
				args = append(args, d+"/")
			}
			out := []glTreeEntry{}
			for _, l := range strings.Split(strings.Trim(g.git(t, args...), "\x00"), "\x00") {
				meta, path, ok := strings.Cut(l, "\t")
				f := strings.Fields(meta)
				if ok && path != q.Get("path") {
					out = append(out, glTreeEntry{Mode: f[0], Type: f[1], ID: f[2], Path: path})
				}
			}
			page, _ := strconv.Atoi(q.Get("page"))
			end := min(page*2, len(out))
			if end < len(out) {
				w.Header().Set("X-Next-Page", strconv.Itoa(page+1))
			}
			_ = json.NewEncoder(w).Encode(out[min((page-1)*2, end):end])
		case strings.Contains(p, "/repository/files/"):
			g.fileCalls.Add(1)
			_, f, _ := strings.Cut(p, "/repository/files/")
			_, _ = io.WriteString(w, g.git(t, "show", q.Get("ref")+":"+strings.TrimSuffix(f, "/raw")))
		default:
			t.Errorf("unexpected %s", r.URL)
		}
	}))
	t.Cleanup(srv.Close)
	return NewGitLab(srv.URL, "t", false)
}

func newGitLabRepo(t *testing.T) *gitLabRepo {
	t.Helper()
	g := &gitLabRepo{dir: t.TempDir()}
	g.git(t, "init", "-q")
	g.base = g.commit(t, map[string]string{
		"a.go": "a\n", "same/deep/x.go": "x\n", "same/y.go": "y\n",
		"lib/one.js": "1\n", "lib/sub/two.js": "2\n", "lib/sub/three.js": "3\n",
		"src/app/main.go": "one\ntwo\n", "src/app/old.go": "moved\n", "src/keep.go": "k\n",
		"src/listed_old.go": "l\n", "thing": "file\n", "dir with space/é.go": "e\n",
	})
	g.git(t, "rm", "-r", "-q", "lib", "thing")
	g.head = g.commit(t, map[string]string{
		"a.go": "b\n", "src/app/main.go": "one\n2\n", "src/app/old.go": "", "src/new/place.go": "moved\n",
		"src/listed_old.go": "", "src/listed_new.go": "l\n", "thing/in.go": "in\n", "fresh/f.go": "f\n",
		"dir with space/é.go": "E\n",
	})
	g.diffs = `[{"old_path":"a.go","new_path":"a.go","diff":"@@ -1 +1 @@\n-a\n+b\n"},
		{"old_path":"src/listed_old.go","new_path":"src/listed_new.go","renamed_file":true,"diff":""}]`
	g.count = "2+"
	return g
}

func (g *gitLabRepo) pr() *PR {
	return &PR{Ref: Ref{Repo: "g/p", Number: 7}, BaseSHA: g.base, HeadSHA: g.head}
}

// Issue #155: the files that GitLab leaves out of its list are found in the
// folders of the two commits.
func TestGitLabCutFileList(t *testing.T) {
	g := newGitLabRepo(t)
	l, err := g.client(t).ListFiles(context.Background(), g.pr())
	if err != nil || l.Incomplete != "" || l.Found != 9 {
		t.Fatalf("found %d, incomplete %q, %v", l.Found, l.Incomplete, err)
	}
	var got []string
	for _, f := range l.Files {
		if f.Truncated {
			t.Errorf("%s has no diff: %s", f.Path, f.TruncatedWhy)
		}
		got = append(got, fmt.Sprintf("%s %s<%s +%d-%d", f.Status, f.Path, f.OldPath, f.AddedCount(), f.DeletedCount()))
	}
	slices.Sort(got)
	want := []string{
		"added fresh/f.go<fresh/f.go +1-0",
		"added thing/in.go<thing/in.go +1-0",
		"deleted lib/one.js<lib/one.js +0-1",
		"deleted lib/sub/three.js<lib/sub/three.js +0-1",
		"deleted lib/sub/two.js<lib/sub/two.js +0-1",
		"deleted thing<thing +0-1",
		"modified a.go<a.go +1-1",
		"modified dir with space/é.go<dir with space/é.go +1-1",
		"modified src/app/main.go<src/app/main.go +1-1",
		"renamed src/listed_new.go<src/listed_old.go +0-0",
		"renamed src/new/place.go<src/app/old.go +0-0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("files:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestGitLabFileCount(t *testing.T) {
	g := newGitLabRepo(t)
	for _, c := range []struct {
		name, count string
		status      int
		incomplete  string
		walks       bool
	}{
		{"complete", "2", 0, "", false},
		{"no count", "", 0, "", false},
		{"fewer listed than counted", "3", 0, "", true},
		{"folders can't be read", "2+", 403, "GitLab reports 2+ changed files but lists 2, and the bot couldn't find the others: reading a folder failed with status 403", true},
	} {
		g.count, g.treeStatus = c.count, c.status
		g.treeCalls.Store(0)
		l, err := g.client(t).ListFiles(context.Background(), g.pr())
		if err != nil || l.Incomplete != c.incomplete || (g.treeCalls.Load() > 0) != c.walks {
			t.Errorf("%s: incomplete %q, %d folder requests, %v", c.name, l.Incomplete, g.treeCalls.Load(), err)
		}
	}
	pr := g.pr()
	pr.BaseSHA, g.count = "", "2+"
	if l, err := g.client(t).ListFiles(context.Background(), pr); err != nil || !strings.HasSuffix(l.Incomplete, "the commits to compare are unknown") {
		t.Errorf("no base: %q, %v", l.Incomplete, err)
	}
}

func TestGitLabCutCompare(t *testing.T) {
	g := newGitLabRepo(t)
	g.compare = `{"diffs":[{"new_path":"a.go"}],"compare_timeout":false}`
	paths, err := g.client(t).ChangedPaths(context.Background(), g.pr(), g.base, g.head)
	if err != nil || !slices.Equal(paths, []string{"a.go"}) {
		t.Errorf("complete: %v %v", paths, err)
	}
	g.compare = `{"diffs":[{"new_path":"a.go"}],"compare_timeout":true}`
	paths, err = g.client(t).ChangedPaths(context.Background(), g.pr(), g.base, g.head)
	if err != nil || len(paths) != 13 || !slices.Contains(paths, "lib/sub/two.js") || slices.Contains(paths, "src/keep.go") {
		t.Errorf("cut: %v %v", paths, err)
	}
	g.treeStatus = 403
	if _, err = g.client(t).ChangedPaths(context.Background(), g.pr(), g.base, g.head); !errors.Is(err, ErrFileListCut) {
		t.Errorf("cut, no folders: %v", err)
	}
}

func TestGitHubCutFileList(t *testing.T) {
	compared := 299
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/compare/") {
			_, _ = io.WriteString(w, `{"status":"ahead","files":[`+strings.Repeat(`{"filename":"a.go"},`, compared-1)+`{"filename":"b.go"}]}`)
			return
		}
		_, _ = io.WriteString(w, `[{"filename":"a.go","status":"modified","changes":1,"patch":"@@ -1 +1 @@\n-a\n+b"}]`)
	}))
	defer srv.Close()
	c := NewGitHub(srv.URL, StaticToken("t"))
	for total, want := range map[string]string{"": "", "0": "", "1": "", "3200": "GitHub reports 3200 changed files but lists 1"} {
		l, err := c.ListFiles(context.Background(), &PR{Ref: Ref{Repo: "o/r", Number: 7}, ChangedFiles: total})
		if err != nil || l.Incomplete != want || len(l.Files) != 1 {
			t.Errorf("%s files: %+v %v", total, l, err)
		}
	}
	if paths, err := c.ChangedPaths(context.Background(), &PR{Ref: Ref{Repo: "o/r"}}, "a", "b"); err != nil || len(paths) != 299 {
		t.Errorf("%d paths, %v", len(paths), err)
	}
	compared = 300
	if _, err := c.ChangedPaths(context.Background(), &PR{Ref: Ref{Repo: "o/r"}}, "a", "b"); !errors.Is(err, ErrFileListCut) {
		t.Errorf("300 files: %v", err)
	}
}

// GitHub compares with the merge base, so after a force-push its list lacks
// the files that only the dropped commits changed (issue #157).
func TestGitHubChangedPathsAfterForcePush(t *testing.T) {
	for status, ok := range map[string]bool{"ahead": true, "identical": true, "diverged": false, "behind": false, "": false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"status":%q,"files":[{"filename":"README.md"}]}`, status)
		}))
		paths, err := NewGitHub(srv.URL, StaticToken("t")).ChangedPaths(context.Background(), &PR{Ref: Ref{Repo: "o/r"}}, "a", "b")
		srv.Close()
		if ok && (err != nil || len(paths) != 1) || !ok && (err == nil || paths != nil) {
			t.Errorf("status %q: %v %v", status, paths, err)
		}
	}
}

func TestBitbucketFilesMissingFromDiff(t *testing.T) {
	f := &fakeBB{diffstat: `{"values":[{"new":{"path":"app.go"},"old":{"path":"app.go"}},{"new":null,"old":{"path":"gone.go"}},{"new":{"path":"n.go"},"old":null},{"new":{"path":"to.go"},"old":{"path":"from.go"}}]}`}
	srv := f.server(t)
	defer srv.Close()
	pr := &PR{Ref: Ref{Platform: Bitbucket, Repo: "acme/web", Number: 7}}
	l, err := NewBitbucket(srv.URL+"/2.0", BitbucketAuth{Token: "tok"}).ListFiles(context.Background(), pr)
	if err != nil || l.Incomplete != "" || l.Found != 3 || len(l.Files) != 4 {
		t.Fatalf("%+v %v", l, err)
	}
	for i, want := range []diff.File{
		{Path: "gone.go", OldPath: "gone.go", Status: diff.Deleted, Truncated: true},
		{Path: "n.go", OldPath: "n.go", Status: diff.Added, Truncated: true},
		{Path: "to.go", OldPath: "from.go", Status: diff.Renamed, Truncated: true},
	} {
		if got := l.Files[i+1]; got.Path != want.Path || got.OldPath != want.OldPath || got.Status != want.Status || !got.Truncated {
			t.Errorf("%+v, want %+v", got, want)
		}
	}
	f.diffstat = "not JSON"
	if l, err = NewBitbucket(srv.URL+"/2.0", BitbucketAuth{Token: "tok"}).ListFiles(context.Background(), pr); err != nil || l.Incomplete == "" {
		t.Errorf("no diffstat: %+v %v", l, err)
	}
	if p := unquoteGitPath(`"b/caf\303\251.go"`); p != "café.go" {
		t.Errorf("unquoted: %s", p)
	}
}
