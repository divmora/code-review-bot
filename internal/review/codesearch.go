package review

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// CodeSearch finds code outside the diff for cross-file context (issue #69).
type CodeSearch interface {
	// Grep returns lines that contain word as a whole word, at most limit
	// of them; more reports that there were others.
	Grep(ctx context.Context, word string, limit int) (matches []Match, more bool, err error)
	// GrepFunc is Grep for the lines keep accepts; only those count towards
	// limit. fold ignores case. keep is called for one line at a time.
	GrepFunc(ctx context.Context, word string, fold bool, limit int, keep func(Match) bool) (matches []Match, more bool, err error)
	// File returns a file's content.
	File(ctx context.Context, path string) ([]byte, error)
}

// Match is one line Grep found.
type Match struct {
	Path string
	Line int
	Text string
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
	return cmd
}

// Grep runs git grep for word (fixed string, whole word, text files only).
func (g *GitSearch) Grep(ctx context.Context, word string, limit int) ([]Match, bool, error) {
	return g.GrepFunc(ctx, word, false, limit, nil)
}

// GrepFunc is Grep for the lines keep accepts (nil: every line).
func (g *GitSearch) GrepFunc(ctx context.Context, word string, fold bool, limit int, keep func(Match) bool) ([]Match, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	args := []string{"grep", "-n", "-z", "-I", "-w", "-F", "--no-color"}
	if fold {
		args = append(args, "-i")
	}
	args = append(args, "-e", word)
	if g.Rev != "" {
		args = append(args, g.Rev)
	}
	args = append(append(args, "--", "."), grepExcludes...)
	cmd := g.git(ctx, args...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	var matches []Match
	more := false
	rd := bufio.NewReaderSize(out, 64<<10)
	prefix := ""
	if g.Rev != "" {
		prefix = g.Rev + ":"
	}
	for {
		line, err := readLine(rd)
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
		m := Match{Path: strings.TrimPrefix(parts[0], prefix), Line: n, Text: parts[2]}
		if keep != nil && !keep(m) {
			continue
		}
		if len(matches) == limit {
			more = true
			cancel()
			break
		}
		matches = append(matches, m)
	}
	err = cmd.Wait()
	if more {
		return matches, true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 1 && stderr.Len() == 0 {
		return nil, false, nil // no match
	}
	if err != nil {
		return nil, false, fmt.Errorf("git grep: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return matches, false, nil
}

// maxGrepLine is how much of a matching line is kept: a bundle can be
// megabytes on one line.
const maxGrepLine = 1 << 20

// readLine reads up to the next newline, keeping at most maxGrepLine bytes.
func readLine(r *bufio.Reader) (string, error) {
	var b []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(b) < maxGrepLine {
			b = append(b, part...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && len(b) == 0 {
			return "", err
		}
		return strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), nil
	}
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

// MapSearch searches files held in memory (codereview eval, tests).
type MapSearch map[string][]byte

// Grep scans the files in path order.
func (m MapSearch) Grep(ctx context.Context, word string, limit int) ([]Match, bool, error) {
	return m.GrepFunc(ctx, word, false, limit, nil)
}

// GrepFunc is Grep for the lines keep accepts (nil: every line).
func (m MapSearch) GrepFunc(_ context.Context, word string, fold bool, limit int, keep func(Match) bool) ([]Match, bool, error) {
	pat := `\b` + regexp.QuoteMeta(word) + `\b`
	if fold {
		pat = "(?i)" + pat
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, false, err
	}
	paths := make([]string, 0, len(m))
	for p := range m {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var out []Match
	for _, p := range paths {
		if bytes.IndexByte(m[p], 0) >= 0 {
			continue
		}
		for i, l := range strings.Split(string(m[p]), "\n") {
			hit := Match{Path: p, Line: i + 1, Text: l}
			if !re.MatchString(l) || keep != nil && !keep(hit) {
				continue
			}
			if len(out) == limit {
				return out, true, nil
			}
			out = append(out, hit)
		}
	}
	return out, false, nil
}

// File returns a file's content.
func (m MapSearch) File(_ context.Context, path string) ([]byte, error) {
	if b, ok := m[path]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}
