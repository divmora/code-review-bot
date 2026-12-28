package config

import (
	"fmt"
	"strings"
)

// Approve configures approving pull requests (issues #40, #42). The rule
// comes from the operator config (review.approve), which Divmora Code
// Review Console writes for each job; --approve turns it on or off for one
// run. A repository's .codereview.yaml cannot set it.
type Approve struct {
	// Enabled approves PRs that pass (with --post). Default false.
	Enabled *bool `yaml:"enabled"`
	// Block is the lowest severity that blocks approval: critical, major,
	// minor, nitpick, or none (approve whatever the review found). Empty:
	// unset (default major).
	Block string `yaml:"block"`
	// MinScore, 1 to 100, also needs every score at least this high; 0
	// ignores the scores. Nil: unset (default 0).
	MinScore *int `yaml:"min_score"`
	// MinSecurityScore, 0 to 100, also needs the security score at least
	// this high (issue #70): a review can find no blocking issue and still
	// rate security low. 0 turns it off. Nil: unset (default
	// DefaultMinSecurityScore).
	MinSecurityScore *int `yaml:"min_security_score"`
	// Withdraw removes the bot's earlier approval when a review doesn't
	// pass or can't judge a new commit. Default true.
	Withdraw *bool `yaml:"withdraw"`
	// UnusedDeletions lets a deleted file that no model reads (an image, a
	// minified or vendored file) count as checked when nothing left in the
	// repository names it (issue #149). A lookup by name misses paths built
	// at run time, so the default is false.
	UnusedDeletions *bool `yaml:"unused_deletions"`
}

// DefaultMinSecurityScore is the security score an approval needs when
// review.approve.min_security_score is unset: below it the score is red.
const DefaultMinSecurityScore = 50

// severityRank orders fail_on and approve.block values; "" and "none"
// rank 0 (off).
var severityRank = map[string]int{"": 0, "none": 0, "nitpick": 1, "minor": 2, "major": 3, "critical": 4}

// NormSeverity lowercases and trims a fail_on or approve.block value.
func NormSeverity(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// CheckSeverity validates a fail_on or approve.block value ("" is unset).
func CheckSeverity(key, s string) error {
	if _, ok := severityRank[NormSeverity(s)]; !ok {
		return fmt.Errorf("%s %q: want critical, major, minor, nitpick or none", key, s)
	}
	return nil
}

// failOnAllowed reports whether a repository's fail_on may replace the
// operator's: it may set one where the operator has none, and otherwise
// only make it stricter (a lower severity), never turn it off.
func failOnAllowed(repo, operator string) bool {
	o := severityRank[NormSeverity(operator)]
	if o == 0 {
		return true
	}
	r := severityRank[NormSeverity(repo)]
	return r > 0 && r <= o
}

// Check validates the rule; key names it in errors (e.g. "review.approve").
func (a Approve) Check(key string) []error {
	var errs []error
	if err := CheckSeverity(key+".block", a.Block); err != nil {
		errs = append(errs, err)
	}
	if a.MinScore != nil && (*a.MinScore < 0 || *a.MinScore > 100) {
		errs = append(errs, fmt.Errorf("%s.min_score %d: want 0 to 100", key, *a.MinScore))
	}
	if a.MinSecurityScore != nil && (*a.MinSecurityScore < 0 || *a.MinSecurityScore > 100) {
		errs = append(errs, fmt.Errorf("%s.min_security_score %d: want 0 to 100", key, *a.MinSecurityScore))
	}
	return errs
}

// Warnings name approval settings that are valid but risky; key names them
// (e.g. "review.approve").
func (a Approve) Warnings(key string) []string {
	if a.Enabled == nil || !*a.Enabled {
		return nil
	}
	minScore := a.MinScore != nil && *a.MinScore > 0
	minSec := a.MinSecurityScore == nil || *a.MinSecurityScore > 0
	if !minScore && !minSec {
		return []string{key + ": approvals are on with no score check (min_score and min_security_score are 0): " +
			"a PR with a low security score is approved when no finding blocks it"}
	}
	return nil
}
