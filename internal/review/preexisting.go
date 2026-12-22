package review

import (
	"fmt"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// A problem the change didn't cause (it renamed a variable in an old raw
// query, say) is worth a comment, but the author's score shouldn't pay for
// it. The verifier says when that is so, from the earlier code shown with
// the finding. Without earlier code in the diff nothing shows that the
// problem is old, whatever the verifier says.

const maxEarlierLines = 12

type earlierLine struct {
	path string
	diff.Line
}

// earlierCode is the removed code a finding's lines replace: the removed
// lines of the same block of changes, or else lines removed anywhere in the
// PR that the finding's added lines repeat (code moved between files).
func earlierCode(files map[string]*diff.File, fd Finding) []earlierLine {
	f := files[fd.Path]
	if f == nil || fd.removal {
		return nil
	}
	start := fd.StartLine
	if start <= 0 {
		start = fd.EndLine
	}
	var out, block []earlierLine
	var added []diff.Line
	for _, h := range f.Hunks {
		block = nil
		hit := false
		flush := func() {
			if hit {
				out = append(out, block...)
			}
			block, hit = nil, false
		}
		for _, l := range h.Lines {
			switch l.Kind {
			case diff.Context:
				flush()
			case diff.Del:
				block = append(block, earlierLine{f.Path, l})
			case diff.Add:
				if l.NewNo >= start && l.NewNo <= fd.EndLine {
					hit = true
					added = append(added, l)
				}
			}
		}
		flush()
	}
	if len(out) == 0 {
		out = movedFrom(files, added)
	}
	return out[:min(len(out), maxEarlierLines)]
}

// movedFrom finds the removed lines, in any file, that added lines repeat.
func movedFrom(files map[string]*diff.File, added []diff.Line) []earlierLine {
	var out []earlierLine
	var texts []diff.Line
	for _, a := range added {
		if len(tokenRe.FindAllString(a.Text, -1)) >= 3 { // more than a brace or "return x"
			texts = append(texts, a)
		}
	}
	if len(texts) == 0 {
		return nil
	}
	for _, p := range sortedMapKeys(files) {
		for _, h := range files[p].Hunks {
			for _, l := range h.Lines {
				if l.Kind != diff.Del || len(tokenRe.FindAllString(l.Text, -1)) < 3 {
					continue
				}
				if _, like := closest(l.Text, texts); like {
					out = append(out, earlierLine{p, l})
				}
			}
		}
	}
	return out
}

// candidate is one finding in the verifier's list.
func candidate(n int, f Finding, files map[string]*diff.File) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d. [%s/%s] %s:%s %s\n   %s\n", n, f.Severity, f.Category, f.Path, lineRange(f), f.Title, strings.ReplaceAll(f.Body, "\n", " "))
	if old := earlierCode(files, f); len(old) > 0 {
		b.WriteString("   <earlier_code>\n")
		for _, l := range old {
			t := l.Text
			if secretLine(t) {
				t = "[line hidden: looks like a credential]"
			}
			fmt.Fprintf(&b, "   %s:%d - | %s\n", l.path, l.OldNo, t)
		}
		b.WriteString("   </earlier_code>\n")
	}
	return b.String()
}

func preexistingNote(f Finding) string {
	if f.Preexisting {
		return " (there before this change)"
	}
	return ""
}
