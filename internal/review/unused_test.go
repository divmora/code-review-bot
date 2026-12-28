package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/diff"
)

func goneBinary(p string) diff.File {
	return diff.File{Path: p, OldPath: p, Status: diff.Deleted, Binary: true}
}

func unusedLimits() config.Review {
	on := true
	lim := limits()
	lim.Approve.UnusedDeletions = &on
	return lim
}

func skippedWhy(res *Result, p string) string {
	for _, s := range res.Skipped {
		if s.Path == p {
			return s.Reason
		}
	}
	return "not skipped"
}

func TestUnusedDeletions(t *testing.T) {
	gone := func(p, line string) diff.File { return fileOf(t, p, diff.Deleted, "@@ -1 +0,0 @@\n-"+line) }
	logo := goneBinary("public/oldlib/images/logo.png")
	for _, c := range []struct {
		name string
		f    diff.File
		repo MapSearch
		want string // part of the reason; "" for unused
	}{
		{"unused", logo, MapSearch{"a.html": []byte("<img src='/img/other.png'>")}, ""},
		{"by its path", logo, MapSearch{"a.html": []byte("x\n<img src='/oldlib/images/logo.png?v=2'>")}, "still named in a.html:2"},
		{"by its name alone", logo, MapSearch{"a.php": []byte("asset($dir . 'logo.png')")}, "a.php:1"},
		{"in other case", logo, MapSearch{"a.html": []byte("Logo.PNG")}, "a.html:1"},
		{"at the end of a sentence", logo, MapSearch{"a.md": []byte("See logo.png.")}, "a.md:1"},
		{"with escaped slashes", logo, MapSearch{"a.json": []byte(`"oldlib\/images\/logo.png"`)}, "a.json:1"},
		{"in built files", logo, MapSearch{"dist/app.css": []byte("url(images/logo.png)")}, "dist/app.css:1"},
		{"another name", logo, MapSearch{"a.html": []byte("biglogo.png logo.png2 logo.png.bak")}, ""},
		{"only ignored paths", logo, MapSearch{".eslintignore": []byte("public/oldlib/images/logo.png")}, ""},
		{"another file of that name", logo, MapSearch{"new/images/logo.png": {0}, "new/a.css": []byte("url(images/logo.png)"), "b.html": []byte("new/images/logo.png")}, ""},
		{"which of two is unclear", logo, MapSearch{"new/images/logo.png": {0}, "b.html": []byte("logo.png")}, "b.html:1"},
		{"the file's own path beats another", logo, MapSearch{"images/logo.png": {0}, "b.html": []byte("oldlib/images/logo.png")}, "b.html:1"},
		{"still there", logo, MapSearch{"public/oldlib/images/logo.png": {0}}, "head commit still has a file"},

		{"its folder, gone", logo, MapSearch{"Dockerfile": []byte("COPY public/oldlib /srv")}, "Dockerfile:1"},
		{"a name built in its folder", logo, MapSearch{"public/oldlib/images/b.png": {0}, "a.js": []byte("img('images/' + name)")}, "a.js:1"},
		{"a name built with a format", logo, MapSearch{"public/oldlib/images/b.png": {0}, "a.go": []byte(`Sprintf("oldlib/images/%s.png", n)`)}, "a.go:1"},
		{"its folder, with other files in it", logo, MapSearch{"public/oldlib/images/b.png": {0}, "a.js": []byte("out: 'public/oldlib/images/',")}, ""},
		{"another folder of that name", logo, MapSearch{"src/images/b.png": {0}, "a.js": []byte("'src/images/' + name")}, ""},
		{"the word", logo, MapSearch{"a.md": []byte("The oldlib images are gone")}, ""},

		{"space in the name", goneBinary("img/my logo (1).png"), MapSearch{"a.html": []byte("<img src='img/my logo (1).png'>")}, "a.html:1"},
		{"space, escaped", goneBinary("img/my logo.png"), MapSearch{"a.html": []byte("<img src='img/my%20logo.png'>")}, "a.html:1"},

		{"minified, by its import", gone("js/old.min.js", "x"), MapSearch{"a.js": []byte("paths: { old: 'js/old.min' }")}, "a.js:1"},
		{"minified, not shown", diff.File{Path: "a/old.min.css", Status: diff.Deleted, Truncated: true}, MapSearch{"a.js": []byte("")}, ""},
		{"source map", gone("js/old.min.js.map", "{}"), MapSearch{"js/old.min.js": []byte("//# sourceMappingURL=old.min.js.map")}, "js/old.min.js:1"},
		{"built script, by its import", gone("dist/util.js", "x"), MapSearch{"a.js": []byte("util\nrequire('../dist/util')")}, "a.js:2"},
		{"package", gone("node_modules/left-pad/lib/x.js", "x"), MapSearch{"a.js": []byte("import pad from 'left-pad'")}, "a.js:1"},
		{"generated code, still used", gone("api/x.pb.go", "type Invoice struct {"), MapSearch{"a.go": []byte("var i api.Invoice")}, "a.go:1"},
		{"generated code, moved", gone("api/x.pb.go", "type Invoice struct {"), MapSearch{"a.go": []byte("var i api.Invoice"), "gen/y.pb.go": []byte("type Invoice struct {")}, ""},
		{"vendored code, still imported", gone("vendor/github.com/foo/bar/x.go", "package bar"), MapSearch{"a.go": []byte(`import "github.com/foo/bar"`)}, "a.go:1"},

		// Not checked by name.
		{"lockfile", gone("yarn.lock", "x"), MapSearch{}, skipIgnoredByDefault},
		{"binary lockfile", goneBinary("bun.lockb"), MapSearch{}, "binary"},
		{"source marked as binary", goneBinary("auth/check.go"), MapSearch{}, "binary"},
		{"generated code, not shown", diff.File{Path: "x.pb.go", Status: diff.Deleted, Truncated: true}, MapSearch{}, skipDiffTooLargeOnAPI},
		{"source, not shown", diff.File{Path: "a.go", Status: diff.Deleted}, MapSearch{}, SkipDeletedNoContent},
		{"added", diff.File{Path: "a.png", Status: diff.Added, Binary: true}, MapSearch{}, "binary"},
		{"modified", diff.File{Path: "a.png", Status: diff.Modified, Binary: true}, MapSearch{}, "binary"},
	} {
		in := deletionInput(t, c.f)
		in.Search = c.repo
		res, _ := runScripted(t, unusedLimits(), in, "", "")
		s := res.Skipped[0]
		if (s.Reason == SkipDeletedUnused) != (c.want == "") || !strings.Contains(s.Reason, c.want) || s.Unreviewed() != (c.want != "") {
			t.Errorf("%s: %q, want %q", c.name, s.Reason, c.want)
		}
	}
}

type brokenSearch struct{ MapSearch }

func (brokenSearch) GrepAll(context.Context, []string, bool, func(Match) bool) error {
	return errors.New("no git")
}

type cutSearch struct{ MapSearch }

func (cutSearch) GrepAll(_ context.Context, _ []string, _ bool, each func(Match) bool) error {
	each(Match{Path: "bundle.js", Line: 1, Text: "x", Cut: true})
	return nil
}

func TestUnusedDeletionsNeedALookup(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*Input)
		want string
	}{
		{"no search", func(in *Input) {}, "lookups are off"},
		{"no checkout", func(in *Input) { in.SearchNote = "no checkout" }, "no checkout"},
		{"base commit", func(in *Input) { in.Search, in.SearchAtBase = MapSearch{}, true }, "head commit"},
		{"failed", func(in *Input) { in.Search = brokenSearch{} }, "lookup failed"},
		{"line cut", func(in *Input) { in.Search = cutSearch{} }, "a line in bundle.js is too long"},
	} {
		in := deletionInput(t, goneBinary("a.png"))
		c.set(&in)
		res, _ := runScripted(t, unusedLimits(), in, "", "")
		if s := res.Skipped[0]; !strings.HasPrefix(s.Reason, "binary; ") || !strings.Contains(s.Reason, c.want) || !s.Unreviewed() {
			t.Errorf("%s: %q", c.name, s.Reason)
		}
	}
	// Off by default.
	in := deletionInput(t, goneBinary("a.png"))
	in.Search = MapSearch{}
	if res, _ := runScripted(t, limits(), in, "", ""); skippedWhy(res, "a.png") != "binary" {
		t.Errorf("without the setting: %v", res.Skipped)
	}
}

func TestGrepAllAndPaths(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for p, s := range map[string]string{"dist/a.css": "url(Logo.PNG)\n", "é b.txt": "logo.png\n", "big.js": strings.Repeat("x", 17<<20) + " a.png\nb.png"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "x")
	for _, rev := range []string{"HEAD", ""} {
		g := &GitSearch{Dir: dir, Rev: rev}
		paths, err := g.Paths(context.Background())
		slices.Sort(paths)
		if err != nil || !slices.Equal(paths, []string{"big.js", "dist/a.css", "é b.txt"}) {
			t.Errorf("rev %q: %q, %v", rev, paths, err)
		}
		var got []string
		if err := g.GrepAll(context.Background(), []string{"png"}, true, func(m Match) bool {
			got = append(got, fmt.Sprintf("%s:%d %v", m.Path, m.Line, m.Cut))
			return true
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"big.js:1 true", "big.js:2 false", "dist/a.css:1 false", "é b.txt:1 false"}) {
			t.Errorf("rev %q: %q", rev, got)
		}
	}
	if err := os.Remove(filepath.Join(dir, "big.js")); err != nil {
		t.Fatal(err)
	}
	if paths, _ := (&GitSearch{Dir: dir}).Paths(context.Background()); slices.Contains(paths, "big.js") {
		t.Errorf("a deleted file is listed: %q", paths)
	}
}

func TestSkippedList(t *testing.T) {
	res := &Result{Reviewed: []string{"public/app.js"}}
	skip := func(reason string, used bool, paths ...string) {
		for _, p := range paths {
			res.Skipped = append(res.Skipped, SkippedFile{Path: p, Reason: reason, used: used})
		}
	}
	skip("binary", false, "public/old/img/a.png", "public/old/img/b.png", "public/old/c.png", "public/new/d.gif", "x.bin")
	skip("ignored", false, "yarn.lock")
	skip("binary; still named in a.html:1", true, "public/old/used.png")
	skip(SkipDeletedUnused, false, "lib/a.min.js", "lib/b.min.js", "lib/c.min.js")
	skip(SkipOverLimit, false, "a.go", "b.go", "c.go")
	got := skippedList(res)
	want := "- `public/old/img/a.png` — binary\n- `public/old/img/b.png` — binary\n- `public/old/c.png` — binary\n- `public/new/d.gif` — binary\n- `x.bin` — binary\n" +
		"- `yarn.lock` — ignored\n- `public/old/used.png` — binary; still named in a.html:1\n- `lib/` (3 files) — " + SkipDeletedUnused + "\n" +
		"- `a.go` — over max_files, not reviewed yet\n- `b.go` — over max_files, not reviewed yet\n- `c.go` — over max_files, not reviewed yet\n"
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "path_filters:\n  - \"!public/old/img/a.png\"\n") || strings.Contains(got, "used.png\"") || strings.Contains(got, "!lib") || strings.Contains(got, "!a.go") {
		t.Errorf("got:\n%s", got)
	}

	// A folder with nothing else changed in it becomes one line.
	res.Skipped = nil
	skip("binary", false, "public/old/img/a.png", "public/old/img/b.png", "public/old/c.gif", "public/new/d.gif")
	got = skippedList(res)
	if !strings.HasPrefix(got, "- `public/old/` (3 files) — binary\n- `public/new/d.gif` — binary\n") ||
		!strings.Contains(got, "  - \"!public/old/**/*.gif\"\n  - \"!public/old/**/*.png\"\n  - \"!public/new/d.gif\"\n") {
		t.Errorf("got:\n%s", got)
	}
}
