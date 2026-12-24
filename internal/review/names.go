package review

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Made-up names: a finding can rest on something that doesn't exist ("names
// are stored encrypted, use NameCrypt::open()"). It reads as if the reviewer
// had seen that code, and the verifier can't tell. So the names a finding
// writes as code are looked up, and the verifier is told which of them are
// nowhere in the repository or the change.

const maxNameLookups = 16 // names looked up per verification call

const unknownNamesNote = `<note>
Names the candidate findings write as code that are nowhere in this repository or this pull request (searched as whole
words). The reviewer did not see them in the code, and may have made them up. When a finding's claim rests on such a name
(the repository has a helper for this, a column holds that, values are stored a certain way because a class handles
them), look for other evidence in the code shown; without any, the finding is a "false_positive".
A missing name proves nothing by itself. It can come from the language, a framework or a library, be generated or built
from parts (getters, scopes, accessors), or be something the finding suggests adding. When the code shown has the
problem and only the suggested remedy names something unknown, judge the problem on its own.
Not searched: vendor, node_modules, third_party, dist and build folders, *.min.js, binary files, other repositories.
</note>
`

var (
	// codeNameRe finds words; group 2 is set when one is called.
	codeNameRe = regexp.MustCompile(`(\w+)(\()?`)
	// proseCodeRe finds code outside backticks: Owner::member, a->b, name().
	proseCodeRe = regexp.MustCompile(`[A-Za-z_][\w\\]*(?:(?:::|->)\$?[A-Za-z_]\w*)+(?:\(\))?|\b[A-Za-z_]\w*\(\)`)
	// innerCapRe matches camelCase and PascalCase names of two words or more.
	innerCapRe = regexp.MustCompile(`[a-z0-9][A-Z]`)
)

// codeNames are the names a finding writes as code: called functions first,
// then classes, members and the like. Files, paths and plain words are left
// out.
func codeNames(f Finding) []string {
	text := f.Title + "\n" + f.Body
	var spans []string
	for _, m := range backtickRe.FindAllStringSubmatch(text, -1) {
		spans = append(spans, m[1])
	}
	spans = append(spans, proseCodeRe.FindAllString(backtickRe.ReplaceAllString(text, " "), -1)...)

	var calls, others []string
	seen := map[string]bool{}
	for _, s := range spans {
		if strings.Contains(s, "/") || (fileNameRe.FindString(s) == s && moduleExts[path.Ext(s)]) {
			continue // a path, a URI or a file
		}
		for _, m := range codeNameRe.FindAllStringSubmatch(s, -1) {
			name, called := m[1], m[2] != ""
			// In a longer span only names that can't be plain words count.
			plain := name != s && !called && !strings.Contains(name, "_") && !innerCapRe.MatchString(name)
			if plain || name[0] >= '0' && name[0] <= '9' || seen[name] || !usefulTerm(name) {
				continue
			}
			seen[name] = true
			if called {
				calls = append(calls, name)
			} else {
				others = append(others, name)
			}
		}
	}
	return append(calls, others...)
}

// unknownNamesBlock lists the names of each candidate finding (numbered from
// 1 as in <candidate_findings>) that are nowhere in the code.
func unknownNamesBlock(ctx context.Context, in Input, fs []Finding) string {
	if in.Search == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	known := map[string]bool{}
	var b strings.Builder
	for i, f := range fs {
		var unknown []string
		for _, n := range codeNames(f) {
			found, done := known[n]
			if !done {
				if len(known) == maxNameLookups {
					continue
				}
				found = inCode(ctx, in, n)
				known[n] = found
			}
			if !found {
				unknown = append(unknown, n)
			}
		}
		if len(unknown) > 0 {
			b.WriteString("- finding " + strconv.Itoa(i+1) + ": " + strings.Join(unknown, ", ") + "\n")
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n<unknown_names>\n" + unknownNamesNote + b.String() + "</unknown_names>\n"
}

// inCode reports whether the change or the repository has a name. A failed
// search counts as found: it says nothing.
func inCode(ctx context.Context, in Input, name string) bool {
	if slices.ContainsFunc(in.Files, func(f diff.File) bool {
		return slices.ContainsFunc(f.Hunks, func(h diff.Hunk) bool {
			return slices.ContainsFunc(h.Lines, func(l diff.Line) bool { return hasWord(l.Text, name) })
		})
	}) {
		return true
	}
	ms, more, err := in.Search.Grep(ctx, name, 1)
	return err != nil || more || len(ms) > 0
}
