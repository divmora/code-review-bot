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

func TestEarlierCode(t *testing.T) {
	f := mod(t, "a.php", "@@ -1,3 +1,5 @@\n x\n-old($a);\n+old($b);\n y\n+added($one, $two);\n+more();")
	gone := mod(t, "old/config.php", "@@ -7 +6,0 @@\n-    'key' => env('APP_KEY', 'made-up-default'),")
	moved := mod(t, "config/keys.php", "@@ -0,0 +1,3 @@\n+return [\n+  'key' => env('ENC_KEY', 'made-up-default'),\n+];")
	moved.Status = diff.Added
	value := mod(t, "app/Crypt.php", "@@ -0,0 +1,2 @@\n+private const FALLBACK = \"made-up-default\";\n+private const MODE = \"cbc\";")
	files := map[string]*diff.File{f.Path: &f, gone.Path: &gone, moved.Path: &moved, value.Path: &value}
	for _, tc := range []struct {
		path string
		line int
		want string
	}{
		{"a.php", 2, "a.php:2"},
		{"a.php", 4, ""},
		{"config/keys.php", 2, "old/config.php:7"},
		{"config/keys.php", 3, ""},
		{"app/Crypt.php", 1, "old/config.php:7"},
		{"app/Crypt.php", 2, ""},
		{"none.php", 1, ""},
	} {
		var got []string
		for _, l := range earlierCode(files, Finding{Path: tc.path, EndLine: tc.line}) {
			got = append(got, fmt.Sprintf("%s:%d", l.path, l.OldNo))
		}
		if strings.Join(got, ",") != tc.want {
			t.Errorf("%s:%d: got %v, want %q", tc.path, tc.line, got, tc.want)
		}
	}
	if c := candidate(1, Finding{Path: "a.php", EndLine: 2, Title: "t"}, files); !strings.Contains(c, "<earlier_code>\n   a.php:2 - | old($a);\n") {
		t.Errorf("candidate: %s", c)
	}
	if c := candidate(1, Finding{Path: "app/Crypt.php", EndLine: 1}, files); !strings.Contains(c, "old/config.php:7 (has the same quoted value") {
		t.Errorf("candidate for a moved value: %s", c)
	}
	if c := candidate(1, Finding{Path: "a.php", EndLine: 4}, files); strings.Contains(c, "earlier_code") {
		t.Errorf("candidate without earlier code: %s", c)
	}
}

// An old problem is posted and stays open, but the scores don't follow it.
func TestPreexistingFindingKeepsScores(t *testing.T) {
	const comment = `{"path":"a.php","start_line":2,"end_line":2,"severity":"critical","category":"security","title":"raw SQL from the request","body":"x","confidence":0.9}`
	run := func(patch, verdict string) *Result {
		t.Helper()
		fake := &scripted{
			review:  func(llm.Request) (string, error) { return `{"files":[],"comments":[` + comment + `]}`, nil },
			verify:  `{"verdicts":[{"id":1,"verdict":"confirmed","reason":"r","confidence":0.9` + verdict + `}],"missed":[]}`,
			summary: `{"summary":"s","cohorts":[],"effort":1,"title":"t","title_ok":true,"description_check":"","highlights":[],"scores":{"quality":90,"security":90,"maintainability":90}}`,
		}
		res, err := (&Engine{LLM: fake, Limits: limits(), Logger: quiet}).Run(context.Background(),
			Input{PR: &vcs.PR{HeadSHA: "h"}, Files: []diff.File{mod(t, "a.php", patch)}, Repo: defaults()})
		if err != nil || len(res.Findings) != 1 || res.Scores == nil {
			t.Fatalf("%+v, %v", res, err)
		}
		return res
	}
	const edited = "@@ -1,2 +1,2 @@\n x\n-raw($a);\n+raw($b);"

	res := run(edited, `,"preexisting":true`)
	if f := res.Findings[0]; !f.Preexisting || f.Severity != Critical || res.Scores.Security != 90 {
		t.Errorf("old problem: %+v, scores %+v", f, res.Scores)
	}
	if body := CommentBody(res.Findings[0], vcs.GitLab); !strings.Contains(body, "there before this change") {
		t.Errorf("comment doesn't say so: %s", body)
	}
	if len(res.open) != 1 || !res.open[0].Preexisting {
		t.Errorf("the next review must still know it: %+v", res.open)
	}

	for name, r := range map[string]*Result{
		"new problem":               run(edited, ""),
		"not a boolean":             run(edited, `,"preexisting":"maybe"`),
		"only added lines can't be": run("@@ -1 +1,2 @@\n x\n+raw($b);", `,"preexisting":true`),
	} {
		if r.Findings[0].Preexisting || r.Scores.Security > 40 {
			t.Errorf("%s: %+v, scores %+v", name, r.Findings[0], r.Scores)
		}
	}
}

func TestCarriedPreexistingFinding(t *testing.T) {
	res := &Result{}
	(&Engine{}).reconcile(res, Input{PrevFindings: []PrevFinding{{Path: "a.php", End: 2, Severity: Critical, Category: "security", Title: "raw SQL", Preexisting: true}}})
	if len(res.Carried) != 1 || !res.Carried[0].Preexisting || OpenFindings(res.Carried)["security"] != 0 || len(res.openState(nil)) != 1 {
		t.Errorf("carried: %+v", res.Carried)
	}
}
