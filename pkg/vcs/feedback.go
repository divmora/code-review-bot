package vcs

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// Feedback is what became of one of the bot's inline comments on a pull
// request: whether its lines changed afterwards, whether its thread was
// resolved, and how people answered it. A console reads it when the pull
// request closes to tell fixed findings from dismissed or ignored ones
// (code-review-console issue #179); the bot can use the same facts to
// resolve comments whose issue was fixed.
type Feedback struct {
	// Fingerprint identifies the finding (the comment's fingerprint tag).
	Fingerprint string `json:"fingerprint"`
	Path        string `json:"path"`
	// StartLine..Line is the commented range at Commit (StartLine is 0
	// for one line).
	StartLine int `json:"start_line,omitempty"`
	Line      int `json:"line"`
	// Commit is the head the comment was posted on ("" when unknown).
	Commit   string `json:"commit,omitempty"`
	URL      string `json:"url,omitempty"`
	Question bool   `json:"question,omitempty"`
	// Changed: the commented lines are no longer in the pull request's
	// head (edited, moved away or deleted). Nil when it can't be told: no
	// known commit, or the files couldn't be read.
	Changed *bool `json:"changed,omitempty"`
	// Resolved: the comment's thread is resolved. ResolvedKnown is false
	// when the code host didn't say.
	Resolved      bool `json:"resolved"`
	ResolvedKnown bool `json:"resolved_known"`
	// Replies are replies in the thread by anyone but the bot.
	Replies int `json:"replies"`
	// ThumbsUp and ThumbsDown count 👍 and 👎 reactions on the comment.
	// ReactionsKnown is false where the code host has none (Bitbucket).
	ThumbsUp       int  `json:"thumbs_up"`
	ThumbsDown     int  `json:"thumbs_down"`
	ReactionsKnown bool `json:"reactions_known"`
}

// FeedbackReader is a Client that can report Feedback (GitHub, GitLab and
// Bitbucket; not the local client).
type FeedbackReader interface {
	// Feedback lists the bot's inline comments on pr with what became of
	// them. pr.HeadSHA is the head to compare their lines with.
	Feedback(ctx context.Context, pr *PR) ([]Feedback, error)
}

// commitPrefix tags an inline comment with the head it was posted on,
// where the code host doesn't record it (Bitbucket).
const commitPrefix = "<!-- codereview:commit="

var commitRe = regexp.MustCompile(`<!-- codereview:commit=([0-9a-fA-F]{7,64}) -->`)

// CommitTag is embedded in inline comments the code host doesn't anchor
// to a commit.
func CommitTag(sha string) string { return commitPrefix + sha + " -->" }

func taggedCommit(body string) string {
	if m := commitRe.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

// fileLines reads files at commits once each, for markChanged.
type fileLines struct {
	c     Client
	pr    *PR
	cache map[[2]string]fileRead
}

type fileRead struct {
	lines   []string
	missing bool
	err     error
}

func (f *fileLines) get(ctx context.Context, path, ref string) fileRead {
	k := [2]string{path, ref}
	if r, ok := f.cache[k]; ok {
		return r
	}
	var r fileRead
	b, err := f.c.FileContent(ctx, f.pr, path, ref)
	switch {
	case errors.Is(err, ErrNotFound):
		r.missing = true
	case err != nil:
		r.err = err
	default:
		r.lines = strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	}
	f.cache[k] = r
	return r
}

// markChanged sets Changed on each comment with a known commit: whether
// the commented lines, as they were at that commit, are still somewhere
// in the head. A one-line comment looks at the line with its neighbours,
// so that a common line ("}") isn't found elsewhere by chance. Lines are
// compared without surrounding whitespace, so re-indenting isn't a change.
func markChanged(ctx context.Context, c Client, pr *PR, fbs []Feedback) {
	if pr.HeadSHA == "" {
		return
	}
	files := &fileLines{c: c, pr: pr, cache: map[[2]string]fileRead{}}
	for i := range fbs {
		fb := &fbs[i]
		if fb.Commit == "" || fb.Path == "" || fb.Line <= 0 {
			continue
		}
		if fb.Commit == pr.HeadSHA {
			changed := false
			fb.Changed = &changed
			continue
		}
		before := files.get(ctx, fb.Path, fb.Commit)
		if before.err != nil || before.missing {
			continue
		}
		after := files.get(ctx, fb.Path, pr.HeadSHA)
		if after.err != nil {
			continue
		}
		start, end := fb.StartLine, fb.Line
		if start <= 0 || start > end {
			start = end
		}
		if start == end {
			start, end = start-1, end+1 // with its neighbours
		}
		block := trimmedRange(before.lines, start, end)
		if blank(block) {
			continue
		}
		changed := after.missing || !containsBlock(trimmedAll(after.lines), block)
		fb.Changed = &changed
	}
}

// trimmedRange is lines start..end (1-based, clamped), trimmed.
func trimmedRange(lines []string, start, end int) []string {
	start, end = max(start, 1), min(end, len(lines))
	if start > end {
		return nil
	}
	return trimmedAll(lines[start-1 : end])
}

func trimmedAll(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimSpace(l)
	}
	return out
}

func blank(lines []string) bool {
	for _, l := range lines {
		if l != "" {
			return false
		}
	}
	return true
}

// containsBlock reports whether block appears in lines as consecutive lines.
func containsBlock(lines, block []string) bool {
	if len(block) == 0 {
		return true
	}
outer:
	for i := 0; i+len(block) <= len(lines); i++ {
		for k, b := range block {
			if lines[i+k] != b {
				continue outer
			}
		}
		return true
	}
	return false
}

var (
	_ FeedbackReader = (*GitHubClient)(nil)
	_ FeedbackReader = (*GitLabClient)(nil)
	_ FeedbackReader = (*BitbucketClient)(nil)
)
