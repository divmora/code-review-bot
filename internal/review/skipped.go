package review

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// The summary's list of skipped files: many files skipped for the same
// reason are shown by folder, followed by the path_filters entries that
// would accept them (issue #149).

const (
	minSkippedGroup    = 3  // files shown as one folder
	maxFilterHints     = 10 // path_filters entries suggested
	maxFilterExtension = 4  // extensions per folder, else the whole folder
)

// skippedGroup is a file, or the files of a folder.
type skippedGroup struct {
	dir   string // "" for a single file
	paths []string
}

// groupSkipped sorts files by folder. A folder that also holds one of keep,
// at any depth, is split further, so that no group (and no path_filters
// entry made from it) covers a file that was reviewed.
func groupSkipped(paths, keep []string) []skippedGroup {
	if len(paths) >= minSkippedGroup {
		dir := commonDir(paths)
		if dir != "" && !slices.ContainsFunc(keep, func(p string) bool { return strings.HasPrefix(p, dir+"/") }) {
			return []skippedGroup{{dir, paths}}
		}
		sub := map[string][]string{} // by the folder below dir, "" for dir itself
		var order []string
		for _, p := range paths {
			first, _, below := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(p, dir), "/"), "/")
			if !below {
				first = ""
			}
			if sub[first] == nil {
				order = append(order, first)
			}
			sub[first] = append(sub[first], p)
		}
		var out []skippedGroup
		for _, k := range order {
			if k == "" {
				for _, p := range sub[k] {
					out = append(out, skippedGroup{"", []string{p}})
				}
				continue
			}
			out = append(out, groupSkipped(sub[k], keep)...)
		}
		return out
	}
	var out []skippedGroup
	for _, p := range paths {
		out = append(out, skippedGroup{"", []string{p}})
	}
	return out
}

// commonDir is the deepest folder that holds all paths ("" for the root).
func commonDir(paths []string) string {
	dir := path.Dir(paths[0])
	for _, p := range paths[1:] {
		for dir != "." && !strings.HasPrefix(p, dir+"/") {
			dir = path.Dir(dir)
		}
	}
	if dir == "." {
		return ""
	}
	return dir
}

// filters are the path_filters entries that exclude the group's files, as
// narrow as is practical.
func (g skippedGroup) filters() []string {
	if g.dir == "" {
		return []string{"!" + g.paths[0]}
	}
	exts := map[string]bool{}
	for _, p := range g.paths {
		exts[path.Ext(p)] = true
	}
	if exts[""] || len(exts) > maxFilterExtension {
		return []string{"!" + g.dir + "/**"}
	}
	var out []string
	for _, e := range sortedKeys(exts) {
		out = append(out, "!"+g.dir+"/**/*"+e)
	}
	return out
}

// skippedList is the skipped files as a Markdown list.
func skippedList(res *Result) string {
	byReason := map[string][]string{}
	hint := map[string]bool{} // reasons path_filters can settle
	var reasons []string
	keep := slices.Concat(res.Reviewed, res.Unchanged)
	for _, s := range res.Skipped {
		if byReason[s.Reason] == nil {
			reasons = append(reasons, s.Reason)
		}
		byReason[s.Reason] = append(byReason[s.Reason], s.Path)
		waits := s.Reason == SkipOverLimit || s.Reason == SkipTooManyDeletions || strings.HasPrefix(s.Reason, SkipDeletionTooLarge+";")
		if waits || s.used {
			keep = append(keep, s.Path)
		}
		hint[s.Reason] = s.Unreviewed() && !waits && !s.used
	}
	var b strings.Builder
	var filters []string
	for _, r := range reasons {
		if r == SkipOverLimit { // in order of risk
			ps := byReason[r]
			for _, p := range ps[:min(len(ps), maxSkippedOut)] {
				fmt.Fprintf(&b, "- `%s` — %s\n", p, r)
			}
			if n := len(ps) - maxSkippedOut; n > 0 {
				fmt.Fprintf(&b, "- and %d more %s\n", n, r)
			}
			continue
		}
		others := slices.DeleteFunc(slices.Clone(keep), func(p string) bool { return slices.Contains(byReason[r], p) })
		groups := groupSkipped(byReason[r], others)
		for i, g := range groups {
			if i == maxSkippedOut {
				left := 0
				for _, g := range groups[i:] {
					left += len(g.paths)
				}
				fmt.Fprintf(&b, "- and %d more: %s\n", left, r)
				break
			}
			if g.dir == "" {
				fmt.Fprintf(&b, "- `%s` — %s\n", g.paths[0], r)
			} else {
				fmt.Fprintf(&b, "- `%s/` (%d files) — %s\n", g.dir, len(g.paths), r)
			}
		}
		if hint[r] {
			for _, g := range groups {
				for _, f := range g.filters() {
					if !slices.Contains(filters, f) {
						filters = append(filters, f)
					}
				}
			}
		}
	}
	if len(filters) == 0 {
		return b.String()
	}
	b.WriteString("\nTo accept changes to files like these without a review, now and later, add what fits to `.codereview.yaml` on the target branch:\n\n```yaml\npath_filters:\n")
	for _, f := range filters[:min(len(filters), maxFilterHints)] {
		fmt.Fprintf(&b, "  - %q\n", f)
	}
	b.WriteString("```\n")
	if n := len(filters) - maxFilterHints; n > 0 {
		fmt.Fprintf(&b, "\n(%d more not listed)\n", n)
	}
	return b.String()
}
