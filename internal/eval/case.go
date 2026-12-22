// Package eval measures review quality: it runs the review pipeline
// (review, verification, filters; nothing is posted) over a benchmark of
// diffs with known issues and scores the findings per model.
//
// A case is a directory:
//
//	case.yaml   title, description, commits, language, expected and acceptable issues
//	diff.patch  a unified diff (git diff output)
//	files/      optional: full post-change files, sent as context like a real review
//
// Expected issues are the bugs a good reviewer must report. Acceptable
// issues are real but minor points that are neither required nor counted
// as false positives. A case with no expected issues is a clean diff and
// measures false positives.
package eval

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// builtin is the bundled benchmark. It lives in testdata so the go tool
// doesn't build or vet its (deliberately buggy) Go files.
//
//go:embed all:testdata
var builtin embed.FS

// Builtin returns the bundled benchmark as a file system rooted at its cases.
func Builtin() fs.FS {
	sub, err := fs.Sub(builtin, "testdata")
	if err != nil {
		panic(err) // the directory is embedded at build time
	}
	return sub
}

// Issue is a known issue in a case.
type Issue struct {
	ID        string `yaml:"id" json:"id"`
	Path      string `yaml:"path" json:"path"`
	StartLine int    `yaml:"start_line" json:"start_line"`
	EndLine   int    `yaml:"end_line,omitempty" json:"end_line,omitempty"`
	// Categories a matching finding may have; empty accepts any.
	Categories []string `yaml:"categories,omitempty" json:"categories,omitempty"`
	Note       string   `yaml:"note,omitempty" json:"note,omitempty"`
}

func (i Issue) end() int { return max(i.EndLine, i.StartLine) }

// Case is one benchmark entry.
type Case struct {
	Name        string `yaml:"-" json:"name"` // directory path
	Title       string `yaml:"title" json:"title"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	// Commits are the messages of the PR's commits, oldest first.
	Commits    []string `yaml:"commits,omitempty" json:"commits,omitempty"`
	Language   string   `yaml:"language,omitempty" json:"language,omitempty"`
	Expect     []Issue  `yaml:"expect,omitempty" json:"expect,omitempty"`
	Acceptable []Issue  `yaml:"acceptable,omitempty" json:"acceptable,omitempty"`

	Files []diff.File       `yaml:"-" json:"-"`
	Patch string            `yaml:"-" json:"-"`
	Full  map[string][]byte `yaml:"-" json:"-"` // files/ contents by path
	Src   string            `yaml:"-" json:"-"` // where the case was loaded from
}

// Clean reports whether the case has no expected issues.
func (c *Case) Clean() bool { return len(c.Expect) == 0 }

// Content returns a post-change file from files/, for review context.
func (c *Case) Content(p string) ([]byte, error) {
	if b, ok := c.Full[p]; ok {
		return b, nil
	}
	return nil, fs.ErrNotExist
}

// Load reads every case under root in fsys: each directory that holds a
// case.yaml. src labels the source in errors and reports ("builtin" or a
// directory path).
func Load(fsys fs.FS, src string) ([]*Case, error) {
	var cases []*Case
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "case.yaml" {
			return nil
		}
		dir := path.Dir(p)
		c, err := loadCase(fsys, dir)
		if err != nil {
			return fmt.Errorf("%s: case %s: %w", src, dir, err)
		}
		c.Src = src
		cases = append(cases, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].Name < cases[j].Name })
	return cases, nil
}

// LoadDir loads the cases under a directory on disk.
func LoadDir(dir string) ([]*Case, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	return Load(os.DirFS(dir), dir)
}

func loadCase(fsys fs.FS, dir string) (*Case, error) {
	raw, err := fs.ReadFile(fsys, path.Join(dir, "case.yaml"))
	if err != nil {
		return nil, err
	}
	c := &Case{Name: dir, Full: map[string][]byte{}}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("case.yaml: %w", err)
	}
	c.Name = dir
	patch, err := fs.ReadFile(fsys, path.Join(dir, "diff.patch"))
	if err != nil {
		return nil, err
	}
	c.Patch = string(patch)
	c.Files, err = diff.ParseMulti(c.Patch)
	if err != nil {
		return nil, fmt.Errorf("diff.patch: %w", err)
	}
	if len(c.Files) == 0 {
		return nil, errors.New("diff.patch has no file changes")
	}
	filesDir := path.Join(dir, "files")
	if _, err := fs.Stat(fsys, filesDir); err == nil {
		err := fs.WalkDir(fsys, filesDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return err
			}
			c.Full[strings.TrimPrefix(p, filesDir+"/")] = b
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	return c, nil
}

// issueLines are the lines a finding on f can have: the ones the diff adds
// or, in a file it only removes lines from, the old lines of a deleted file
// or the lines shown around the removal.
func issueLines(f *diff.File) map[int]bool {
	if f.AddedCount() > 0 {
		return f.AddedLines()
	}
	out := map[int]bool{}
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if f.RemovedOnly() {
				out[l.OldNo] = true
			} else if l.NewNo > 0 {
				out[l.NewNo] = true
			}
		}
	}
	return out
}

// check validates the case: titles, unique ids, and every issue anchored
// on lines the engine can keep findings on (see issueLines).
func (c *Case) check() error {
	if strings.TrimSpace(c.Title) == "" {
		return errors.New("case.yaml: title is required")
	}
	byPath := map[string]*diff.File{}
	for i := range c.Files {
		byPath[c.Files[i].Path] = &c.Files[i]
	}
	ids := map[string]bool{}
	for _, list := range [][]Issue{c.Expect, c.Acceptable} {
		for i := range list {
			is := &list[i]
			if is.ID == "" {
				return fmt.Errorf("issue %d (%s): id is required", i+1, is.Path)
			}
			if ids[is.ID] {
				return fmt.Errorf("issue %s: duplicate id", is.ID)
			}
			ids[is.ID] = true
			f, ok := byPath[is.Path]
			if !ok {
				return fmt.Errorf("issue %s: %s is not in diff.patch", is.ID, is.Path)
			}
			if is.StartLine <= 0 || (is.EndLine != 0 && is.EndLine < is.StartLine) {
				return fmt.Errorf("issue %s: bad line range %d-%d", is.ID, is.StartLine, is.EndLine)
			}
			lines := issueLines(f)
			touches := false
			for l := is.StartLine; l <= is.end(); l++ {
				touches = touches || lines[l]
			}
			if !touches {
				return fmt.Errorf("issue %s: lines %d-%d of %s are not added by the diff", is.ID, is.StartLine, is.end(), is.Path)
			}
			for j, cat := range is.Categories {
				is.Categories[j] = strings.ToLower(strings.TrimSpace(cat))
				if !slices.Contains(categories, is.Categories[j]) {
					return fmt.Errorf("issue %s: unknown category %q (want one of %s)", is.ID, cat, strings.Join(categories, ", "))
				}
			}
		}
	}
	return nil
}

// categories the engine assigns (review.normCategory).
var categories = []string{"bug", "security", "performance", "reliability", "maintainability", "style", "docs", "tests"}

// Filter keeps the cases whose name contains any of the patterns (all when
// none are given).
func Filter(cases []*Case, patterns []string) []*Case {
	if len(patterns) == 0 {
		return cases
	}
	var out []*Case
	for _, c := range cases {
		for _, p := range patterns {
			if strings.Contains(c.Name, p) {
				out = append(out, c)
				break
			}
		}
	}
	return out
}
