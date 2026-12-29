package review

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Lookups of a major upgrade that a review couldn't finish (issue #146) are
// kept in the summary's state and done by the next review, which otherwise
// wouldn't look at the unchanged file that makes the upgrade again.

// UndoneLookups are the lookups for one major upgrade that weren't done.
type UndoneLookups struct {
	Library string       `json:"library"`
	From    string       `json:"from"`
	To      string       `json:"to"`
	Path    string       `json:"path"`
	Fold    bool         `json:"fold,omitempty"` // names ignore case
	Names   []undoneName `json:"names"`
}

// undoneName is a removedName in the state.
type undoneName struct {
	Name        string `json:"name"`
	Member      bool   `json:"member,omitempty"`
	Replacement string `json:"replacement,omitempty"`
	Pattern     string `json:"pattern,omitempty"`
	Change      string `json:"change,omitempty"`
	Label       string `json:"label,omitempty"`
}

// lateUse is a use found by a lookup that the last review didn't finish.
type lateUse struct {
	path string // the file that makes the upgrade
	line int
	name string
}

func newUndoneLookups(u UpgradeCheck, names []removedName, fold bool) UndoneLookups {
	out := UndoneLookups{Library: u.Library, From: u.From, To: u.To, Path: u.Path, Fold: fold}
	for _, n := range names {
		s := undoneName{Name: n.name, Member: n.member, Replacement: n.replacement, Change: n.change, Label: n.label}
		if n.pattern != nil {
			s.Pattern = n.pattern.String()
		}
		out.Names = append(out.Names, s)
	}
	return out
}

// lookups are the names to look up; one that can't be read is left out.
func (u UndoneLookups) lookups() []removedName {
	var out []removedName
	for _, s := range u.Names {
		n := removedName{name: s.Name, member: s.Member, replacement: s.Replacement, change: s.Change, label: s.Label}
		if !apiNameRe.MatchString(s.Name) {
			continue
		}
		if s.Pattern != "" {
			re, err := regexp.Compile(s.Pattern)
			if err != nil {
				continue
			}
			n.pattern = re
		}
		out = append(out, n)
	}
	return out
}

// UndoneUpgrades are the major-upgrade lookups the last review didn't finish.
func (s *State) UndoneUpgrades() ([]UndoneLookups, error) {
	if len(s.Upgrades) == 0 {
		return nil, nil
	}
	var out []UndoneLookups
	if err := unpackState(s.Upgrades, &out); err != nil {
		return nil, fmt.Errorf("upgrade lookups in the summary: %w", err)
	}
	return out, nil
}

func sameUpgrade(a, b UpgradeCheck) bool {
	return strings.EqualFold(a.Library, b.Library) && a.From == b.From && a.To == b.To && a.Path == b.Path
}

// finishUpgrades does the lookups the last review didn't finish, when this
// one wouldn't check the upgrade again anyway. A file with uses found counts
// as changed, so that it is reviewed again with them; the notes for the
// prompt are by path.
func (e *Engine) finishUpgrades(ctx context.Context, in *Input, res *Result, ups []UpgradeCheck) map[string]string {
	if in.OnlyPaths == nil || len(in.PrevUpgrades) == 0 || !e.Limits.CrossFile.On() {
		return nil
	}
	left := map[string]bool{}
	for i := range in.Files {
		f := &in.Files[i]
		// Files this review reads get the whole check.
		left[f.Path] = !in.OnlyPaths[f.Path] && (skipReason(f, &in.Repo) != "" || in.PrevCovered == nil || in.PrevCovered[f.Path] != "")
	}
	look := e.newAPILookup(*in, res)
	for _, u := range ups {
		if !left[u.Path] || u.Note != "" {
			continue
		}
		i := slices.IndexFunc(in.PrevUpgrades, func(p UndoneLookups) bool {
			return sameUpgrade(u, UpgradeCheck{Library: p.Library, From: p.From, To: p.To, Path: p.Path})
		})
		if i < 0 {
			continue
		}
		p := in.PrevUpgrades[i]
		if in.Search == nil { // keep them until there is a checkout
			res.undone = append(res.undone, p)
			continue
		}
		if names := p.lookups(); len(names) > 0 {
			look.run(ctx, &u, names, p.Fold, []string{"only what the last review left"})
			if !u.nothingKnown() {
				res.Upgrades = append(res.Upgrades, u)
			}
		}
	}
	if len(look.notes) > 0 {
		in.OnlyPaths = maps.Clone(in.OnlyPaths)
		for p := range look.notes {
			in.OnlyPaths[p] = true
		}
	}
	return look.notes
}

// findLateUses notes the uses that only this review could find.
func (r *Result) findLateUses(in Input) {
	for _, u := range r.Upgrades {
		for _, p := range in.PrevUpgrades {
			if !strings.EqualFold(p.Library, u.Library) {
				continue
			}
			for _, a := range slices.Concat(u.StillUsed, u.ChangedUsed) {
				if slices.ContainsFunc(p.Names, func(n undoneName) bool { return n.Name == a.ident && firstNonEmpty(n.Label, n.Name) == a.Name }) {
					r.lateUses = append(r.lateUses, lateUse{u.Path, u.Line, a.ident})
				}
			}
		}
	}
}

// namesLateUse reports whether a finding on an upgrade names a use the last
// review couldn't know of. Its comment on the same upgrade then doesn't
// cover the finding.
func (r *Result) namesLateUse(f Finding) bool {
	start := f.StartLine
	if start <= 0 {
		start = f.EndLine
	}
	return slices.ContainsFunc(r.lateUses, func(u lateUse) bool {
		return f.Path == u.path && f.Side != SideOld && start <= u.line && u.line <= f.EndLine && hasWord(f.Title+"\n"+f.Body, u.name)
	})
}
