package review

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// Fixed versus dismissed (issue #15). A finding open at the previous
// review that this review doesn't report again was either fixed (the code
// at its location changed, or code near it did and a model says that fixed
// it, see checkFixes) or not: its thread was resolved with no change
// (dismissed), or it is in code this review didn't look at again (still
// open). Only fixed findings, and ones a reply showed to be wrong (see
// checkReplies), stop counting towards the scores.

// PrevFinding is a finding open at a review, kept in the summary's state
// for the next review.
type PrevFinding struct {
	Path        string   `json:"path"`
	Start       int      `json:"start,omitempty"`
	End         int      `json:"end"`
	Severity    Severity `json:"sev"`
	Category    string   `json:"cat"`
	Title       string   `json:"title"`
	Fingerprint string   `json:"fp,omitempty"`
	// CodeHash and CodeLines identify the code at the finding when it was
	// reported (CodeLines non-blank lines, see codeHash); empty when it
	// wasn't in the diff.
	CodeHash  string `json:"code,omitempty"`
	CodeLines int    `json:"lines,omitempty"`
	// Removed: the finding is about removed code, which CodeHash then
	// identifies: finding it in the file again means it was restored.
	Removed bool `json:"removed,omitempty"`
	// Preexisting is Finding.Preexisting.
	Preexisting bool `json:"old,omitempty"`

	// Changed is set by the caller before a review: the code at the
	// finding changed (or the file is gone) since the previous review.
	Changed bool `json:"-"`
	// Near is set by the caller too: the change around the finding's lines
	// when they are unchanged themselves (see NearChange); checkFixes says
	// whether it fixed the finding.
	Near string `json:"-"`
	// CheckFrom is the commit from which that change still has to be
	// checked: the last review couldn't. Empty: from the last review.
	CheckFrom string `json:"check_from,omitempty"`
	// fixedNear is set by checkFixes: the change near it fixed it.
	fixedNear bool
	// answered is set by checkReplies: a reply showed it was wrong.
	answered bool
}

func carriedFinding(p PrevFinding) Finding {
	return Finding{Path: p.Path, StartLine: p.Start, EndLine: p.End, Severity: p.Severity, Category: p.Category, Title: p.Title,
		Fingerprint: p.Fingerprint, Preexisting: p.Preexisting, carried: &p}
}

// FindingRef names a finding in the JSON result.
type FindingRef struct {
	Path     string   `json:"path"`
	Line     int      `json:"line"`
	Severity Severity `json:"severity"`
	Category string   `json:"category"`
	Title    string   `json:"title"`
}

// PreviousFindings is what became of the previous review's open findings.
type PreviousFindings struct {
	// Fixed: not reported again, and the code at them changed, or a change
	// near them fixed them (see Result.FixChecks).
	Fixed int `json:"fixed"`
	// Dismissed: not reported again, code unchanged, thread resolved.
	Dismissed int `json:"dismissed"`
	// Answered: dropped, because a reply showed the finding was wrong (see
	// Result.Replies).
	Answered int `json:"answered,omitempty"`
	// StillOpen: reported again, or code unchanged and thread open.
	StillOpen     int          `json:"still_open"`
	FixedList     []FindingRef `json:"fixed_findings,omitempty"`
	DismissedList []FindingRef `json:"dismissed_findings,omitempty"`
	fixedBy       map[string]int
	fixedNearBy   map[string]int // of fixedBy, by a change near them
	answeredBy    map[string]int
	dismissedBy   map[string]int
	carriedBy     map[string]int
}

// maxPrevFindings bounds the findings kept in the summary's state.
const maxPrevFindings = 80

// normCode is the code's non-blank lines, trimmed: what a re-indent or a
// blank line doesn't change.
func normCode(lines []string) []string {
	var out []string
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func codeHash(lines []string) string {
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:8])
}

// HashCode is what a PrevFinding keeps for these lines of code.
func HashCode(lines ...string) string { return codeHash(normCode(lines)) }

// CodeStillThere reports whether content still holds the code a
// PrevFinding was reported on, anywhere in the file (moved code counts).
func CodeStillThere(content []byte, p PrevFinding) bool {
	return len(copiesOf(content, p)) > 0
}

// CopyRemoved reports whether the copy of the code p was reported on is
// gone from now while another copy of it is left, as when duplicated code is
// fixed by deleting one of the two. before is the file at the last review.
// A copy deleted elsewhere in the file doesn't count.
func CopyRemoved(before, now []byte, p PrevFinding) bool {
	was, left := copiesOf(before, p), copiesOf(now, p)
	if len(left) == 0 || len(left) >= len(was) {
		return false
	}
	start := p.Start
	if start <= 0 {
		start = p.End
	}
	own := was[0]
	for _, c := range was[1:] {
		if abs(c.line-start) < abs(own.line-start) {
			own = c
		}
	}
	for _, c := range left {
		if c.before == own.before && c.after == own.after {
			return false
		}
	}
	return true
}

// codeCopy is one place in a file that holds a finding's code: its first
// line and the non-blank lines on either side ("" at the file's ends).
type codeCopy struct {
	line          int
	before, after string
}

func copiesOf(content []byte, p PrevFinding) []codeCopy {
	if p.CodeHash == "" || p.CodeLines <= 0 {
		return nil
	}
	var lines []string // as normCode, with each line's number kept
	var nos []int
	for i, l := range strings.Split(string(content), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines, nos = append(lines, l), append(nos, i+1)
		}
	}
	var out []codeCopy
	for i := 0; i+p.CodeLines <= len(lines); i++ {
		end := i + p.CodeLines
		if codeHash(lines[i:end]) != p.CodeHash {
			continue
		}
		c := codeCopy{line: nos[i]}
		if i > 0 {
			c.before = lines[i-1]
		}
		if end < len(lines) {
			c.after = lines[end]
		}
		out = append(out, c)
	}
	return out
}

// findingCode is the new-side code of a finding's lines from the diff.
func findingCode(files []diff.File, f Finding) (hash string, n int) {
	start := f.StartLine
	if start <= 0 {
		start = f.EndLine
	}
	for i := range files {
		if files[i].Path != f.Path {
			continue
		}
		var got []string
		want := f.EndLine - start + 1
		for _, h := range files[i].Hunks {
			for _, l := range h.Lines {
				if l.NewNo >= start && l.NewNo <= f.EndLine && l.Kind != diff.Del {
					got = append(got, l.Text)
				}
			}
		}
		if len(got) != want { // not all of it is in the diff
			return "", 0
		}
		code := normCode(got)
		if len(code) == 0 {
			return "", 0
		}
		return codeHash(code), len(code)
	}
	return "", 0
}

// staysOpen: a finding the next review must know of until it is fixed.
func staysOpen(f Finding) bool { return f.Kind != KindQuestion && f.Severity.AtLeast(Minor) }

// affectsScore: a problem the change is to blame for.
func affectsScore(f Finding) bool { return staysOpen(f) && !f.Preexisting }

func ref(p PrevFinding) FindingRef {
	return FindingRef{Path: p.Path, Line: p.End, Severity: p.Severity, Category: p.Category, Title: p.Title}
}

// reportedAgain: a finding of this review is about the same code and topic.
func reportedAgain(p PrevFinding, fs []Finding) bool {
	for _, f := range fs {
		if p.Fingerprint != "" && f.Fingerprint == p.Fingerprint {
			return true
		}
	}
	for _, f := range fs {
		if postedBefore(f, []vcs.PostedComment{{Path: p.Path, Line: p.End, Title: p.Title}}) {
			return true
		}
	}
	return false
}

// resolvedThread: the bot's comment for p is on a resolved thread.
func resolvedThread(p PrevFinding, existing []vcs.PostedComment) bool {
	for _, e := range existing {
		if !e.Resolved || e.Path != p.Path {
			continue
		}
		if p.Fingerprint != "" && e.Fingerprint == p.Fingerprint {
			return true
		}
		if e.Line >= p.End-2 && e.Line <= p.End+2 && sameTopic(Finding{Path: p.Path, StartLine: p.End, EndLine: p.End, Title: p.Title},
			Finding{Path: e.Path, StartLine: e.Line, EndLine: e.Line, Title: e.Title}) {
			return true
		}
	}
	return false
}

// reconcile sorts the previous review's open findings into fixed,
// dismissed and still open. Findings not reported again whose code didn't
// change are carried: they keep counting towards the scores.
func (e *Engine) reconcile(res *Result, in Input) {
	if in.PrevFindings == nil {
		return
	}
	pf := &PreviousFindings{fixedBy: map[string]int{}, fixedNearBy: map[string]int{}, answeredBy: map[string]int{}, dismissedBy: map[string]int{}, carriedBy: map[string]int{}}
	now := res.allFindings()
	for _, p := range in.PrevFindings {
		k := dimensionOf(p.Category)
		switch {
		case reportedAgain(p, now):
			pf.StillOpen++
		case p.answered:
			pf.Answered++
			if !p.Preexisting {
				pf.answeredBy[k]++
			}
		case p.Changed:
			pf.Fixed++
			if !p.Preexisting {
				pf.fixedBy[k]++
				if p.fixedNear {
					pf.fixedNearBy[k]++
				}
			}
			pf.FixedList = append(pf.FixedList, ref(p))
		default:
			res.Carried = append(res.Carried, carriedFinding(p))
			if !p.Preexisting {
				pf.carriedBy[k]++
			}
			if resolvedThread(p, in.Existing) {
				pf.Dismissed++
				if !p.Preexisting {
					pf.dismissedBy[k]++
				}
				pf.DismissedList = append(pf.DismissedList, ref(p))
			} else {
				pf.StillOpen++
			}
		}
	}
	res.Previous = pf
}

// keepOpen carries the previous review's open findings through a review
// that looked at no code: the next one must still know them.
func (e *Engine) keepOpen(res *Result, in Input) {
	e.reconcile(res, in)
	if pf := res.Previous; pf != nil && pf.Answered+len(pf.fixedNearBy) > 0 && in.PrevScores != nil {
		// No model scores such a review: keep the last scores, raised to
		// what the findings left open support.
		sc := *in.PrevScores
		res.Scores = &sc
		e.anchor(res, in, nil)
		res.ScoreBasis = scoreBasis(res, nil)
	}
	res.open = res.openState(in.Files)
}

// scoreFindings are the findings the scores follow: everything still wrong
// with the change, including earlier findings carried over.
func (r *Result) scoreFindings() []Finding {
	return append(r.allFindings(), r.Carried...)
}

// openState is what the summary's state keeps for the next review: the
// findings still open, with the code they point at.
func (r *Result) openState(files []diff.File) []PrevFinding {
	var out []PrevFinding
	for _, f := range r.scoreFindings() {
		if !staysOpen(f) || len(out) >= maxPrevFindings {
			continue
		}
		if f.carried != nil {
			c := *f.carried
			c.Changed, c.Near = false, ""
			out = append(out, c)
			continue
		}
		hash, n := findingCode(files, f)
		if f.removal {
			hash, n = removedCode(files, f)
		}
		out = append(out, PrevFinding{Path: f.Path, Start: f.StartLine, End: f.EndLine, Severity: f.Severity, Category: f.Category,
			Title: f.Title, Fingerprint: f.Fingerprint, CodeHash: hash, CodeLines: n, Removed: f.removal, Preexisting: f.Preexisting})
	}
	return out
}
