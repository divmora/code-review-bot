package review

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

const (
	timerPath  = "app/Http/Middleware/RequestTimer.php"
	timerQuery = `{"path":"bootstrap/app.php","start_line":2,"end_line":2,"severity":"minor","category":"bug","kind":"question",` +
		`"title":"Is the RequestTimer file committed?","body":"It is not among the files this PR changes.","confidence":0.8}`
)

// earlierInput is the issue #163 case: the push changes only the file that
// registers a class; the class itself was reviewed before.
func earlierInput(t *testing.T) Input {
	t.Helper()
	return Input{
		Files: []diff.File{
			fileOf(t, timerPath, diff.Added, "@@ -0,0 +1,3 @@\n+<?php\n+class RequestTimer\n+{}"),
			fileOf(t, "bootstrap/app.php", diff.Modified, "@@ -1,2 +1,3 @@\n <?php\n+$app->middleware(RequestTimer::class);\n $app->run();"),
		},
		Repo:              defaults(),
		OnlyPaths:         map[string]bool{"bootstrap/app.php": true},
		IncrementalFrom:   "h0",
		PrevCovered:       map[string]string{timerPath: "h0", "bootstrap/app.php": "h0"},
		PrevFileSummaries: map[string]string{timerPath: "Adds the RequestTimer middleware."},
	}
}

func TestEarlierReviewedFilesStayInTheChange(t *testing.T) {
	for _, layout := range []string{"per_step", "shared"} {
		t.Run(layout, func(t *testing.T) {
			fake := &scripted{
				review: func(llm.Request) (string, error) { return `{"files":[],"comments":[` + timerQuery + `]}`, nil },
				verify: `{"verdicts":[{"id":1,"verdict":"false_positive","reason":"added in this PR","confidence":0.95}],"missed":[]}`,
			}
			lim := limits()
			lim.PromptLayout = layout
			res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), earlierInput(t))
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Reviewed) != 1 || len(res.Unchanged) != 1 || len(res.Findings) != 0 {
				t.Errorf("reviewed %v, unchanged %v, findings %+v", res.Reviewed, res.Unchanged, res.Findings)
			}
			listed := []string{`<changed_files total="2">`, "1 file of them, marked",
				"- " + timerPath + " (added, +3/-0, reviewed earlier, unchanged): Adds the RequestTimer middleware.\n"}
			seen := 0
			for _, r := range fake.requests {
				prompt, want := r.Prefix+r.Messages[0].Content, listed
				if strings.Contains(prompt, "<candidate_findings>") {
					want = append([]string{"<pr_evidence>", `path="` + timerPath + `" line="2" names="RequestTimer"`}, listed...)
					prompt = r.Messages[0].Content // the shared prefix has the list too
				}
				seen++
				for _, w := range want {
					if !strings.Contains(prompt, w) {
						t.Errorf("call %d lacks %q:\n%s", seen, w, prompt)
					}
				}
			}
			if seen != 2 {
				t.Errorf("%d calls, want a review and a verification", seen)
			}
		})
	}
}

// Without verification an asserted finding becomes a question that names the
// file an earlier review read.
func TestEarlierReviewedFilesAreCrossChecked(t *testing.T) {
	fake := &scripted{review: func(llm.Request) (string, error) {
		return `{"files":[],"comments":[{"path":"bootstrap/app.php","start_line":2,"end_line":2,"severity":"major","category":"bug",` +
			`"title":"RequestTimer has no class file","body":"It is not among the files this PR changes.","confidence":0.9}]}`, nil
	}}
	off := false
	lim := limits()
	lim.Verify = &off
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet, FindingsOnly: true}).Run(context.Background(), earlierInput(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 1 || res.Findings[0].Kind != KindQuestion || !strings.Contains(res.Findings[0].Body, "`"+timerPath+":2`") {
		t.Errorf("findings %+v", res.Findings)
	}
}

func TestManifestDropsEarlierSummariesFirst(t *testing.T) {
	r := &Result{FileSummaries: map[string]string{"now.go": "Now."}}
	for i := range 20 {
		p := fmt.Sprintf("old%02d.go", i)
		r.earlier = append(r.earlier, &diff.File{Path: p, Status: diff.Modified})
		r.FileSummaries[p] = strings.Repeat("long ", 60)
	}
	got := r.manifest([]*diff.File{{Path: "now.go", Status: diff.Modified}}, "note", 3000)
	if strings.Contains(got, "long") || !strings.Contains(got, "now.go (modified, +0/-0): Now.\n") || !strings.Contains(got, "old19.go") || strings.Contains(got, "more\n") {
		t.Errorf("manifest:\n%s", got)
	}
	// A file under review again isn't marked.
	if got := r.manifest(r.earlier, "note", 3000); strings.Contains(got, reviewedEarlier) || !strings.Contains(got, `total="20"`) {
		t.Errorf("manifest:\n%s", got)
	}
}
