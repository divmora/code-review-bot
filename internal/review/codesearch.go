package review

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// CodeSearch finds code outside the diff for cross-file context (issue #69).
type CodeSearch interface {
	// Grep returns lines that contain word as a whole word, at most limit
	// of them; more reports that there were others.
	Grep(ctx context.Context, word string, limit int) (matches []Match, more bool, err error)
	// GrepWords calls each, one line at a time, for the lines that contain
	// one of words as a whole word, until each returns false. fold ignores
	// case. After an error some lines are missing.
	GrepWords(ctx context.Context, words []string, fold bool, each func(Match) bool) error
	// GrepAll is GrepWords in every text file, the vendored and built ones
	// too.
	GrepAll(ctx context.Context, words []string, fold bool, each func(Match) bool) error
	// Paths lists the files.
	Paths(ctx context.Context) ([]string, error)
	// File returns a file's content.
	File(ctx context.Context, path string) ([]byte, error)
}

// Match is one line Grep found.
type Match struct {
	Path string
	Line int
	Text string
	// Cut: the line is longer than Text.
	Cut bool
}

// GitSearch searches a git repository with git grep: at Rev, or the
// working tree when Rev is empty.
type GitSearch struct {
	Dir string
	Rev string
}

// grepExcludes keep vendored and built code out of the search: it would
// crowd out the project's own call sites.
var grepExcludes = []string{
	":(exclude,glob)**/vendor/**", ":(exclude,glob)**/node_modules/**", ":(exclude,glob)**/third_party/**",
	":(exclude,glob)**/dist/**", ":(exclude,glob)**/build/**", ":(exclude,glob)**/*.min.js",
}

func (g *GitSearch) git(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.quotePath=false"}, args...)...)
	cmd.Dir = g.Dir
	// Searching bytes is faster than UTF-8 characters, and names are ASCII.
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	return cmd
}

// Grep runs git grep for word (fixed string, whole word, text files only).
func (g *GitSearch) Grep(ctx context.Context, word string, limit int) ([]Match, bool, error) {
	return grepLimited(ctx, g, word, limit)
}

// grepLimited is CodeSearch.Grep with s.GrepWords.
func grepLimited(ctx context.Context, s CodeSearch, word string, limit int) (matches []Match, more bool, err error) {
	err = s.GrepWords(ctx, []string{word}, false, func(m Match) bool {
		if len(matches) == limit {
			more = true
			return false
		}
		matches = append(matches, m)
		return true
	})
	if err != nil {
		return nil, false, err
	}
	return matches, more, nil
}

// anyOf is a pattern that matches each of words.
func anyOf(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = regexp.QuoteMeta(w)
	}
	return strings.Join(quoted, "|")
}

// GrepWords runs one git grep for all words.
func (g *GitSearch) GrepWords(ctx context.Context, words []string, fold bool, each func(Match) bool) error {
	return g.grep(ctx, words, fold, grepExcludes, maxGrepLine, each)
}

// GrepAll runs one git grep for all words, without the excludes.
func (g *GitSearch) GrepAll(ctx context.Context, words []string, fold bool, each func(Match) bool) error {
	return g.grep(ctx, words, fold, nil, 16*maxGrepLine, each)
}

func (g *GitSearch) grep(parent context.Context, words []string, fold bool, excludes []string, maxLine int, each func(Match) bool) error {
	if len(words) == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	args := []string{"grep", "-n", "-z", "-I", "-w", "--no-color"}
	if fold {
		args = append(args, "-i")
	}
	if len(words) == 1 {
		args = append(args, "-F", "-e", words[0])
	} else {
		// One pattern, not an -e for each word: git looks for every -e again
		// after each match, which takes many times as long (issue #146).
		args = append(args, "-E", "-e", anyOf(words))
	}
	if g.Rev != "" {
		args = append(args, g.Rev)
	}
	args = append(append(args, "--", "."), excludes...)
	cmd := g.git(ctx, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	stopped := false
	rd := bufio.NewReaderSize(out, 64<<10)
	prefix := ""
	if g.Rev != "" {
		prefix = g.Rev + ":"
	}
	for {
		line, cut, err := readLine(rd, maxLine)
		if err != nil {
			break // the end; a failed git shows in Wait
		}
		// rev:path NUL line NUL text
		parts := strings.SplitN(line, "\x00", 3)
		if len(parts) != 3 {
			continue
		}
		n, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		if !each(Match{Path: strings.TrimPrefix(parts[0], prefix), Line: n, Text: parts[2], Cut: cut}) {
			stopped = true
			cancel()
			break
		}
	}
	err = cmd.Wait()
	if stopped {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 && stderr.Len() == 0 {
		return nil // no match
	}
	if err != nil && parent.Err() != nil {
		return fmt.Errorf("git grep: %w", parent.Err()) // killed: say why
	}
	if err != nil {
		return fmt.Errorf("git grep: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// maxGrepLine is how much of a matching line is kept: a bundle can be
// megabytes on one line.
const maxGrepLine = 1 << 20

// readLine reads up to the next newline, keeping about limit bytes; cut
// reports that there were more.
func readLine(r *bufio.Reader, limit int) (line string, cut bool, err error) {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(b) < limit {
			b = append(b, part...)
		} else if len(part) > 0 {
			cut = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && len(b) == 0 {
			return "", false, err
		}
		return strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), cut, nil
	}
}

// Paths lists the files at Rev, or the tracked files that are still in the
// working tree.
func (g *GitSearch) Paths(ctx context.Context) ([]string, error) {
	list := func(args ...string) ([]string, error) {
		out, err := g.git(ctx, args...).Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w", args[0], err)
		}
		return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), nil
	}
	if g.Rev != "" {
		return list("ls-tree", "-r", "-z", "--name-only", "--full-tree", g.Rev)
	}
	all, err := list("ls-files", "-z")
	if err != nil {
		return nil, err
	}
	gone, err := list("ls-files", "-z", "--deleted")
	if err != nil {
		return nil, err
	}
	missing := setOf(gone...)
	return slices.DeleteFunc(all, func(p string) bool { return missing[p] }), nil
}

// File reads a file at Rev (or from the working tree).
func (g *GitSearch) File(ctx context.Context, path string) ([]byte, error) {
	clean := filepath.ToSlash(filepath.Clean(path))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return nil, fmt.Errorf("path %q escapes the repository", path)
	}
	if g.Rev == "" {
		return os.ReadFile(filepath.Join(g.Dir, clean))
	}
	return g.git(ctx, "show", g.Rev+":"+clean).Output()
}

// FindGitSearch looks for a git checkout at dir that holds the PR's head
// commit, or else its base commit. atBase is true when only the base
// commit was found: files the PR changes are then out of date there. It
// returns nil and a note saying why when there is neither.
func FindGitSearch(ctx context.Context, dir, head, base string) (s *GitSearch, atBase bool, note string) {
	top, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil, false, "no git checkout in the working directory"
	}
	root := strings.TrimSpace(string(top))
	has := func(sha string) bool {
		if sha == "" {
			return false
		}
		return exec.CommandContext(ctx, "git", "-C", root, "cat-file", "-e", sha+"^{commit}").Run() == nil
	}
	switch {
	case has(head):
		return &GitSearch{Dir: root, Rev: head}, false, ""
	case has(base):
		return &GitSearch{Dir: root, Rev: base}, true, ""
	}
	return nil, false, "the git checkout in the working directory has neither the PR's head nor its base commit (fetch it, or check out the head commit)"
}

// GitSearchAt searches the commit sha of the checkout at dir, or returns nil
// when it isn't there.
func GitSearchAt(ctx context.Context, dir, sha string) CodeSearch {
	if sha == "" {
		return nil
	}
	top, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil
	}
	root := strings.TrimSpace(string(top))
	if exec.CommandContext(ctx, "git", "-C", root, "cat-file", "-e", sha+"^{commit}").Run() != nil {
		return nil
	}
	return &GitSearch{Dir: root, Rev: sha}
}

// MapSearch searches files held in memory (codereview eval, tests).
type MapSearch map[string][]byte

// Grep scans the files in path order.
func (m MapSearch) Grep(ctx context.Context, word string, limit int) ([]Match, bool, error) {
	return grepLimited(ctx, m, word, limit)
}

// GrepWords scans the files in path order.
func (m MapSearch) GrepWords(ctx context.Context, words []string, fold bool, each func(Match) bool) error {
	if len(words) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pat := `\b(?:` + anyOf(words) + `)\b`
	if fold {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(m))
	for p := range m {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if bytes.IndexByte(m[p], 0) >= 0 {
			continue
		}
		for i, l := range strings.Split(string(m[p]), "\n") {
			if re.MatchString(l) && !each(Match{Path: p, Line: i + 1, Text: l}) {
				return nil
			}
		}
	}
	return nil
}

// GrepAll scans the files in path order.
func (m MapSearch) GrepAll(ctx context.Context, words []string, fold bool, each func(Match) bool) error {
	return m.GrepWords(ctx, words, fold, each)
}

// Paths lists the files.
func (m MapSearch) Paths(context.Context) ([]string, error) {
	return slices.Sorted(maps.Keys(m)), nil
}

// File returns a file's content.
func (m MapSearch) File(_ context.Context, path string) ([]byte, error) {
	if b, ok := m[path]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}
