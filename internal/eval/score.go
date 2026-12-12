package eval

import (
	"slices"

	"github.com/divmora/code-review-bot/internal/review"
)

// Score is how one review of one case compares with its known issues.
type Score struct {
	Expected int `json:"expected"`
	// Found lists the ids of expected issues that a finding matched.
	Found []string `json:"found,omitempty"`
	// Missed lists the ids of expected issues no finding matched.
	Missed []string `json:"missed,omitempty"`
	// Findings is every finding the review kept (shown and overflow).
	Findings int `json:"findings"`
	// TruePositives counts findings matched to an expected issue (one per issue).
	TruePositives int `json:"true_positives"`
	// Duplicates are further findings on an already-matched issue: not
	// counted for or against precision.
	Duplicates int `json:"duplicates"`
	// Acceptable are findings on an acceptable issue: also neutral.
	Acceptable int `json:"acceptable"`
	// FalsePositives match no known issue.
	FalsePositives []FindingRef `json:"false_positives,omitempty"`
	// WrongCategory counts false positives that sit on an expected issue's
	// lines but have a category the issue does not allow.
	WrongCategory int `json:"wrong_category"`
}

// FindingRef identifies a finding in a report.
type FindingRef struct {
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Severity  string `json:"severity"`
	Category  string `json:"category"`
	Title     string `json:"title"`
}

func ref(f review.Finding) FindingRef {
	return FindingRef{f.Path, f.StartLine, f.EndLine, string(f.Severity), f.Category, f.Title}
}

// overlaps reports whether f touches is's lines, give or take slack lines.
func overlaps(f review.Finding, is Issue, slack int) bool {
	if f.Path != is.Path {
		return false
	}
	end := max(f.EndLine, f.StartLine)
	return f.StartLine <= is.end()+slack && end >= is.StartLine-slack
}

func matches(f review.Finding, is Issue, slack int) bool {
	return overlaps(f, is, slack) && (len(is.Categories) == 0 || slices.Contains(is.Categories, f.Category))
}

// ScoreFindings matches findings to a case's known issues. Matching is by
// path, line range (with slack lines either side) and category. Each
// expected issue is credited once, using a maximum bipartite matching so
// one finding spanning two issues can't take the credit both need.
func ScoreFindings(c *Case, findings []review.Finding, slack int) Score {
	s := Score{Expected: len(c.Expect), Findings: len(findings)}
	adj := make([][]int, len(findings))
	for i, f := range findings {
		for j, is := range c.Expect {
			if matches(f, is, slack) {
				adj[i] = append(adj[i], j)
			}
		}
	}
	owner := make([]int, len(c.Expect)) // expected issue -> finding
	for j := range owner {
		owner[j] = -1
	}
	var try func(i int, seen []bool) bool
	try = func(i int, seen []bool) bool {
		for _, j := range adj[i] {
			if seen[j] {
				continue
			}
			seen[j] = true
			if owner[j] < 0 || try(owner[j], seen) {
				owner[j] = i
				return true
			}
		}
		return false
	}
	matched := make([]bool, len(findings))
	for i := range findings {
		if try(i, make([]bool, len(c.Expect))) {
			s.TruePositives++
		}
	}
	for j, is := range c.Expect {
		if owner[j] >= 0 {
			matched[owner[j]] = true
			s.Found = append(s.Found, is.ID)
		} else {
			s.Missed = append(s.Missed, is.ID)
		}
	}
	for i, f := range findings {
		switch {
		case matched[i]:
		case len(adj[i]) > 0:
			s.Duplicates++
		case anyMatch(f, c.Acceptable, slack, matches):
			s.Acceptable++
		default:
			s.FalsePositives = append(s.FalsePositives, ref(f))
			if anyMatch(f, c.Expect, slack, func(f review.Finding, is Issue, slack int) bool { return overlaps(f, is, slack) }) {
				s.WrongCategory++
			}
		}
	}
	return s
}

func anyMatch(f review.Finding, list []Issue, slack int, m func(review.Finding, Issue, int) bool) bool {
	for _, is := range list {
		if m(f, is, slack) {
			return true
		}
	}
	return false
}
