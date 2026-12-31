package review

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Changes too big for one review, and lines too long for one prompt
// (issue #174).
//
// A diff the code host withheld can be megabytes. Like a large deletion it
// is read in parts: this review takes what fits, the next one goes on from
// there, and until all of it was read the file is reported as skipped.
//
// A line too long for a prompt is shown in pieces: of a line that replaces
// another the parts that differ, with some text around them, and of any
// other changed line all of it. Every changed byte is still read; which
// lines had unchanged text left out is reported (Result.LongLines).

const (
	// wholeChangeChars is the size up to which a withheld change is always
	// read in one review, whatever the budget.
	wholeChangeChars = 200 << 10
	// minLongLine is the least length of a line that is shown in pieces. A
	// suggestion never replaces a line this long: the model may have seen
	// only pieces of it.
	minLongLine = 4000
	// pieceContext is the unchanged text shown around a changed part of a
	// long line, and the overlap of the pieces of a long part.
	pieceContext = 200
	// maxLineDiff bounds the edits looked for between two long lines; past
	// it everything between the first and the last one counts as changed.
	maxLineDiff = 500
	// maxLongLinesOut bounds the lines named in the summary.
	maxLongLinesOut = 5
)

// LongLine is a changed line of which the model saw only the changed parts.
type LongLine struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Bytes int    `json:"bytes"`
	Shown int    `json:"shown"`
}

func (l LongLine) String() string {
	return fmt.Sprintf("`%s:%d` (%d of %d KB read)", l.Path, l.Line, (l.Shown+1023)>>10, l.Bytes>>10)
}

// longLine is the length from which a line is shown in pieces: a removed
// line and the one that replaces it fit in one prompt below it.
func (e *Engine) longLine() int {
	return max(e.Limits.BatchTokens*charsPerToken*3/4/2-100, minLongLine)
}

// cutLongLines is f with the lines longer than limit in pieces. Pieces keep
// their line's number. f itself is returned when no line is that long.
func cutLongLines(f *diff.File, limit int) (*diff.File, []LongLine) {
	long := func(l diff.Line) bool { return len(l.Text) > limit }
	if !slices.ContainsFunc(f.Hunks, func(h diff.Hunk) bool { return slices.ContainsFunc(h.Lines, long) }) {
		return f, nil
	}
	c := *f
	c.Hunks = slices.Clone(f.Hunks)
	var cuts []LongLine
	for i := range c.Hunks {
		h := &c.Hunks[i]
		if !slices.ContainsFunc(h.Lines, long) {
			continue
		}
		var out []diff.Line
		var dels []diff.Line // long removed lines a later added one may replace
		flush := func() {
			for _, l := range dels {
				out = append(out, pieces(l, [][2]int{{0, len(l.Text)}}, limit)...)
			}
			dels = nil
		}
		for _, l := range h.Lines {
			switch {
			case l.Kind == diff.Context:
				flush()
				if long(l) {
					l.Text = clip(l.Text)
				}
				out = append(out, l)
			case !long(l):
				out = append(out, l)
			case l.Kind == diff.Del:
				if f.RemovedOnly() {
					l.Text = hideSecrets(l.Text)
				}
				dels = append(dels, l)
			case len(dels) == 0:
				out = append(out, pieces(l, [][2]int{{0, len(l.Text)}}, limit)...)
			default:
				old := dels[0]
				dels = dels[1:]
				shown := 0
				for _, r := range changedParts(old.Text, l.Text) {
					out = append(out, pieces(old, [][2]int{r.old}, limit)...)
					out = append(out, pieces(l, [][2]int{r.now}, limit)...)
					from, to := widen(l.Text, r.now)
					shown += to - from
				}
				if shown < len(l.Text) {
					cuts = append(cuts, LongLine{Path: f.Path, Line: l.NewNo, Bytes: len(l.Text), Shown: shown})
				}
			}
		}
		flush()
		h.Lines = out
	}
	return &c, cuts
}

// widen is a part of s with pieceContext bytes either side, at character
// boundaries.
func widen(s string, part [2]int) (from, to int) {
	from, to = max(0, part[0]-pieceContext), min(len(s), part[1]+pieceContext)
	for from > 0 && !utf8.RuneStart(s[from]) {
		from--
	}
	for to < len(s) && !utf8.RuneStart(s[to]) {
		to++
	}
	return from, to
}

// pieces shows parts of a line, each at most limit long.
func pieces(l diff.Line, parts [][2]int, limit int) []diff.Line {
	var out []diff.Line
	step := limit - 2*pieceContext - 80 // 80: the marker
	for _, p := range parts {
		for at := p[0]; ; at += step {
			from, to := widen(l.Text, [2]int{at, min(at+step, p[1])})
			c := l
			c.Text = fmt.Sprintf("[bytes %d-%d of %d] %s", from+1, to, len(l.Text), l.Text[from:to])
			out = append(out, c)
			if at+step >= p[1] {
				break
			}
		}
	}
	return out
}

// clip is the start of a long line that is only context.
func clip(s string) string {
	_, to := widen(s, [2]int{0, 0})
	return fmt.Sprintf("[bytes 1-%d of %d, unchanged] %s", to, len(s), s[:to])
}

// clipLines clips the lines of a file that are longer than limit.
func clipLines(content string, limit int) string {
	if len(content) <= limit {
		return content
	}
	lines := strings.Split(content, "\n")
	cut := false
	for i, l := range lines {
		if len(l) > limit {
			lines[i], cut = strings.Replace(clip(l), ", unchanged]", "]", 1), true
		}
	}
	if !cut {
		return content
	}
	return strings.Join(lines, "\n")
}

// hideSecrets takes the credentials out of a long line. The rest of it has
// to be read, so it isn't hidden whole like a short one.
func hideSecrets(s string) string {
	for _, r := range secretRules {
		var b strings.Builder
		for {
			m := r.re.FindStringIndex(s)
			if m == nil {
				break
			}
			end := m[1]
			if r.name == "private key" { // the match is only its first line
				end = min(len(s), end+8<<10)
				if i := strings.Index(s[m[1]:end], "-----END"); i >= 0 {
					end = m[1] + i
				}
				for end < len(s) && !utf8.RuneStart(s[end]) {
					end++
				}
			}
			b.WriteString(s[:m[0]] + "[hidden: looks like a credential]")
			s = s[end:]
		}
		b.WriteString(s)
		s = b.String()
	}
	return s
}

// changedPart is a part of a line and what replaces it, as byte ranges.
type changedPart struct{ old, now [2]int }

// changedParts finds where two versions of a line differ. Parts so close
// that their surroundings would overlap are one.
func changedParts(a, b string) []changedPart {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	for pre > 0 && (pre < len(a) && !utf8.RuneStart(a[pre]) || pre < len(b) && !utf8.RuneStart(b[pre])) {
		pre--
	}
	ea, eb := len(a), len(b)
	for ea > pre && eb > pre && a[ea-1] == b[eb-1] {
		ea, eb = ea-1, eb-1
	}
	for ea < len(a) && !utf8.RuneStart(a[ea]) {
		ea, eb = ea+1, eb+1
	}
	all := []changedPart{{[2]int{pre, ea}, [2]int{pre, eb}}}
	ta, tb := lineTokens(a[pre:ea]), lineTokens(b[pre:eb])
	keep := commonTokens(ta, tb)
	if keep == nil {
		return all
	}
	var out []changedPart
	add := func(p changedPart) {
		if p.old[0] == p.old[1] && p.now[0] == p.now[1] {
			return
		}
		if n := len(out) - 1; n >= 0 && p.now[0]-out[n].now[1] <= 2*pieceContext {
			out[n].old[1], out[n].now[1] = p.old[1], p.now[1]
			return
		}
		out = append(out, p)
	}
	oa, ob := pre, pre // where the text after the last common token starts
	ia, ib := 0, 0
	pa, pb := pre, pre
	for _, k := range keep {
		for ; ia < k[0]; ia++ {
			pa += len(ta[ia])
		}
		for ; ib < k[1]; ib++ {
			pb += len(tb[ib])
		}
		add(changedPart{[2]int{oa, pa}, [2]int{ob, pb}})
		pa, pb = pa+len(ta[ia]), pb+len(tb[ib])
		ia, ib = ia+1, ib+1
		oa, ob = pa, pb
	}
	add(changedPart{[2]int{oa, ea}, [2]int{ob, eb}})
	return out
}

// lineTokens splits text into words and single other characters.
func lineTokens(s string) []string {
	word := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	var out []string
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if word(r) {
			if i := strings.IndexFunc(s, func(r rune) bool { return !word(r) }); i >= 0 {
				n = i
			} else {
				n = len(s)
			}
		}
		out = append(out, s[:n])
		s = s[n:]
	}
	return out
}

// commonTokens pairs the tokens that a and b share, in order, with the
// fewest edits (Myers' algorithm). nil when they share none or it takes
// more than maxLineDiff edits.
func commonTokens(a, b []string) [][2]int {
	var trace [][]int // per number of edits, the furthest x on each diagonal
	v := []int{0, 0, 0}
	for d := 0; d <= min(maxLineDiff, len(a)+len(b)); d++ {
		// v holds diagonals -d-1 to d+1.
		trace = append(trace, slices.Clone(v))
		next := make([]int, 2*d+5)
		at := func(k int) int { return v[k+d+1] }
		for k := -d; k <= d; k += 2 {
			x := 0
			if d > 0 {
				if k == -d || k != d && at(k-1) < at(k+1) {
					x = at(k + 1)
				} else {
					x = at(k-1) + 1
				}
			}
			y := x - k
			for x < len(a) && y < len(b) && a[x] == b[y] {
				x, y = x+1, y+1
			}
			next[k+d+2] = x
			if x >= len(a) && y >= len(b) {
				return walkBack(trace, a, b)
			}
		}
		v = next
	}
	return nil
}

// walkBack follows the edits commonTokens found from the end.
func walkBack(trace [][]int, a, b []string) [][2]int {
	var out [][2]int
	x, y := len(a), len(b)
	for d := len(trace) - 1; d >= 0; d-- {
		at := func(k int) int { return trace[d][k+d+1] }
		k := x - y
		px, py := 0, 0
		if d > 0 {
			if k == -d || k != d && at(k-1) < at(k+1) {
				px = at(k + 1)
				py = px - k - 1
			} else {
				px = at(k - 1)
				py = px - k + 1
			}
		}
		for x > px && y > py {
			x, y = x-1, y-1
			out = append(out, [2]int{x, y})
		}
		x, y = px, py
	}
	slices.Reverse(out)
	return out
}

// inPieces reports whether f, as shown, has lines in pieces.
func inPieces(f *diff.File) bool {
	return slices.ContainsFunc(f.Hunks, func(h diff.Hunk) bool {
		return slices.ContainsFunc(h.Lines, func(l diff.Line) bool { return strings.HasPrefix(l.Text, "[bytes ") })
	})
}

const longLineNote = `<note>
This file has lines too long to show whole. Text after "[bytes A-B of N]" is a piece of such a line, with the number of
the line; the marker is not part of the file. All that changed in the line is shown, the rest is left out: never report
a line as cut off, unclosed or incomplete because of it. Leave suggestion empty for these lines.
</note>
`

// changeChars is how much of a prompt the changes of f take.
func changeChars(f *diff.File) int {
	n := 0
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			n += len(l.Text) + 1
		}
	}
	return n
}

// readInParts picks what to read now of the withheld changes too large for
// one review, smallest first. shown has the files with their long lines cut.
func (e *Engine) readInParts(in Input, shown []*diff.File, parts map[string]*filePart) {
	var big []*diff.File
	for _, f := range shown {
		if f.Withheld && !f.RemovedOnly() && changeChars(f) > wholeChangeChars {
			big = append(big, f)
		}
	}
	slices.SortStableFunc(big, func(a, b *diff.File) int { return changeChars(a) - changeChars(b) })
	budget := e.partBudget()
	for _, f := range big {
		p := e.nextPart(f, in.PrevDeletionParts[f.Path], budget)
		budget -= p.chars
		if p.from > 0 || !p.done() {
			parts[f.Path] = p
		}
	}
}

// changePartNote tells the model which part of a large change it sees.
func changePartNote(p *filePart) string {
	return fmt.Sprintf("<note>\nThe change to this file is too large for one review: lines %d to %d of the %d lines of its diff are below. Other reviews read\nthe rest, so don't report something as missing, unused or unfinished because it isn't shown.\n</note>\n", p.from+1, p.to, p.total)
}

// near are the hunks of f that hold a finding, cut to maxChars each: what a
// verifier needs of a change too large to show whole.
func near(f *diff.File, fs []Finding, maxChars int) []diff.Hunk {
	var out []diff.Hunk
	for _, h := range f.Hunks {
		for _, piece := range cutHunk(h, maxChars) {
			if slices.ContainsFunc(fs, func(fd Finding) bool {
				return fd.Path == f.Path && slices.ContainsFunc(piece.Lines, func(l diff.Line) bool {
					n := l.NewNo
					if fd.Side == SideOld {
						n = l.OldNo
					}
					return n > 0 && n == fd.EndLine
				})
			}) {
				out = append(out, piece)
			}
		}
	}
	return out
}
