package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/diff"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func builtinCases(t *testing.T) []*Case {
	t.Helper()
	cases, err := Load(Builtin(), "builtin")
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

// The bundled benchmark loads, and its known issues sit on added lines
// (Load checks that), across several languages with clean diffs too.
func TestBuiltinBenchmark(t *testing.T) {
	cases := builtinCases(t)
	langs := map[string]bool{}
	clean := 0
	for _, c := range cases {
		langs[c.Language] = true
		if c.Clean() {
			clean++
		}
		for _, f := range c.Files {
			if f.Status == diff.Deleted {
				continue
			}
			if _, ok := c.Full[f.Path]; !ok {
				t.Errorf("%s: no files/%s for context", c.Name, f.Path)
			}
		}
	}
	if len(cases) < 10 || len(langs) < 4 || clean < 3 {
		t.Fatalf("benchmark too small: %d cases, %d languages, %d clean", len(cases), len(langs), clean)
	}
}

func writeCase(t *testing.T, dir, yaml, patch string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "case.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "diff.patch"), []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
}

const patch = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1,3 +1,5 @@
 package a
+var x = 1
+var y = 2
 func f() {}
 func g() {}
`

func TestLoadDirValidates(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, err string }{
		"ok":           {"title: t\nexpect:\n  - id: x\n    path: a.go\n    start_line: 2\n    categories: [Bug]\n", ""},
		"unknown key":  {"title: t\nexpected: []\n", "field expected not found"},
		"no title":     {"expect: []\n", "title is required"},
		"not added":    {"title: t\nexpect:\n  - id: x\n    path: a.go\n    start_line: 1\n", "not added by the diff"},
		"other file":   {"title: t\nexpect:\n  - id: x\n    path: b.go\n    start_line: 2\n", "not in diff.patch"},
		"bad category": {"title: t\nexpect:\n  - id: x\n    path: a.go\n    start_line: 2\n    categories: [typo]\n", "unknown category"},
		"dup id":       {"title: t\nexpect:\n  - id: x\n    path: a.go\n    start_line: 2\nacceptable:\n  - id: x\n    path: a.go\n    start_line: 3\n", "duplicate id"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeCase(t, filepath.Join(dir, "mine", "one"), tc.yaml, patch)
			cases, err := LoadDir(dir)
			if tc.err == "" {
				if err != nil || len(cases) != 1 || cases[0].Name != "mine/one" || cases[0].Expect[0].Categories[0] != "bug" {
					t.Fatalf("cases %+v, err %v", cases, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("err = %v, want %q", err, tc.err)
			}
		})
	}
}

// In a file the diff only removes lines from, an issue may sit on the lines
// shown; in a deleted file, on its old lines (issue #104).
func TestLoadDirDeletions(t *testing.T) {
	const deletions = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1,4 +1,3 @@
 package a
-var x = 1
 func f() {}
 func g() {}
diff --git a/b.go b/b.go
deleted file mode 100644
--- a/b.go
+++ /dev/null
@@ -1,2 +0,0 @@
-package b
-var y = 1
`
	for _, tc := range []struct {
		path string
		line int
		ok   bool
	}{{"a.go", 2, true}, {"a.go", 9, false}, {"b.go", 2, true}, {"b.go", 3, false}} {
		dir := t.TempDir()
		writeCase(t, dir, fmt.Sprintf("title: t\nexpect:\n  - id: x\n    path: %s\n    start_line: %d\n", tc.path, tc.line), deletions)
		if _, err := LoadDir(dir); (err == nil) != tc.ok {
			t.Errorf("%s:%d: err = %v, want ok=%v", tc.path, tc.line, err, tc.ok)
		}
	}
}

func fd(path string, start, end int, cat string) review.Finding {
	return review.Finding{Path: path, StartLine: start, EndLine: end, Category: cat, Severity: review.Major, Title: fmt.Sprintf("%s:%d", path, start)}
}

func TestScoreFindings(t *testing.T) {
	c := &Case{
		Expect: []Issue{
			{ID: "a", Path: "x.go", StartLine: 10, EndLine: 12, Categories: []string{"bug"}},
			{ID: "b", Path: "x.go", StartLine: 20, Categories: []string{"security", "bug"}},
			{ID: "c", Path: "y.go", StartLine: 5},
		},
		Acceptable: []Issue{{ID: "ok", Path: "x.go", StartLine: 40}},
	}
	s := ScoreFindings(c, []review.Finding{
		fd("x.go", 14, 15, "bug"),             // within slack of a, also b? no: b is at 20
		fd("x.go", 11, 11, "bug"),             // duplicate on a (or takes a, pushing the first to... nothing else)
		fd("x.go", 21, 21, "maintainability"), // on b's lines, wrong category
		fd("x.go", 40, 40, "style"),           // acceptable
		fd("z.go", 1, 1, "bug"),               // unrelated
	}, 3)
	if strings.Join(s.Found, ",") != "a" || strings.Join(s.Missed, ",") != "b,c" {
		t.Fatalf("found %v missed %v", s.Found, s.Missed)
	}
	if s.TruePositives != 1 || s.Duplicates != 1 || s.Acceptable != 1 || len(s.FalsePositives) != 2 || s.WrongCategory != 1 {
		t.Fatalf("score %+v", s)
	}

	// One finding that could match two issues must not starve the issue
	// only another finding can cover: a matching, not first-come.
	c2 := &Case{Expect: []Issue{
		{ID: "p", Path: "x.go", StartLine: 10},
		{ID: "q", Path: "x.go", StartLine: 14},
	}}
	s = ScoreFindings(c2, []review.Finding{fd("x.go", 11, 13, "bug"), fd("x.go", 9, 9, "bug")}, 1)
	if len(s.Found) != 2 || s.TruePositives != 2 || len(s.FalsePositives) != 0 {
		t.Fatalf("matching: %+v", s)
	}
}

// oracle answers review requests with each expected issue of the files in
// the prompt, plus one false positive on the clean Python case, and fails
// one request with non-JSON output.
type oracle struct {
	issues  map[string][]Issue
	noisy   string // path that gets a false positive
	failOn  string // path whose review returns broken JSON
	calls   atomic.Int64
	pathsRe *regexp.Regexp
}

func (o *oracle) Name() string           { return "fake:oracle" }
func (o *oracle) StructuredMode() string { return "forced_tool" }

func (o *oracle) Complete(_ context.Context, req llm.Request) (*llm.Response, error) {
	o.calls.Add(1)
	type comment struct {
		Path       string  `json:"path"`
		StartLine  int     `json:"start_line"`
		EndLine    int     `json:"end_line"`
		Severity   string  `json:"severity"`
		Category   string  `json:"category"`
		Title      string  `json:"title"`
		Body       string  `json:"body"`
		Confidence float64 `json:"confidence"`
	}
	var out struct {
		Files    []any     `json:"files"`
		Comments []comment `json:"comments"`
	}
	out.Files, out.Comments = []any{}, []comment{}
	for _, m := range o.pathsRe.FindAllStringSubmatch(req.Messages[0].Content, -1) {
		p := m[1]
		if p == o.failOn {
			return &llm.Response{Text: "sorry", JSON: json.RawMessage(`"not an object"`)}, nil
		}
		for _, is := range o.issues[p] {
			cat := "bug"
			if len(is.Categories) > 0 {
				cat = is.Categories[0]
			}
			out.Comments = append(out.Comments, comment{p, is.StartLine, is.end(), "major", cat, is.ID, is.Note, 0.9})
		}
		if p == o.noisy {
			out.Comments = append(out.Comments, comment{p, 13, 13, "minor", "maintainability", "speculative", "x", 0.8})
		}
	}
	raw, _ := json.Marshal(out)
	return &llm.Response{JSON: raw, Usage: llm.Usage{InputTokens: 100, OutputTokens: 10}}, nil
}

func TestRunScoresModels(t *testing.T) {
	cases := builtinCases(t)
	o := &oracle{issues: map[string][]Issue{}, noisy: "app/text.py", failOn: "src/tickets.ts", pathsRe: regexp.MustCompile(`<file path="([^"]+)"`)}
	expected := 0
	for _, c := range cases {
		for _, is := range c.Expect {
			o.issues[is.Path] = append(o.issues[is.Path], is)
			expected++
		}
	}
	rc, _ := config.ParseRepoConfig(nil, config.RepoConfig{})
	off := false
	limits := config.Review{Concurrency: 2, BatchTokens: 40000, MaxFiles: 100, FullFileMaxLines: 800, Verify: &off}
	rep, err := Run(context.Background(), []Model{{Name: "fake:oracle", Review: o}}, cases,
		Options{Limits: limits, Repo: rc, LineSlack: 3, Concurrency: 3, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	m := rep.Models[0]
	// Every expected issue but the one in the failed case is found. That one
	// was asked twice (issue #134).
	if m.Expected != expected || m.Found != expected-1 || m.FailedRuns != 1 || m.JSONFailures != 2 {
		t.Fatalf("model %+v", m)
	}
	if m.FalsePositives != 1 || m.CleanFalsePositives != 1 || m.CleanRuns != 7 {
		t.Fatalf("false positives: %+v", m)
	}
	if m.StructuredOutput != "forced_tool" || m.Calls != int(o.calls.Load()) || m.InputTokens == 0 {
		t.Fatalf("model %+v", m)
	}
	wantRecall := float64(expected-1) / float64(expected)
	if d := m.Recall - wantRecall; d > 0.001 || d < -0.001 || m.Precision != round3(float64(expected-1)/float64(expected)) {
		t.Fatalf("recall %v (want %v) precision %v", m.Recall, wantRecall, m.Precision)
	}

	// The reports render, and JSON round-trips into the markdown table.
	var text, js, md bytes.Buffer
	if err := WriteText(&text, rep); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fake:oracle", "typescript/inverted-null-check: failed", "false positive: app/text.py:13-13"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("text report lacks %q:\n%s", want, text.String())
		}
	}
	if err := WriteJSON(&js, rep); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "r.json")
	if err := os.WriteFile(p, js.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	back, err := ReadReport(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteMarkdown(&md, back, back); err != nil {
		t.Fatal(err)
	}
	if rows := strings.Count(md.String(), "| `fake:oracle` | forced_tool |"); rows != 2 {
		t.Fatalf("markdown:\n%s", md.String())
	}
}

func TestStructuredModeThroughWrappers(t *testing.T) {
	c := llm.WithRetry(&oracle{}, 1, quiet)
	if got := llm.StructuredMode(c); got != "forced_tool" {
		t.Fatalf("StructuredMode = %q", got)
	}
	if got := llm.StructuredMode(&counting{Client: c}); got != "forced_tool" {
		t.Fatalf("counting StructuredMode = %q", got)
	}
}

// capture records review prompts and finds nothing.
type capture struct {
	mu      sync.Mutex
	prompts []string
}

func (c *capture) Name() string { return "fake:capture" }
func (c *capture) Complete(_ context.Context, req llm.Request) (*llm.Response, error) {
	c.mu.Lock()
	c.prompts = append(c.prompts, req.Messages[0].Content)
	c.mu.Unlock()
	return &llm.Response{JSON: json.RawMessage(`{"files":[],"comments":[],"libraries":[]}`)}, nil
}

// The case files stand in for the repository: a case whose bug is in a
// caller outside the diff gets that caller as related code (issue #69).
func TestRunGivesCrossFileContext(t *testing.T) {
	var cases []*Case
	for _, c := range builtinCases(t) {
		if c.Name == "go/caller-nil-result" {
			cases = append(cases, c)
		}
	}
	if len(cases) != 1 {
		t.Fatal("case go/caller-nil-result not found")
	}
	rc, _ := config.ParseRepoConfig(nil, config.RepoConfig{})
	off := false
	limits := config.Review{Concurrency: 1, BatchTokens: 40000, MaxFiles: 100, FullFileMaxLines: 800, Verify: &off,
		CrossFile: config.CrossFile{MaxSymbols: 16, MaxCallSites: 3, MaxTokens: 6000}}
	c := &capture{}
	if _, err := Run(context.Background(), []Model{{Name: "fake:capture", Review: c}}, cases,
		Options{Limits: limits, Repo: rc, Concurrency: 1, Logger: quiet}); err != nil {
		t.Fatal(err)
	}
	if len(c.prompts) == 0 || !strings.Contains(c.prompts[0], `<code path="internal/api/profile.go"`) ||
		!strings.Contains(c.prompts[0], "u.Name, \"email\": u.Email") {
		t.Fatalf("prompt lacks the caller:\n%s", strings.Join(c.prompts, "\n---\n"))
	}
}

// Issue #159: the old jQuery is only in the deleted copy, the new one only in
// package.json. The reviewer is shown what breaks, and that jQuery Migrate is
// off by default.
func TestOldCopyCaseShowsTheUpgrade(t *testing.T) {
	cases := Filter(builtinCases(t), []string{"javascript/major-upgrade-old-copy-deleted"})
	if len(cases) != 1 {
		t.Fatalf("%d cases", len(cases))
	}
	rc, _ := config.ParseRepoConfig(nil, config.RepoConfig{})
	off := false
	limits := config.Review{Concurrency: 1, BatchTokens: 40000, MaxFiles: 100, FullFileMaxLines: 800, Verify: &off,
		CrossFile: config.CrossFile{MaxSymbols: 16, MaxCallSites: 3, MaxTokens: 6000}}
	m := &capture{}
	if _, err := Run(context.Background(), []Model{{Name: "fake:capture", Review: m}}, cases, Options{Limits: limits, Repo: rc, Logger: quiet}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(m.prompts, "\n")
	for _, want := range []string{`<upgrade_note library="jquery" from="2.1.4" to="3.7.1" line="7">`, "public/bower_components/jquery/.bower.json, which this pull request deletes",
		`<still_used name="andSelf"`, `<still_used name="swap"`, `<loaded at="views/report.ejs:7">`,
		`<set at="config/assets.js:6">jqueryMigrate: process.env.JQUERY_MIGRATE === '1',</set>`} {
		if !strings.Contains(got, want) {
			t.Errorf("prompts lack %q", want)
		}
	}
}

// Issue #139: the reviewer of the Laravel case is shown both calls that break,
// in a file the diff doesn't touch, without the model naming them.
func TestLaravelCaseShowsBothCalls(t *testing.T) {
	cases := Filter(builtinCases(t), []string{"php/major-upgrade-changed-call"})
	if len(cases) != 1 {
		t.Fatalf("%d cases", len(cases))
	}
	rc, _ := config.ParseRepoConfig(nil, config.RepoConfig{})
	off := false
	limits := config.Review{Concurrency: 1, BatchTokens: 40000, MaxFiles: 100, FullFileMaxLines: 800, Verify: &off,
		CrossFile: config.CrossFile{MaxSymbols: 16, MaxCallSites: 3, MaxTokens: 6000}}
	m := &capture{}
	if _, err := Run(context.Background(), []Model{{Name: "fake:capture", Review: m}}, cases, Options{Limits: limits, Repo: rc, Logger: quiet}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(m.prompts, "\n")
	for _, want := range []string{`<changed_call name="DB::select(DB::raw())" lines="1"`, `<use at="app/Http/Controllers/ReportController.php:13">`,
		`<changed_call name="orderByRaw(DB::raw())" lines="1"`, `<use at="app/Http/Controllers/ReportController.php:23">`} {
		if !strings.Contains(got, want) {
			t.Errorf("prompts lack %q", want)
		}
	}
}
