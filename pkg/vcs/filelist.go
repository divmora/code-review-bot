package vcs

import (
	"context"
	"errors"
	"fmt"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Code hosts cut the list of changed files of a very large PR short: GitLab
// at its diff limits (files, lines or bytes), GitHub at 3000 files. A file
// missing from the list is neither reviewed nor reported as skipped, so a
// cut list must never pass as the whole change (issue #155).

// ErrFileListCut is returned by ChangedPaths when the code host lists only
// a part of the paths.
var ErrFileListCut = errors.New("the code host's list of changed files is incomplete")

// FileList is the changed files of a PR.
type FileList struct {
	Files []diff.File
	// Incomplete says why files are known to be missing from Files, or why
	// that couldn't be ruled out. "" when the list is complete.
	Incomplete string
	// Found counts the files that the code host left out of its list and
	// that were found another way. They are in Files.
	Found int
}

// FileLister is implemented by clients that can tell whether the list of
// changed files is complete. It is separate from Client so that other
// implementations keep working.
type FileLister interface {
	ListFiles(ctx context.Context, pr *PR) (FileList, error)
}

// ListFiles lists a PR's changed files. The list of a client that isn't a
// FileLister is taken to be complete.
func ListFiles(ctx context.Context, c Client, pr *PR) (FileList, error) {
	if l, ok := c.(FileLister); ok {
		return l.ListFiles(ctx, pr)
	}
	files, err := c.Files(ctx, pr)
	return FileList{Files: files}, err
}

// cutList is the reason for a list that is shorter than the PR.
func cutList(host, total string, listed int) string {
	return fmt.Sprintf("%s reports %s changed files but lists %d", host, total, listed)
}
