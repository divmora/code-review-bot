package vcs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Bitbucket is the platform name for Bitbucket Cloud (bitbucket.org).
const Bitbucket = "bitbucket"

// BitbucketClient talks to the Bitbucket Cloud REST API 2.0.
//
// Bitbucket's Markdown escapes raw HTML, so the bot's hidden markers
// (<!-- codereview:... -->) and <details> sections are rewritten into
// Bitbucket-friendly Markdown on the way out and back on the way in. The
// rest of the bot keeps working with one marker format.
type BitbucketClient struct {
	r    *rest
	self selfCache // the token account's UUID
	stateKey
}

// BitbucketAuth holds one of the two supported credentials:
//   - Token: a repository, project or workspace access token (Bearer);
//   - Email + APIToken: an Atlassian account API token (Basic).
type BitbucketAuth struct {
	Token    string
	Email    string
	APIToken string
}

// NewBitbucket creates a client. apiURL defaults to https://api.bitbucket.org/2.0.
func NewBitbucket(apiURL string, auth BitbucketAuth) *BitbucketClient {
	if apiURL == "" {
		apiURL = "https://api.bitbucket.org/2.0"
	}
	return &BitbucketClient{r: &rest{
		base:   strings.TrimRight(apiURL, "/"),
		hc:     &http.Client{Timeout: 60 * time.Second, CheckRedirect: sameHostRedirects},
		name:   "bitbucket",
		accept: "application/json",
		auth: func(_ context.Context, req *http.Request) error {
			switch {
			case auth.Token != "":
				req.Header.Set("Authorization", "Bearer "+auth.Token)
			case auth.Email != "" && auth.APIToken != "":
				req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(auth.Email+":"+auth.APIToken)))
			default:
				return errors.New("no Bitbucket credentials: set BITBUCKET_TOKEN (access token) or BITBUCKET_EMAIL + BITBUCKET_API_TOKEN")
			}
			return nil
		},
	}}
}

func (b *BitbucketClient) Platform() string { return Bitbucket }

func (b *BitbucketClient) repoPath(repo string) string {
	ws, slug, _ := strings.Cut(repo, "/")
	return "/repositories/" + url.PathEscape(ws) + "/" + url.PathEscape(slug)
}

func (b *BitbucketClient) prPath(ref Ref) string {
	return fmt.Sprintf("%s/pullrequests/%d", b.repoPath(ref.Repo), ref.Number)
}

type bbCommitRef struct {
	Branch struct {
		Name string `json:"name"`
	} `json:"branch"`
	Commit struct {
		Hash string `json:"hash"`
	} `json:"commit"`
}

type bbPR struct {
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Draft       bool        `json:"draft"`
	State       string      `json:"state"`
	Source      bbCommitRef `json:"source"`
	Destination bbCommitRef `json:"destination"`
	Author      struct {
		Nickname    string `json:"nickname"`
		DisplayName string `json:"display_name"`
	} `json:"author"`
	Links struct {
		HTML struct {
			Href string `json:"href"`
		} `json:"html"`
	} `json:"links"`
}

func (b *BitbucketClient) GetPR(ctx context.Context, ref Ref) (*PR, error) {
	var v bbPR
	if _, err := b.r.do(ctx, "GET", b.prPath(ref), nil, &v); err != nil {
		return nil, err
	}
	// The PR object carries abbreviated hashes; statuses and comparisons
	// need the full SHA.
	head, err := b.fullHash(ctx, ref.Repo, v.Source.Commit.Hash)
	if err != nil {
		return nil, err
	}
	base, err := b.fullHash(ctx, ref.Repo, v.Destination.Commit.Hash)
	if err != nil {
		return nil, err
	}
	return &PR{
		Ref: ref, Title: v.Title, Body: fromBitbucketMarkdown(v.Description),
		Author: firstNonEmpty(v.Author.Nickname, v.Author.DisplayName), Draft: v.Draft,
		URL: v.Links.HTML.Href, BaseBranch: v.Destination.Branch.Name, HeadBranch: v.Source.Branch.Name,
		BaseSHA: base, HeadSHA: head,
		State: map[string]string{"OPEN": StateOpen, "MERGED": StateMerged, "DECLINED": StateClosed, "SUPERSEDED": StateClosed}[v.State],
	}, nil
}

func (b *BitbucketClient) fullHash(ctx context.Context, repo, short string) (string, error) {
	if len(short) >= 40 || short == "" {
		return short, nil
	}
	var v struct {
		Hash string `json:"hash"`
	}
	if _, err := b.r.do(ctx, "GET", b.repoPath(repo)+"/commit/"+url.PathEscape(short), nil, &v); err != nil {
		return "", fmt.Errorf("resolve commit %s: %w", short, err)
	}
	return v.Hash, nil
}

func (b *BitbucketClient) Files(ctx context.Context, pr *PR) ([]diff.File, error) {
	r := *b.r
	r.accept = "text/plain"
	var raw []byte
	if _, err := r.do(ctx, "GET", b.prPath(pr.Ref)+"/diff", nil, &raw); err != nil {
		return nil, err
	}
	return diff.ParseMulti(string(raw))
}

// ListFiles implements FileLister. A file that the diffstat has and the diff
// doesn't is listed without its diff (Truncated).
func (b *BitbucketClient) ListFiles(ctx context.Context, pr *PR) (FileList, error) {
	files, err := b.Files(ctx, pr)
	l := FileList{Files: files}
	if err != nil {
		return l, err
	}
	stats, err := b.diffstat(ctx, b.prPath(pr.Ref)+"/diffstat?pagelen=100")
	if err != nil {
		if ctx.Err() != nil {
			return l, ctx.Err()
		}
		l.Incomplete = "the bot couldn't check Bitbucket's diff against its list of changed files"
		if s := statusOf(err); s != 0 {
			l.Incomplete += fmt.Sprintf(" (status %d)", s)
		}
	}
	have := map[string]bool{}
	for _, f := range files {
		have[unquoteGitPath(f.Path)] = true
	}
	for _, s := range stats {
		f := diff.File{Path: s.path(), OldPath: s.path(), Status: diff.Modified, Truncated: true}
		if f.Path == "" || have[f.Path] {
			continue
		}
		switch {
		case s.Old == nil:
			f.Status = diff.Added
		case s.New == nil:
			f.Status = diff.Deleted
		case s.Old.Path != s.New.Path:
			f.Status, f.OldPath = diff.Renamed, s.Old.Path
		}
		l.Files = append(l.Files, f)
		l.Found++
	}
	return l, nil
}

// unquoteGitPath is the plain form of a path that git quoted in a diff
// because of its characters, such as "b/caf\303\251.go".
func unquoteGitPath(p string) string {
	u, err := strconv.Unquote(p)
	if err != nil {
		return p
	}
	if s, ok := strings.CutPrefix(u, "a/"); ok {
		return s
	}
	return strings.TrimPrefix(u, "b/")
}

func (b *BitbucketClient) FileContent(ctx context.Context, pr *PR, path, ref string) ([]byte, error) {
	r := *b.r
	r.accept = "*/*"
	escaped := make([]string, 0)
	for _, seg := range strings.Split(path, "/") {
		escaped = append(escaped, url.PathEscape(seg))
	}
	var raw []byte
	_, err := r.do(ctx, "GET", b.repoPath(pr.Repo)+"/src/"+url.PathEscape(ref)+"/"+strings.Join(escaped, "/"), nil, &raw)
	return raw, err
}

// pages follows Bitbucket's "next" links.
func (b *BitbucketClient) pages(ctx context.Context, path string, each func(values json.RawMessage) error) error {
	_, err := b.pagesCut(ctx, path, each)
	return err
}

// pagesCut is pages, and reports whether there were more than it reads.
func (b *BitbucketClient) pagesCut(ctx context.Context, path string, each func(values json.RawMessage) error) (cut bool, err error) {
	next := path
	for i := 0; next != "" && i < 100; i++ {
		var page struct {
			Values json.RawMessage `json:"values"`
			Next   string          `json:"next"`
		}
		if _, err := b.r.do(ctx, "GET", next, nil, &page); err != nil {
			return false, err
		}
		if err := each(page.Values); err != nil {
			return false, err
		}
		next = page.Next
	}
	return next != "", nil
}

type bbStatPath struct {
	Path string `json:"path"`
}

// bbStat is a changed file in a diffstat.
type bbStat struct {
	New *bbStatPath `json:"new"`
	Old *bbStatPath `json:"old"`
}

func (s bbStat) path() string {
	switch {
	case s.New != nil:
		return s.New.Path
	case s.Old != nil:
		return s.Old.Path
	}
	return ""
}

// diffstat reads all pages of a diffstat, or fails with ErrFileListCut and
// the files read so far.
func (b *BitbucketClient) diffstat(ctx context.Context, path string) ([]bbStat, error) {
	var out []bbStat
	cut, err := b.pagesCut(ctx, path, func(values json.RawMessage) error {
		var page []bbStat
		if err := json.Unmarshal(values, &page); err != nil {
			return err
		}
		out = append(out, page...)
		return nil
	})
	if err == nil && cut {
		err = ErrFileListCut
	}
	return out, err
}

func (b *BitbucketClient) ChangedPaths(ctx context.Context, pr *PR, from, to string) ([]string, error) {
	// topic=false compares the two commits directly, not via merge base.
	spec := url.PathEscape(to) + ".." + url.PathEscape(from)
	stats, err := b.diffstat(ctx, b.repoPath(pr.Repo)+"/diffstat/"+spec+"?topic=false&pagelen=100")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range stats {
		if p := s.path(); p != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

type bbComment struct {
	ID      int64 `json:"id"`
	Deleted bool  `json:"deleted"`
	User    struct {
		UUID string `json:"uuid"`
		Type string `json:"type"`
	} `json:"user"`
	Content struct {
		Raw string `json:"raw"`
	} `json:"content"`
	Inline *struct {
		Path string `json:"path"`
		To   *int   `json:"to"`
		From *int   `json:"from"`
	} `json:"inline"`
	Parent *struct {
		ID int64 `json:"id"`
	} `json:"parent"`
}

// selfUUID is the token account's UUID: only its comments are the bot's.
// It is "" for an access token, which has no account to read: then only
// bot accounts (app_user) are trusted, which participants are not.
func (b *BitbucketClient) selfUUID(ctx context.Context) (string, error) {
	return b.self.get(ctx, func(ctx context.Context) (string, error) {
		var v struct {
			UUID string `json:"uuid"`
		}
		_, err := b.r.do(ctx, "GET", "/user", nil, &v)
		if s := statusOf(err); s == http.StatusForbidden || s == http.StatusUnauthorized || s == http.StatusNotFound {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("read the token's account: %w", err)
		}
		return v.UUID, nil
	})
}

// bitbucketTrusted: a comment by the token's account, or, for an access
// token (self ""), by a bot account.
func bitbucketTrusted(self, uuid, typ string) bool {
	if self != "" {
		return uuid == self
	}
	return typ == "app_user"
}

func (b *BitbucketClient) BotState(ctx context.Context, pr *PR) (*BotState, error) {
	self, err := b.selfUUID(ctx)
	if err != nil {
		return nil, err
	}
	st := &BotState{Fingerprints: map[string]bool{}}
	var pick summaryPick
	type reply struct {
		to   int64
		body string
	}
	byID := map[int64]int{} // bot comment ID -> index in st.Comments
	var replies []reply
	err = b.pages(ctx, b.prPath(pr.Ref)+"/comments?pagelen=100", func(values json.RawMessage) error {
		var page []bbComment
		if err := json.Unmarshal(values, &page); err != nil {
			return err
		}
		for _, c := range page {
			if c.Deleted {
				continue
			}
			body := fromBitbucketMarkdown(c.Content.Raw)
			own := bitbucketTrusted(self, c.User.UUID, c.User.Type)
			if !own && !b.signed(pr.Ref, body) {
				if c.Parent != nil && c.User.Type != "app_user" {
					replies = append(replies, reply{c.Parent.ID, body})
				}
				continue // only the bot's own comments, or signed ones (issue #21)
			}
			if c.Inline == nil && isSummary(body) {
				pick.offer(fmt.Sprint(c.ID), body, own)
			}
			collectFingerprints(body, st.Fingerprints)
			if c.Inline != nil {
				line := 0
				if c.Inline.To != nil {
					line = *c.Inline.To
				} else if c.Inline.From != nil {
					line = *c.Inline.From
				}
				if pc, ok := parsePosted(c.Inline.Path, line, body); ok {
					byID[c.ID] = len(st.Comments)
					st.Comments = append(st.Comments, pc)
				}
			}
		}
		return nil
	})
	for _, r := range replies {
		if i, ok := byID[r.to]; ok {
			st.Comments[i].addReply(r.body)
		}
	}
	pick.apply(st)
	return st, err
}

func (b *BitbucketClient) bbContent(ref Ref, body string) map[string]string {
	return map[string]string{"raw": toBitbucketMarkdown(b.sign(ref, Sanitize(body)))}
}

func (b *BitbucketClient) PostInline(ctx context.Context, pr *PR, _ string, comments []Comment) ([]Comment, error) {
	var rejected []Comment
	for i, c := range comments {
		text := c.Body
		if pr.HeadSHA != "" {
			// Bitbucket doesn't say which commit a comment was made on:
			// Feedback needs it to tell whether the lines changed later.
			text = strings.TrimRight(text, "\n") + "\n\n" + CommitTag(pr.HeadSHA)
		}
		side := "to"
		if c.OldSide {
			side = "from"
		}
		body := map[string]any{
			"content": b.bbContent(pr.Ref, text),
			"inline":  map[string]any{"path": c.Path, side: c.Line},
		}
		var posted struct {
			Links struct {
				HTML struct {
					Href string `json:"href"`
				} `json:"html"`
			} `json:"links"`
		}
		if _, err := b.r.do(ctx, "POST", b.prPath(pr.Ref)+"/comments", body, &posted); err != nil {
			if s := statusOf(err); s == http.StatusBadRequest || s == http.StatusUnprocessableEntity {
				rejected = append(rejected, c)
				continue
			}
			return rejected, err
		}
		comments[i].URL = posted.Links.HTML.Href
	}
	return rejected, nil
}

func (b *BitbucketClient) UpsertSummary(ctx context.Context, pr *PR, st *BotState, body string) error {
	if st != nil && st.SummaryID != "" {
		_, err := b.r.do(ctx, "PUT", b.prPath(pr.Ref)+"/comments/"+url.PathEscape(st.SummaryID), map[string]any{"content": b.bbContent(pr.Ref, body)}, nil)
		if err == nil || !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return b.PostComment(ctx, pr, body)
}

func (b *BitbucketClient) PostComment(ctx context.Context, pr *PR, body string) error {
	_, err := b.r.do(ctx, "POST", b.prPath(pr.Ref)+"/comments", map[string]any{"content": b.bbContent(pr.Ref, body)}, nil)
	return err
}

// React is a no-op: Bitbucket Cloud has no emoji reactions on comments.
func (b *BitbucketClient) React(context.Context, *PR, string, string) error { return nil }

// SetScoreLabels is a no-op: Bitbucket Cloud pull requests have no labels.
// The scores are still shown in the summary comment and the build status.
func (b *BitbucketClient) SetScoreLabels(context.Context, *PR, []ScoreLabel) error { return nil }

func (b *BitbucketClient) UpdatePR(ctx context.Context, pr *PR, title, description *string) error {
	if title == nil && description == nil {
		return nil
	}
	// Bitbucket expects the title on every update.
	body := map[string]string{"title": pr.Title}
	if title != nil {
		body["title"] = *title
	}
	if description != nil {
		body["description"] = toBitbucketMarkdown(*description)
	}
	_, err := b.r.do(ctx, "PUT", b.prPath(pr.Ref), body, nil)
	return err
}

func (b *BitbucketClient) SetCommitStatus(ctx context.Context, pr *PR, sha string, st CommitStatus) error {
	state := map[string]string{StatusRunning: "INPROGRESS", StatusSuccess: "SUCCESSFUL", StatusFailed: "FAILED", StatusCanceled: "STOPPED"}[st.State]
	if state == "" {
		return fmt.Errorf("unknown status %q", st.State)
	}
	link := firstNonEmpty(st.TargetURL, pr.URL)
	if link == "" { // Bitbucket requires a URL on build statuses
		link = fmt.Sprintf("https://bitbucket.org/%s/pull-requests/%d", pr.Repo, pr.Number)
	}
	body := map[string]string{
		"key": CommitStatusName, "name": CommitStatusName, "state": state,
		"description": trimStatus(st.Description), "url": link,
	}
	_, err := b.r.do(ctx, "POST", b.repoPath(pr.Repo)+"/commit/"+url.PathEscape(sha)+"/statuses/build", body, nil)
	return err
}

// CurrentUser returns the authenticated account's nickname (user tokens),
// or an error for access tokens, which are not tied to a user.
func (b *BitbucketClient) CurrentUser(ctx context.Context) (string, error) {
	var v struct {
		Nickname string `json:"nickname"`
	}
	if _, err := b.r.do(ctx, "GET", "/user", nil, &v); err != nil {
		return "", err
	}
	return v.Nickname, nil
}

// ---- Markdown conversion ----

var (
	htmlMarker   = regexp.MustCompile(`<!-- (codereview:[^>]*?) -->`)
	linkMarker   = regexp.MustCompile(`(?m)^\[//\]: # \((codereview:[^)]*)\)$`)
	detailsOpen  = regexp.MustCompile(`(?s)<details>\s*<summary>(.*?)</summary>`)
	detailsClose = regexp.MustCompile(`</details>`)
	subTag       = regexp.MustCompile(`</?sub>`)
)

// toBitbucketMarkdown rewrites HTML the bot uses into Markdown Bitbucket
// renders: hidden markers become invisible link reference definitions on
// their own lines, <details> sections become bold headings.
func toBitbucketMarkdown(s string) string {
	s = htmlMarker.ReplaceAllString(s, "\n[//]: # ($1)\n")
	s = detailsOpen.ReplaceAllString(s, "**$1**\n")
	s = detailsClose.ReplaceAllString(s, "")
	s = subTag.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "<br>", " · ")
	s = strings.ReplaceAll(s, "> [!NOTE]\n", "> **Note**\n")
	// Collapse the blank lines the replacements leave behind.
	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(s) + "\n"
}

// fromBitbucketMarkdown turns markers back into the bot's standard form.
// The summary marker must lead the body again so isSummary still works.
func fromBitbucketMarkdown(s string) string {
	return strings.TrimLeft(linkMarker.ReplaceAllString(s, "<!-- $1 -->"), "\n")
}

var bbPRPath = regexp.MustCompile(`^/([^/]+)/([^/]+)/pull-requests/(\d+)`)
