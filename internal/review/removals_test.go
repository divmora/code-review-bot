package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func fileOf(t *testing.T, path string, st diff.Status, patch string) diff.File {
	t.Helper()
	h, err := diff.ParsePatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	return diff.File{Path: path, OldPath: path, Status: st, Hunks: h}
}

const deletedPatch = `@@ -1,5 +0,0 @@
-package auth
-
-func CheckOwner(id string) error {
-	return nil
-}`

const removedLinesPatch = `@@ -10,7 +10,4 @@ func Get(id string) {
 	inv := load(id)
-	if inv.Owner != user() {
-		return
-	}
 	send(inv)
 	log()
 }`

func deletionInput(t *testing.T, files ...diff.File) Input {
	t.Helper()
	return Input{PR: &vcs.PR{Title: "Remove code", HeadSHA: "h"}, Files: files, Repo: defaults()}
}

func runScripted(t *testing.T, lim config.Review, in Input, comments, verify string) (*Result, []string) {
	t.Helper()
	fake := &scripted{summary: `{"summary":"s","cohorts":[],"effort":1}`, verify: verify,
		review: func(llm.Request) (string, error) { return `{"files":[],"comments":[` + comments + `]}`, nil }}
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	for _, r := range fake.requests {
		prompts = append(prompts, r.Prefix+r.Messages[0].Content)
	}
	return res, prompts
}

func comment(path string, line int, sev, cat, kind string) string {
	return fmt.Sprintf(`{"path":%q,"start_line":%d,"end_line":%d,"severity":%q,"category":%q,"title":"Owner check removed","body":"b","confidence":0.9,"kind":%q}`, path, line, line, sev, cat, kind)
}

func TestSkipReasonDeletions(t *testing.T) {
	rc := defaults()
	rc.PathFilters = []string{"!old/**"}
	deleted := fileOf(t, "a.go", diff.Deleted, deletedPatch)
	in := func(f diff.File, path string) diff.File { f.Path = path; return f }
	for _, c := range []struct {
		name string
		f    diff.File
		want string
	}{
		{"deleted file", deleted, ""},
		{"only removed lines", fileOf(t, "a.go", diff.Modified, removedLinesPatch), ""},
		{"deleted, excluded", in(deleted, "old/a.go"), SkipPathFilters},
		{"binary, excluded", diff.File{Path: "old/a.bin", Binary: true}, SkipPathFilters},
		{"deleted, content not shown", diff.File{Path: "a.go", Status: diff.Deleted}, SkipDeletedNoContent},
		{"deleted binary", diff.File{Path: "a.bin", Status: diff.Deleted, Binary: true}, "binary"},
		{"deleted, too large for the host", diff.File{Path: "a.go", Status: diff.Deleted, Truncated: true}, skipDiffTooLargeOnAPI},
		{"too large for the host, and not computed either", diff.File{Path: "a.go", Truncated: true, TruncatedWhy: "git isn't installed"}, skipDiffTooLargeOnAPI + "; git isn't installed"},
		{"deleted lockfile", in(deleted, "go.sum"), skipIgnoredByDefault},
		{"pure rename", diff.File{Path: "b.go", Status: diff.Renamed}, SkipNoTextChanges},
	} {
		got := skipReason(&c.f, &rc)
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if (SkippedFile{Reason: SkipPathFilters}).Unreviewed() || !(SkippedFile{Reason: SkipDeletedNoContent}).Unreviewed() {
		t.Error("what counts as unreviewed is wrong")
	}
}

func TestDeletedFileIsReviewed(t *testing.T) {
	f := fileOf(t, "auth/check.go", diff.Deleted, deletedPatch)
	res, prompts := runScripted(t, limits(), deletionInput(t, f), "", "")
	if !slices.Equal(res.Reviewed, []string{"auth/check.go"}) || len(res.Skipped) != 0 || !slices.Equal(res.deletions, res.Reviewed) {
		t.Fatalf("reviewed %v, skipped %v, deletions %v", res.Reviewed, res.Skipped, res.deletions)
	}
	for _, want := range []string{"<removal_note>", "    3 - | func CheckOwner", "the repository was not searched"} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompts[0])
		}
	}
	// Other files' prompts are as before.
	_, prompts = runScripted(t, limits(), deletionInput(t, testFiles(t)...), "", "")
	if strings.Contains(prompts[0], "removal_note") {
		t.Error("removal note in a prompt without a removal")
	}
}

func TestRemainingUses(t *testing.T) {
	in := deletionInput(t, fileOf(t, "auth/check.go", diff.Deleted, deletedPatch), fileOf(t, "src/owner.ts", diff.Deleted, "@@ -1,2 +0,0 @@\n-export function ownerName() {\n-}"))
	in.Search = MapSearch{
		"api/get.go":  []byte("package api\n\nfunc Get(id string) {\n\tif err := auth.CheckOwner(id); err != nil {\n\t\treturn\n\t}\n}\n"),
		"src/page.ts": []byte("import { x } from \"./owner\";\nconst owner = 1;\n"),
	}
	_, prompts := runScripted(t, xfLimits(), in, "", "")
	for _, want := range []string{
		"- `CheckOwner`: 1 remaining line(s) name it: api/get.go:4",
		`<remaining_uses symbol="CheckOwner" removed_from="auth/check.go" uses="1">`,
		"- `check.go`: no remaining use found",
		"- `owner` (this file, in imports): 1 remaining line(s) name it: src/page.ts:1",
		"- `ownerName`: no remaining use found",
	} {
		if !strings.Contains(prompts[0], want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompts[0])
		}
	}
}

func TestFindingsOnRemovals(t *testing.T) {
	deleted := fileOf(t, "a.go", diff.Deleted, deletedPatch)
	modified := fileOf(t, "a.go", diff.Modified, removedLinesPatch)
	moved := fileOf(t, "a.go", diff.Modified, "@@ -110,3 +10,2 @@\n a()\n-check()\n b()")
	for _, c := range []struct {
		name      string
		f         diff.File
		line      int
		sev, side string
		wantLine  int // 0: dropped
	}{
		{"on a removed line", deleted, 3, "major", SideOld, 3},
		{"past the end of a deleted file", deleted, 40, "minor", SideOld, 5},
		{"no line in a deleted file", deleted, 0, "major", SideOld, 1},
		{"on a shown line", modified, 11, "major", "", 11},
		{"unchanged code after the change, minor", modified, 14, "minor", "", 0},
		{"by the old number of a removed line", moved, 111, "minor", "", 11},
		{"far from the change, major", modified, 90, "major", "", 13},
		{"far from the change, minor", modified, 90, "minor", "", 0},
	} {
		res, _ := runScripted(t, limits(), deletionInput(t, c.f), comment("a.go", c.line, c.sev, "bug", ""), "")
		if c.wantLine == 0 {
			if len(res.Findings) != 0 {
				t.Errorf("%s: kept at %d", c.name, res.Findings[0].EndLine)
			}
			continue
		}
		if len(res.Findings) != 1 || res.Findings[0].EndLine != c.wantLine || res.Findings[0].Side != c.side {
			t.Errorf("%s: %+v", c.name, res.Findings)
			continue
		}
		if cm := ToComments(res.Findings, vcs.GitHub)[0]; cm.OldSide != (c.side == SideOld) {
			t.Errorf("%s: comment side: %+v", c.name, cm)
		}
	}
}

// A removed security check stays a finding (questions never block an
// approval), whoever calls it a question; other findings can be asked.
func TestRemovedSecurityCheckIsNoQuestion(t *testing.T) {
	f := fileOf(t, "a.go", diff.Modified, removedLinesPatch)
	ask := `{"verdicts":[{"id":1,"verdict":"question","reason":"maybe intended","confidence":0.9}],"missed":[]}`
	yes := true
	lim := limits()
	lim.Verify = &yes
	for _, c := range []struct{ cat, kind, verify, wantKind string }{
		{"security", "question", "", ""},
		{"security", "issue", ask, ""},
		{"bug", "question", "", KindQuestion},
		{"bug", "issue", ask, KindQuestion},
	} {
		res, _ := runScripted(t, lim, deletionInput(t, f), comment("a.go", 11, "major", c.cat, c.kind), c.verify)
		if len(res.Findings) != 1 || res.Findings[0].Kind != c.wantKind || (c.wantKind == "") != res.Findings[0].Severity.AtLeast(Major) {
			t.Errorf("%+v: %+v", c, res.Findings)
		}
	}
}

func removedFuncs(n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "@@ -1,%d +0,0 @@", n)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "\n-func removed%d() {}", i)
	}
	return b.String()
}

// A large deletion is read in parts, over as many reviews as it takes.
func TestLargeDeletionIsReadInParts(t *testing.T) {
	big := fileOf(t, "big.go", diff.Deleted, removedFuncs(3000))
	lim := limits()
	lim.BatchTokens, lim.DeletionBatches = 5000, 3
	in := deletionInput(t, big, fileOf(t, "small.go", diff.Deleted, deletedPatch))
	res, prompts := runScripted(t, lim, in, comment("big.go", 5, "major", "bug", ""), "")
	part := res.parts["big.go"]
	if part.Lines < 1000 || part.Lines >= 3000 || res.pending != 1 {
		t.Fatalf("part %+v, pending %d", part, res.pending)
	}
	why := fmt.Sprintf("%s; %d of 3000 lines read, the next review continues", SkipDeletionTooLarge, part.Lines)
	if !slices.Equal(res.Reviewed, []string{"small.go"}) || len(res.Skipped) != 1 || res.Skipped[0] != (SkippedFile{Path: "big.go", Reason: why}) || !res.Skipped[0].Unreviewed() {
		t.Errorf("reviewed %v, skipped %v", res.Reviewed, res.Skipped)
	}
	if len(res.Findings) != 1 || slices.Contains(res.deletions, "big.go") {
		t.Errorf("findings %v, deletions %v", res.Findings, res.deletions)
	}
	all := strings.Join(prompts, "\n")
	last := fmt.Sprintf("removed%d()", part.Lines)
	next := fmt.Sprintf("removed%d()", part.Lines+1)
	if !strings.Contains(all, fmt.Sprintf("only the first %d of its 3000 removed lines", part.Lines)) || !strings.Contains(all, last) || strings.Contains(all, next) {
		t.Error("the first part is wrong")
	}

	// The next review takes the rest, and nothing else.
	in.OnlyPaths, in.IncrementalFrom = map[string]bool{}, "h"
	in.PrevDeletions, in.PrevDeletionParts = map[string]bool{"small.go": true}, res.parts
	res, prompts = runScripted(t, lim, in, "", "")
	all = strings.Join(prompts, "\n")
	if !slices.Equal(res.Reviewed, []string{"big.go"}) || len(res.Skipped) != 0 || len(res.parts) != 0 || !slices.Contains(res.deletions, "big.go") || res.pending != 0 {
		t.Errorf("reviewed %v, skipped %v, parts %v", res.Reviewed, res.Skipped, res.parts)
	}
	if !strings.Contains(all, next) || !strings.Contains(all, "removed3000()") || strings.Contains(all, last) || !strings.Contains(all, "earlier reviews read the ones before") {
		t.Error("the second part is wrong")
	}

	// Other content at that path is read from the start.
	in.PrevDeletionParts = map[string]ReadPart{"big.go": {Lines: part.Lines, Hash: "other"}}
	if res, _ = runScripted(t, lim, in, "", ""); res.parts["big.go"].Lines <= part.Lines || res.parts["big.go"].Lines == 3000 {
		t.Errorf("after a change: %+v", res.parts)
	}
	// Without incremental reviews there is no next one to read on.
	off := false
	in.Repo.AutoReview.Incremental = &off
	if res, _ = runScripted(t, lim, in, "", ""); res.Skipped[0].Reason != SkipDeletionTooLarge {
		t.Errorf("skipped %v", res.Skipped)
	}
}

// A part whose batch failed is read again.
func TestFailedPartIsReadAgain(t *testing.T) {
	lim := limits()
	lim.BatchTokens, lim.DeletionBatches = 5000, 3
	in := deletionInput(t, fileOf(t, "big.go", diff.Deleted, removedFuncs(3000)), testFiles(t)[0])
	fake := &scripted{summary: `{"summary":"s","cohorts":[],"effort":1}`, review: func(r llm.Request) (string, error) {
		if strings.Contains(r.Messages[0].Content, "removed1()") {
			return "", fmt.Errorf("down")
		}
		return `{"files":[],"comments":[]}`, nil
	}}
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.parts) != 0 || slices.Contains(res.Reviewed, "big.go") || len(res.Skipped) == 0 || !res.Skipped[0].Unreviewed() {
		t.Errorf("parts %v, reviewed %v, skipped %v", res.parts, res.Reviewed, res.Skipped)
	}
}

// A deleted line longer than a prompt takes is read in pieces.
func TestDeletionWithHugeLine(t *testing.T) {
	lim := limits()
	lim.BatchTokens, lim.DeletionBatches = 3000, 6
	res, _ := runScripted(t, lim, deletionInput(t, fileOf(t, "bundle.js", diff.Deleted, "@@ -1 +0,0 @@\n-"+strings.Repeat("x", 50000))), "", "")
	if len(res.Reviewed) != 1 || len(res.Skipped) != 0 || res.pending != 0 {
		t.Errorf("reviewed %v, skipped %v, pending %d", res.Reviewed, res.Skipped, res.pending)
	}
}

// A mass deletion doesn't take the review away from the rest of the PR.
func TestDeletionsShareMaxFiles(t *testing.T) {
	files := testFiles(t)[:1]
	for i := range 5 {
		files = append(files, fileOf(t, fmt.Sprintf("d%d.go", i), diff.Deleted, deletedPatch))
	}
	lim := limits()
	lim.MaxFiles = 3
	res, _ := runScripted(t, lim, deletionInput(t, files...), "", "")
	if len(res.Reviewed) != 3 || res.Reviewed[0] != "main.go" || len(res.Skipped) != 3 || res.Skipped[0].Reason != SkipTooManyDeletions {
		t.Errorf("reviewed %v, skipped %v", res.Reviewed, res.Skipped)
	}
}

// When other files took the room, "too many deletions" is the wrong reason
// (issue #174).
func TestDeletionsWithoutRoom(t *testing.T) {
	files := []diff.File{testFiles(t)[0], fileOf(t, "less.go", diff.Modified, removedLinesPatch), fileOf(t, "gone.go", diff.Deleted, deletedPatch)}
	lim := limits()
	lim.MaxFiles = 1
	res, _ := runScripted(t, lim, deletionInput(t, files...), "", "")
	if len(res.Skipped) != 1+1 || res.Skipped[0].Reason != SkipOverLimit || res.Skipped[1].Reason != SkipOverLimit || res.Coverage.OverLimit != 2 || res.pending != 2 {
		t.Errorf("skipped %v, coverage %+v, pending %d", res.Skipped, res.Coverage, res.pending)
	}
}

func TestDeletedCredentialsAreNotSent(t *testing.T) {
	res, prompts := runScripted(t, limits(), deletionInput(t, fileOf(t, "old.env", diff.Deleted, "@@ -1,2 +0,0 @@\n-KEY="+fakeAWSKey+"\n-B=1")), "", "")
	if strings.Contains(strings.Join(prompts, ""), fakeAWSKey) || !strings.Contains(prompts[0], "line hidden") || len(res.Findings) != 0 {
		t.Errorf("findings %v\n%s", res.Findings, prompts[0])
	}
}

func TestRemovedCodeRestored(t *testing.T) {
	for _, c := range []struct {
		f    diff.File
		line int
		back string
	}{
		{fileOf(t, "a.go", diff.Modified, removedLinesPatch), 11, "x\n  if inv.Owner != user() {\n\treturn\n}\ny"},
		{fileOf(t, "a.go", diff.Deleted, deletedPatch), 3, "package auth\nfunc CheckOwner(id string) error {\nreturn nil\n}\n"},
	} {
		res, _ := runScripted(t, limits(), deletionInput(t, c.f), comment("a.go", c.line, "major", "bug", ""), "")
		if len(res.open) != 1 || !res.open[0].Removed {
			t.Fatalf("open = %+v", res.open)
		}
		if !CodeStillThere([]byte(c.back), res.open[0]) || CodeStillThere([]byte("inv := load(id)\nsend(inv)\n"), res.open[0]) {
			t.Errorf("removed code not recognised: %+v", res.open[0])
		}
	}
}
