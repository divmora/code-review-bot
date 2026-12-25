package review

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func edited(t *testing.T, path, before, after string) diff.File {
	t.Helper()
	return fileOf(t, path, diff.Modified, "@@ -1,3 +1,3 @@\n context of "+path+"\n-"+before+"\n+"+after+"\n end")
}

func skippedFor(res *Result, reason string) []string {
	var out []string
	for _, s := range res.Skipped {
		if s.Reason == reason {
			out = append(out, s.Path)
		}
	}
	return out
}

func TestRiskOf(t *testing.T) {
	plain := func(p string) diff.File { return edited(t, p, "a", "b") }
	for _, c := range []struct {
		f    diff.File
		want int
	}{
		{plain("web/package.json"), riskManifest},
		{plain("requirements-dev.txt"), riskManifest},
		{plain("src/App.csproj"), riskManifest},
		{plain("app/Http/Middleware/Verify.php"), riskAuth},
		{plain("app/UserPolicies.php"), riskAuth},
		{plain("app/Models/Author.php"), riskCode}, // not auth
		{plain("src/InvoiceController.php"), riskPayment},
		{plain("src/HomeController.php"), riskController},
		{plain("src/APIClient.go"), riskController},
		{edited(t, "src/report.php", "x", `DB::select("...")`), riskSQL},
		{plain("database/migrations/2026_add.php"), riskMigration},
		{plain("db/schema.sql"), riskMigration},
		{plain("deploy/values.yaml"), riskConfig},
		{plain("tests/AuthTest.php"), riskTest},
		{plain("docs/auth.md"), riskText},
	} {
		if got := riskOf(&c.f); got != c.want {
			t.Errorf("%s: risk %d, want %d", c.f.Path, got, c.want)
		}
	}
}

func TestLineEdits(t *testing.T) {
	a := lineEdits(`<a data-toggle="tab" data-target="#one" id="x">`, `<a data-bs-toggle="tab" data-bs-target="#one" id="x">`)
	b := lineEdits(`<div class="row" data-toggle="modal" data-target="#two">`, `<div class="row" data-bs-toggle="modal" data-bs-target="#two">`)
	if len(a) != 2 || !slices.Equal(a, b) {
		t.Errorf("the same edits on different lines: %q, %q", a, b)
	}
	if e := lineEdits("  x = 1", "x = 1"); e != nil {
		t.Errorf("white space only: %q", e)
	}
	if e := lineEdits("a b c", "a c d"); !slices.Equal(e, []string{"b\x01", "\x01d"}) {
		t.Errorf("edits = %q", e)
	}
}

// Issue #137: above max_files the riskiest files are reviewed, the rest are
// listed and keep the bot from approving, and secrets are found in all.
func TestOverLimitReviewsRiskiest(t *testing.T) {
	files := []diff.File{
		edited(t, "src/a.go", "one", "two"),
		edited(t, "docs/readme.md", "three", "four"),
		edited(t, "src/z.go", "five", `key = "`+fakeAWSKey+`"`),
		edited(t, "src/LoginController.go", "six", "seven"),
		edited(t, "package.json", `"left": "^1.0.0"`, `"left": "^2.0.0"`),
	}
	lim := limits()
	lim.MaxFiles = 2
	res, prompts := runScripted(t, lim, deletionInput(t, files...), comment("src/LoginController.go", 2, "major", "bug", ""), "")
	if !slices.Equal(res.Reviewed, []string{"src/LoginController.go", "package.json"}) {
		t.Errorf("reviewed %v", res.Reviewed)
	}
	if got := skippedFor(res, SkipOverLimit); !slices.Equal(got, []string{"src/a.go", "src/z.go", "docs/readme.md"}) {
		t.Errorf("left out %v", got)
	}
	if !(SkippedFile{Reason: SkipOverLimit}).Unreviewed() {
		t.Error("a file over the limit must keep the bot from approving")
	}
	if len(res.Findings) != 2 || res.Findings[0].Path != "src/z.go" || res.Findings[0].Source != "secret-scan" {
		t.Errorf("findings %+v", res.Findings)
	}
	if c := res.Coverage; c.Files != 5 || c.Reviewed != 2 || c.OverLimit != 3 || c.String() != "2 of 5 changed files reviewed (2 at `h`)" {
		t.Errorf("coverage %+v: %s", c, c)
	}
	if !strings.Contains(prompts[0], `<changed_files total="5">`) || !strings.Contains(prompts[0], "3 files of them, listed last") {
		t.Errorf("the prompt doesn't name the files left out:\n%s", prompts[0])
	}
	if last := prompts[len(prompts)-1]; !strings.Contains(last, "<not_reviewed>3 files more changed") {
		t.Errorf("walkthrough prompt:\n%s", last)
	}
	for _, md := range []string{SummaryMarkdown(res, SummaryOptions{}), Markdown(res), Text(res, false)} {
		if !strings.Contains(strings.ToLower(md), "partly reviewed") || !strings.Contains(md, "3 files are not reviewed yet; the next review continues with them") {
			t.Errorf("summary doesn't say it is partial:\n%s", md)
		}
	}
}

// The major-upgrade check runs whatever the size, also for an upgrade that
// is made in a file of low risk.
func TestOverLimitChecksUpgrades(t *testing.T) {
	files := []diff.File{
		edited(t, "src/auth.go", "a", "b"),
		edited(t, "docs/index.md", `<script src="/js/jquery-2.1.4.min.js">`, `<script src="/js/jquery-3.7.1.min.js">`),
	}
	lim := limits()
	lim.MaxFiles = 1
	res, _ := runScripted(t, lim, deletionInput(t, files...), "", "")
	if len(res.Upgrades) != 1 || !slices.Equal(res.Reviewed, []string{"docs/index.md"}) {
		t.Errorf("upgrades %+v, reviewed %v", res.Upgrades, res.Reviewed)
	}
}

func TestSameEditSendsChangedLines(t *testing.T) {
	var files []diff.File
	for i := range 8 {
		files = append(files, edited(t, fmt.Sprintf("views/v%d.html", i), fmt.Sprintf(`<a id="n%d" data-toggle="tab">`, i), fmt.Sprintf(`<a id="n%d" data-bs-toggle="tab">`, i)))
	}
	files = append(files, edited(t, "src/own.go", "x := 1", "x := other(2)"))
	lim := limits()
	lim.MaxFiles = 6
	res, prompts := runScripted(t, lim, deletionInput(t, files...), comment("views/v3.html", 2, "major", "bug", ""), "")
	if len(res.Reviewed) != 6 || !slices.Contains(res.Reviewed, "src/own.go") || len(res.ChangedLinesOnly) != 4 {
		t.Fatalf("reviewed %v, changed lines only %v", res.Reviewed, res.ChangedLinesOnly)
	}
	if !strings.Contains(prompts[0], "context of views/v0.html") || !strings.Contains(prompts[0], "context of src/own.go") {
		t.Error("one file of the group, and every other file, is sent with its context")
	}
	if strings.Contains(prompts[0], "context of views/v3.html") || !strings.Contains(prompts[0], `<a id="n3" data-bs-toggle="tab">`) {
		t.Error("the others are sent as changed lines")
	}
	if len(res.Findings) != 1 || res.Findings[0].Path != "views/v3.html" {
		t.Errorf("a finding on a changed line counts: %+v", res.Findings)
	}
	// Below the limit nothing changes.
	res, prompts = runScripted(t, limits(), deletionInput(t, files...), "", "")
	if len(res.ChangedLinesOnly) != 0 || !strings.Contains(prompts[0], "context of views/v3.html") {
		t.Error("a PR within max_files is sent whole")
	}
}

// Each review goes on where the last one stopped, what was pushed first.
func TestCoverageContinues(t *testing.T) {
	var files []diff.File
	for i := range 5 {
		files = append(files, edited(t, fmt.Sprintf("f%d.go", i), "a", fmt.Sprintf("b%d", i)))
	}
	lim := limits()
	lim.MaxFiles = 2
	in := deletionInput(t, files...)
	next := func(head string, changed ...string) *Result {
		t.Helper()
		in.PR = &vcs.PR{HeadSHA: head}
		in.OnlyPaths = map[string]bool{}
		for _, p := range changed {
			in.OnlyPaths[p] = true
		}
		res, _ := runScripted(t, lim, in, "", "")
		// Through the summary's state, as between two runs.
		var st State
		if err := json.Unmarshal(stateOf(t, SummaryMarkdown(res, SummaryOptions{})), &st); err != nil {
			t.Fatal(err)
		}
		var err error
		if in.PrevCovered, err = st.CoveredFiles(); err != nil || in.PrevCovered == nil {
			t.Fatalf("covered files: %v, %v", in.PrevCovered, err)
		}
		if st.Pending != res.Coverage.OverLimit {
			t.Errorf("pending %d, over the limit %d", st.Pending, res.Coverage.OverLimit)
		}
		in.IncrementalFrom = head
		return res
	}
	in.PrevCovered = map[string]string{}
	if res := next("aaa"); !slices.Equal(res.Reviewed, []string{"f0.go", "f1.go"}) {
		t.Fatalf("first: %v", res.Reviewed)
	}
	// f4 was pushed: before f2 and f3. f1 changed too: reviewed again.
	if res := next("bbb", "f4.go", "f1.go"); !slices.Equal(res.Reviewed, []string{"f1.go", "f4.go"}) || res.Coverage.String() != "3 of 5 changed files reviewed (1 at `aaa`, 2 at `bbb`)" {
		t.Fatalf("second: %v, %s", res.Reviewed, res.Coverage)
	}
	res := next("bbb")
	if !slices.Equal(res.Reviewed, []string{"f2.go", "f3.go"}) || res.Coverage.Reviewed != 5 || len(res.Skipped) != 0 || res.partlyReviewed() != "" {
		t.Errorf("third: %v, %s, skipped %v", res.Reviewed, res.Coverage, res.Skipped)
	}
	if md := SummaryMarkdown(res, SummaryOptions{}); !strings.Contains(md, "- **Coverage:** 5 of 5 changed files reviewed (1 at `aaa`, 4 at `bbb`)") || !strings.Contains(md, "continued with files not reviewed before") {
		t.Error(md)
	}
}

var stateTagRe = regexp.MustCompile(`<!-- codereview:state=(\S+) -->`)

func stateOf(t *testing.T, md string) []byte {
	t.Helper()
	m := stateTagRe.FindStringSubmatch(md)
	if m == nil {
		t.Fatal("no state in the summary")
	}
	b, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A file whose batch failed isn't covered: the next review takes it.
func TestFailedBatchIsNotCovered(t *testing.T) {
	files := []diff.File{edited(t, "a.go", "a", strings.Repeat("x", 300)), edited(t, "b.go", "a", strings.Repeat("y", 300))}
	fake := &scripted{review: func(req llm.Request) (string, error) {
		if strings.Contains(req.Messages[0].Content, `<file path="b.go"`) {
			return "", fmt.Errorf("boom")
		}
		return `{"files":[],"comments":[]}`, nil
	}}
	lim := limits()
	lim.BatchTokens = 120
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), deletionInput(t, files...))
	if err != nil {
		t.Fatal(err)
	}
	if res.pending != 1 || res.covered["a.go"] != "h" || res.covered["b.go"] != "" || res.Coverage.Reviewed != 1 {
		t.Errorf("pending %d, covered %v", res.pending, res.covered)
	}
}

// Files left out of a review at the same commit are new code to score.
func TestContinuedReviewCanLowerScores(t *testing.T) {
	in := deletionInput(t, edited(t, "a.go", "a", "b"), edited(t, "b.go", "c", "d"))
	in.OnlyPaths, in.PrevCovered, in.IncrementalFrom = map[string]bool{}, map[string]string{"a.go": "h"}, "h"
	in.PrevScores, in.PrevScoresSHA, in.PrevOpen = &Scores{Quality: 95, Security: 95, Maintainability: 95}, "h", map[string]int{}
	fake := &scripted{summary: `{"summary":"s","cohorts":[],"effort":1,"scores":{"quality":40,"security":95,"maintainability":95}}`,
		review: func(llm.Request) (string, error) {
			return `{"files":[],"comments":[` + comment("b.go", 2, "major", "bug", "") + `]}`, nil
		}}
	res, err := (&Engine{LLM: fake, Limits: limits(), Logger: quiet}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Scores == nil || res.Scores.Quality >= 95 {
		t.Errorf("scores %+v", res.Scores)
	}
}

func TestSummaryFitsTheHost(t *testing.T) {
	res := &Result{Summary: "s", HeadSHA: "abc", FileSummaries: map[string]string{}, covered: map[string]string{}, pending: 7}
	for i := range 400 {
		p := fmt.Sprintf("app/some/long/directory/name/file_%03d.php", i)
		res.Cohorts = append(res.Cohorts, Cohort{Label: p, Files: []string{p}, Summary: strings.Repeat("words ", 30)})
		res.FileSummaries[p] = strings.Repeat("words ", 30)
		res.covered[p] = "abc"
	}
	for _, limit := range []int{65000, 32000} {
		md := SummaryMarkdown(res, SummaryOptions{MaxBytes: limit})
		var st State
		if err := json.Unmarshal(stateOf(t, md), &st); err != nil {
			t.Fatal(err)
		}
		if covered, err := st.CoveredFiles(); len(md) > limit || err != nil || len(covered) != 400 || st.Pending != 7 {
			t.Errorf("limit %d: %d bytes, %d covered, pending %d, %v", limit, len(md), len(covered), st.Pending, err)
		}
	}
	if _, err := (&State{Covered: []byte("junk")}).CoveredFiles(); err == nil {
		t.Error("damaged coverage must be an error")
	}
}

// Issue #140: scores that rest on a part of the change say so.
func TestScoresSayWhatTheyCover(t *testing.T) {
	scores := `{"summary":"s","cohorts":[],"effort":1,"scores":{"quality":90,"security":90,"maintainability":90}}`
	in := deletionInput(t, edited(t, "a.go", "a", "b"), edited(t, "b.go", "c", "d"), edited(t, "docs/x.md", "e", "f"))
	in.Repo.PathFilters = []string{"!docs/**"}
	for limit, want := range map[int]string{1: "Based on 1 of 2 changed files; the others weren't reviewed.", 2: ""} {
		lim := limits()
		lim.MaxFiles = limit
		fake := &scripted{summary: scores, review: func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }}
		res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		for _, md := range []string{SummaryMarkdown(res, SummaryOptions{}), Markdown(res), Text(res, false)} {
			if want != "" && !strings.Contains(md, want) || want == "" && strings.Contains(md, "Based on") {
				t.Errorf("limit %d:\n%s", limit, md)
			}
		}
	}
}
