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
		prompts = append(prompts, r.Messages[0].Content)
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

func TestLargeDeletionIsShortened(t *testing.T) {
	var b strings.Builder
	b.WriteString("@@ -1,3000 +0,0 @@")
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&b, "\n-func removed%d() {}", i)
	}
	big := fileOf(t, "big.go", diff.Deleted, b.String())
	lim := limits()
	lim.BatchTokens = 5000
	res, prompts := runScripted(t, lim, deletionInput(t, big, fileOf(t, "small.go", diff.Deleted, deletedPatch)), comment("big.go", 5, "major", "bug", ""), "")
	if !slices.Equal(res.Reviewed, []string{"small.go"}) || len(res.Skipped) != 1 || res.Skipped[0] != (SkippedFile{"big.go", SkipDeletionTooLarge}) {
		t.Errorf("reviewed %v, skipped %v", res.Reviewed, res.Skipped)
	}
	if len(res.Findings) != 1 || slices.Contains(res.deletions, "big.go") {
		t.Errorf("findings %v, deletions %v", res.Findings, res.deletions)
	}
	all := strings.Join(prompts, "\n")
	if !strings.Contains(all, "only the first 120 of its 3000 removed lines") || !strings.Contains(all, "removed120()") || strings.Contains(all, "removed121()") {
		t.Error("the shortened form is wrong")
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
