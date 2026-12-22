package config

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// LabelRule is one labels.require entry: a label matching Parent needs
// exactly one label matching each of Companions next to it.
type LabelRule struct {
	Parent     string
	Companions []string
}

// Rules are the require entries in a stable order.
func (l Labels) Rules() []LabelRule {
	out := make([]LabelRule, 0, len(l.Require))
	for p, c := range l.Require {
		out = append(out, LabelRule{Parent: p, Companions: c})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Parent < out[j].Parent })
	return out
}

// Limit is the most labels to pick.
func (l Labels) Limit() int {
	if l.Max <= 0 {
		return 4
	}
	return l.Max
}

// LabelGlob matches a label name against a pattern: * any run of
// characters, ? one; case-insensitive; anything else is literal.
func LabelGlob(pattern, name string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	if !strings.ContainsAny(pattern, "*?") {
		return strings.EqualFold(pattern, name)
	}
	var b strings.Builder
	b.WriteString("(?i)^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	return err == nil && re.MatchString(name)
}

// LabelGlobAny reports whether any of the patterns matches name.
func LabelGlobAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if LabelGlob(p, name) {
			return true
		}
	}
	return false
}

// Warnings name deny and require rules that are valid but can't work as
// written. project are the labels the project has; nil when they aren't
// known, and then only the patterns are compared with each other.
func (l Labels) Warnings(project []string) []string {
	if len(l.Deny) == 0 && len(l.Require) == 0 {
		return nil
	}
	var out []string
	warn := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	allowed := append(append([]string{}, l.Allow...), l.SuggestOnly...)

	// exists: the project may have a label the pattern matches; usable: one
	// that may also be picked (allowed and not denied).
	var exists, usable func(pattern string) bool
	if project != nil {
		var matched, cands []string
		for _, n := range project {
			if !LabelGlobAny(allowed, n) {
				continue
			}
			matched = append(matched, n)
			if !LabelGlobAny(l.Deny, n) {
				cands = append(cands, n)
			}
		}
		if len(matched) > 0 && len(cands) == 0 {
			warn("labels.deny removes every project label that labels.allow matches: no label is ever picked")
		}
		in := func(names []string) func(string) bool {
			return func(pattern string) bool {
				for _, n := range names {
					if LabelGlob(pattern, n) {
						return true
					}
				}
				return false
			}
		}
		exists, usable = in(project), in(cands)
	} else {
		denied := func(pattern string) bool {
			for _, d := range l.Deny {
				if globCovers(d, pattern) {
					return true
				}
			}
			return false
		}
		if len(allowed) > 0 {
			all := true
			for _, a := range allowed {
				all = all && denied(a)
			}
			if all {
				warn("labels.deny covers everything labels.allow matches: no label is ever picked")
			}
		}
		exists = func(string) bool { return true }
		usable = func(pattern string) bool {
			if denied(pattern) {
				return false
			}
			for _, a := range allowed {
				if globsOverlap(a, pattern) {
					return true
				}
			}
			// Without allow patterns here, the repository's own config may
			// have them.
			return len(allowed) == 0
		}
	}

	for _, r := range l.Rules() {
		if !exists(r.Parent) {
			warn("labels.require %q matches no project label: the rule never applies", r.Parent)
		}
		for _, c := range r.Companions {
			switch {
			case !exists(c):
				warn("labels.require %q: %q matches no project label, so %q is never picked", r.Parent, c, r.Parent)
			case !usable(c):
				warn("labels.require %q: no label matching %q may be picked (labels.allow, labels.deny), so %q is never picked", r.Parent, c, r.Parent)
			}
		}
		if n := 1 + len(r.Companions); n > l.Limit() {
			warn("labels.require %q needs %d labels together, over labels.max %d", r.Parent, n, l.Limit())
		}
	}
	return out
}

// globsOverlap reports whether some name matches both patterns.
func globsOverlap(a, b string) bool {
	return globTable(a, b, func(x, y rune) bool { return x == y || x == '?' || y == '?' }, true)
}

// globCovers reports whether wide matches every name that narrow matches
// (it may miss a case, never claims one wrongly).
func globCovers(wide, narrow string) bool {
	return globTable(wide, narrow, func(x, y rune) bool { return y != '*' && (x == y || x == '?') }, false)
}

// globTable compares two patterns from their ends: same says whether two
// characters can match each other, and bothStars whether a * in b is a
// wildcard too, or only something a * in a can take in.
func globTable(a, b string, same func(x, y rune) bool, bothStars bool) bool {
	x, y := []rune(strings.ToLower(strings.TrimSpace(a))), []rune(strings.ToLower(strings.TrimSpace(b)))
	if len(x) == 0 || len(y) == 0 {
		return false
	}
	t := make([][]bool, len(x)+1)
	for i := range t {
		t[i] = make([]bool, len(y)+1)
	}
	for i := len(x); i >= 0; i-- {
		for j := len(y); j >= 0; j-- {
			switch {
			case i == len(x) && j == len(y):
				t[i][j] = true
			case i < len(x) && x[i] == '*':
				t[i][j] = t[i+1][j] || (j < len(y) && t[i][j+1])
			case bothStars && j < len(y) && y[j] == '*':
				t[i][j] = t[i][j+1] || (i < len(x) && t[i+1][j])
			case i < len(x) && j < len(y):
				t[i][j] = same(x[i], y[j]) && t[i+1][j+1]
			}
		}
	}
	return t[0][0]
}
