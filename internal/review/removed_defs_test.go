package review

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// A definition removed from a file that also gains lines is looked up, and
// reviewer and verifier are told what still uses it (issue #126).
func TestRemovedDefinitions(t *testing.T) {
	const (
		svcPatch  = "@@ -1,5 +1,3 @@\n class Bills {\n-  function sendBill() {\n-  }\n+  // sent elsewhere now\n }\n"
		svcNew    = "class Bills {\n  // sent elsewhere now\n}\n"
		jobPatch  = "@@ -1,3 +1,3 @@\n function run() {\n-  bills.sendBill();\n+  queue.push();\n }\n"
		jobNew    = "function run() {\n  queue.push();\n}\n"
		unused    = "`sendBill`, removed from svc.js: no remaining use found\n"
		unusedRev = "- `sendBill`: no remaining use found\n"
	)
	old := map[string][]byte{"svc.js": []byte("class Bills {\n  function sendBill() {\n  }\n}\n"), "job.js": []byte("function run() {\n  bills.sendBill();\n}\n")}
	comment := `{"path":"job.js","start_line":2,"end_line":2,"severity":"major","category":"bug","title":"Undefined method","body":"` +
		"`sendBill()` is gone, so its callers fail." + `","confidence":0.9}`
	drop := `{"verdicts":[{"id":1,"verdict":"false_positive","reason":"every caller was removed too","confidence":0.9}],"missed":[]}`
	for _, c := range []struct {
		name    string
		svc     string            // patch of svc.js, if not svcPatch
		content map[string]string // new contents, over the defaults
		search  CodeSearch
		base    bool // search at the base commit
		max     int
		want    string // the line for reviewer and verifier; "" for none
	}{
		{name: "removed with every caller", want: "no remaining use found\n"},
		{name: "a caller is left", content: map[string]string{"cron.js": "function tick() {\n  bills.sendBill();\n}\n"}, want: "1 remaining line(s) name it: cron.js:2\n"},
		{name: "a caller is left in generated code", content: map[string]string{"gen.pb.go": "\tsendBill()\n"}, want: "unclear: 1 line(s) not shown (generated, excluded or too long) name it: gen.pb.go:1\n"},
		{name: "method without a modifier", svc: "@@ -1,5 +1,3 @@\n class Bills {\n-  sendBill(id: number): void {\n-  }\n+  // sent elsewhere now\n }\n", want: "no remaining use found\n"},
		{name: "signature edited", svc: "@@ -1,4 +1,4 @@\n class Bills {\n-  function sendBill() {\n+  function sendBill(id) {\n   }\n }\n", content: map[string]string{"svc.js": "class Bills {\n  function sendBill(id) {\n  }\n}\n"}},
		{name: "moved to another changed file", content: map[string]string{"job.js": "function run() {\n  queue.push();\n}\nfunction sendBill() {\n}\n"}},
		{name: "searched at the base commit", base: true, want: "no remaining use found\n"},
		{name: "base commit, a changed file still calls it", base: true, content: map[string]string{"job.js": "function run() {\n  queue.push();\n  bills.sendBill();\n}\n"}, want: "1 remaining line(s) name it: job.js:3\n"},
		{name: "base commit, a changed file can't be read", base: true, content: map[string]string{"other.js": ""}, want: "unclear: no use found, but 1 changed file(s) could not be searched\n"},
		{name: "search fails", search: failingSearch{}, want: "lookup failed\n"},
		{name: "over max_symbols", max: 1, want: "not looked up\n"},
	} {
		for _, layout := range []string{"shared", "per_step"} {
			t.Run(c.name+"/"+layout, func(t *testing.T) {
				now := map[string]string{"svc.js": svcNew, "job.js": jobNew}
				for p, s := range c.content {
					now[p] = s
				}
				patch := svcPatch
				if c.svc != "" {
					patch = c.svc
				}
				in := deletionInput(t, mod(t, "svc.js", patch), mod(t, "job.js", jobPatch))
				if _, ok := c.content["other.js"]; ok {
					in.Files = append(in.Files, diff.File{Path: "other.js", OldPath: "other.js", Status: diff.Modified})
				}
				in.Content = func(_ context.Context, p string) ([]byte, error) {
					if s, ok := now[p]; ok && s != "" {
						return []byte(s), nil
					}
					return nil, errors.New("no such file")
				}
				repo := MapSearch{}
				for p, s := range now {
					repo[p] = []byte(s)
				}
				in.Search, in.SearchAtBase = repo, c.base
				if c.base {
					in.Search = MapSearch(old)
				}
				if c.search != nil {
					in.Search = c.search
				}
				lim := xfLimits()
				lim.PromptLayout = layout
				if c.max > 0 {
					lim.CrossFile.MaxSymbols = c.max
				}
				review, verify := removedDefPrompts(t, lim, in, comment, drop)
				if c.want == "" {
					if strings.Contains(review+verify, "removed_names>") || strings.Contains(verify, "<removed_definitions>") {
						t.Errorf("not removed, but noted as removed:\n%s", verify)
					}
					return
				}
				if !strings.Contains(review, "- `sendBill`: "+c.want) {
					t.Errorf("the reviewer isn't told %q:\n%s", c.want, review)
				}
				if !strings.Contains(verify, "- `sendBill`, removed from svc.js: "+c.want) {
					t.Errorf("the verifier isn't told %q:\n%s", c.want, verify)
				}
				if none := strings.Contains(verify, unused) || strings.Contains(review, unusedRev); none != (c.want == "no remaining use found\n") {
					t.Error("says no use is left")
				}
			})
		}
	}
}

func removedDefPrompts(t *testing.T, lim config.Review, in Input, comment, verdict string) (review, verify string) {
	t.Helper()
	fake := &scripted{verify: verdict, review: func(llm.Request) (string, error) { return `{"files":[],"comments":[` + comment + `]}`, nil }}
	in.PR = &vcs.PR{Title: "Send bills from the queue", HeadSHA: "h"}
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 {
		t.Errorf("the verifier's verdict wasn't used: %+v", res.Findings)
	}
	for _, r := range fake.requests {
		text := r.Prefix
		for _, m := range r.Messages {
			text += m.Content
		}
		if r.Schema == verifySchema {
			verify += text
		} else {
			review += text
		}
	}
	return review, verify
}

func TestParseDefIn(t *testing.T) {
	for line, want := range map[string]string{
		"  save(row: Row): void {":                     "save",
		"  save(row) { return post(row); }":            "save",
		"  async load(id = next()): Promise<Bill[]> {": "load",
		"  find<T>(cb: (x: T) => void) {":              "find",
		"  *walk() {":                                  "walk",
		"  if (ready(x)) {":                            "",
		"  items.each(x) {":                            "",
		"  subscribe(function (x) {":                   "",
		"  subscribe((x) => {":                         "",
		"  subscribe((x): void => {":                   "",
		"  save(row);":                                 "",
		"  constructor(private http: HttpClient) {":    "",
	} {
		if d, ok := parseDefIn("a.ts", line); ok != (want != "") || ok && (d.name != want || !d.method) {
			t.Errorf("%q: %+v, %v; want %q", line, d, ok, want)
		}
	}
	if _, ok := parseDefIn("a.kt", "    withLock(x) {"); ok {
		t.Error("a call with a trailing block is no definition")
	}
}

// Without a verdict, a finding on a removed definition that is still used
// isn't turned into a question because another file has a similar line.
func TestRemovedDefinitionStillUsedIsNoQuestion(t *testing.T) {
	other := mod(t, "job.js", "@@ -1,1 +1,2 @@\n x\n+  // sendBill() is gone\n")
	for what, asked := range map[string]bool{noUse: true, "1 remaining line(s) name it: cron.js:2": false, "lookup failed": false} {
		fs := []Finding{{Path: "svc.js", Severity: Major, Title: "`sendBill` is not defined", Body: "`sendBill()` is undefined: it is missing for its callers."}}
		crossCheckMissing(&Result{}, fs, []*diff.File{&other}, &crossFile{gone: []goneName{{"sendBill", "svc.js", what}}})
		if (fs[0].Kind == KindQuestion) != asked {
			t.Errorf("%s: %+v", what, fs[0])
		}
	}
}
