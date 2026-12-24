package review

import (
	"context"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// The verifier is told whether anything loads a file a finding blames that
// the change doesn't touch.
func TestFileUseForTheVerifier(t *testing.T) {
	search := MapSearch{
		"public/js/old-bundle.js": []byte("post('/save');\n// old-bundle.js\n"),
		"public/js/app-shell.js":  []byte("post('/save');\n"),
		"views/page.php":          []byte("<script src=\"js/app-shell.js\"></script>\n"),
		"a.php":                   []byte("x\none();\ny\n"),
	}
	comment := `{"path":"a.php","start_line":2,"end_line":2,"severity":"major","category":"bug","title":"Bundles still call the endpoint","body":"` +
		"`public/js/old-bundle.js` line 1 and public/js/app-shell.js:1 post to it, and `public/js/gone.js` and `a.php` too." + `","confidence":0.9}`
	for _, layout := range []string{"shared", "per_step"} {
		t.Run(layout, func(t *testing.T) {
			fake := &scripted{review: func(llm.Request) (string, error) { return `{"files":[],"comments":[` + comment + `]}`, nil }}
			lim := limits()
			lim.PromptLayout = layout
			in := Input{Files: []diff.File{mod(t, "a.php", "@@ -1,2 +1,3 @@\n x\n+one();\n y")}, Repo: defaults(), Search: search}
			if _, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in); err != nil {
				t.Fatal(err)
			}
			prompt := ""
			for _, r := range fake.requests {
				if r.Schema == verifySchema {
					prompt = r.Messages[len(r.Messages)-1].Content
				}
			}
			_, block, _ := strings.Cut(prompt, "<file_use>")
			block, _, _ = strings.Cut(block, "</file_use>")
			for _, want := range []string{
				"- public/js/old-bundle.js: named nowhere else (searched for old-bundle.js, old-bundle)",
				"- public/js/app-shell.js: named in 1 other line:\n  views/page.php:1: <script src=\"js/app-shell.js\"></script>",
			} {
				if !strings.Contains(block, want) {
					t.Errorf("no %q in:\n%s", want, prompt)
				}
			}
			if strings.Contains(block, "gone.js") || strings.Contains(block, "- a.php") {
				t.Errorf("only unchanged files that exist: %s", block)
			}
		})
	}
	if got := fileUseBlock(context.Background(), Input{Search: search}, []Finding{{Path: "a.php", Title: "Missing check", Body: "`one()` has no check."}}); got != "" {
		t.Errorf("no file named: %s", got)
	}
	if got := fileUse(context.Background(), Input{Search: search}, "database/migrations/2026_01_01_add_role.php"); !strings.Contains(got, "count it as used") {
		t.Errorf("a file loaded by folder: %s", got)
	}
	for _, p := range []string{"internal/billing/refund_handler.go", "app/models/user_profile.rb", "src/main/java/app/RefundListener.java", "infra/main_network.tf"} {
		if got := fileUse(context.Background(), Input{Search: search}, p); !strings.Contains(got, "count it as used") {
			t.Errorf("%s is loaded without its name: %s", p, got)
		}
	}
	if got := fileUse(context.Background(), Input{Search: search}, "src/db.js"); got != "" {
		t.Errorf("a name too short to look up proves nothing: %s", got)
	}
}
