package review

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func mod(t *testing.T, path, patch string) diff.File {
	t.Helper()
	h, err := diff.ParsePatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	return diff.File{Path: path, OldPath: path, Status: diff.Modified, Hunks: h}
}

func TestReplacedTerms(t *testing.T) {
	for name, tc := range map[string]struct {
		patch, want string
	}{
		"call":             {"@@ -1 +1 @@\n-  saveWithBlob(data, name);\n+  bridgeDownload(data, name);", "saveWithBlob"},
		"rewritten label":  {"@@ -1 +1 @@\n-  <th>Total amount due</th>\n+  <th>Total amount payable</th>", "Total amount due"},
		"quoted key":       {"@@ -1 +1 @@\n-  cfg['old_limit'] = n;\n+  cfg['new_limit'] = n;", "old_limit"},
		"only removed":     {"@@ -1,2 +1 @@\n-  saveWithBlob(data, name);\n x", ""},
		"unrelated lines":  {"@@ -1 +1 @@\n-  title = 'Quarterly report';\n+  return n > 3;", ""},
		"moved":            {"@@ -1 +1 @@\n-  saveWithBlob(data, name);\n+  if (ok) { saveWithBlob(data, name); }", ""},
		"framework call":   {"@@ -1 +1 @@\n-  rows.toArray(x);\n+  buildRows(x);", ""},
		"between strings":  {"@@ -1 +1 @@\n-  add('a', firstValue, 'b', one);\n+  add('a', firstValue, 'b', two);", ""},
		"large rewrite":    {"@@ -1,3 +1,2 @@\n-  loadBills(year);\n-  const total = sumOf(year, office);\n-  showTotal(total);\n+  const page = await fetchPage(office);\n+  draw(page);", ""},
		"wrapped":          {"@@ -1 +1,5 @@\n-  window.open(url);\n+  if (inApp()) {\n+    bridgeOpen(url);\n+  } else {\n+    window.open(url);\n+  }", "window.open"},
		"moved into a map": {"@@ -1 +1 @@\n-  <th>Total amount due</th>\n+  <th>{{labels.total.amount.due}}</th>\n@@ -9,0 +10 @@\n+  due: 'Total amount due',", "Total amount due"},
	} {
		f := mod(t, "a.js", tc.patch)
		var got []string
		for _, lo := range replacedTerms(&f) {
			got = append(got, lo.term)
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("%s: got %v, want %q", name, got, tc.want)
		}
	}
}

func TestHasWord(t *testing.T) {
	for line, want := range map[string]bool{"x.save(y)": true, "saver()": false, "autosave saves save": true, "": false} {
		if hasWord(line, "save") != want {
			t.Errorf("hasWord(%q) = %v", line, !want)
		}
	}
}

// bigJS is a file too large to be sent whole: the change is at line 5, an
// old-style download and the function the change calls are far below.
func bigJS() string {
	lines := make([]string, 1000)
	for i := range lines {
		lines[i] = fmt.Sprintf("// line %d", i+1)
	}
	lines[4] = "  if ($scope.canExport()) { bridgeDownload(data, name); }"
	lines[699] = "$scope.canExport = function () {"
	lines[700] = "  return false;"
	lines[701] = "};"
	lines[899] = "  saveWithBlob(rows, 'bills.xls');"
	return strings.Join(lines, "\n") + "\n"
}

func reviewPrompts(t *testing.T, in Input, batchTokens int) []string {
	t.Helper()
	fake := &scripted{review: func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }}
	lim := xfLimits()
	if batchTokens > 0 {
		lim.BatchTokens = batchTokens
	}
	if _, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range fake.requests {
		if r.Schema == reviewSchema {
			out = append(out, r.Messages[0].Content)
		}
	}
	return out
}

func TestLeftoversAndHiddenDefinitions(t *testing.T) {
	repo := MapSearch{
		"web/list.js":   []byte(bigJS()),
		"web/other.js":  []byte("function dl() {\n  saveWithBlob(a, b);\n}\n"),
		"tests/list.js": []byte("saveWithBlob();\n"),
	}
	in := Input{
		PR:      &vcs.PR{Title: "fix downloads", HeadSHA: "h"},
		Files:   []diff.File{mod(t, "web/list.js", "@@ -5 +5 @@\n-  saveWithBlob(data, name);\n+  if ($scope.canExport()) { bridgeDownload(data, name); }")},
		Repo:    defaults(),
		Content: func(_ context.Context, p string) ([]byte, error) { return repo[p], nil },
		Search:  repo, SearchSource: "test",
	}
	p := reviewPrompts(t, in, 0)[0]
	for _, want := range []string{
		`<still_used old="saveWithBlob" changed_at="web/list.js:5" places="2">`,
		"  900 |   saveWithBlob(rows, 'bills.xls');",
		`<code path="web/other.js"`,
		`<definition symbol="canExport" called_from="web/list.js">`,
		"  701 |   return false;",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p[strings.Index(p, "<related_code>")+1:])
		}
	}
	if strings.Contains(p, "tests/list.js") {
		t.Error("a test that still uses the old name is not a leftover")
	}

	// The same replacement in a second file isn't repeated.
	twice := in
	twice.Files = append(twice.Files[:1:1], mod(t, "web/more.js", "@@ -1 +1 @@\n-  saveWithBlob(data, name);\n+  bridgeDownload(data, name);"))
	if p := reviewPrompts(t, twice, 0)[0]; strings.Count(p, "<still_used old=") != 1 {
		t.Error("a leftover shown more than once")
	}

	// At the base commit the search is out of date for changed files, but
	// their new content isn't.
	in.SearchAtBase = true
	if p := reviewPrompts(t, in, 0)[0]; !strings.Contains(p, `places="2">`) {
		t.Error("leftovers with a search at the base commit")
	}

	// A name used everywhere tells nothing.
	many := MapSearch{"web/list.js": repo["web/list.js"], "web/many.js": []byte(strings.Repeat("saveWithBlob(x);\n", 30))}
	in.Search, in.SearchAtBase = many, false
	if p := reviewPrompts(t, in, 0)[0]; strings.Contains(p, "<still_used old=") {
		t.Error("a common name is not a leftover")
	}
}

// A function defined in a changed file of another batch is shown to the
// batch that calls it, and not to the one that already has it.
func TestDefinitionFromAnotherBatch(t *testing.T) {
	pad := strings.Repeat("// padding padding padding padding\n", 400)
	repo := MapSearch{
		"a/page.html": []byte("<div ng-if=\"isLate(bill)\">Late</div>\n" + pad),
		"z/ctrl.js":   []byte("$scope.isLate = function (bill) {\n  return bill.days > 30;\n};\nlet version = 2;\n" + pad),
	}
	in := Input{
		PR: &vcs.PR{Title: "late bills", HeadSHA: "h"},
		Files: []diff.File{
			mod(t, "a/page.html", "@@ -1 +1 @@\n-<div>\n+<div ng-if=\"isLate(bill)\">Late</div>"),
			mod(t, "z/ctrl.js", "@@ -4 +4 @@\n-let version = 1;\n+let version = 2;"),
		},
		Repo:    defaults(),
		Content: func(_ context.Context, p string) ([]byte, error) { return repo[p], nil },
		Search:  repo, SearchSource: "test",
	}
	ps := reviewPrompts(t, in, 8000)
	if len(ps) != 2 {
		t.Fatalf("want 2 batches, got %d", len(ps))
	}
	for _, p := range ps {
		calls := strings.Contains(p, `<file path="a/page.html"`)
		if got := strings.Contains(p, `<definition symbol="isLate"`); got != calls {
			t.Errorf("definition shown: %v, in the batch that calls it: %v", got, calls)
		}
	}
}

// The diff of a new file is its whole content: it is sent once.
func TestNewFileSentOnce(t *testing.T) {
	h, _ := diff.ParsePatch("@@ -0,0 +1,2 @@\n+const uniqueLine = 1;\n+export default uniqueLine;")
	in := Input{
		PR: &vcs.PR{HeadSHA: "h"}, Repo: defaults(),
		Files: []diff.File{{Path: "new.js", OldPath: "new.js", Status: diff.Added, Hunks: h}},
		Content: func(context.Context, string) ([]byte, error) {
			return []byte("const uniqueLine = 1;\nexport default uniqueLine;\n"), nil
		},
	}
	if p := reviewPrompts(t, in, 0)[0]; strings.Count(p, "const uniqueLine") != 1 || strings.Contains(p, "<full_content lines") {
		t.Errorf("new file sent twice:\n%s", p)
	}
}

// With a shared prefix, a batch's second pass starts after its first, so
// that it reads the prefix from the cache.
func TestSharedPassesRunInOrder(t *testing.T) {
	var order []string
	fake := &scripted{}
	fake.review = func(req llm.Request) (string, error) {
		pass := "first"
		if strings.Contains(req.Messages[0].Content, "Another reviewer looked") {
			pass = "second"
		}
		fake.mu.Lock()
		order = append(order, pass)
		fake.mu.Unlock()
		return `{"files":[],"comments":[]}`, nil
	}
	lim := limits()
	lim.PromptLayout, lim.Passes, lim.Concurrency, lim.BatchTokens = "shared", 2, 8, 60
	if _, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), Input{Files: twoFiles(t), Repo: defaults()}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "first,first,second,second" {
		t.Errorf("order: %s", got)
	}
}
