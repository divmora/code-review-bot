package config

import (
	"fmt"
	"regexp"
	"strings"
)

// Title configures the generated PR title (issue #166): suggest (default, a
// line in the walkthrough when the title is inaccurate), apply (also replace
// a title that says nothing, like "fix" or a lone ticket key) or off. The
// placeholder (auto_title_placeholder) works in every mode: the author asked.
type Title struct {
	Mode string `yaml:"mode" json:"mode,omitempty"`
	// BaseBranches limits suggest and apply to PRs into matching branches
	// (globs); "!pattern" excludes. Empty means all.
	BaseBranches []string `yaml:"base_branches" json:"base_branches,omitempty"`
	// TicketPattern (a regular expression) matches the ticket keys a new
	// title keeps from the current one; "none" keeps none.
	TicketPattern string `yaml:"ticket_pattern" json:"ticket_pattern,omitempty"`
	// TicketFromBranch takes the key from the source branch when the title
	// has none. Default false.
	TicketFromBranch *bool `yaml:"ticket_from_branch" json:"ticket_from_branch,omitempty"`
}

// Title modes.
const (
	TitleOff     = "off"
	TitleSuggest = "suggest"
	TitleApply   = "apply"
)

// DefaultTicketPattern matches Jira-style keys (ABC-123).
const DefaultTicketPattern = `[A-Z][A-Z0-9]+-\d+`

// NoTicketPattern as the pattern keeps no keys.
const NoTicketPattern = "none"

// notTickets look like the default pattern's keys but are standards.
var notTickets = regexp.MustCompile(`^(?:AES|CP|CVE|CWE|ES|GPT|HTTP|IEEE|ISO|MD|PEP|RFC|RSA|SHA|TLS|UTC|UTF)-`)

// validate checks a title block (empty fields are fine: inherited).
func (t Title) validate() error {
	switch strings.ToLower(strings.TrimSpace(t.Mode)) {
	case "", TitleOff, TitleSuggest, TitleApply:
	default:
		return fmt.Errorf("title.mode %q: want off, suggest or apply", t.Mode)
	}
	if len(t.BaseBranches) > 200 {
		return fmt.Errorf("title.base_branches: at most 200 patterns")
	}
	if len(t.TicketPattern) > 500 {
		return fmt.Errorf("title.ticket_pattern is limited to 500 characters")
	}
	if t.TicketPattern != "" && t.TicketPattern != NoTicketPattern {
		re, err := regexp.Compile(t.TicketPattern)
		if err != nil {
			return fmt.Errorf("title.ticket_pattern: %w", err)
		}
		if re.MatchString("") {
			return fmt.Errorf("title.ticket_pattern %q matches empty text", t.TicketPattern)
		}
	}
	return nil
}

// merge writes the set fields of o over t.
func (t *Title) merge(o Title) {
	if o.Mode != "" {
		t.Mode = strings.ToLower(strings.TrimSpace(o.Mode))
	}
	if o.BaseBranches != nil {
		t.BaseBranches = o.BaseBranches
	}
	if o.TicketPattern != "" {
		t.TicketPattern = o.TicketPattern
	}
	if o.TicketFromBranch != nil {
		t.TicketFromBranch = o.TicketFromBranch
	}
}

// ModeFor is the mode for PRs into a branch: off where BaseBranches doesn't
// include it.
func (t Title) ModeFor(baseBranch string) string {
	if len(t.BaseBranches) > 0 && !included(t.BaseBranches, baseBranch) {
		return TitleOff
	}
	if t.Mode == "" {
		return TitleSuggest
	}
	return strings.ToLower(strings.TrimSpace(t.Mode))
}

// Tickets are the places in s of the ticket keys, as [start, end). A key
// next to a letter or digit is part of something else.
func (t Title) Tickets(s string) [][]int {
	p := t.TicketPattern
	if p == NoTicketPattern {
		return nil
	}
	if p == "" {
		p = DefaultTicketPattern
	}
	re, err := regexp.Compile(p)
	if err != nil { // Check reports it; the default is better than losing keys
		p, re = DefaultTicketPattern, regexp.MustCompile(DefaultTicketPattern)
	}
	var out [][]int
	for _, m := range re.FindAllStringIndex(s, -1) {
		if m[0] == m[1] || m[0] > 0 && alnum(s[m[0]-1]) && alnum(s[m[0]]) || m[1] < len(s) && alnum(s[m[1]]) && alnum(s[m[1]-1]) {
			continue
		}
		if p == DefaultTicketPattern && notTickets.MatchString(s[m[0]:m[1]]) {
			continue
		}
		out = append(out, m)
	}
	return out
}

func alnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
