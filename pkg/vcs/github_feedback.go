package vcs

import (
	"context"
	"fmt"
	"strings"
)

// Feedback reads the bot's review comments with their replies and
// reactions (REST), and whether their threads are resolved (GraphQL: REST
// doesn't say). A failed GraphQL call leaves ResolvedKnown false.
func (g *GitHubClient) Feedback(ctx context.Context, pr *PR) ([]Feedback, error) {
	self := g.selfLogin(ctx)
	type ghComment struct {
		ID                int64    `json:"id"`
		InReplyTo         int64    `json:"in_reply_to_id"`
		Body              string   `json:"body"`
		Path              string   `json:"path"`
		OriginalLine      *int     `json:"original_line"`
		OriginalStartLine *int     `json:"original_start_line"`
		OriginalCommit    string   `json:"original_commit_id"`
		HTMLURL           string   `json:"html_url"`
		User              ghAuthor `json:"user"`
		Reactions         struct {
			Up   int `json:"+1"`
			Down int `json:"-1"`
		} `json:"reactions"`
	}
	var out []Feedback
	byID := map[int64]int{} // bot comment ID -> index in out
	var replies []ghComment
	err := g.pages(ctx, fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100", repoPath(pr.Repo), pr.Number), func(raw []byte) error {
		var page []ghComment
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, c := range page {
			bot := githubTrusted(self, c.User) || g.signed(pr.Ref, c.Body)
			if c.InReplyTo != 0 {
				if !bot {
					replies = append(replies, c)
				}
				continue
			}
			if !bot || c.OriginalLine == nil {
				continue
			}
			pc, ok := parsePosted(c.Path, *c.OriginalLine, c.Body)
			if !ok {
				continue
			}
			fb := Feedback{Fingerprint: pc.Fingerprint, Path: c.Path, Line: *c.OriginalLine, Commit: c.OriginalCommit,
				URL: c.HTMLURL, Question: pc.Question, ThumbsUp: c.Reactions.Up, ThumbsDown: c.Reactions.Down, ReactionsKnown: true}
			if c.OriginalStartLine != nil && *c.OriginalStartLine < fb.Line {
				fb.StartLine = *c.OriginalStartLine
			}
			byID[c.ID] = len(out)
			out = append(out, fb)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, r := range replies {
		if i, ok := byID[r.InReplyTo]; ok {
			out[i].Replies++
		}
	}
	if len(out) > 0 {
		if resolved, err := g.resolvedThreads(ctx, pr); err == nil {
			for id, i := range byID {
				out[i].Resolved, out[i].ResolvedKnown = resolved[id], true
			}
		}
	}
	markChanged(ctx, g, pr, out)
	return out, nil
}

// graphqlURL is the GraphQL endpoint next to the REST base:
// https://api.github.com/graphql, or https://<ghes>/api/graphql.
func (g *GitHubClient) graphqlURL() string {
	if b, ok := strings.CutSuffix(g.r.base, "/api/v3"); ok {
		return b + "/api/graphql"
	}
	return g.r.base + "/graphql"
}

// resolvedThreads maps the first comment of each review thread (its REST
// ID) to whether the thread is resolved.
func (g *GitHubClient) resolvedThreads(ctx context.Context, pr *PR) (map[int64]bool, error) {
	owner, name, ok := strings.Cut(pr.Repo, "/")
	if !ok {
		return nil, fmt.Errorf("github: bad repository %q", pr.Repo)
	}
	const q = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $after) {
        nodes { isResolved comments(first: 1) { nodes { databaseId } } }
        pageInfo { hasNextPage endCursor }
      }
    }
  }
}`
	out := map[int64]bool{}
	var after *string
	for range 50 {
		var v struct {
			Data struct {
				Repository struct {
					PullRequest struct {
						ReviewThreads struct {
							Nodes []struct {
								IsResolved bool `json:"isResolved"`
								Comments   struct {
									Nodes []struct {
										DatabaseID int64 `json:"databaseId"`
									} `json:"nodes"`
								} `json:"comments"`
							} `json:"nodes"`
							PageInfo struct {
								HasNextPage bool   `json:"hasNextPage"`
								EndCursor   string `json:"endCursor"`
							} `json:"pageInfo"`
						} `json:"reviewThreads"`
					} `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		in := map[string]any{"query": q, "variables": map[string]any{"owner": owner, "name": name, "number": pr.Number, "after": after}}
		if _, err := g.r.do(ctx, "POST", g.graphqlURL(), in, &v); err != nil {
			return nil, err
		}
		if len(v.Errors) > 0 {
			return nil, fmt.Errorf("github graphql: %s", v.Errors[0].Message)
		}
		t := v.Data.Repository.PullRequest.ReviewThreads
		for _, n := range t.Nodes {
			if len(n.Comments.Nodes) > 0 {
				out[n.Comments.Nodes[0].DatabaseID] = n.IsResolved
			}
		}
		if !t.PageInfo.HasNextPage {
			return out, nil
		}
		c := t.PageInfo.EndCursor
		after = &c
	}
	return out, nil
}
