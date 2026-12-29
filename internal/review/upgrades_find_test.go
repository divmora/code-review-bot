package review

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

const (
	banner2 = "/*! jQuery v2.1.4 | (c) 2005, 2015 jQuery Foundation, Inc. | jquery.org/license */"
	banner3 = "/*! jQuery v3.7.1 | (c) OpenJS Foundation and other contributors | jquery.org/license */"
	// What a script the diff doesn't touch still calls.
	oldCalls = "var w = el.andSelf();\n$.swap(el[0], css, fn);\n"
	pkg3     = "@@ -7,0 +8 @@\n+    \"jquery\": \"3.7.1\",\n"
	bowerDir = "public/bower_components/jquery/"
)

func TestBannerVersion(t *testing.T) {
	for _, c := range []struct{ path, line, want string }{
		{"js/jquery.min.js", banner3 + "!function(e,t){", "jquery 3.7.1"},
		{"js/jquery.js", " * jQuery JavaScript Library v2.1.4", "jquery 2.1.4"},
		{"js/jquery-ui.min.js", "/*! jQuery UI - v1.12.1 - 2016-09-14", "jquery-ui 1.12.1"},
		{"js/jquery-migrate.js", " * jQuery Migrate - v3.4.1 - 2023-02-23T15:31Z", "jquery-migrate 3.4.1"},
		{"css/bootstrap.min.css", " * Bootstrap v4.6.2 (https://getbootstrap.com/)", "bootstrap 4.6.2"},
		{"js/angular.min.js", " AngularJS v1.8.2", "angular 1.8.2"},
		{"js/vue.js", " * Vue.js v2.6.14", "vue 2.6.14"},

		{"js/app.js", banner3, ""}, // a bundle
		{"js/jquery.validate.js", " * Requires jQuery v1.7.2", ""},
		{"js/jquery.js", " * Date: 2015-04-28T16:01Z", ""},
		{"js/jquery.js", "var version = \"2.1.4\";", ""},
		{"js/jquery.go", banner3, ""},
	} {
		got := ""
		if n, v, ok := bannerVersion(c.path, c.line); ok {
			got = n + " " + v
		}
		if got != c.want {
			t.Errorf("%s %q: got %q, want %q", c.path, c.line, got, c.want)
		}
	}
}

func TestPathVersion(t *testing.T) {
	for p, want := range map[string]string{
		"js/jquery-3.7.1.min.js":            "jquery 3.7.1",
		"libs/jquery/3.7.1/jquery.min.js":   "jquery 3.7.1",
		"lib/jquery-migrate-1.4.1.min.js":   "jquery-migrate 1.4.1",
		"css/bootstrap-4.6.2.css":           "bootstrap 4.6.2",
		"api/2.0/users.js":                  "",
		"docs/jquery-3.7.1.md":              "",
		"libs/jquery/3.7.1/plugins/tree.js": "",
	} {
		got := ""
		if n, v, ok := pathVersion(p); ok {
			got = n + " " + v
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", p, got, want)
		}
	}
}

func changedFile(t *testing.T, path string, st diff.Status, patch string) diff.File {
	t.Helper()
	f := patched(t, path, patch)
	f.Status = st
	return f
}

// oldBower deletes a vendored jQuery 2.1.4.
func oldBower(t *testing.T) []diff.File {
	return []diff.File{
		changedFile(t, bowerDir+".bower.json", diff.Deleted, "@@ -1,4 +0,0 @@\n-{\n-  \"name\": \"jquery\",\n-  \"version\": \"2.1.4\",\n-}\n"),
		changedFile(t, bowerDir+"dist/jquery.min.js", diff.Deleted, "@@ -1 +0,0 @@\n-"+banner2+"\n"),
	}
}

func acrossInput(t *testing.T, repo, base MapSearch, filters []string, files ...diff.File) Input {
	in := upgradeInput(t, repo)
	in.Files = files
	in.Repo.PathFilters = filters
	if base != nil {
		in.SearchBase = base
	}
	return in
}

func with(repo MapSearch, kv ...string) MapSearch {
	out := maps.Clone(repo)
	for i := 0; i < len(kv); i += 2 {
		out[kv[i]] = []byte(kv[i+1])
	}
	return out
}

// Issue #159: the old and the new version are in different files.
func TestUpgradeAcrossFiles(t *testing.T) {
	repo := MapSearch{"public/js/grid.js": []byte(oldCalls)}
	newMin := changedFile(t, "public/js/jquery.min.js", diff.Added, "@@ -0,0 +1,2 @@\n+"+banner3+"\n+!function(e,t){}\n")
	pkg := patched(t, "package.json", pkg3)
	page := func(del string) diff.File {
		return patched(t, "a.html", "@@ -3 +3 @@\n-"+del+"\n+<script src=\"/js/app.js\"></script>\n")
	}
	base2 := with(repo, "public/js/jquery.min.js", banner2)
	withheld := func(p string, st diff.Status) diff.File {
		return diff.File{Path: p, OldPath: p, Status: st, Truncated: true}
	}

	for _, c := range []struct {
		name string
		in   Input
		want string // library from>to path:line
	}{
		{"deleted copy", acrossInput(t, repo, nil, nil, append(oldBower(t), pkg)...), "jquery 2.1.4>3.7.1 package.json:8"},
		{"deleted copy excluded", acrossInput(t, repo, nil, []string{"!**/bower_components/**"}, append(oldBower(t), pkg)...), "jquery 2.1.4>3.7.1 package.json:8"},
		{"manifest and new copy", acrossInput(t, repo, nil, []string{"!**/bower_components/**"}, append(oldBower(t), newMin, pkg)...), "jquery 2.1.4>3.7.1 package.json:8"},
		{"only vendored files", acrossInput(t, repo, nil, []string{"!**/bower_components/**"}, append(oldBower(t), newMin)...), "jquery 2.1.4>3.7.1 public/js/jquery.min.js:1"},
		{"same vendored file", acrossInput(t, repo, nil, nil, patched(t, "public/js/jquery.min.js", "@@ -1 +1 @@\n-"+banner2+"\n+"+banner3+"\n")), "jquery 2.1.4>3.7.1 public/js/jquery.min.js:1"},
		{"file names", acrossInput(t, repo, nil, nil, changedFile(t, "js/jquery-2.1.4.min.js", diff.Deleted, "@@ -1 +0,0 @@\n-x\n"), changedFile(t, "js/jquery-3.7.1.min.js", diff.Added, "@@ -0,0 +1 @@\n+x\n")), "jquery 2.1.4>3.7.1 js/jquery-3.7.1.min.js:1"},
		{"script tag to manifest", acrossInput(t, repo, nil, nil, page(`<script src="https://code.jquery.com/jquery-2.2.4.min.js"></script>`), pkg), "jquery 2.2.4>3.7.1 package.json:8"},
		{"bower.json is left behind", acrossInput(t, with(repo, "bower.json", `"jquery": "~2.1.4"`), nil, nil, append(oldBower(t), pkg)...), "jquery 2.1.4>3.7.1 package.json:8"},
		{"a tag for the deleted file is left behind", acrossInput(t, with(repo, "b.html", `<script src="/js/jquery-2.1.4.min.js"></script>`), nil, nil,
			changedFile(t, "js/jquery-2.1.4.min.js", diff.Deleted, "@@ -1 +0,0 @@\n-x\n"), pkg), "jquery 2.1.4>3.7.1 package.json:8"},
		{"deletion not shown by the host", acrossInput(t, repo, base2, nil, withheld("public/js/jquery.min.js", diff.Deleted), pkg), "jquery 2.1.4>3.7.1 package.json:8"},
		{"change not shown by the host", acrossInput(t, with(repo, "public/js/jquery.min.js", banner3), base2, nil, withheld("public/js/jquery.min.js", diff.Modified)), "jquery 2.1.4>3.7.1 public/js/jquery.min.js:0"},
		{"deletion missing from the list", acrossInput(t, repo, base2, nil, pkg), "jquery 2.1.4>3.7.1 package.json:8"},
		{"copy stays but isn't loaded", acrossInput(t, base2, base2, nil, page(`<script src="/js/jquery.min.js"></script>`), pkg), "jquery 2.1.4>3.7.1 package.json:8"},
		{"old version nowhere", acrossInput(t, repo, nil, nil, pkg), "jquery unknown>3.7.1 package.json:8"},

		{"old copy still loaded", acrossInput(t, with(base2, "b.html", `<script src="/js/jquery.min.js"></script>`), base2, nil, page(`<script src="/js/jquery.min.js"></script>`), pkg), ""},
		{"old copy untouched", acrossInput(t, base2, base2, nil, pkg), ""},
		{"old version from a CDN elsewhere", acrossInput(t, with(repo, "b.html", `<script src="https://code.jquery.com/jquery-2.2.4.min.js"></script>`), nil, nil, pkg), ""},
		{"new version was used before", acrossInput(t, with(repo, "web/package.json", `"jquery": "^3.4.0"`), nil, nil, pkg), ""},
		{"new copy was there before", acrossInput(t, repo, with(base2, "js/jquery-3.4.1.js", "x"), nil, pkg), ""},
		{"old copy moved", acrossInput(t, repo, nil, nil, append(oldBower(t), pkg, changedFile(t, "legacy/jquery.min.js", diff.Added, "@@ -0,0 +1 @@\n+"+banner2+"\n"))...), ""},
		{"minor, and a stale copy deleted", acrossInput(t, repo, nil, nil, append(oldBower(t), patched(t, "package.json", "@@ -8 +8 @@\n-\"jquery\": \"3.4.1\",\n+\"jquery\": \"3.7.1\",\n"))...), ""},
		{"downgrade", acrossInput(t, repo, nil, nil, changedFile(t, "js/jquery-3.7.1.js", diff.Deleted, "@@ -1 +0,0 @@\n-x\n"), patched(t, "package.json", "@@ -7,0 +8 @@\n+\"jquery\": \"2.1.4\",\n")), ""},
		{"other ecosystem", acrossInput(t, repo, nil, nil, changedFile(t, "requirements.txt", diff.Deleted, "@@ -1 +0,0 @@\n-redis==3.0.0\n"), patched(t, "package.json", "@@ -7,0 +8 @@\n+\"redis\": \"4.0.0\",\n")), ""},
		{"lockfile", acrossInput(t, repo, nil, nil, patched(t, "package-lock.json", "@@ -8 +8 @@\n-\"resolved\": \"https://r/bn.js/-/bn.js-4.12.0.tgz\",\n+\"resolved\": \"https://r/bn.js/-/bn.js-5.2.0.tgz\",\n")), ""},
		{"copy inside another package", acrossInput(t, repo, nil, nil, changedFile(t, "bower_components/select2/vendor/jquery-1.7.1.js", diff.Deleted, "@@ -1 +0,0 @@\n-x\n"), patched(t, "package.json", "@@ -7,0 +8 @@\n+\"left-pad\": \"2.0.0\",\n")), ""},
		{"new library without a list", acrossInput(t, repo, nil, nil, patched(t, "package.json", "@@ -7,0 +8 @@\n+\"react\": \"18.0.0\",\n")), ""},
	} {
		got := ""
		m := &upgradeLLM{answer: `{"libraries":[]}`}
		res, err := (&Engine{LLM: m, Limits: xfLimits(), Logger: quiet, FindingsOnly: true}).Run(context.Background(), c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(res.Upgrades) > 0 {
			u := res.Upgrades[0]
			got = u.Library + " " + u.From + ">" + u.To + " " + fmt.Sprintf("%s:%d", u.Path, u.Line)
			if len(res.Upgrades) != 1 || usesOf(u.StillUsed) != "andSelf public/js/grid.js:1; swap public/js/grid.js:2" || u.Note != "" {
				t.Errorf("%s: %+v", c.name, res.Upgrades)
			}
			if p := m.prompt(reviewSchema); u.Line > 0 && !strings.Contains(p, `<still_used name="andSelf"`) {
				t.Errorf("%s: the reviewer isn't told:\n%s", c.name, p)
			}
			if u.From == unknownVersion && m.prompt(upgradeSchema) != "" {
				t.Errorf("%s: asked the model about an unknown version", c.name)
			}
			if !strings.Contains(SummaryMarkdown(res, SummaryOptions{}), "**Major upgrade:** `jquery` "+u.From+" → 3.7.1") {
				t.Errorf("%s: no line in the walkthrough", c.name)
			}
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// The change removes the old version in one place, but another still loads it.
func TestUpgradeSideBySideIsNotChecked(t *testing.T) {
	repo := MapSearch{"js/grid.js": []byte(oldCalls), "old/b.html": []byte("<html>\n<script src=\"https://code.jquery.com/jquery-2.2.4.min.js\"></script>\n")}
	in := acrossInput(t, repo, nil, nil, patched(t, "a.html", "@@ -3 +3 @@\n-<script src=\"https://code.jquery.com/jquery-2.2.4.min.js\"></script>\n+<p>\n"), patched(t, "package.json", pkg3))
	m := &upgradeLLM{answer: `{"libraries":[]}`}
	u := runUpgrade(t, m, in).Upgrades[0]
	if u.Note != "not checked: version 2.2.4 is still loaded in old/b.html:2" || len(u.StillUsed) != 0 || m.prompt(upgradeSchema) != "" {
		t.Errorf("%+v", u)
	}
}

// Most new libraries are just new: nothing is said without a use.
func TestNewLibraryIsNoUpgrade(t *testing.T) {
	repo := MapSearch{"js/grid.js": []byte("$('a').addBack();\n"), "A.java": []byte("list.size();\n")}
	res, err := (&Engine{LLM: &upgradeLLM{answer: `{}`}, Limits: xfLimits(), Logger: quiet, FindingsOnly: true}).Run(context.Background(), acrossInput(t, repo, nil, nil, patched(t, "package.json", pkg3)))
	if err != nil || len(res.Upgrades) != 0 {
		t.Errorf("%v %+v", err, res.Upgrades)
	}
}

// vendoredLLM answers the review with answer.
type vendoredLLM struct {
	upgradeLLM
	answer string
}

func (v *vendoredLLM) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	resp, err := v.upgradeLLM.Complete(ctx, req)
	switch req.Schema {
	case reviewSchema:
		resp.JSON = []byte(v.answer)
	case upgradeSchema:
		resp.JSON = []byte(`{"libraries":[]}`)
	}
	return resp, err
}

// A finding can be on the version line of a vendored file, which stays
// unreviewed otherwise.
func TestUpgradeFindingOnVendoredFile(t *testing.T) {
	m := &vendoredLLM{answer: `{"files":[],"comments":[{"path":"public/js/jquery.min.js","start_line":1,"end_line":1,"severity":"major","category":"bug","kind":"issue","title":"jQuery 3 removes andSelf","body":"public/js/grid.js:1","confidence":0.9}]}`}
	min := changedFile(t, "public/js/jquery.min.js", diff.Added, "@@ -0,0 +1,2 @@\n+"+banner3+"\n+!function(SECRETBODY){}\n")
	in := acrossInput(t, MapSearch{"public/js/grid.js": []byte(oldCalls)}, nil, []string{"!**/bower_components/**"}, append(oldBower(t), min)...)
	res := runUpgrade(t, &upgradeLLM{answer: `{"libraries":[]}`}, in)
	if len(res.Reviewed) != 0 || len(res.Skipped) != 3 {
		t.Errorf("reviewed %v, skipped %v", res.Reviewed, res.Skipped)
	}
	res, err := (&Engine{LLM: m, Limits: xfLimits(), Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
	if err != nil || len(res.Findings) != 1 || res.Findings[0].Path != "public/js/jquery.min.js" {
		t.Fatalf("%v %+v", err, res)
	}
	if p := m.prompt(reviewSchema); strings.Contains(p, "SECRETBODY") || !strings.Contains(p, "only its line with the version is shown") {
		t.Errorf("prompt:\n%s", p)
	}
}

// A push that only deletes the old copy makes the upgrade: the manifest,
// which it doesn't touch, is reviewed again with the uses.
func TestUpgradeCompletedByALaterPush(t *testing.T) {
	in := acrossInput(t, MapSearch{"js/grid.js": []byte(oldCalls)}, nil, nil, append(oldBower(t), patched(t, "package.json", pkg3), patched(t, "c.go", "@@ -1 +1 @@\n-a\n+b\n"))...)
	in.PrevCovered = map[string]string{"package.json": "old", "c.go": "old"}
	in.OnlyPaths, in.IncrementalFrom = map[string]bool{bowerDir + ".bower.json": true}, "old"
	m := &upgradeLLM{answer: `{"libraries":[]}`}
	res := runUpgrade(t, m, in)
	if !strings.Contains(m.prompt(reviewSchema), `<still_used name="andSelf"`) || len(in.OnlyPaths) != 1 || strings.Contains(strings.Join(res.Reviewed, " "), "c.go") {
		t.Errorf("reviewed %v", res.Reviewed)
	}
	in.OnlyPaths = map[string]bool{"c.go": true}
	if res, err := (&Engine{LLM: m, Limits: xfLimits(), Logger: quiet, FindingsOnly: true}).Run(context.Background(), in); err != nil || len(res.Upgrades) != 0 {
		t.Errorf("checked again: %v %+v", err, res.Upgrades)
	}
}

// Issue #159: jQuery Migrate behind a flag that is off doesn't make the
// removed functions work. The model has to see the flag and its default.
func TestCompatLayerBehindAFlag(t *testing.T) {
	repo := MapSearch{
		"public/js/grid.js":                []byte(oldCalls),
		"public/js/jquery-migrate.min.js":  []byte("/*! jQuery Migrate v3.4.1 */"),
		"resources/views/layout.blade.php": []byte("<head>\n<script src=\"/js/jquery.min.js\"></script>\n@if (config('assets.jquery_migrate'))\n<script src=\"/js/jquery-migrate.min.js\"></script>\n@endif\n"),
		"config/assets.php":                []byte("<?php\nreturn [\n    'jquery_migrate' => env('JQUERY_MIGRATE', false),\n];\n"),
		"docs/jquery.md":                   []byte("jquery_migrate = true\n"),
		"resources/views/other.blade.php":  []byte("nothing\n"),
	}
	m := &upgradeLLM{answer: `{"libraries":[]}`}
	runUpgrade(t, m, acrossInput(t, repo, nil, nil, append(oldBower(t), patched(t, "package.json", pkg3))...))
	p := m.prompt(reviewSchema)
	for _, want := range []string{`<loaded at="resources/views/layout.blade.php:4">`, "    3 | @if (config('assets.jquery_migrate'))",
		`<set at="config/assets.php:3">'jquery_migrate' => env('JQUERY_MIGRATE', false),</set>`, "the severity stays major"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "docs/jquery.md") {
		t.Error("prompt has the docs")
	}
	m = &upgradeLLM{answer: `{"libraries":[]}`}
	runUpgrade(t, m, upgradeInput(t, MapSearch{"a.js": []byte(oldCalls)}))
	if strings.Contains(m.prompt(reviewSchema), "<compat_layer>\n") {
		t.Error("a layer nobody loads")
	}
}

// The same through git, with the old copy only at the base commit.
func TestUpgradeAcrossFilesInGit(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(p, s string) {
		t.Helper()
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("public/js/grid.js", oldCalls)
	write(bowerDir+"dist/jquery.min.js", banner2+"\n!function(){}")
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	git("rm", "-rq", "public/bower_components")
	write("package.json", "{\n  \"jquery\": \"3.7.1\"\n}\n")
	git("add", ".")
	git("commit", "-qm", "head")
	in := acrossInput(t, nil, nil, nil, changedFile(t, "package.json", diff.Added, "@@ -0,0 +1,3 @@\n+{\n+  \"jquery\": \"3.7.1\"\n+}\n"))
	in.Search, in.SearchBase = &GitSearch{Dir: dir, Rev: "HEAD"}, GitSearchAt(context.Background(), dir, base)
	u := runUpgrade(t, &upgradeLLM{answer: `{"libraries":[]}`}, in).Upgrades[0]
	if u.From != "2.1.4" || u.FromPath != bowerDir+"dist/jquery.min.js" || len(u.StillUsed) != 2 {
		t.Errorf("%+v", u)
	}
	if s := GitSearchAt(context.Background(), dir, strings.Repeat("1", 40)); s != nil {
		t.Error("a commit that isn't there")
	}
}
