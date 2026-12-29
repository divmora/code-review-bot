package vcs

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// TokenSource yields a bearer token (static PAT or GitHub App installation).
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a fixed token.
type StaticToken string

func (s StaticToken) Token(context.Context) (string, error) {
	if s == "" {
		return "", fmt.Errorf("no GitHub token configured (set GITHUB_TOKEN or github.token / GitHub App credentials)")
	}
	return string(s), nil
}

// GitHubClient talks to the GitHub REST API (github.com or GHES).
type GitHubClient struct {
	r    *rest
	self selfCache // the token user's login; "" for an App or Actions token
	stateKey
}

// NewGitHub creates a client. apiURL is https://api.github.com or
// https://<ghes-host>/api/v3.
func NewGitHub(apiURL string, tokens TokenSource) *GitHubClient {
	return &GitHubClient{r: &rest{
		base:   strings.TrimRight(apiURL, "/"),
		hc:     &http.Client{Timeout: 60 * time.Second, CheckRedirect: sameHostRedirects},
		name:   "github",
		accept: "application/vnd.github+json",
		auth: func(ctx context.Context, req *http.Request) error {
			t, err := tokens.Token(ctx)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+t)
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
			return nil
		},
	}}
}

func (g *GitHubClient) Platform() string { return GitHub }

func repoPath(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func (g *GitHubClient) GetPR(ctx context.Context, ref Ref) (*PR, error) {
	var v struct {
		Title   string `json:"title"`
		Body    string `json:"body"`
		Draft   bool   `json:"draft"`
		State   string `json:"state"` // open, closed
		Merged  bool   `json:"merged"`
		HTMLURL string `json:"html_url"`
		Changed int    `json:"changed_files"`
		User    struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
	}
	if _, err := g.r.do(ctx, "GET", fmt.Sprintf("/repos/%s/pulls/%d", repoPath(ref.Repo), ref.Number), nil, &v); err != nil {
		return nil, err
	}
	state := v.State
	if v.Merged {
		state = StateMerged
	}
	return &PR{
		Ref: ref, Title: v.Title, Body: v.Body, Author: v.User.Login, Draft: v.Draft, URL: v.HTMLURL,
		BaseBranch: v.Base.Ref, HeadBranch: v.Head.Ref, BaseSHA: v.Base.SHA, HeadSHA: v.Head.SHA, State: state,
		ChangedFiles: strconv.Itoa(v.Changed),
	}, nil
}

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// pages follows Link: rel="next" pagination.
func (g *GitHubClient) pages(ctx context.Context, path string, each func(page []byte) error) error {
	next := path
	for i := 0; next != "" && i < 100; i++ {
		var raw []byte
		h, err := g.r.do(ctx, "GET", next, nil, &raw)
		if err != nil {
			return err
		}
		if err := each(raw); err != nil {
			return err
		}
		next = ""
		if m := linkNext.FindStringSubmatch(h.Get("Link")); m != nil {
			next = m[1]
		}
	}
	return nil
}

const (
	maxGitHubFiles   = 3000 // files listed of a PR
	maxGitHubCompare = 300  // files listed of a comparison
)

// ListFiles implements FileLister: GitHub lists at most 3000 files.
func (g *GitHubClient) ListFiles(ctx context.Context, pr *PR) (FileList, error) {
	files, err := g.Files(ctx, pr)
	l := FileList{Files: files}
	if err != nil {
		return l, err
	}
	total, _ := strconv.Atoi(pr.ChangedFiles)
	switch {
	case total > len(files):
		l.Incomplete = cutList("GitHub", pr.ChangedFiles, len(files))
	case len(files) >= maxGitHubFiles:
		l.Incomplete = fmt.Sprintf("GitHub lists at most %d changed files", maxGitHubFiles)
	}
	return l, nil
}

// Files lists the changed files, at most 3000 (see ListFiles).
func (g *GitHubClient) Files(ctx context.Context, pr *PR) ([]diff.File, error) {
	var out []diff.File
	err := g.pages(ctx, fmt.Sprintf("/repos/%s/pulls/%d/files?per_page=100", repoPath(pr.Repo), pr.Number), func(raw []byte) error {
		var page []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
			Status           string `json:"status"`
			Patch            string `json:"patch"`
			Changes          int    `json:"changes"`
		}
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, f := range page {
			df := diff.File{Path: f.Filename, OldPath: firstNonEmpty(f.PreviousFilename, f.Filename)}
			switch f.Status {
			case "added":
				df.Status = diff.Added
			case "removed":
				df.Status = diff.Deleted
			case "renamed":
				df.Status = diff.Renamed
			default:
				df.Status = diff.Modified
			}
			if f.Patch == "" && f.Changes > 0 {
				// GitHub omits patches for binary and very large files.
				df.Truncated = true
			}
			if f.Patch != "" {
				h, err := diff.ParsePatch(f.Patch)
				if err != nil {
					return fmt.Errorf("parse patch for %s: %w", f.Filename, err)
				}
				df.Hunks = h
			}
			out = append(out, df)
		}
		return nil
	})
	return out, err
}

func (g *GitHubClient) FileContent(ctx context.Context, pr *PR, path, ref string) ([]byte, error) {
	r := *g.r
	r.accept = "application/vnd.github.raw+json"
	var raw []byte
	escaped := make([]string, 0)
	for _, seg := range strings.Split(path, "/") {
		escaped = append(escaped, url.PathEscape(seg))
	}
	_, err := r.do(ctx, "GET", fmt.Sprintf("/repos/%s/contents/%s?ref=%s", repoPath(pr.Repo), strings.Join(escaped, "/"), url.QueryEscape(ref)), nil, &raw)
	return raw, err
}

// ChangedPaths fails when to doesn't build on from, as after a force-push.
// GitHub compares to with the merge base of the two commits, not with from:
// a file that only the dropped commits changed would be missing (issue #157).
func (g *GitHubClient) ChangedPaths(ctx context.Context, pr *PR, from, to string) ([]string, error) {
	var v struct {
		Status string `json:"status"` // of to against from: ahead, behind, diverged or identical
		Files  []struct {
			Filename string `json:"filename"`
		} `json:"files"`
	}
	if _, err := g.r.do(ctx, "GET", fmt.Sprintf("/repos/%s/compare/%s...%s?per_page=300", repoPath(pr.Repo), url.PathEscape(from), url.PathEscape(to)), nil, &v); err != nil {
		return nil, err
	}
	if v.Status != "ahead" && v.Status != "identical" {
		return nil, fmt.Errorf("%s does not build on %s (GitHub's comparison status: %q)", to, from, v.Status)
	}
	if len(v.Files) >= maxGitHubCompare {
		return nil, fmt.Errorf("%w: GitHub compares at most %d files", ErrFileListCut, maxGitHubCompare)
	}
	out := make([]string, 0, len(v.Files))
	for _, f := range v.Files {
		out = append(out, f.Filename)
	}
	return out, nil
}

// selfLogin is the token user's login, or "" when the token has no user
// (a GitHub App installation or the Actions GITHUB_TOKEN).
func (g *GitHubClient) selfLogin(ctx context.Context) string {
	login, _ := g.self.get(ctx, func(ctx context.Context) (string, error) {
		l, err := g.CurrentUser(ctx)
		if s := statusOf(err); s == http.StatusForbidden || s == http.StatusNotFound || s == http.StatusUnauthorized {
			return "", nil // no user: trust bot accounts only
		}
		return l, err
	})
	return login
}

func (g *GitHubClient) BotState(ctx context.Context, pr *PR) (*BotState, error) {
	st := &BotState{Fingerprints: map[string]bool{}}
	self := g.selfLogin(ctx)
	type comment struct {
		ID   int64    `json:"id"`
		Body string   `json:"body"`
		User ghAuthor `json:"user"`
	}
	var pick summaryPick
	err := g.pages(ctx, fmt.Sprintf("/repos/%s/issues/%d/comments?per_page=100", repoPath(pr.Repo), pr.Number), func(raw []byte) error {
		var page []comment
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, c := range page {
			if own := githubTrusted(self, c.User); isSummary(c.Body) && (own || g.signed(pr.Ref, c.Body)) {
				pick.offer(fmt.Sprint(c.ID), c.Body, own)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	pick.apply(st)
	type reply struct {
		to   int64
		body string
	}
	byID := map[int64]int{} // bot comment ID -> index in st.Comments
	var replies []reply
	err = g.pages(ctx, fmt.Sprintf("/repos/%s/pulls/%d/comments?per_page=100", repoPath(pr.Repo), pr.Number), func(raw []byte) error {
		var page []struct {
			ID           int64    `json:"id"`
			InReplyTo    int64    `json:"in_reply_to_id"`
			Body         string   `json:"body"`
			Path         string   `json:"path"`
			Line         *int     `json:"line"`
			OriginalLine *int     `json:"original_line"`
			User         ghAuthor `json:"user"`
		}
		if err := jsonUnmarshal(raw, &page); err != nil {
			return err
		}
		for _, c := range page {
			if !githubTrusted(self, c.User) && !g.signed(pr.Ref, c.Body) {
				if c.InReplyTo != 0 && c.User.Type != "Bot" {
					replies = append(replies, reply{c.InReplyTo, c.Body})
				}
				continue // only the bot's own comments, or signed ones (issue #21)
			}
			collectFingerprints(c.Body, st.Fingerprints)
			line := 0
			if c.Line != nil {
				line = *c.Line
			} else if c.OriginalLine != nil {
				line = *c.OriginalLine
			}
			if pc, ok := parsePosted(c.Path, line, c.Body); ok {
				byID[c.ID] = len(st.Comments)
				st.Comments = append(st.Comments, pc)
			}
		}
		return nil
	})
	for _, r := range replies {
		if i, ok := byID[r.to]; ok {
			st.Comments[i].addReply(r.body)
		}
	}
	return st, err
}

type ghReviewComment struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
}

func toGH(c Comment) ghReviewComment {
	side := "RIGHT"
	if c.OldSide {
		side = "LEFT"
	}
	gc := ghReviewComment{Path: c.Path, Body: c.Body, Line: c.Line, Side: side}
	if c.StartLine > 0 && c.StartLine < c.Line {
		gc.StartLine, gc.StartSide = c.StartLine, side
	}
	return gc
}

func (g *GitHubClient) PostInline(ctx context.Context, pr *PR, header string, comments []Comment) ([]Comment, error) {
	if len(comments) == 0 {
		return nil, nil
	}
	gcs := make([]ghReviewComment, len(comments))
	for i, c := range comments {
		c.Body = g.sign(pr.Ref, Sanitize(c.Body))
		gcs[i] = toGH(c)
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews", repoPath(pr.Repo), pr.Number)
	var review struct {
		ID int64 `json:"id"`
	}
	_, err := g.r.do(ctx, "POST", path, map[string]any{
		"commit_id": pr.HeadSHA, "event": "COMMENT", "body": header, "comments": gcs,
	}, &review)
	if err == nil {
		g.linkReviewComments(ctx, pr, review.ID, comments)
		return nil, nil
	}
	if statusOf(err) != http.StatusUnprocessableEntity {
		return nil, err
	}
	// One bad position fails the whole review; post one by one instead.
	var rejected []Comment
	single := fmt.Sprintf("/repos/%s/pulls/%d/comments", repoPath(pr.Repo), pr.Number)
	for i, c := range comments {
		body := map[string]any{"commit_id": pr.HeadSHA, "path": gcs[i].Path, "body": gcs[i].Body, "line": gcs[i].Line, "side": gcs[i].Side}
		if gcs[i].StartLine > 0 {
			body["start_line"], body["start_side"] = gcs[i].StartLine, gcs[i].StartSide
		}
		var posted struct {
			HTMLURL string `json:"html_url"`
		}
		if _, err := g.r.do(ctx, "POST", single, body, &posted); err != nil {
			if statusOf(err) == http.StatusUnprocessableEntity {
				rejected = append(rejected, c)
				continue
			}
			return rejected, err
		}
		comments[i].URL = posted.HTMLURL
	}
	return rejected, nil
}

// linkReviewComments sets URL on comments from the review's posted comments,
// matched by fingerprint. A failure only leaves the links out.
func (g *GitHubClient) linkReviewComments(ctx context.Context, pr *PR, reviewID int64, comments []Comment) {
	if reviewID == 0 {
		return
	}
	var got []struct {
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
	}
	path := fmt.Sprintf("/repos/%s/pulls/%d/reviews/%d/comments?per_page=100", repoPath(pr.Repo), pr.Number, reviewID)
	if _, err := g.r.do(ctx, "GET", path, nil, &got); err != nil {
		return
	}
	links := map[string]string{}
	for _, c := range got {
		if m := fpRe.FindStringSubmatch(c.Body); m != nil && c.HTMLURL != "" {
			links[m[1]] = c.HTMLURL
		}
	}
	for i := range comments {
		if u, ok := links[comments[i].Fingerprint]; ok {
			comments[i].URL = u
		}
	}
}

func (g *GitHubClient) UpsertSummary(ctx context.Context, pr *PR, st *BotState, body string) error {
	if st != nil && st.SummaryID != "" {
		_, err := g.r.do(ctx, "PATCH", fmt.Sprintf("/repos/%s/issues/comments/%s", repoPath(pr.Repo), st.SummaryID), map[string]string{"body": g.sign(pr.Ref, Sanitize(body))}, nil)
		if err == nil || statusOf(err) != http.StatusNotFound {
			return err
		}
	}
	return g.PostComment(ctx, pr, body)
}

func (g *GitHubClient) PostComment(ctx context.Context, pr *PR, body string) error {
	_, err := g.r.do(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/comments", repoPath(pr.Repo), pr.Number), map[string]string{"body": g.sign(pr.Ref, Sanitize(body))}, nil)
	return err
}

func (g *GitHubClient) React(ctx context.Context, pr *PR, commentID, emoji string) error {
	_, err := g.r.do(ctx, "POST", fmt.Sprintf("/repos/%s/issues/comments/%s/reactions", repoPath(pr.Repo), url.PathEscape(commentID)), map[string]string{"content": emoji}, nil)
	return err
}

// CurrentUser returns the login of the token's user.
func (g *GitHubClient) CurrentUser(ctx context.Context) (string, error) {
	var v struct {
		Login string `json:"login"`
	}
	if _, err := g.r.do(ctx, "GET", "/user", nil, &v); err != nil {
		return "", err
	}
	return v.Login, nil
}

func (g *GitHubClient) SetScoreLabels(ctx context.Context, pr *PR, scores []ScoreLabel) error {
	base := "/repos/" + repoPath(pr.Repo)
	var current []struct {
		Name string `json:"name"`
	}
	if _, err := g.r.do(ctx, "GET", fmt.Sprintf("%s/issues/%d/labels?per_page=100", base, pr.Number), nil, &current); err != nil {
		return err
	}
	names := make([]string, len(current))
	for i, l := range current {
		names[i] = l.Name
	}
	for _, stale := range staleScoreLabels(names, scores, GitHubScoreLabel) {
		if _, err := g.r.do(ctx, "DELETE", fmt.Sprintf("%s/issues/%d/labels/%s", base, pr.Number, url.PathEscape(stale)), nil, nil); err != nil && statusOf(err) != http.StatusNotFound {
			return fmt.Errorf("remove label %s: %w", stale, err)
		}
	}
	if len(scores) == 0 {
		return nil
	}
	var add []string
	for _, sc := range scores {
		name := GitHubScoreLabel(sc.Name, sc.Value)
		add = append(add, name)
		if _, err := g.r.do(ctx, "POST", base+"/labels", map[string]string{"name": name, "color": sc.Color}, nil); err != nil {
			if statusOf(err) != http.StatusUnprocessableEntity {
				return fmt.Errorf("create label %s: %w", name, err)
			}
			// It exists: give it the band colour (best effort).
			var l struct {
				Color string `json:"color"`
			}
			lp := base + "/labels/" + url.PathEscape(name)
			if _, err := g.r.do(ctx, "GET", lp, nil, &l); err == nil && !sameColor(l.Color, sc.Color) {
				_, _ = g.r.do(ctx, "PATCH", lp, map[string]string{"color": sc.Color}, nil)
			}
		}
	}
	_, err := g.r.do(ctx, "POST", fmt.Sprintf("%s/issues/%d/labels", base, pr.Number), map[string][]string{"labels": add}, nil)
	return err
}

func (g *GitHubClient) UpdatePR(ctx context.Context, pr *PR, title, description *string) error {
	body := map[string]string{}
	if title != nil {
		body["title"] = *title
	}
	if description != nil {
		body["body"] = *description
	}
	if len(body) == 0 {
		return nil
	}
	_, err := g.r.do(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repoPath(pr.Repo), pr.Number), body, nil)
	return err
}

func (g *GitHubClient) SetCommitStatus(ctx context.Context, pr *PR, sha string, st CommitStatus) error {
	state := map[string]string{StatusRunning: "pending", StatusSuccess: "success", StatusFailed: "failure", StatusCanceled: "error"}[st.State]
	if state == "" {
		return fmt.Errorf("unknown status %q", st.State)
	}
	body := map[string]string{"state": state, "context": CommitStatusName, "description": trimStatus(st.Description)}
	if st.TargetURL != "" {
		body["target_url"] = st.TargetURL
	}
	_, err := g.r.do(ctx, "POST", fmt.Sprintf("/repos/%s/statuses/%s", repoPath(pr.Repo), url.PathEscape(sha)), body, nil)
	return err
}
