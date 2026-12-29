package vcs

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// GitLab has no API that lists every changed path of a large change on all
// versions. The folders of the two commits show them: a folder with the same
// ID on both sides is unchanged with all it holds, so only the folders that
// differ are read.

const (
	maxTreeRequests = 3000 // for one comparison
	treeWorkers     = 6
	treeTime        = 5 * time.Minute
	// maxFoundDiffs is how many of the files missing from GitLab's list get
	// their diff computed. The others are listed without one.
	maxFoundDiffs = 2000
)

type glTreeEntry struct {
	ID   string `json:"id"`
	Type string `json:"type"` // blob, tree or commit (a submodule)
	Path string `json:"path"`
	Mode string `json:"mode"`
}

// treeChange is a path that differs between two commits. before or after is
// "" where the path doesn't exist.
type treeChange struct {
	path          string
	before, after string // object IDs
}

func (c treeChange) status() diff.Status {
	switch {
	case c.before == "":
		return diff.Added
	case c.after == "":
		return diff.Deleted
	}
	return diff.Modified
}

// treeJob is a folder to compare, or to list with all it holds when only one
// commit has it.
type treeJob struct {
	path     string
	old, new bool
}

// treeWalk compares the folders of two commits.
type treeWalk struct {
	g        *GitLabClient
	repo     string
	from, to string
	requests atomic.Int32
}

// treeChanges lists every path that differs between two commits, by path.
func (g *GitLabClient) treeChanges(ctx context.Context, repo, from, to string) ([]treeChange, error) {
	if from == "" || to == "" {
		return nil, errors.New("the commits to compare are unknown")
	}
	ctx, cancel := context.WithTimeout(ctx, treeTime)
	defer cancel()
	w := &treeWalk{g: g, repo: repo, from: from, to: to}
	var out []treeChange
	for jobs := []treeJob{{old: true, new: true}}; len(jobs) > 0; {
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			next []treeJob
			fail error
		)
		sem := make(chan struct{}, treeWorkers)
		for _, j := range jobs {
			sem <- struct{}{}
			mu.Lock()
			failed := fail != nil
			mu.Unlock()
			if failed {
				break
			}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				changes, below, err := w.compare(ctx, j)
				mu.Lock()
				defer mu.Unlock()
				if err != nil && fail == nil {
					fail = err
				}
				out, next = append(out, changes...), append(next, below...)
			}()
		}
		wg.Wait()
		if fail != nil {
			return nil, fail
		}
		jobs = next
	}
	slices.SortFunc(out, func(a, b treeChange) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// compare returns the changed files of a folder and the folders below it
// that still have to be compared.
func (w *treeWalk) compare(ctx context.Context, j treeJob) (changes []treeChange, below []treeJob, err error) {
	var before, after map[string]glTreeEntry
	whole := !j.old || !j.new // everything in it was added or deleted
	if j.old {
		if before, err = w.list(ctx, w.from, j.path, whole); err != nil {
			return nil, nil, err
		}
	}
	if j.new {
		if after, err = w.list(ctx, w.to, j.path, whole); err != nil {
			return nil, nil, err
		}
	}
	for p, b := range before {
		a, both := after[p]
		switch {
		case both && a == b:
		case both && a.Type == "tree" && b.Type == "tree":
			below = append(below, treeJob{path: p, old: true, new: true})
		case b.Type != "tree" && both && a.Type != "tree":
			changes = append(changes, treeChange{p, b.ID, a.ID})
		case b.Type != "tree":
			changes = append(changes, treeChange{p, b.ID, ""})
		case !whole:
			below = append(below, treeJob{path: p, old: true})
		}
	}
	for p, a := range after {
		b, both := before[p]
		switch {
		case both && (b.Type == "tree") == (a.Type == "tree"): // done above
		case a.Type != "tree":
			changes = append(changes, treeChange{p, "", a.ID})
		case !whole:
			below = append(below, treeJob{path: p, new: true})
		}
	}
	return changes, below, nil
}

// list reads a folder at a commit, by path.
func (w *treeWalk) list(ctx context.Context, ref, dir string, recursive bool) (map[string]glTreeEntry, error) {
	q := url.Values{"ref": {ref}, "per_page": {"100"}}
	if dir != "" {
		q.Set("path", dir)
	}
	if recursive {
		q.Set("recursive", "true")
	}
	out := map[string]glTreeEntry{}
	for page := "1"; page != ""; {
		if w.requests.Add(1) > maxTreeRequests {
			return nil, errors.New("too many folders changed to compare them all")
		}
		q.Set("page", page)
		var entries []glTreeEntry
		h, err := w.g.r.do(ctx, "GET", fmt.Sprintf("/projects/%s/repository/tree?%s", proj(w.repo), q.Encode()), nil, &entries)
		if s := statusOf(err); s != 0 {
			return nil, fmt.Errorf("reading a folder failed with status %d", s)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, errors.New("comparing the folders took too long")
			}
			return nil, errors.New("reading a folder failed")
		}
		for _, e := range entries {
			out[e.Path] = e
		}
		page = h.Get("X-Next-Page")
	}
	return out, nil
}

// missingFiles are the changes that GitLab's list doesn't have, without
// their diffs (Truncated). A file moved as it is counts as a rename, as it
// does in GitLab's own list.
func missingFiles(listed []diff.File, changes []treeChange) []diff.File {
	have, renamed := map[string]bool{}, map[string]bool{}
	for _, f := range listed {
		have[f.Path] = true
		if f.Status == diff.Renamed {
			renamed[f.OldPath] = true
		}
	}
	var missing []treeChange
	deleted := map[string][]string{} // content ID -> paths
	for _, c := range changes {
		if have[c.path] || c.status() == diff.Deleted && renamed[c.path] {
			continue
		}
		missing = append(missing, c)
		if c.status() == diff.Deleted {
			deleted[c.before] = append(deleted[c.before], c.path)
		}
	}
	movedTo, moved := map[string]string{}, map[string]bool{}
	for _, c := range missing {
		if from := deleted[c.after]; c.status() == diff.Added && len(from) > 0 {
			movedTo[c.path], deleted[c.after] = from[0], from[1:]
			moved[from[0]] = true
		}
	}
	var out []diff.File
	for _, c := range missing {
		if moved[c.path] {
			continue
		}
		f := diff.File{Path: c.path, OldPath: c.path, Status: c.status(), Truncated: true}
		if from, ok := movedTo[c.path]; ok {
			f.OldPath, f.Status, f.Truncated = from, diff.Renamed, false
		}
		out = append(out, f)
	}
	return out
}
