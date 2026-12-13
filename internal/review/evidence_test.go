package review

import (
	"context"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// The issue #79 case: a frontend call, its controller method and its route
// in a large routes file, reviewed in different batches.
func crossFiles(t *testing.T) []diff.File {
	t.Helper()
	mk := func(path, patch string) diff.File {
		h, err := diff.ParsePatch(patch)
		if err != nil {
			t.Fatal(err)
		}
		return diff.File{Path: path, OldPath: path, Status: diff.Modified, Hunks: h}
	}
	var routes strings.Builder
	routes.WriteString("@@ -9000,2 +9000,3 @@\n Route::get('x/list', [XController::class, 'list']);\n")
	routes.WriteString("+Route::post('x/email_secret', [XController::class, 'emailSecret']);\n")
	routes.WriteString(" Route::get('x/show', [XController::class, 'show']);\n")
	return []diff.File{
		mk("resources/js/settings.js", "@@ -10,2 +10,5 @@\n function save() {\n+  return axios.post('/x/email_secret', {\n+    id: this.id,\n+  });\n }\n"),
		mk("app/Http/Controllers/XController.php", "@@ -20,2 +20,5 @@\n class XController {\n+    public function emailSecret(Request $request)\n+    {\n+    }\n }\n"),
		mk("routes/web.php", routes.String()),
		mk("docs/unrelated.md", "@@ -1,1 +1,2 @@\n # Docs\n+Something else entirely.\n"),
	}
}

const missingRoute = `{"path":"resources/js/settings.js","start_line":11,"end_line":11,"severity":"major","category":"bug",` +
	`"title":"POST /x/email_secret is not registered","body":"None of the changes registers ` + "`POST /x/email_secret`" + `; the button will 404.","confidence":0.9}`

func TestFindingTermsAndClaims(t *testing.T) {
	f := Finding{Path: "resources/js/settings.js", Title: "POST /x/email_secret is not registered",
		Body: "None of the changes registers `POST /x/email_secret`; call `XController::emailSecret()` instead of `save`."}
	got := strings.Join(findingTerms(f), ",")
	for _, want := range []string{"/x/email_secret", "x/email_secret", "email_secret", "XController::emailSecret", "emailSecret"} {
		if !strings.Contains(","+got+",", ","+want+",") {
			t.Errorf("terms %q lack %q", got, want)
		}
	}
	if strings.Contains(","+got+",", ",save,") || strings.Contains(","+got+",", ",POST,") {
		t.Errorf("common words should not be terms: %q", got)
	}
	for text, want := range map[string]bool{
		"route not registered": true, "function is not defined": true, "no migration adds the column": true,
		"the button will 404": true, "config key never set": true, "class does not exist": true,
		"Missing null check": true, "nil dereference on error path": false, "race on shared map": false,
	} {
		if got := claimsMissing(Finding{Title: text}); got != want {
			t.Errorf("claimsMissing(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestPREvidence(t *testing.T) {
	files := crossFiles(t)
	var ptrs []*diff.File
	for i := range files {
		ptrs = append(ptrs, &files[i])
	}
	f := Finding{Path: "resources/js/settings.js", Title: "route not registered", Body: "`POST /x/email_secret` is never added"}
	hits := prEvidence(f, ptrs)
	if len(hits) == 0 || hits[0].path != "routes/web.php" || hits[0].line != 9001 {
		t.Fatalf("hits = %+v", hits)
	}
	if !strings.Contains(hits[0].text, "9001 + | Route::post('x/email_secret'") {
		t.Errorf("window:\n%s", hits[0].text)
	}
	// Nothing the finding names is in another file: no evidence.
	if h := prEvidence(Finding{Path: "routes/web.php", Title: "`fooBarBaz` is not defined"}, ptrs); len(h) != 0 {
		t.Errorf("unexpected hits %+v", h)
	}
}

func TestLinkGroupsKeepRelatedFilesInOneBatch(t *testing.T) {
	files := crossFiles(t)
	var ptrs []*diff.File
	for i := range files {
		ptrs = append(ptrs, &files[i])
	}
	g := linkGroups(ptrs)
	if g["resources/js/settings.js"] != g["routes/web.php"] || g["routes/web.php"] != g["app/Http/Controllers/XController.php"] {
		t.Errorf("frontend, controller and route should be linked: %v", g)
	}
	if g["docs/unrelated.md"] == g["routes/web.php"] {
		t.Errorf("unrelated file linked: %v", g)
	}
	// Budget for two units per batch: by path alone the frontend and the
	// routes file would land in different batches.
	var units []unit
	for _, f := range ptrs {
		units = append(units, unit{file: f, tokens: 10})
	}
	units = append(units, unit{file: &diff.File{Path: "a/first.go"}, tokens: 10})
	batches := pack(units, 30, g)
	where := map[string]int{}
	for i, b := range batches {
		for _, u := range b {
			where[u.file.Path] = i
		}
	}
	if where["resources/js/settings.js"] != where["routes/web.php"] || where["routes/web.php"] != where["app/Http/Controllers/XController.php"] {
		t.Errorf("related files split across batches: %v", where)
	}
	// Without links, packing is by path as before.
	plain := pack(units, 30, nil)
	if len(plain) != 2 || plain[0][0].file.Path != "a/first.go" {
		t.Errorf("plain packing changed: %v", unitPaths(plain[0]))
	}
}

func TestVerifierSeesPREvidenceAndManifest(t *testing.T) {
	fake := &scripted{
		review: func(req llm.Request) (string, error) {
			if strings.Contains(req.Messages[0].Content, `path="resources/js/settings.js"`) {
				return `{"files":[{"path":"resources/js/settings.js","summary":"Adds a save call."}],"comments":[` + missingRoute + `]}`, nil
			}
			return `{"files":[{"path":"routes/web.php","summary":"Adds a POST mapping for x/email_secret."}],"comments":[]}`, nil
		},
		verify: `{"verdicts":[{"id":1,"verdict":"false_positive","reason":"routes/web.php:9001 registers it","confidence":0.95}],"missed":[]}`,
	}
	lim := limits()
	lim.BatchTokens = 200 // one file per batch
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), Input{Files: crossFiles(t), Repo: defaults()})
	if err != nil {
		t.Fatal(err)
	}
	var verifyPrompt string
	batches := 0
	for _, r := range fake.requests {
		switch r.Schema {
		case verifySchema:
			verifyPrompt = r.Messages[0].Content
		case reviewSchema:
			batches++
			if !strings.Contains(r.Messages[0].Content, "<changed_files total=\"4\">") || !strings.Contains(r.Messages[0].Content, "- routes/web.php (modified, +1/-0)") {
				t.Errorf("review batch lacks the changed-files list:\n%s", r.Messages[0].Content)
			}
		}
	}
	if batches < 2 {
		t.Fatalf("test needs several batches, got %d", batches)
	}
	for _, want := range []string{"<pr_evidence>", `<for_finding id="1">`, `path="routes/web.php" line="9001"`, "Route::post('x/email_secret'",
		"- routes/web.php (modified, +1/-0): Adds a POST mapping for x/email_secret."} {
		if !strings.Contains(verifyPrompt, want) {
			t.Errorf("verification prompt lacks %q:\n%s", want, verifyPrompt)
		}
	}
	if len(res.Findings) != 0 || res.Verification.FalsePositives != 1 {
		t.Errorf("findings = %+v, verification = %+v", res.Findings, res.Verification)
	}
}

func TestMissingClaimBecomesQuestionWithoutVerification(t *testing.T) {
	fake := &scripted{review: func(req llm.Request) (string, error) {
		if strings.Contains(req.Messages[0].Content, `path="resources/js/settings.js"`) {
			return `{"files":[],"comments":[` + missingRoute + `,
				{"path":"resources/js/settings.js","start_line":12,"end_line":12,"severity":"major","category":"bug","title":"id is undefined here","body":"` + "`this.id`" + ` is never set.","confidence":0.9}]}`, nil
		}
		return `{"files":[],"comments":[]}`, nil
	}}
	off := false
	lim := limits()
	lim.Verify = &off
	lim.BatchTokens = 200
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), Input{Files: crossFiles(t), Repo: defaults()})
	if err != nil {
		t.Fatal(err)
	}
	if res.CrossChecked != 1 || len(res.Findings) != 2 {
		t.Fatalf("cross_checked = %d, findings = %+v", res.CrossChecked, res.Findings)
	}
	for _, f := range res.Findings {
		switch f.Title {
		case "POST /x/email_secret is not registered":
			if f.Kind != KindQuestion || f.Severity != Minor || !strings.Contains(f.Body, "`routes/web.php:9001`") {
				t.Errorf("missing-route finding should be a question pointing at the route: %+v", f)
			}
		default:
			// Nothing in another file adds this.id: still asserted.
			if f.Kind == KindQuestion || f.Severity != Major {
				t.Errorf("unrelated finding changed: %+v", f)
			}
		}
	}
}
