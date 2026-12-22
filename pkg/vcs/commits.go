package vcs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Commit is one commit of a pull/merge request.
type Commit struct {
	SHA     string `json:"sha"`
	Message string `json:"message"` // subject and body
	// Merge: the commit has more than one parent (a branch merged in).
	Merge bool `json:"merge,omitempty"`
}

// CommitLister is implemented by clients that can list a PR's commits. It
// is separate from Client so that other implementations keep working.
type CommitLister interface {
	// Commits returns the PR's commits, oldest first.
	Commits(ctx context.Context, pr *PR) ([]Commit, error)
}

// Commits implements CommitLister. GitHub lists at most 250 commits.
func (g *GitHubClient) Commits(ctx context.Context, pr *PR) ([]Commit, error) {
	var out []Commit
	err := g.pages(ctx, fmt.Sprintf("/repos/%s/pulls/%d/commits?per_page=100", repoPath(pr.Repo), pr.Number), func(raw []byte) error {
		var page []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
			Parents []struct{} `json:"parents"`
		}
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, c := range page {
			out = append(out, Commit{SHA: c.SHA, Message: c.Commit.Message, Merge: len(c.Parents) > 1})
		}
		return nil
	})
	return out, err
}

// Commits implements CommitLister.
func (g *GitLabClient) Commits(ctx context.Context, pr *PR) ([]Commit, error) {
	var out []Commit
	err := g.pages(ctx, g.mrPath(pr.Ref)+"/commits", func(raw []byte) error {
		var page []struct {
			ID        string   `json:"id"`
			Message   string   `json:"message"`
			ParentIDs []string `json:"parent_ids"`
		}
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, c := range page {
			// This endpoint leaves parent_ids empty on some versions, so
			// a merge is also recognised by git's own message.
			merge := len(c.ParentIDs) > 1 || strings.HasPrefix(c.Message, "Merge branch '") || strings.HasPrefix(c.Message, "Merge remote-tracking branch '")
			out = append(out, Commit{SHA: c.ID, Message: c.Message, Merge: merge})
		}
		return nil
	})
	slices.Reverse(out) // listed newest first
	return out, err
}

// Commits implements CommitLister.
func (b *BitbucketClient) Commits(ctx context.Context, pr *PR) ([]Commit, error) {
	var out []Commit
	err := b.pages(ctx, b.prPath(pr.Ref)+"/commits?pagelen=100", func(values json.RawMessage) error {
		var page []struct {
			Hash    string     `json:"hash"`
			Message string     `json:"message"`
			Parents []struct{} `json:"parents"`
		}
		if err := json.Unmarshal(values, &page); err != nil {
			return err
		}
		for _, c := range page {
			out = append(out, Commit{SHA: c.Hash, Message: c.Message, Merge: len(c.Parents) > 1})
		}
		return nil
	})
	slices.Reverse(out) // listed newest first
	return out, err
}
