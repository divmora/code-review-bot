package review

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/divmora/code-review-bot/pkg/vcs"
)

const (
	maxCommits      = 40   // newest kept
	maxCommitChars  = 600  // per message
	maxCommitsChars = 6000 // all messages
	maxSkippedList  = 30
)

// commitsBlock shows the reviewer and verifier what the PR's commit
// messages say. Authors often give the reason for a change only there, and
// without it the review asks about, or reports, what a commit explains.
// Merge commits are left out: they carry no intent, and in a promotion PR
// (one branch merged into another) they are most of the list.
func commitsBlock(commits []vcs.Commit) string {
	var lines []string
	for _, c := range commits {
		msg := commitText(c.Message)
		if c.Merge || msg == "" {
			continue
		}
		lines = append(lines, "- "+msg+"\n")
	}
	total := len(lines)
	if total == 0 {
		return ""
	}
	// Newest first when choosing what fits, oldest first when shown.
	from, used := total, 0
	for from > 0 && total-from < maxCommits && used+len(lines[from-1]) <= maxCommitsChars {
		from--
		used += len(lines[from])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<commits total=\"%d\">\n", total)
	if from > 0 {
		fmt.Fprintf(&b, "[%d older commits not shown]\n", from)
	}
	b.WriteString(strings.Join(lines[from:], ""))
	b.WriteString("</commits>\n")
	return b.String()
}

// commitText is a commit message without trailers and credentials, cut to
// maxCommitChars, its lines indented under the first.
func commitText(msg string) string {
	var keep []string
	for _, l := range strings.Split(strings.TrimSpace(msg), "\n") {
		l = strings.TrimSpace(l)
		low := strings.ToLower(l)
		if l == "" || strings.HasPrefix(low, "co-authored-by:") || strings.HasPrefix(low, "signed-off-by:") {
			continue
		}
		if secretLine(l) {
			l = "[line hidden: looks like a credential]"
		}
		keep = append(keep, l)
	}
	s := strings.Join(keep, "\n  ")
	if len(s) > maxCommitChars {
		cut := maxCommitChars
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + " [truncated]"
	}
	return s
}

// skippedBlock lists changed files the review doesn't show (lock files,
// generated code, binaries), so that it doesn't report one as not updated.
func skippedBlock(skipped []SkippedFile) string {
	if len(skipped) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<changed_but_not_shown>\n")
	for i, s := range skipped {
		if i == maxSkippedList {
			fmt.Fprintf(&b, "- ... and %d more\n", len(skipped)-i)
			break
		}
		fmt.Fprintf(&b, "- %s (%s)\n", s.Path, s.Reason)
	}
	b.WriteString("</changed_but_not_shown>\n")
	return b.String()
}

// changeContext is what the review and verification prompts say about the
// PR before its files: title, description, commits and files not shown.
func changeContext(in Input, res *Result) string {
	return prContext(in.PR) + commitsBlock(in.Commits) + skippedBlock(res.Skipped) + missingNote(res)
}

// missingNote keeps the review from reporting as missing what an unlisted
// file may add.
func missingNote(res *Result) string {
	if res.FilesIncomplete == "" {
		return ""
	}
	return "The change has more files than are listed here: the code host cut the list short. Don't report something as missing or not updated when an unlisted file could hold it.\n"
}
