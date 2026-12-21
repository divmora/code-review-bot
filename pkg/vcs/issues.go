package vcs

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Issues (issue #88): the bot picks the project's own labels for an issue,
// as it does for a pull request. Only GitLab and GitHub issues have labels;
// Bitbucket Cloud issues don't.

// IssueLabelsMarker leads the bot's label comment on an issue.
const IssueLabelsMarker = "<!-- codereview:issue-labels -->"

// ErrNotAnIssue is returned for an issue URL whose number is a pull
// request (GitHub serves both under /issues/N).
var ErrNotAnIssue = errors.New("not an issue")

// Issue is an issue's metadata.
type Issue struct {
	Ref
	Title  string
	Body   string
	Author string
	// State is open or closed.
	State  string
	URL    string
	Labels []string
	// DefaultBranch is the repository's default branch ("" for an empty
	// repository): the repository config is read there, since an issue
	// has no base commit.
	DefaultBranch string
}

// IssueBotState is the bot's label comment on an issue.
type IssueBotState struct {
	// CommentID is the comment the bot can edit ("" when there is none, or
	// it was written by an earlier token user: read, not edited).
	CommentID string
	Body      string
	// State is the JSON the bot stored in the comment.
	State []byte
}

// IssueLabeler reads an issue and sets its labels and the bot's comment.
// GitLab and GitHub implement it. The project's labels come from
// Labeler.AvailableLabels with a PR holding the issue's Ref.
type IssueLabeler interface {
	Labeler
	GetIssue(ctx context.Context, ref Ref) (*Issue, error)
	// IssueBotState finds the bot's label comment (nil fields without one).
	IssueBotState(ctx context.Context, ref Ref) (*IssueBotState, error)
	// UpsertIssueComment edits the bot's label comment, or posts one.
	UpsertIssueComment(ctx context.Context, ref Ref, st *IssueBotState, body string) error
	// EditIssueLabels adds and removes labels. Callers pass only labels
	// from AvailableLabels: both hosts would create a missing one.
	EditIssueLabels(ctx context.Context, ref Ref, add, remove []string) error
}

func isIssueLabels(body string) bool {
	return strings.HasPrefix(strings.TrimSpace(body), IssueLabelsMarker)
}

func parseIssueState(id, body string, own bool) *IssueBotState {
	st := &IssueBotState{Body: body}
	if own {
		st.CommentID = id
	}
	st.State = decodeState(body)
	return st
}

var (
	ghIssue   = regexp.MustCompile(`^/([^/]+)/([^/]+)/issues/(\d+)/?$`)
	glIssue   = regexp.MustCompile(`^/(.+?)/-/(?:issues|work_items)/(\d+)/?$`)
	bbIssuePs = regexp.MustCompile(`^/([^/]+)/([^/]+)/issues/(\d+)`)
)

// ParseIssueURL parses an issue's web URL: .../owner/repo/issues/N
// (GitHub) or .../group/project/-/issues/N (GitLab; /-/work_items/N too).
func ParseIssueURL(raw string) (Ref, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return Ref{}, fmt.Errorf("not a URL: %q", raw)
	}
	if m := glIssue.FindStringSubmatch(u.Path); m != nil {
		n, _ := strconv.Atoi(m[2])
		return Ref{Platform: GitLab, Host: u.Host, Repo: m[1], Number: n}, nil
	}
	if bbIssuePs.MatchString(u.Path) && (u.Host == "bitbucket.org" || u.Host == "www.bitbucket.org") {
		return Ref{}, errors.New("issues on Bitbucket Cloud have no labels")
	}
	if m := ghIssue.FindStringSubmatch(u.Path); m != nil {
		n, _ := strconv.Atoi(m[3])
		return Ref{Platform: GitHub, Host: u.Host, Repo: m[1] + "/" + m[2], Number: n}, nil
	}
	return Ref{}, fmt.Errorf("unrecognised issue URL %q (want .../owner/repo/issues/N or .../group/project/-/issues/N)", raw)
}

// ---- GitLab ----

func (g *GitLabClient) issuePath(ref Ref) string {
	return fmt.Sprintf("/projects/%s/issues/%d", proj(ref.Repo), ref.Number)
}

func (g *GitLabClient) GetIssue(ctx context.Context, ref Ref) (*Issue, error) {
	var v struct {
		Title       string   `json:"title"`
		Description string   `json:"description"`
		State       string   `json:"state"` // opened, closed
		WebURL      string   `json:"web_url"`
		Labels      []string `json:"labels"`
		Author      struct {
			Username string `json:"username"`
		} `json:"author"`
	}
	if _, err := g.r.do(ctx, "GET", g.issuePath(ref), nil, &v); err != nil {
		return nil, err
	}
	var p struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := g.r.do(ctx, "GET", "/projects/"+proj(ref.Repo), nil, &p); err != nil {
		return nil, fmt.Errorf("read the project: %w", err)
	}
	state := StateOpen
	if v.State == "closed" {
		state = StateClosed
	}
	return &Issue{
		Ref: ref, Title: v.Title, Body: v.Description, Author: v.Author.Username, State: state,
		URL: v.WebURL, Labels: v.Labels, DefaultBranch: p.DefaultBranch,
	}, nil
}

func (g *GitLabClient) IssueBotState(ctx context.Context, ref Ref) (*IssueBotState, error) {
	self, err := g.selfID(ctx)
	if err != nil {
		return nil, err
	}
	var found, foundOwn *IssueBotState
	err = g.pages(ctx, g.issuePath(ref)+"/notes?sort=asc", func(raw []byte) error {
		var page []glNote
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, n := range page {
			if n.System || !isIssueLabels(n.Body) {
				continue
			}
			own := strconv.FormatInt(n.Author.ID, 10) == self
			if !own && !g.signed(ref, n.Body) {
				continue // only the bot's own notes, or signed ones (issue #21)
			}
			st := parseIssueState(strconv.FormatInt(n.ID, 10), n.Body, own)
			if own {
				foundOwn = st
			} else {
				found = st
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if foundOwn != nil {
		return foundOwn, nil
	}
	if found != nil {
		return found, nil
	}
	return &IssueBotState{}, nil
}

func (g *GitLabClient) UpsertIssueComment(ctx context.Context, ref Ref, st *IssueBotState, body string) error {
	body = g.sign(ref, Sanitize(body))
	if st != nil && st.CommentID != "" {
		_, err := g.r.do(ctx, "PUT", g.issuePath(ref)+"/notes/"+url.PathEscape(st.CommentID), map[string]string{"body": body}, nil)
		if err == nil || !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	_, err := g.r.do(ctx, "POST", g.issuePath(ref)+"/notes", map[string]string{"body": body}, nil)
	return err
}

func (g *GitLabClient) EditIssueLabels(ctx context.Context, ref Ref, add, remove []string) error {
	if len(add)+len(remove) == 0 {
		return nil
	}
	body := map[string]string{}
	if len(add) > 0 {
		body["add_labels"] = strings.Join(add, ",")
	}
	if len(remove) > 0 {
		body["remove_labels"] = strings.Join(remove, ",")
	}
	_, err := g.r.do(ctx, "PUT", g.issuePath(ref), body, nil)
	return err
}

// ---- GitHub ----

func (g *GitHubClient) GetIssue(ctx context.Context, ref Ref) (*Issue, error) {
	var v struct {
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		State       string          `json:"state"` // open, closed
		HTMLURL     string          `json:"html_url"`
		Labels      []Label         `json:"labels"`
		PullRequest *map[string]any `json:"pull_request"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if _, err := g.r.do(ctx, "GET", fmt.Sprintf("/repos/%s/issues/%d", repoPath(ref.Repo), ref.Number), nil, &v); err != nil {
		return nil, err
	}
	if v.PullRequest != nil {
		return nil, fmt.Errorf("%s is a pull request (use codereview review): %w", ref, ErrNotAnIssue)
	}
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := g.r.do(ctx, "GET", "/repos/"+repoPath(ref.Repo), nil, &repo); err != nil {
		return nil, fmt.Errorf("read the repository: %w", err)
	}
	labels := make([]string, 0, len(v.Labels))
	for _, l := range v.Labels {
		labels = append(labels, l.Name)
	}
	state := StateOpen
	if v.State == "closed" {
		state = StateClosed
	}
	return &Issue{
		Ref: ref, Title: v.Title, Body: v.Body, Author: v.User.Login, State: state,
		URL: v.HTMLURL, Labels: labels, DefaultBranch: repo.DefaultBranch,
	}, nil
}

func (g *GitHubClient) IssueBotState(ctx context.Context, ref Ref) (*IssueBotState, error) {
	self := g.selfLogin(ctx)
	var found, foundOwn *IssueBotState
	err := g.pages(ctx, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repoPath(ref.Repo), ref.Number), func(raw []byte) error {
		var page []struct {
			ID   int64    `json:"id"`
			Body string   `json:"body"`
			User ghAuthor `json:"user"`
		}
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, c := range page {
			if !isIssueLabels(c.Body) {
				continue
			}
			own := githubTrusted(self, c.User)
			if !own && !g.signed(ref, c.Body) {
				continue
			}
			st := parseIssueState(fmt.Sprint(c.ID), c.Body, own)
			if own {
				foundOwn = st
			} else {
				found = st
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if foundOwn != nil {
		return foundOwn, nil
	}
	if found != nil {
		return found, nil
	}
	return &IssueBotState{}, nil
}

func (g *GitHubClient) UpsertIssueComment(ctx context.Context, ref Ref, st *IssueBotState, body string) error {
	body = g.sign(ref, Sanitize(body))
	if st != nil && st.CommentID != "" {
		_, err := g.r.do(ctx, "PATCH", fmt.Sprintf("/repos/%s/issues/comments/%s", repoPath(ref.Repo), url.PathEscape(st.CommentID)), map[string]string{"body": body}, nil)
		if err == nil || statusOf(err) != http.StatusNotFound {
			return err
		}
	}
	_, err := g.r.do(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", repoPath(ref.Repo), ref.Number), map[string]string{"body": body}, nil)
	return err
}

// EditIssueLabels uses the same endpoints as a pull request's labels.
func (g *GitHubClient) EditIssueLabels(ctx context.Context, ref Ref, add, remove []string) error {
	return g.EditLabels(ctx, &PR{Ref: ref}, add, remove)
}

// decodeState is the JSON in a body's state tag (nil without one).
func decodeState(body string) []byte {
	if m := stateRe.FindStringSubmatch(body); m != nil {
		if b, err := base64.StdEncoding.DecodeString(m[1]); err == nil {
			return b
		}
	}
	return nil
}
