package vcs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// A code host withholds the diff of a big file, even of a small change to it
// (issue #138). Such a diff is computed from the file's content at the two
// commits. A checkout can't be relied on for it: it often holds the head
// commit only.

const (
	maxWithheldFile = 20 << 20  // content larger than this isn't compared
	maxWithheldDiff = 200 << 10 // GitLab's own default limit for one file's diff
	// A deleted file is reviewed in parts, so more of it is of use.
	maxWithheldDeletion = 2 << 20
	withheldWorkers     = 6
	maxWithheldTotal    = 128 << 20 // all computed diffs together
)

// fillWithheld computes the hunks of the truncated files. A file it can't do
// that for stays truncated, with the reason in TruncatedWhy.
func fillWithheld(ctx context.Context, files []diff.File, base, head string, content func(ctx context.Context, path, ref string) ([]byte, error)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, withheldWorkers)
	var total atomic.Int64
	for i := range files {
		f := &files[i]
		if !f.Truncated || f.TruncatedWhy != "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := fillOne(ctx, f, base, head, &total, content); err != nil {
				f.TruncatedWhy = err.Error()
			}
		}()
	}
	wg.Wait()
}

func fillOne(ctx context.Context, f *diff.File, base, head string, total *atomic.Int64, content func(ctx context.Context, path, ref string) ([]byte, error)) error {
	if base == "" || head == "" {
		return errors.New("the commits to compare are unknown")
	}
	read := func(path, ref, side string) ([]byte, error) {
		b, err := content(ctx, path, ref)
		switch s := statusOf(err); {
		case errors.Is(err, ErrNotFound):
			return nil, fmt.Errorf("the %s file wasn't found", side)
		case s != 0:
			return nil, fmt.Errorf("reading the %s file failed with status %d", side, s)
		case err != nil:
			return nil, fmt.Errorf("reading the %s file failed", side)
		case len(b) > maxWithheldFile:
			return nil, fmt.Errorf("the %s file is over %d MB", side, maxWithheldFile>>20)
		}
		return b, nil
	}
	var before, after []byte
	var err error
	if f.Status != diff.Added {
		if before, err = read(firstNonEmpty(f.OldPath, f.Path), base, "old"); err != nil {
			return err
		}
	}
	if f.Status != diff.Deleted {
		if after, err = read(f.Path, head, "new"); err != nil {
			return err
		}
	}
	if bytes.IndexByte(before, 0) >= 0 || bytes.IndexByte(after, 0) >= 0 {
		f.Truncated, f.Binary = false, true
		return nil
	}
	patch, err := diffContents(ctx, before, after)
	if err != nil {
		return err
	}
	limit := maxWithheldDiff
	if f.Status == diff.Deleted {
		limit = maxWithheldDeletion
	}
	if len(patch) > limit {
		return fmt.Errorf("the change itself is over %d KB", limit>>10)
	}
	if total.Add(int64(len(patch))) > maxWithheldTotal {
		return fmt.Errorf("the withheld changes are over %d MB together", maxWithheldTotal>>20)
	}
	h, err := diff.ParsePatch(patch)
	if err != nil {
		return errors.New("the computed diff couldn't be read")
	}
	f.Hunks, f.Truncated = h, false
	return nil
}

// diffContents is the patch between two contents, from its first hunk on;
// "" when they are equal.
func diffContents(ctx context.Context, before, after []byte) (string, error) {
	if bytes.Equal(before, after) {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "codereview-diff-")
	if err != nil {
		return "", errors.New("no temporary folder to compare the files in")
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for name, b := range map[string][]byte{"old": before, "new": after} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return "", errors.New("the files to compare couldn't be written")
		}
	}
	// --no-index compares two files outside any repository. Its exit code
	// is 1 when they differ.
	cmd := exec.CommandContext(ctx, "git", "diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv", "--text", "--unified=3", "--", "old", "new")
	cmd.Dir = dir
	out, err := cmd.Output()
	var ee *exec.ExitError
	if err != nil && (!errors.As(err, &ee) || ee.ExitCode() != 1) {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("git isn't installed")
		}
		return "", errors.New("git diff failed")
	}
	i := strings.Index(string(out), "\n@@")
	if i < 0 {
		return "", errors.New("git diff showed no change")
	}
	return string(out[i+1:]), nil
}
