package vcs

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// BranchReader is implemented by clients that can resolve a branch of the
// PR's repository to its current commit. It is separate from Client so that
// other implementations keep working.
type BranchReader interface {
	// BranchHead returns the full SHA of the branch's latest commit in the
	// repository the PR targets, or ErrNotFound.
	BranchHead(ctx context.Context, pr *PR, branch string) (string, error)
}

var errNoHead = errors.New("the code host returned no commit for the branch")

func headSHA(sha string, err error) (string, error) {
	if err == nil && sha == "" {
		err = errNoHead
	}
	return sha, err
}

// escapeSegments escapes a branch name for a URL path, keeping its slashes.
func escapeSegments(name string) string {
	segs := strings.Split(name, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// BranchHead implements BranchReader.
func (g *GitHubClient) BranchHead(ctx context.Context, pr *PR, branch string) (string, error) {
	var v struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	_, err := g.r.do(ctx, "GET", "/repos/"+repoPath(pr.Repo)+"/git/ref/heads/"+escapeSegments(branch), nil, &v)
	return headSHA(v.Object.SHA, err)
}

// BranchHead implements BranchReader.
func (g *GitLabClient) BranchHead(ctx context.Context, pr *PR, branch string) (string, error) {
	var v struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	_, err := g.r.do(ctx, "GET", "/projects/"+proj(pr.Repo)+"/repository/branches/"+url.PathEscape(branch), nil, &v)
	return headSHA(v.Commit.ID, err)
}

// BranchHead implements BranchReader.
func (b *BitbucketClient) BranchHead(ctx context.Context, pr *PR, branch string) (string, error) {
	var v struct {
		Target struct {
			Hash string `json:"hash"`
		} `json:"target"`
	}
	_, err := b.r.do(ctx, "GET", b.repoPath(pr.Repo)+"/refs/branches/"+escapeSegments(branch), nil, &v)
	return headSHA(v.Target.Hash, err)
}
