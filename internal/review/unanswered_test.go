package review

import (
	"context"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// The verifier answers only for the first finding it is given, each time:
// the second is checked when asked again, the third never is.
func TestVerifierAnswersForSome(t *testing.T) {
	const patch = "@@ -1,2 +1,5 @@\n x\n+one();\n+two();\n+three();\n y"
	comment := func(line, title string) string {
		return `{"path":"a.php","start_line":` + line + `,"end_line":` + line + `,"severity":"major","category":"bug","title":"` + title + `","body":"b","confidence":0.9}`
	}
	for _, layout := range []string{"shared", "per_step"} {
		t.Run(layout, func(t *testing.T) {
			fake := &scripted{
				review: func(llm.Request) (string, error) {
					return `{"files":[],"comments":[` + comment("2", "alpha breaks") + "," + comment("3", "bravo is lost") + "," + comment("4", "charlie leaks") + `]}`, nil
				},
				verify: `{"verdicts":[{"id":1,"verdict":"confirmed","reason":"yes"},{"id":1,"verdict":"false_positive","reason":"no","confidence":1},{"id":9,"verdict":"confirmed","reason":"?"},{"id":2,"verdict":"","reason":""}],"missed":[]}`,
			}
			lim := limits()
			lim.PromptLayout = layout
			res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), Input{Files: []diff.File{mod(t, "a.php", patch)}, Repo: defaults()})
			if err != nil {
				t.Fatal(err)
			}
			v := res.Verification
			if v == nil || v.Confirmed != 2 || v.FalsePositives != 0 || v.Unanswered != 1 || len(res.Findings) != 3 {
				t.Fatalf("%+v, findings %+v", v, res.Findings)
			}
			for _, f := range res.Findings {
				if (f.Verdict == "") != (f.Title == "charlie leaks") {
					t.Errorf("%s: verdict %q", f.Title, f.Verdict)
				}
			}
			calls := 0
			for _, r := range fake.requests {
				if text := r.Messages[0].Content; r.Schema == verifySchema {
					if calls++; calls == 2 && (strings.Contains(text, "alpha breaks") || !strings.Contains(text, "1. [major/bug] a.php:3")) {
						t.Errorf("the second call asks only for the rest: %s", text)
					}
				}
			}
			if calls != 2 {
				t.Errorf("%d verification calls, want 2", calls)
			}
			for _, report := range []string{Text(res, false), SummaryMarkdown(res, SummaryOptions{})} {
				if !strings.Contains(report, "1 not checked (no answer)") {
					t.Errorf("the report doesn't say so:\n%s", report)
				}
			}
		})
	}
}
