package review

import (
	"fmt"
	"strings"
)

// Scores rate the change from 1 (poor) to 100 (excellent).
type Scores struct {
	Quality         int `json:"quality"`
	Security        int `json:"security"`
	Maintainability int `json:"maintainability"`
}

// ScoreNames are used for labels and display, in order.
var ScoreNames = []string{"Quality", "Security", "Maintainability"}

// Get returns a score by display name.
func (s Scores) Get(name string) int {
	switch name {
	case "Quality":
		return s.Quality
	case "Security":
		return s.Security
	case "Maintainability":
		return s.Maintainability
	}
	return 0
}

const scoreRubric = `- scores: rate the change from 1 to 100 on three axes, judging only what this PR changes:
  quality (correctness, edge cases, error handling, tests), security (vulnerabilities, secrets, access control,
  data exposure; 100 if the change has no security impact), maintainability (readability, structure, duplication,
  naming, documentation). 90-100: excellent, nothing to fix. 75-89: good, minor issues. 50-74: real problems that
  should be fixed before merging. Below 50: serious defects.
  Base each score on the findings you are given (they are final: the verifier has already removed the false ones).
  Findings marked as there before the change don't count: the change is not to blame for them.
  An axis with no finding scores 85 or more; with only minor findings, 55-88; with a major finding, 30-70; with a
  critical finding, 40 or less. Use the whole band: rate a small clean change higher than a large one with nits,
  and do not give every PR the same numbers.
- score_reasons: for any score below 80, name the findings behind it in a few words.`

// scoreCaps limits scores by the findings: a PR with a critical security
// finding cannot score high on security, whatever the model says.
func scoreCaps(fs []Finding) Scores {
	c := Scores{Quality: 100, Security: 100, Maintainability: 100}
	capAt := func(v *int, max int) {
		if max < *v {
			*v = max
		}
	}
	for _, f := range fs {
		if !affectsScore(f) {
			continue
		}
		var target *int
		switch f.Category {
		case "security":
			target = &c.Security
		case "maintainability", "style", "docs":
			target = &c.Maintainability
		default: // bug, performance, reliability, tests
			target = &c.Quality
		}
		switch f.Severity {
		case Critical:
			capAt(target, 40)
		case Major:
			capAt(target, 70)
		case Minor:
			capAt(target, 88)
		}
	}
	return c
}

// scoreFloors raises scores the findings do not support (issue #70): a
// score can't fall below what its worst remaining finding warrants. With
// no issue of at least minor severity (questions and findings the
// verifier removed do not count) a dimension scores at least 85, with only
// minor ones at least 55, with a major one at least 30. Only a critical
// finding allows any score. A disputed or speculative finding cannot drag
// a score down on its own, and a minor nit cannot sink one.
func scoreFloors(fs []Finding) Scores {
	worst := worstBy(fs)
	floor := func(k string) int {
		switch worst[k] {
		case Critical:
			return 1
		case Major:
			return 30
		case Minor:
			return 55
		}
		return 85
	}
	return Scores{Quality: floor("quality"), Security: floor("security"), Maintainability: floor("maintainability")}
}

// worstBy is the worst severity of the findings that affect each score
// (minor or worse, not questions), by score key.
func worstBy(fs []Finding) map[string]Severity {
	out := map[string]Severity{}
	for _, f := range fs {
		if !affectsScore(f) {
			continue
		}
		k := dimensionOf(f.Category)
		if severityRank[f.Severity] > severityRank[out[k]] {
			out[k] = f.Severity
		}
	}
	return out
}

// finalScores applies the floors, then the caps.
func finalScores(s Scores, fs []Finding) Scores {
	fl := scoreFloors(fs)
	s.Quality, s.Security, s.Maintainability = max(s.Quality, fl.Quality), max(s.Security, fl.Security), max(s.Maintainability, fl.Maintainability)
	return clampScores(s, scoreCaps(fs))
}

func clampScores(s, caps Scores) Scores {
	fix := func(v, max int) int {
		if v < 1 {
			v = 1
		}
		if v > 100 {
			v = 100
		}
		if v > max {
			v = max
		}
		return v
	}
	return Scores{
		Quality:         fix(s.Quality, caps.Quality),
		Security:        fix(s.Security, caps.Security),
		Maintainability: fix(s.Maintainability, caps.Maintainability),
	}
}

// ScoreBand returns green (>= 80), orange (>= 50) or red.
func ScoreBand(v int) string {
	switch {
	case v >= 80:
		return "green"
	case v >= 50:
		return "orange"
	}
	return "red"
}

// Score anchoring (issue #9): each run's scores start from the previous
// review's, so they move only when the change does.

// scoreAnchorThreshold is the smallest change a score makes from the
// previous review; smaller ones keep the previous value.
const scoreAnchorThreshold = 5

// scoreDimensions are the score keys, in display order, with their names.
var scoreDimensions = [][2]string{{"quality", "Quality"}, {"security", "Security"}, {"maintainability", "Maintainability"}}

// ScoreChange is a score that moved from the previous review, and why.
type ScoreChange struct {
	Name   string `json:"name"` // Quality, Security, Maintainability
	From   int    `json:"from"`
	To     int    `json:"to"`
	Reason string `json:"reason,omitempty"`
}

// dimensionOf maps a finding's category to the score it affects.
func dimensionOf(category string) string {
	switch category {
	case "security":
		return "security"
	case "maintainability", "style", "docs":
		return "maintainability"
	}
	return "quality"
}

// OpenFindings counts findings that affect a score (minor or worse, not
// questions) by score key.
func OpenFindings(fs []Finding) map[string]int {
	out := map[string]int{}
	for _, f := range fs {
		if !affectsScore(f) {
			continue
		}
		out[dimensionOf(f.Category)]++
	}
	return out
}

func (s Scores) getKey(k string) int {
	switch k {
	case "quality":
		return s.Quality
	case "security":
		return s.Security
	}
	return s.Maintainability
}

func (s *Scores) setKey(k string, v int) {
	switch k {
	case "quality":
		s.Quality = v
	case "security":
		s.Security = v
	default:
		s.Maintainability = v
	}
}

// anchorScores keeps each score at its previous value unless the change
// supports a new one:
//   - a change smaller than scoreAnchorThreshold keeps the previous value;
//   - a score drops only with an open finding in its dimension;
//   - a score rises only when that dimension has fewer open findings than
//     before (or none), or the model said why and no earlier finding in it
//     is carried over unfixed.
//
// fs includes earlier findings carried over (not fixed), so only fixed
// findings lower the open count. The floors and caps from the findings are
// applied last and still win. prevOpen is nil when the previous counts
// aren't known (older summaries); pf is nil without previous findings.
func anchorScores(prev, proposed Scores, fs []Finding, prevOpen map[string]int, reasons map[string]string, pf *PreviousFindings) (Scores, []ScoreChange) {
	open := OpenFindings(fs)
	carried := map[string]int{}
	if pf != nil {
		carried = pf.carriedBy
	}
	next := proposed
	for _, d := range scoreDimensions {
		k := d[0]
		p, v := prev.getKey(k), proposed.getKey(k)
		switch {
		case abs(v-p) < scoreAnchorThreshold:
			v = p
		case v < p && open[k] == 0:
			v = p
		case v > p && open[k] > 0 && (strings.TrimSpace(reasons[k]) == "" || carried[k] > 0) && (prevOpen == nil || open[k] >= prevOpen[k]):
			v = p
		}
		next.setKey(k, v)
	}
	next = finalScores(next, fs)
	var changes []ScoreChange
	for _, d := range scoreDimensions {
		k, name := d[0], d[1]
		from, to := prev.getKey(k), next.getKey(k)
		if from == to {
			continue
		}
		reason := strings.TrimSpace(reasons[k])
		if len(reason) > 200 {
			reason = reason[:200]
		}
		if pf != nil && to > from && pf.fixedBy[k]+pf.answeredBy[k] > 0 {
			reason = "" // say what was fixed or dropped, not the model's words
		}
		if reason == "" {
			switch {
			case to < from:
				reason = fmt.Sprintf("%d open finding(s)", open[k])
			case pf != nil && pf.fixedBy[k] > 0:
				reason = fmt.Sprintf("%d finding(s) fixed", pf.fixedBy[k])
			case pf != nil && pf.answeredBy[k] > 0:
				reason = fmt.Sprintf("%d finding(s) dropped after a reply", pf.answeredBy[k])
			case open[k] == 0:
				reason = "no open findings"
			default:
				reason = "fewer open findings"
			}
		}
		if pf != nil && to > from && pf.dismissedBy[k] > 0 {
			reason += fmt.Sprintf("; %d dismissed without a change, still counted", pf.dismissedBy[k])
		}
		changes = append(changes, ScoreChange{Name: name, From: from, To: to, Reason: reason})
	}
	return next, changes
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// carriedScores are the previous review's scores, passed on unchanged.
type carriedScores struct {
	Scores Scores
	SHA    string
	Open   map[string]int
}

// ScoreBasis is what a score rests on (issue #70): the findings in its
// dimension that count towards it, by severity, and where they are, so a
// low score with no inline comment on this commit can be explained.
type ScoreBasis struct {
	Name  string `json:"name"` // Quality, Security, Maintainability
	Score int    `json:"score"`
	// Findings counts the findings behind the score by severity (minor or
	// worse, not questions).
	Findings map[Severity]int `json:"findings,omitempty"`
	// New are this review's inline findings, Overflow those beyond
	// max_comments (not posted inline), Repeated those already commented on
	// the PR, Carried earlier findings whose code didn't change.
	New      int `json:"new,omitempty"`
	Overflow int `json:"overflow,omitempty"`
	Repeated int `json:"repeated,omitempty"`
	Carried  int `json:"carried,omitempty"`
	// Reason is the model's explanation, when it gave one.
	Reason string `json:"reason,omitempty"`
}

// scoreBasis explains each score from the findings behind it.
func scoreBasis(res *Result, reasons map[string]string) []ScoreBasis {
	if res.Scores == nil {
		return nil
	}
	out := make([]ScoreBasis, 0, len(scoreDimensions))
	for _, d := range scoreDimensions {
		k := d[0]
		b := ScoreBasis{Name: d[1], Score: res.Scores.getKey(k), Reason: strings.TrimSpace(reasons[k])}
		if len(b.Reason) > 200 {
			b.Reason = b.Reason[:200]
		}
		count := func(fs []Finding, n *int) {
			for _, f := range fs {
				if !affectsScore(f) || dimensionOf(f.Category) != k {
					continue
				}
				if b.Findings == nil {
					b.Findings = map[Severity]int{}
				}
				b.Findings[f.Severity]++
				*n++
			}
		}
		count(res.Findings, &b.New)
		count(res.Overflow, &b.Overflow)
		count(res.Repeated, &b.Repeated)
		count(res.Carried, &b.Carried)
		out = append(out, b)
	}
	return out
}

// Explain says, in one line, which findings a score rests on.
func (b ScoreBasis) Explain() string {
	var sev []string
	for _, s := range []Severity{Critical, Major, Minor} {
		if n := b.Findings[s]; n > 0 {
			sev = append(sev, fmt.Sprintf("%d %s", n, s))
		}
	}
	if len(sev) == 0 {
		return "no finding supports it"
	}
	out := strings.Join(sev, ", ")
	var where []string
	for _, w := range []struct {
		n    int
		what string
	}{{b.New, "commented on now"}, {b.Repeated, "already commented on earlier"}, {b.Carried, "from an earlier review, code unchanged"}, {b.Overflow, "not posted inline, over max_comments"}} {
		if w.n > 0 {
			where = append(where, fmt.Sprintf("%d %s", w.n, w.what))
		}
	}
	if len(where) > 0 {
		out += " (" + strings.Join(where, "; ") + ")"
	}
	return out
}

// StandingScores are the previous review's scores when this one read no new
// code and they still hold; nil otherwise.
func (r *Result) StandingScores() *Scores {
	if r.carry == nil || r.ScoresOutdated {
		return nil
	}
	return &r.carry.Scores
}
