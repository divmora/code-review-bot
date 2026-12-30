package review

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// PR-wide evidence (issue #79). Batches are built per file under a token
// budget and the verifier re-reads only the files that have findings, so a
// finding that says something is missing ("route not registered",
// "function not defined", "migration not added") can be wrong because
// another file of the same PR adds it, and nothing saw that file. Three
// cheap checks, before full cross-file context:
//   - the verifier gets the added lines of other changed files that mention
//     each finding's key identifiers, and the one-line summary of every
//     changed file (what the walkthrough is built from);
//   - a "missing" finding the verifier did not judge (verification off or
//     failed, or a finding it added) whose identifier another changed file
//     adds is posted as a question, not asserted;
//   - files that reference each other are packed into the same batch when
//     the budget allows, and every batch of a multi-batch review lists all
//     changed files.

// missingRe matches findings that claim something is absent elsewhere.
var missingRe = regexp.MustCompile(`(?i)\b(?:missing|never (?:set|defined|declared|registered|added|created|imported|exported|wired|mapped|configured)|not (?:be |been |yet )?(?:registered|defined|declared|added|created|implemented|imported|exported|wired|mapped|configured|exposed|routed|present|found|set|included)|not (?:among|part of|in) (?:the |this )?(?:changed |other )?(?:files|changes?|diff|pull request|merge request)|(?:does|do|did)(?: not|n't|n’t) exist|no (?:such |matching |corresponding )?(?:route|handler|endpoint|migration|definition|mapping|column|table|method|function|controller|action|key|entry)|undefined|unregistered|unknown (?:route|method|function|column|key|table)|(?:will|would|to) 404|404s?)\b`)

// claimsMissing reports whether a finding says something is not there.
func claimsMissing(f Finding) bool {
	return missingRe.MatchString(f.Title + "\n" + f.Body)
}

var (
	backtickRe = regexp.MustCompile("`([^`\n]{3,160})`")
	// uriRe finds paths and URIs outside backticks: /x/email_secret.
	uriRe = regexp.MustCompile(`(?:^|[\s"'(=])(/?[A-Za-z0-9_\-{}:.$]+(?:/[A-Za-z0-9_\-{}:.$]+)+)`)
	// identRe finds code-like identifiers outside backticks: camelCase,
	// snake_case, Pascal.Case and scope::names.
	identRe = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9]*(?:(?:_|::|->|\.)[A-Za-z0-9_]+|[a-z0-9][A-Z][A-Za-z0-9]*)+\b`)
	wordRe  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// findingTerms are the identifiers, paths and URIs a finding names, most
// specific first. Common words are left out: they would match unrelated
// lines.
func findingTerms(f Finding) []string {
	text := f.Title + "\n" + f.Body
	var raw []string
	for _, m := range backtickRe.FindAllStringSubmatch(text, -1) {
		raw = append(raw, strings.Fields(m[1])...)
	}
	rest := backtickRe.ReplaceAllString(text, " ")
	for _, m := range uriRe.FindAllStringSubmatch(rest, -1) {
		raw = append(raw, m[1])
	}
	raw = append(raw, identRe.FindAllString(rest, -1)...)

	own := map[string]bool{strings.ToLower(f.Path): true, strings.ToLower(baseName(f.Path)): true}
	seen := map[string]bool{}
	var out []string
	add := func(t string) {
		t = strings.Trim(t, "()[]{};,:'\"`.!?<>")
		if i := strings.IndexByte(t, '('); i > 0 {
			t = t[:i]
		}
		if !usefulTerm(t) || own[strings.ToLower(t)] || seen[t] {
			return
		}
		seen[t] = true
		out = append(out, t)
	}
	for _, t := range raw {
		t = strings.Trim(t, "()[]{};,:'\"`.!?<>")
		add(t)
		// A route may be registered without its leading slash or under a
		// prefix: /api/x/email_secret is 'x/email_secret' in a routes file.
		if strings.Contains(t, "/") && !strings.Contains(t, "://") {
			segs := strings.FieldsFunc(t, func(r rune) bool { return r == '/' })
			if len(segs) >= 2 {
				add(strings.Join(segs[len(segs)-2:], "/"))
			}
			if len(segs) >= 1 {
				add(segs[len(segs)-1])
			}
		}
		// Class::method, obj->method, pkg.Func: the member name alone too.
		for _, sep := range []string{"::", "->", "."} {
			if i := strings.LastIndex(t, sep); i > 0 && !strings.Contains(t, "/") {
				add(t[i+len(sep):])
			}
		}
	}
	return out
}

func baseName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// usefulTerm keeps terms specific enough to search for: a path, or a name
// with a digit, an underscore, a capital inside it, or at least 8 letters.
func usefulTerm(t string) bool {
	if len(t) < 4 || len(t) > 160 || keywords[t] || strings.ContainsAny(t, " \t") {
		return false
	}
	if strings.Trim(t, "/._-:{}$") == "" {
		return false
	}
	if strings.ContainsAny(t, "/_0123456789:") || len(t) >= 8 {
		return true
	}
	// camelCase or PascalCase, not an all-caps word like POST.
	return strings.ToLower(t[1:]) != t[1:] && strings.ToUpper(t) != t
}

// evidenceHit is an added line in another changed file that names a term.
type evidenceHit struct {
	path string
	line int
	term string
	text string // numbered window of the hunk around the line
}

const (
	maxHitsPerFinding = 3
	// A term added in more lines than this across the PR is too common to
	// tell anything (a column name, a helper used everywhere).
	maxTermHits = 12
)

// prEvidence finds added lines in other changed files that name one of the
// finding's terms. A term matched in too many lines is skipped as generic.
func prEvidence(f Finding, files []*diff.File) []evidenceHit {
	terms := findingTerms(f)
	if len(terms) == 0 {
		return nil
	}
	var hits []evidenceHit
	for _, t := range terms {
		var th []evidenceHit
		for _, df := range files {
			if df.Path == f.Path || isTest(df.Path) {
				continue
			}
			for _, h := range df.Hunks {
				for i, l := range h.Lines {
					if l.Kind != diff.Add || !strings.Contains(l.Text, t) || secretLine(l.Text) {
						continue
					}
					th = append(th, evidenceHit{path: df.Path, line: l.NewNo, term: t, text: hunkWindow(h, i, 2)})
				}
			}
			if len(th) > maxTermHits {
				break
			}
		}
		if len(th) > maxTermHits {
			continue
		}
		for _, hit := range th {
			if dup(hits, hit) {
				continue
			}
			hits = append(hits, hit)
			if len(hits) == maxHitsPerFinding {
				return hits
			}
		}
	}
	return hits
}

func dup(hits []evidenceHit, h evidenceHit) bool {
	for _, x := range hits {
		if x.path == h.path && x.line == h.line {
			return true
		}
	}
	return false
}

// hunkWindow renders n lines either side of h.Lines[i], diff-annotated.
func hunkWindow(h diff.Hunk, i, n int) string {
	var b strings.Builder
	for k := max(0, i-n); k <= min(len(h.Lines)-1, i+n); k++ {
		l := h.Lines[k]
		t := l.Text
		if secretLine(t) {
			t = "[line hidden: looks like a credential]"
		}
		switch l.Kind {
		case diff.Add:
			fmt.Fprintf(&b, "%5d + | %s\n", l.NewNo, t)
		case diff.Del:
			fmt.Fprintf(&b, "      - | %s\n", t)
		default:
			fmt.Fprintf(&b, "%5d   | %s\n", l.NewNo, t)
		}
	}
	return b.String()
}

// evidenceNote opens <pr_evidence> in the verification prompt.
const evidenceNote = `<note>
Added lines from OTHER files changed in this same pull request that name an identifier, path or URI a candidate
finding mentions. They were reviewed in another batch or in an earlier review. A finding that says something is missing,
not registered, not defined, not added or never set, or asks whether it was committed, is a false positive when one of
these lines adds it. Never anchor a finding here.
</note>
`

// evidenceBlock renders PR-wide evidence for the candidate findings
// (numbered from 1 as in <candidate_findings>), within maxChars. Findings
// that claim something is missing come first.
func evidenceBlock(fs []Finding, files []*diff.File, maxChars int) string {
	type entry struct {
		n       int
		missing bool
		hits    []evidenceHit
	}
	var es []entry
	for i, f := range fs {
		if hits := prEvidence(f, files); len(hits) > 0 {
			es = append(es, entry{i + 1, claimsMissing(f), hits})
		}
	}
	if len(es) == 0 {
		return ""
	}
	sort.SliceStable(es, func(i, j int) bool { return es[i].missing && !es[j].missing })
	head := "\n<pr_evidence>\n" + evidenceNote
	tail := "</pr_evidence>\n"
	var b strings.Builder
	used := len(head) + len(tail)
	for _, e := range es {
		var part strings.Builder
		fmt.Fprintf(&part, "<for_finding id=\"%d\">\n", e.n)
		for _, h := range e.hits {
			fmt.Fprintf(&part, "<code path=%q line=\"%d\" names=%q>\n%s</code>\n", h.path, h.line, h.term, h.text)
		}
		part.WriteString("</for_finding>\n")
		if used+part.Len() > maxChars {
			continue
		}
		used += part.Len()
		b.WriteString(part.String())
	}
	if b.Len() == 0 {
		return ""
	}
	return head + b.String() + tail
}

// wholeChange is files plus the others this pull request changes that the
// review doesn't read: those an earlier review read (issue #163), then those
// over max_files.
func (r *Result) wholeChange(files []*diff.File) []*diff.File {
	out := slices.Clone(files)
	seen := map[string]bool{}
	for _, f := range files {
		seen[f.Path] = true
	}
	for _, f := range slices.Concat(r.earlier, r.left) {
		if !seen[f.Path] {
			seen[f.Path] = true
			out = append(out, f)
		}
	}
	return out
}

// reviewedEarlier marks the files of an earlier review in the changed-files
// list.
const reviewedEarlier = "reviewed earlier, unchanged"

// manifest is the changed-files list of a review of files: it has the files
// of earlier reviews and those over max_files too.
func (r *Result) manifest(files []*diff.File, note string, maxChars int) string {
	marks := map[string]string{}
	for _, f := range r.earlier {
		marks[f.Path] = reviewedEarlier
	}
	for _, f := range files {
		delete(marks, f.Path)
	}
	return manifestBlock(r.wholeChange(files), r.FileSummaries, marks, note+earlierNote(len(marks))+overLimitNote(len(r.left)), maxChars)
}

// earlierNote travels with the changed-files list of a review that leaves
// out what earlier reviews read.
func earlierNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\n%s of them, marked %q, had their review before and haven't changed since. They are committed and part of this\n"+
		"pull request like the others, so what they add is there: never report it as missing or ask whether it was committed.", plural(n, "file", "files"), reviewedEarlier)
}

// manifestBlock lists changed files with their status, size, mark and
// one-line summary (when there is one), within maxChars. The summaries of
// marked files go first when there is no room for all.
func manifestBlock(files []*diff.File, summaries, marks map[string]string, note string, maxChars int) string {
	if len(files) == 0 {
		return ""
	}
	head := "\n<changed_files total=\"" + fmt.Sprint(len(files)) + "\">\n<note>\n" + note + "\n</note>\n"
	tail := "</changed_files>\n"
	var b strings.Builder
	used := len(head) + len(tail)
	entry := func(f *diff.File, summary bool) string {
		line := fmt.Sprintf("- %s (%s, +%d/-%d", f.Path, f.Status, f.AddedCount(), f.DeletedCount())
		if m := marks[f.Path]; m != "" {
			line += ", " + m
		}
		line += ")"
		if s := strings.TrimSpace(summaries[f.Path]); s != "" && summary {
			line += ": " + strings.ReplaceAll(s, "\n", " ")
		}
		return line + "\n"
	}
	total := used
	for _, f := range files {
		total += len(entry(f, true))
	}
	for i, f := range files {
		line := entry(f, total <= maxChars || marks[f.Path] == "")
		if used+len(line) > maxChars {
			fmt.Fprintf(&b, "- ... and %d more\n", len(files)-i)
			break
		}
		used += len(line)
		b.WriteString(line)
	}
	return head + b.String() + tail
}

// batchManifestNote travels with the changed-files list in review batches.
const batchManifestNote = `All files this pull request changes. This batch shows only some of them; the others are reviewed separately.
Before reporting that something is missing from the change (a route not registered, a function or class not defined,
a migration, config key or translation not added), consider that one of the other files may add it. If one plausibly
does, do not assert it is missing: either leave it out or ask with kind "question".`

// verifyManifestNote travels with the changed-files list in verification.
const verifyManifestNote = `All files this pull request changes, with the reviewer's one-line summary of each. A finding that
contradicts a summary (says something is missing that another file's summary says it adds) needs evidence from the
code; without it, it is a false positive or at most a question.`

// crossCheckMissing turns "X is missing" findings the verifier did not
// judge into questions when another changed file adds X. Verification off
// or failed, and findings the verifier added itself, have no verdict.
// Findings about a removal are left alone: a line that names the removed
// code is more likely a use of it than its replacement.
func crossCheckMissing(res *Result, fs []Finding, files []*diff.File, xf *crossFile) {
	for i := range fs {
		f := &fs[i]
		if f.Source == "secret-scan" || f.removal || f.Kind == KindQuestion || f.Verdict != "" || !claimsMissing(*f) || xf.stillNeeded(*f) {
			continue
		}
		hits := prEvidence(*f, files)
		if len(hits) == 0 {
			continue
		}
		var where []string
		for _, h := range hits {
			where = append(where, fmt.Sprintf("`%s:%d`", h.path, h.line))
		}
		f.Kind = KindQuestion
		if severityRank[f.Severity] > severityRank[Minor] {
			f.Severity = Minor // a question is not a defect until answered
		}
		f.Body += fmt.Sprintf("\n\n_Another file in this pull request mentions `%s` (%s), so this may already be handled. Please confirm._", hits[0].term, strings.Join(where, ", "))
		res.CrossChecked++
	}
}

// linkGroups groups files whose added lines reference each other: one
// defines a function or class another names, or both use the same path or
// URI literal. The value is the group's first path in sort order.
func linkGroups(files []*diff.File) map[string]string {
	type sets struct{ provides, uses map[string]bool }
	per := map[string]*sets{}
	var paths []string
	for _, f := range files {
		if per[f.Path] != nil {
			continue
		}
		s := &sets{map[string]bool{}, map[string]bool{}}
		per[f.Path] = s
		paths = append(paths, f.Path)
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.Kind != diff.Add || secretLine(l.Text) {
					continue
				}
				if d, ok := parseDefIn(f.Path, l.Text); ok && len(d.name) >= 4 && !keywords[d.name] {
					s.provides[d.name] = true
				}
				for _, lit := range stringRe.FindAllString(l.Text, -1) {
					v := strings.TrimPrefix(lit[1:len(lit)-1], "/")
					if strings.Contains(v, "/") && len(v) >= 4 && !strings.ContainsAny(v, " \t") && !strings.Contains(v, "://") {
						s.provides[v] = true
						s.uses[v] = true
					}
				}
				for _, w := range wordRe.FindAllString(l.Text, -1) {
					if len(w) >= 4 {
						s.uses[w] = true
					}
				}
			}
		}
	}
	sort.Strings(paths)
	parent := map[string]string{}
	for _, p := range paths {
		parent[p] = p
	}
	var find func(string) string
	find = func(p string) string {
		if parent[p] != p {
			parent[p] = find(parent[p])
		}
		return parent[p]
	}
	union := func(a, b string) {
		ra, rb := find(a), find(b)
		if ra == rb {
			return
		}
		if rb < ra {
			ra, rb = rb, ra
		}
		parent[rb] = ra
	}
	// A token many files share (a common helper, a base path) links
	// unrelated files: skip it.
	const maxFilesPerToken = 6
	providers := map[string][]string{}
	for _, p := range paths {
		for t := range per[p].provides {
			providers[t] = append(providers[t], p)
		}
	}
	for t, ps := range providers {
		var users []string
		for _, p := range paths {
			if per[p].uses[t] {
				users = append(users, p)
			}
		}
		if len(uniq(append(append([]string{}, ps...), users...))) > maxFilesPerToken {
			continue
		}
		for _, a := range ps {
			for _, b := range users {
				if a != b {
					union(a, b)
				}
			}
		}
	}
	out := map[string]string{}
	for _, p := range paths {
		out[p] = find(p)
	}
	return out
}
