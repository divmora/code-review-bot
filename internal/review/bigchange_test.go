package review

import (
	"context"
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

func pieceRange(t *testing.T, s string) (from, to, total int, text string) {
	t.Helper()
	m := regexp.MustCompile(`(?s)^\[bytes (\d+)-(\d+) of (\d+)(?:, unchanged)?\] (.*)$`).FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("not a piece: %.80q", s)
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	return n(1) - 1, n(2), n(3), m[4]
}

// What lies outside the changed parts is the same in both versions.
func TestChangedParts(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	words := []string{"alpha", "é", "\"", ",", " ", "日本", "x1", "{", "}", "foo_bar"}
	text := func(n int) []string {
		var out []string
		for range n {
			out = append(out, words[r.Intn(len(words))])
		}
		return out
	}
	for i := range 300 {
		a := text(r.Intn(3000))
		b := slices.Clone(a)
		for range r.Intn(6) {
			at := r.Intn(len(b) + 1)
			b = slices.Insert(b, at, text(1+r.Intn(3))...)
			if at = r.Intn(len(b)); r.Intn(2) == 0 {
				b = slices.Delete(b, at, min(len(b), at+r.Intn(5)))
			}
		}
		old, now := strings.Join(a, ""), strings.Join(b, "")
		pa, pb := 0, 0
		for _, p := range changedParts(old, now) {
			if old[pa:p.old[0]] != now[pb:p.now[0]] {
				t.Fatalf("run %d: text before %v differs", i, p)
			}
			if !utf8.ValidString(old[p.old[0]:p.old[1]]) || !utf8.ValidString(now[p.now[0]:p.now[1]]) {
				t.Fatalf("run %d: cut inside a character", i)
			}
			pa, pb = p.old[1], p.now[1]
		}
		if old[pa:] != now[pb:] {
			t.Fatalf("run %d: text after the last part differs", i)
		}
	}
	// Several edits far apart are several parts.
	long := strings.Repeat("some words here ", 5000)
	now := long[:10000] + "ONE " + long[10000:50000] + "TWO " + long[50000:]
	if ps := changedParts(long, now); len(ps) != 2 {
		t.Errorf("%d parts", len(ps))
	}
	// Nothing in common, and more edits than are looked for.
	if ps := changedParts(strings.Repeat("a ", 5000), strings.Repeat("b,", 5000)); len(ps) != 1 {
		t.Errorf("%d parts", len(ps))
	}
}

// Every byte of a long line that replaces no other is shown.
func TestLongLineIsShownInFull(t *testing.T) {
	line := strings.Repeat("añ日x", 20000)
	f := fileOf(t, "a.json", diff.Modified, "@@ -1,2 +1,3 @@\n a\n+"+line+"\n b")
	c, cuts := cutLongLines(&f, 9000)
	if len(cuts) != 0 {
		t.Errorf("reported %v", cuts)
	}
	end := 0
	for _, l := range c.Hunks[0].Lines[1 : len(c.Hunks[0].Lines)-1] {
		from, to, total, text := pieceRange(t, l.Text)
		if from > end || total != len(line) || text != line[from:to] || !utf8.ValidString(text) || len(l.Text) > 9000 || l.NewNo != 2 {
			t.Fatalf("piece %d-%d of %d after %d, line %d", from, to, total, end, l.NewNo)
		}
		end = to
	}
	if end != len(line) {
		t.Errorf("read up to %d of %d", end, len(line))
	}
	if same, _ := cutLongLines(&f, len(line)); same != &f {
		t.Error("a line that fits was cut")
	}
}

func TestHideSecretsInLongLine(t *testing.T) {
	key := "-----BEGIN RSA " + "PRIVATE KEY-----\\nMIIsecret\\n-----END RSA " + "PRIVATE KEY-----"
	s := hideSecrets("before " + fakeAWSKey + " between " + fakeAWSKey + " and " + key + " after")
	if strings.Contains(s, fakeAWSKey) || strings.Contains(s, "MIIsecret") || !strings.HasPrefix(s, "before [hidden") || !strings.HasSuffix(s, " after") || !strings.Contains(s, " between ") {
		t.Error(s)
	}
}

// Issue #174, second shape: a few edits in a line of 178 KB.
func TestEditInVeryLongLine(t *testing.T) {
	long := strings.Repeat(`{"id":1,"name":"some value"},`, 6200)
	edited := long[:90000] + "EDITED" + long[90000:]
	f := fileOf(t, "data.php", diff.Modified, "@@ -1,3 +1,3 @@\n <?php\n-$x = '"+long+"';\n+$x = '"+edited+"';\n $y = 1;")
	f.Withheld = true
	in := deletionInput(t, f)
	in.Content = func(context.Context, string) ([]byte, error) {
		return []byte("<?php\n$x = '" + edited + "';\n$y = 1;\n"), nil
	}
	for _, layout := range []string{"per_step", "shared"} {
		lim := limits()
		lim.PromptLayout = layout
		res, prompts := runScripted(t, lim, in, `{"path":"data.php","start_line":2,"end_line":2,"severity":"major","category":"bug","title":"Wrong value","body":"b","confidence":0.9,"suggestion":"$x = 1;"}`,
			`{"verdicts":[{"id":1,"verdict":"confirmed","reason":"r"}],"missed":[]}`)
		if !slices.Equal(res.Reviewed, []string{"data.php"}) || len(res.Skipped) != 0 || len(prompts) < 3 {
			t.Fatalf("reviewed %v, skipped %v, %d prompts", res.Reviewed, res.Skipped, len(prompts))
		}
		for i, p := range prompts {
			if len(p) > 40000 {
				t.Errorf("%s: prompt %d has %d bytes", layout, i, len(p))
			}
		}
		for i, p := range prompts[:2] { // the review and the verification
			if !strings.Contains(p, "EDITED") || !strings.Contains(p, "pieces") && !strings.Contains(p, "is a piece of such a line") {
				t.Errorf("%s: prompt %d doesn't show the edit", layout, i)
			}
		}
		if len(res.Findings) != 1 || res.Findings[0].Suggestion != "" || res.Findings[0].EndLine != 2 {
			t.Errorf("findings %+v", res.Findings)
		}
		if len(res.LongLines) != 1 || res.LongLines[0].Line != 2 || !strings.Contains(SummaryMarkdown(res, SummaryOptions{}), "`data.php:2` (1 of 175 KB read)") {
			t.Errorf("long lines %v", res.LongLines)
		}
	}
}

// Issue #174, first shape: a large change is read over several reviews, each
// changed line once.
func TestLargeChangeIsReadInParts(t *testing.T) {
	const n = 16000
	var patch strings.Builder
	for i := 1; i <= n; i += 4 {
		fmt.Fprintf(&patch, "@@ -%d,2 +%d,2 @@\n line\n-old%d();\n+call_number_%d(with, some, arguments, to, make, it, longer);\n", i, i, i, i+1)
	}
	big := fileOf(t, "big.php", diff.Modified, strings.TrimSuffix(patch.String(), "\n"))
	big.Withheld = true
	small := testFiles(t)[0]
	lim := limits()
	lim.BatchTokens, lim.DeletionBatches = 5000, 3
	in := deletionInput(t, big, small)
	in.Files[1].Path = "small.go"

	seen := map[string]int{}
	callRe := regexp.MustCompile(`call_number_\d+\(`)
	reviews := 0
	for {
		reviews++
		fake := &scripted{summary: `{"summary":"s","cohorts":[],"effort":1}`, review: func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }}
		res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range fake.requests {
			if r.Schema != reviewSchema {
				continue
			}
			if len(r.Messages[0].Content) > lim.BatchTokens*charsPerToken*5/4 {
				t.Errorf("a prompt has %d bytes", len(r.Messages[0].Content))
			}
			for _, c := range callRe.FindAllString(r.Messages[0].Content, -1) {
				seen[c]++
			}
		}
		if len(res.Skipped) == 0 {
			if !slices.Contains(res.Reviewed, "big.php") || res.covered["big.php"] == "" || len(res.parts) != 0 || res.pending != 0 {
				t.Errorf("at the end: reviewed %v, parts %v, pending %d", res.Reviewed, res.parts, res.pending)
			}
			break
		}
		s := res.Skipped[0]
		if s.Path != "big.php" || !strings.HasPrefix(s.Reason, SkipChangeTooLarge+"; read up to line ") || !s.Unreviewed() || res.pending != 1 || res.covered["big.php"] != "" {
			t.Fatalf("skipped %v, pending %d, covered %v", res.Skipped, res.pending, res.covered)
		}
		if strings.Contains(skippedList(res), "path_filters") {
			t.Error("suggests excluding a file that the next review reads")
		}
		if reviews == 1 && !slices.Equal(res.Reviewed, []string{"small.go"}) || reviews > 20 {
			t.Fatalf("review %d: reviewed %v", reviews, res.Reviewed)
		}
		in.OnlyPaths, in.IncrementalFrom = map[string]bool{}, "h"
		in.PrevCovered, in.PrevDeletionParts = res.covered, res.parts
	}
	if reviews < 3 || len(seen) != n/4 {
		t.Errorf("%d reviews read %d of %d changed lines", reviews, len(seen), n/4)
	}
	for c, k := range seen {
		if k != 1 {
			t.Errorf("%s shown %d times", c, k)
			break
		}
	}

	// No next review: the reason doesn't promise one.
	off := false
	in = deletionInput(t, big)
	in.Repo.AutoReview.Incremental = &off
	if res, _ := runScripted(t, lim, in, "", ""); len(res.Skipped) != 1 || strings.Contains(res.Skipped[0].Reason, "continues") || res.pending != 0 {
		t.Errorf("skipped %v, pending %d", res.Skipped, res.pending)
	}
	// A change of up to 200 KB, and any the code host shows, is read at once.
	big.Withheld = false
	if res, _ := runScripted(t, lim, deletionInput(t, big), "", ""); len(res.Skipped) != 0 {
		t.Errorf("skipped %v", res.Skipped)
	}
}

// The verifier of a very large change sees the code its findings are on.
func TestVerifierSeesLargeChange(t *testing.T) {
	var patch strings.Builder
	patch.WriteString("@@ -0,0 +1,6000 @@")
	for i := 1; i <= 6000; i++ {
		fmt.Fprintf(&patch, "\n+call_number_%d(with, some, arguments, to, make, it, longer);", i)
	}
	f := fileOf(t, "big.php", diff.Added, patch.String())
	f.Withheld = true
	lim := limits()
	lim.DeletionBatches, lim.PromptLayout = 3, "per_step"
	_, prompts := runScripted(t, lim, deletionInput(t, f), comment("big.php", 3000, "major", "bug", ""), "")
	if !slices.ContainsFunc(prompts, func(p string) bool {
		return strings.Contains(p, "candidate_findings") && strings.Contains(p, " 3000 + | call_number_3000(")
	}) {
		t.Error("the finding's line isn't in the verification prompt")
	}
}

// A part that holds only removed lines isn't taken for a deleted file.
func TestPartOfRemovedLines(t *testing.T) {
	const n = 6000
	var patch strings.Builder
	fmt.Fprintf(&patch, "@@ -1,%d +1,%d @@\n first", n+2, n+2)
	for i := range n {
		fmt.Fprintf(&patch, "\n-old_number_%d(with, some, arguments, to, make, it, longer);", i)
	}
	for i := range n {
		fmt.Fprintf(&patch, "\n+new_number_%d(with, some, arguments, to, make, it, longer);", i)
	}
	f := fileOf(t, "big.php", diff.Modified, patch.String()+"\n last")
	f.Withheld = true
	lim := limits()
	lim.BatchTokens, lim.DeletionBatches = 5000, 3
	in := deletionInput(t, f)
	_, first := runScripted(t, lim, in, "", "")
	res, _ := runScripted(t, lim, in, "", "")
	in.OnlyPaths, in.IncrementalFrom, in.PrevCovered, in.PrevDeletionParts = map[string]bool{}, "h", res.covered, res.parts
	res, prompts := runScripted(t, lim, in, comment("big.php", 2, "major", "bug", ""), "")
	all := strings.Join(prompts, "")
	if len(res.Skipped) != 1 || !strings.HasPrefix(res.Skipped[0].Reason, SkipChangeTooLarge+"; read up to line 1,") {
		t.Errorf("skipped %v", res.Skipped)
	}
	if !strings.Contains(all, "      - | old_number_") || !strings.Contains(all, "    2 + | new_number_0(") || strings.Contains(all, "<removal_note>") {
		t.Error("the second part is shown like a deleted file")
	}
	if len(res.Findings) != 1 || res.Findings[0].Side == SideOld || res.Findings[0].EndLine != 2 {
		t.Errorf("findings %+v", res.Findings)
	}
	if strings.Contains(strings.Join(first, ""), "new_number_0(") {
		t.Error("the first part goes further than expected")
	}
}
