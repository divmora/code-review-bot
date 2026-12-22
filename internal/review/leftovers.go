package review

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Leftovers: when a change replaces one way of doing something with
// another (a call, a label, a key), the places that still do it the old
// way are often the bug, and they are on lines the change didn't touch.
// For each replaced name or text this looks up where the old one is still
// used and shows the reviewer those lines.

// leftover is a replaced name or text and the places that still have it.
type leftover struct {
	term  string
	line  int // new-side line of its replacement
	sites []snippet
	total int
}

const (
	maxLeftoverTerms = 8  // looked up per file
	maxLeftoverSites = 25 // used more often: a generic name, or not a replacement
	leftoverShown    = 4  // places shown with their code
	leftoverContext  = 2
	maxSwapLines     = 2 // removed lines in a swap of one call for another
)

var (
	quotedRe     = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|'((?:[^'\\]|\\.)*)'`)
	htmlTextRe   = regexp.MustCompile(`>([^<>{}]{6,120})<`)
	memberCallRe = regexp.MustCompile(`(?:^|[^\w$.])([A-Za-z_$][\w$]*)\.([A-Za-z_$][\w$]*)\s*\(`)
	tokenRe      = regexp.MustCompile(`[A-Za-z0-9_$]+`)
)

// replacedTerms finds what a file's change replaces: the calls and texts of
// a removed line that the added lines beside it don't have, when those are a
// rewrite of that line or call something new instead. A call that stays but
// now sits next to a new one counts too: it got a guard or an alternative
// (if (inApp()) { … } else { window.open(…) }) that its other uses may lack.
// In a larger rewrite the lines beside a call say little about it, so only a
// line that was itself rewritten counts there.
func replacedTerms(f *diff.File) []leftover {
	var out []leftover
	seen := map[string]bool{}
	for _, h := range f.Hunks {
		for i := 0; i < len(h.Lines); {
			if h.Lines[i].Kind == diff.Context {
				i++
				continue
			}
			var dels, adds []diff.Line
			for ; i < len(h.Lines) && h.Lines[i].Kind != diff.Context; i++ {
				if h.Lines[i].Kind == diff.Del {
					dels = append(dels, h.Lines[i])
				} else {
					adds = append(adds, h.Lines[i])
				}
			}
			if len(dels) == 0 || len(adds) == 0 {
				continue
			}
			var had, has []string
			var block strings.Builder
			for _, d := range dels {
				had = append(had, calls(d.Text)...)
			}
			for _, a := range adds {
				has = append(has, calls(a.Text)...)
				block.WriteString(a.Text + "\n")
			}
			newCall := len(dels) <= maxSwapLines && slices.ContainsFunc(has, func(n string) bool { return !slices.Contains(had, n) })
			for _, d := range dels {
				if secretLine(d.Text) {
					continue
				}
				near, like := closest(d.Text, adds)
				var terms []string
				if like || newCall {
					for _, n := range calls(d.Text) {
						if newCall || !strings.Contains(block.String(), n) {
							terms = append(terms, n)
						}
					}
				}
				if like {
					for _, t := range texts(d.Text) {
						if !strings.Contains(block.String(), t) {
							terms = append(terms, t)
						}
					}
				}
				for _, t := range terms {
					if seen[t] || len(out) == maxLeftoverTerms {
						continue
					}
					seen[t] = true
					out = append(out, leftover{term: t, line: near})
				}
			}
		}
	}
	return out
}

// frameworkCalls are calls of common libraries and frameworks (lower case).
// They are used for many unrelated things, so an old use left in place says
// nothing.
var frameworkCalls = setOf(
	// PHP, Laravel
	"array_key_exists", "array_merge", "array_push", "array_filter", "array_map", "in_array", "is_array", "is_null", "empty",
	"json_encode", "json_decode", "number_format", "str_replace", "strtolower", "strtoupper", "strtotime", "sprintf",
	"response", "toarray", "tosql", "orderby", "groupby", "wherein", "wherenull", "wherenotnull", "wherenotin", "wherebetween",
	"whereraw", "selectraw", "leftjoin", "firstorfail", "findorfail", "updateorcreate", "begintransaction", "rollback",
	"getmessage", "validate", "withheaders", "paginate",
	// JavaScript, jQuery, Angular
	"foreach", "tostring", "parseint", "parsefloat", "tofixed", "stringify", "indexof", "includes", "settimeout",
	"setinterval", "cleartimeout", "preventdefault", "stoppropagation", "addeventlistener", "queryselector",
	"queryselectorall", "getelementbyid", "createelement", "appendchild", "addclass", "removeclass", "hasclass",
	"toggleclass", "tolowercase", "touppercase", "hasownproperty", "replaceall", "findindex", "usestate", "useeffect",
	// Python, Java, Go
	"setdefault", "startswith", "endswith", "isinstance", "getattr", "hasattr", "setattr", "enumerate", "tolist",
	"equalsignorecase", "isempty", "containskey", "hasprefix", "hassuffix", "trimspace", "fieldsfunc",
	// receiver.method
	"console.log", "console.warn", "console.error", "json.parse", "math.round", "math.floor", "object.keys", "object.values",
	"object.assign", "array.from", "promise.all", "date.now",
)

// calls are the calls in a line worth looking up: the function's name, or
// with its receiver when the name alone says little (window.open).
func calls(line string) []string {
	var out []string
	for _, n := range calledNames(line) {
		if usefulTerm(n) && !frameworkCalls[strings.ToLower(n)] {
			out = append(out, n)
		}
	}
	line = stringRe.ReplaceAllString(line, `""`)
	if i := strings.Index(line, "//"); i >= 0 {
		line = line[:i]
	}
	for _, m := range memberCallRe.FindAllStringSubmatch(line, -1) {
		n := m[1] + "." + m[2]
		if !usefulTerm(m[2]) && m[1] != "this" && m[1] != "self" && len(m[1]) >= 4 && !frameworkCalls[strings.ToLower(n)] {
			out = append(out, n)
		}
	}
	return out
}

// closest returns the added line most like text, and whether it is a
// rewrite of it (at least half of their words are the same).
func closest(text string, adds []diff.Line) (line int, like bool) {
	want := setOf(tokenRe.FindAllString(text, -1)...)
	line, best := adds[0].NewNo, 0.0
	for _, a := range adds {
		got := setOf(tokenRe.FindAllString(a.Text, -1)...)
		same := 0
		for w := range got {
			if want[w] {
				same++
			}
		}
		all := len(want) + len(got) - same
		if all == 0 {
			continue
		}
		if s := float64(same) / float64(all); s > best {
			line, best = a.NewNo, s
		}
	}
	return line, best >= 0.5
}

// texts are the quoted strings and the HTML text of a line that are
// specific enough to look for.
func texts(line string) []string {
	var out []string
	for _, re := range []*regexp.Regexp{quotedRe, htmlTextRe} {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			t := strings.TrimSpace(strings.Join(m[1:], ""))
			if len(t) < 6 || len(t) > 120 || !strings.ContainsAny(strings.ToLower(t), "abcdefghijklmnopqrstuvwxyz") {
				continue
			}
			if strings.Contains(t, " ") || usefulTerm(t) {
				out = append(out, t)
			}
		}
	}
	return out
}

// findLeftovers looks up where each replaced term is still used, in the
// changed files' new content and, with a search, in the repository.
func (cf *crossFile) findLeftovers(ctx context.Context, in Input, fc *fileCache, files []*diff.File, contents map[string]string) {
	// What the change itself writes is not left behind.
	added := map[string]map[int]bool{}
	done := map[string]bool{}
	for _, f := range files {
		added[f.Path] = f.AddedLines()
	}
	for _, f := range files {
		if isTest(f.Path) || onlyRemoves(f) {
			continue
		}
		for _, lo := range replacedTerms(f) {
			if done[lo.term] {
				continue // the same change in several files: say it once
			}
			done[lo.term] = true
			sites := map[string][]int{}
			total := 0
			for _, p := range sortedMapKeys(contents) {
				if isTest(p) || !strings.Contains(contents[p], lo.term) {
					continue
				}
				for i, l := range strings.Split(contents[p], "\n") {
					if !added[p][i+1] && hasWord(l, lo.term) {
						sites[p] = append(sites[p], i+1)
						total++
					}
				}
			}
			if in.Search != nil && total <= maxLeftoverSites {
				ms, more, err := in.Search.Grep(ctx, lo.term, grepLimit)
				if err != nil || more {
					continue
				}
				for _, m := range ms {
					if _, ok := contents[m.Path]; ok || cf.excludeAll && cf.changed[m.Path] || isTest(m.Path) || !usable(&in.Repo, m.Path) || len(m.Text) > 500 {
						continue
					}
					sites[m.Path] = append(sites[m.Path], m.Line)
					total++
				}
			}
			if total == 0 || total > maxLeftoverSites {
				continue
			}
			lo.total = total
			// The same file first, then the nearest ones.
			paths := sortedMapKeys(sites)
			sort.SliceStable(paths, func(i, j int) bool { return nearness(f.Path, paths[i]) > nearness(f.Path, paths[j]) })
			for _, p := range paths {
				lines := strings.Split(strings.TrimSuffix(contents[p], "\n"), "\n")
				if _, ok := contents[p]; !ok {
					lines = fc.lines(ctx, p)
				}
				for _, n := range sites[p] {
					if n > len(lines) || len(lo.sites) == leftoverShown {
						continue
					}
					from, to := max(1, n-leftoverContext), min(len(lines), n+leftoverContext)
					if k := len(lo.sites) - 1; k >= 0 && lo.sites[k].path == p && from <= lo.sites[k].to+1 {
						lo.sites[k].to = to
						lo.sites[k].text = numbered(lines, lo.sites[k].from, to)
						continue
					}
					lo.sites = append(lo.sites, snippet{path: p, from: from, to: to, text: numbered(lines, from, to)})
				}
			}
			cf.leftovers[f.Path] = append(cf.leftovers[f.Path], lo)
			cf.stats.Leftovers++
		}
	}
}

// hasWord reports whether line has term with no letter, digit or
// underscore touching it, like git grep -w.
func hasWord(line, term string) bool {
	word := func(b byte) bool {
		return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
	}
	for from := 0; ; {
		i := strings.Index(line[from:], term)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(term)
		if (i == 0 || !word(line[i-1])) && (end == len(line) || !word(line[end])) {
			return true
		}
		from = i + 1
	}
}

// nearness is how many leading path segments two files share; a file is
// nearest to itself.
func nearness(a, b string) int {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(as) && n < len(bs) && as[n] == bs[n] {
		n++
	}
	return n
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// render is the leftover as shown to the model.
func (lo leftover) render(path string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<still_used old=%q changed_at=\"%s:%d\" places=\"%d\">\n", lo.term, path, lo.line, lo.total)
	for _, s := range lo.sites {
		fmt.Fprintf(&b, "<code path=%q lines=\"%d-%d\">\n%s</code>\n", s.path, s.from, s.to, s.text)
	}
	b.WriteString("</still_used>\n")
	return b.String()
}
