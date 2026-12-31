package vcs

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Issue #138: GitLab sends no diff for a big file; it is computed from the
// content at the merge request's base and head.
func TestGitLabWithheldDiffs(t *testing.T) {
	var lines []string
	for i := range 6000 {
		lines = append(lines, fmt.Sprintf("$line%d = 'some code to make the file large';", i+1))
	}
	before := strings.Join(lines, "\n") + "\n"
	edited := slices.Clone(lines)
	edited[2999] = "$changed = true;"
	after := strings.Join(slices.Delete(edited, 4999, 5001), "\n") + "\n"
	big := strings.Repeat("0123456789abcdef\n", 20000)
	contents := map[string]string{
		"base1 app/Big.php": before, "head1 app/Big.php": after,
		"base1 app/Old.php": before, "head1 app/New.php": after,
		"base1 gone.php":  "a\nb\n",
		"base1 biglib.js": big, "base1 huge.js": strings.Repeat(big, 8), "head1 huge.json": strings.Repeat(big, 8),
		"head1 new.php":  "a\nb",
		"head1 big.json": big,
		"base1 x.bin":    "a\x00b", "head1 x.bin": "a\x00c",
		"base1 mode.sh": "same\n", "head1 mode.sh": "same\n",
		"base1 lost.php": "a\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/merge_requests/7/diffs") {
			_, _ = io.WriteString(w, `[
				{"old_path":"small.php","new_path":"small.php","diff":"@@ -1 +1 @@\n-a\n+b\n"},
				{"old_path":"app/Big.php","new_path":"app/Big.php","diff":"","too_large":true},
				{"old_path":"app/Old.php","new_path":"app/New.php","renamed_file":true,"diff":"","collapsed":true},
				{"old_path":"gone.php","new_path":"gone.php","deleted_file":true,"diff":"","collapsed":true},
				{"old_path":"biglib.js","new_path":"biglib.js","deleted_file":true,"diff":"","too_large":true},
				{"old_path":"huge.js","new_path":"huge.js","deleted_file":true,"diff":"","too_large":true},
				{"old_path":"new.php","new_path":"new.php","new_file":true,"diff":"","collapsed":true},
				{"old_path":"big.json","new_path":"big.json","new_file":true,"diff":"","too_large":true},
				{"old_path":"huge.json","new_path":"huge.json","new_file":true,"diff":"","too_large":true},
				{"old_path":"x.bin","new_path":"x.bin","diff":"","too_large":true},
				{"old_path":"mode.sh","new_path":"mode.sh","diff":"","collapsed":true},
				{"old_path":"lost.php","new_path":"lost.php","diff":"","too_large":true}]`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/merge_requests/7") {
			_, _ = io.WriteString(w, `{"changes_count":"12"}`)
			return
		}
		_, p, _ := strings.Cut(r.URL.Path, "/repository/files/")
		c, ok := contents[r.URL.Query().Get("ref")+" "+strings.TrimSuffix(p, "/raw")]
		if !ok {
			w.WriteHeader(404)
			return
		}
		_, _ = io.WriteString(w, c)
	}))
	defer srv.Close()
	files, err := NewGitLab(srv.URL, "t", false).Files(context.Background(), &PR{Ref: Ref{Repo: "g/p", Number: 7}, BaseSHA: "base1", HeadSHA: "head1"})
	if err != nil || len(files) != 12 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	by := map[string]diff.File{}
	for _, f := range files {
		by[f.Path] = f
	}
	for path, want := range map[string]struct {
		add, del, hunks int
		truncated       bool
		why             string
	}{
		"small.php":   {1, 1, 1, false, ""},
		"app/Big.php": {1, 3, 2, false, ""},
		"app/New.php": {1, 3, 2, false, ""},
		"gone.php":    {0, 2, 1, false, ""},
		"biglib.js":   {0, 20000, 1, false, ""},
		"huge.js":     {0, 0, 0, true, "the change itself is over 2 MB"},
		"new.php":     {2, 0, 1, false, ""},
		"big.json":    {20000, 0, 1, false, ""},
		"huge.json":   {0, 0, 0, true, "the change itself is over 2 MB"},
		"x.bin":       {0, 0, 0, false, ""},
		"mode.sh":     {0, 0, 0, false, ""},
		"lost.php":    {0, 0, 0, true, "the new file wasn't found"},
	} {
		f := by[path]
		if f.AddedCount() != want.add || f.DeletedCount() != want.del || len(f.Hunks) != want.hunks || f.Truncated != want.truncated || f.TruncatedWhy != want.why || f.Binary != (path == "x.bin") || len(f.Hunks) > 0 && f.Withheld != (path != "small.php") {
			t.Errorf("%s: +%d/-%d in %d hunk(s), truncated %v (%q), binary %v", path, f.AddedCount(), f.DeletedCount(), len(f.Hunks), f.Truncated, f.TruncatedWhy, f.Binary)
		}
	}
	bigFile := by["app/Big.php"]
	if l := bigFile.Hunks[0].LineAt(3000); l == nil || l.Kind != diff.Add || l.Text != "$changed = true;" {
		t.Errorf("line 3000 = %+v", l)
	}
	if by["app/New.php"].OldPath != "app/Old.php" || by["app/New.php"].Status != diff.Renamed {
		t.Errorf("rename lost: %+v", by["app/New.php"])
	}
}

func TestWithheldWithoutGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	files := []diff.File{{Path: "a.go", OldPath: "a.go", Status: diff.Modified, Truncated: true}}
	fillWithheld(context.Background(), files, "b", "h", func(_ context.Context, _, ref string) ([]byte, error) { return []byte(ref), nil })
	if !files[0].Truncated || files[0].TruncatedWhy != "git isn't installed" {
		t.Errorf("%+v", files[0])
	}
}
