package review

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Titles (issue #166): a generated title keeps the current one's draft marker
// and ticket keys, in code rather than by prompt. In apply mode only a title
// that says nothing is replaced, and at most once per PR.

// TitleChange is a title the bot set.
type TitleChange struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Placeholder: the author asked for it, rather than title.mode apply.
	Placeholder bool `json:"placeholder,omitempty"`
}

const (
	maxGeneratedTitle = 100 // of the model's title
	maxTitle          = 255 // GitLab's limit; GitHub's is 256
)

var (
	// draftRe: GitLab reads a leading "Draft:", "[Draft]" or "(Draft)" as the
	// MR's draft state; people write WIP the same way.
	draftRe = regexp.MustCompile(`(?i)^\s*(?:(?:\[(?:draft|wip)\]|\((?:draft|wip)\)|(?:draft|wip):)\s*)+`)
	// maybeKeyRe is what may be a ticket key the pattern doesn't know.
	maybeKeyRe = regexp.MustCompile(`(?i)[a-z][a-z0-9]*-\d+`)
)

// splitDraft cuts the draft marker off a title.
func splitDraft(title string) (marker, rest string) {
	marker = draftRe.FindString(title)
	return strings.TrimSpace(marker), strings.TrimSpace(title[len(marker):])
}

// cutRunes is s cut to n characters.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}

// KeepTitleParts puts what a new title must keep of the current one into the
// generated one: the draft marker and the ticket keys, in front when that is
// where the current title has them, else at the end. With TicketFromBranch, a
// title without a key gets the source branch's.
func KeepTitleParts(current, suggested, branch string, tc config.Title) string {
	// The model may repeat the marker: only the current title decides.
	_, suggested = splitDraft(suggested)
	if suggested == "" {
		return ""
	}
	marker, cur := splitDraft(current)
	at := tc.Tickets(cur)
	var keys []string
	for _, m := range at {
		if k := cur[m[0]:m[1]]; !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	lead := leadingKeys(cur, at)
	if len(keys) == 0 && tc.TicketFromBranch != nil && *tc.TicketFromBranch {
		if b := tc.Tickets(branch); len(b) > 0 {
			lead = branch[b[0][0]:b[0][1]]
			keys = []string{lead}
		}
	}
	var missing []string
	for _, k := range keys {
		if !hasKey(suggested, k) {
			missing = append(missing, k)
		}
	}
	front, back := "", ""
	if len(missing) == len(keys) && lead != "" {
		front = lead + " "
		missing = slices.DeleteFunc(missing, func(k string) bool { return hasKey(lead, k) })
	}
	if len(missing) > 0 {
		back = " (" + strings.Join(missing, ", ") + ")"
	}
	if marker != "" {
		front = marker + " " + front
	}
	room := maxTitle - utf8.RuneCountInString(front+back)
	return front + cutRunes(suggested, max(room, 20)) + back
}

// leadingKeys is the start of a title made up of ticket keys, as written:
// "ABC-1:", "[ABC-1]", "ABC-1, ABC-2 -".
func leadingKeys(title string, keys [][]int) string {
	const around = " []():;,|/&+-–—_#"
	end := 0
	for _, k := range keys {
		if strings.Trim(title[end:k[0]], around) != "" {
			break
		}
		end = k[1]
	}
	if end == 0 {
		return ""
	}
	rest := title[end:]
	rest = rest[:len(rest)-len(strings.TrimLeft(rest, " ]):;|-–—_"))]
	if !strings.Contains(rest, " ") && end+len(rest) < len(title) {
		rest = strings.TrimRight(rest, "-–—_") // ABC-1-fix-login
	}
	return strings.TrimSpace(title[:end] + rest)
}

// hasKey reports whether a title names a ticket key (not ABC-12 in ABC-123).
func hasKey(title, key string) bool {
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		i := strings.Index(title[from:], key)
		if i < 0 {
			return false
		}
		i += from
		before, _ := utf8.DecodeLastRuneInString(title[:i])
		after, _ := utf8.DecodeRuneInString(title[i+len(key):])
		if !word(before) && !word(after) {
			return true
		}
		from = i + 1
	}
}

// emptyWords say nothing about a change on their own. WIP isn't one: it is a
// marker (auto_review.ignore_title_keywords).
var emptyWords = setOf("a", "an", "the", "and", "some", "few", "more", "small", "minor", "misc", "various", "new", "final", "latest",
	"change", "changes", "changed", "fix", "fixes", "fixed", "fixing", "bug", "bugs", "bugfix", "bugfixes", "hotfix", "hotfixes", "issue", "issues",
	"update", "updates", "updated", "patch", "commit", "commits", "code", "feat", "feature", "chore", "refactor", "test", "temp", "tmp", "pr", "mr")

// saysNothing reports a title with only empty words, numbers and ticket keys.
func saysNothing(title string, tc config.Title) bool {
	at := tc.Tickets(title)
	for i := len(at) - 1; i >= 0; i-- {
		title = title[:at[i][0]] + " " + title[at[i][1]:]
	}
	for _, w := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if !emptyWords[w] && strings.Trim(w, "0123456789") != "" {
			return false
		}
	}
	return true
}

// lettersOnly makes "Feature/add login", "feature/add-login" the same.
func lettersOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// isBranchName reports whether a title is the source branch's name, whole or
// after its last slash.
func isBranchName(title, branch string) bool {
	t := lettersOnly(title)
	return t != "" && (t == lettersOnly(branch) || t == lettersOnly(branch[strings.LastIndex(branch, "/")+1:]))
}

// useless reports whether apply mode may replace a title. A branch name
// written as words can be a fine title ("Add login rate limit"), so that one
// must be inaccurate too.
func useless(title, branch string, accurate bool, tc config.Title) bool {
	_, title = splitDraft(title)
	if saysNothing(title, tc) {
		return true
	}
	return isBranchName(title, branch) && (!strings.Contains(title, " ") || !accurate)
}

// losesKey reports a new title without something in the branch's name that
// may be a ticket key the pattern doesn't match (abc-123).
func losesKey(branch, next string, tc config.Title) bool {
	return tc.TicketPattern != config.NoTicketPattern && slices.ContainsFunc(maybeKeyRe.FindAllString(branch, -1), func(k string) bool {
		return !strings.Contains(strings.ToLower(next), strings.ToLower(k))
	})
}

// NewTitle decides whether to replace the PR's title: always for the
// placeholder (case-insensitive), and in apply mode for one that says nothing.
// pr is the PR as reviewed and fresh as it is now; set is the title the bot
// set on this PR before ("" for none), after which the title is a person's.
func NewTitle(res *Result, pr, fresh *vcs.PR, rc config.RepoConfig, placeholder, set string) *TitleChange {
	if res.SuggestedTitle == "" || len(res.Reviewed) == 0 {
		return nil
	}
	cur, asked := cutPlaceholder(fresh.Title, placeholder)
	next := KeepTitleParts(cur, res.SuggestedTitle, fresh.HeadBranch, rc.Title)
	if next == "" || next == fresh.Title {
		return nil
	}
	if asked {
		return &TitleChange{From: fresh.Title, To: next, Placeholder: true}
	}
	switch {
	case rc.Title.ModeFor(fresh.BaseBranch) != config.TitleApply, set != "", fresh.Title != pr.Title,
		fresh.State == vcs.StateMerged, fresh.State == vcs.StateClosed,
		!useless(cur, fresh.HeadBranch, res.TitleAccurate, rc.Title):
		return nil
	case isBranchName(cur, fresh.HeadBranch) && losesKey(fresh.HeadBranch, next, rc.Title):
		return nil
	}
	// "wipe" contains WIP: such a title would stop the automatic reviews.
	for _, k := range rc.AutoReview.IgnoreTitleKeywords {
		if k = strings.ToLower(k); k != "" && strings.Contains(strings.ToLower(next), k) != strings.Contains(strings.ToLower(cur), k) {
			return nil
		}
	}
	return &TitleChange{From: fresh.Title, To: next}
}

// cutPlaceholder removes the placeholder from a title, and reports whether
// it was there.
func cutPlaceholder(title, placeholder string) (string, bool) {
	if placeholder == "" {
		return title, false
	}
	re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(placeholder))
	return strings.TrimSpace(re.ReplaceAllString(title, " ")), re.MatchString(title)
}

// titleLine is the summary's line about the title ("" for none).
func (res *Result) titleLine(placeholder string) string {
	code := func(s string) string { return "`" + strings.ReplaceAll(s, "`", "'") + "`" }
	if c := res.TitleChange; c != nil {
		return "Title changed to " + code(c.To) + " (it was " + code(c.From) + ")."
	}
	if !res.suggestsTitle() {
		return ""
	}
	s := "Suggested title: " + code(res.SuggestedTitle)
	if placeholder != "" {
		s += fmt.Sprintf(" (put `%s` in the title to apply it)", placeholder)
	}
	return s
}

// suggestsTitle: the current title doesn't fit and there is a better one.
func (res *Result) suggestsTitle() bool { return !res.TitleAccurate && res.SuggestedTitle != "" }
