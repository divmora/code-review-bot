package review

import (
	"context"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// Cross-file context (issue #69): the reviewer and the verifier see the
// diff and the changed file, so a changed signature or return value whose
// callers were not updated, or a call into code whose contract the change
// misreads, goes unnoticed. For each batch this adds, within the token
// budget:
//   - call sites in other files of the functions and types the change
//     defines or edits (callers);
//   - definitions in other files of the functions the added lines call
//     (callees).
// Symbols are found with regular expressions for common languages and
// looked up with a CodeSearch (git grep). It is a first step; a parser or
// LSP would resolve them exactly.

// CrossFileStats reports what cross-file context the review used.
type CrossFileStats struct {
	// Source is where symbols were looked up ("git <sha>", "working tree").
	Source string `json:"source,omitempty"`
	// Symbols counts the symbols looked up, CallSites and Definitions what
	// was found for them (before each prompt's token budget).
	Symbols     int `json:"symbols"`
	CallSites   int `json:"call_sites"`
	Definitions int `json:"definitions"`
	// Leftovers counts replaced calls and texts still used elsewhere.
	Leftovers int `json:"leftovers,omitempty"`
	// Note says why there was none or only some.
	Note string `json:"note,omitempty"`
}

// defRes match the definition of a function, method or type in common
// languages; the first non-empty group is the name. method marks member
// definitions (called as x.name(...)).
var defRes = []struct {
	re     *regexp.Regexp
	method bool
	typ    bool
	// indented: an indented match is a method (Python, Ruby def).
	indented bool
}{
	// Go
	{re: regexp.MustCompile(`^\s*func\s+\([^)]*\)\s*([A-Za-z_]\w*)\s*[\[(]`), method: true},
	{re: regexp.MustCompile(`^\s*func\s+([A-Za-z_]\w*)\s*[\[(]`)},
	{re: regexp.MustCompile(`^\s*type\s+([A-Za-z_]\w*)\s+(?:struct|interface)\b`), typ: true},
	// Python, Ruby
	{re: regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+(?:self\.)?([A-Za-z_]\w*[?!]?)`), indented: true},
	// classes and other types, in most languages
	{re: regexp.MustCompile(`^\s*(?:(?:export|default|public|private|protected|internal|static|final|abstract|sealed|data|open|partial)\s+)*(?:class|interface|enum|struct|trait|record|object)\s+([A-Za-z_]\w*)`), typ: true},
	// JavaScript, TypeScript, PHP
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)\s*[<(]`)},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::[^=]+)?=>`)},
	// $scope.save = function (…), save: function (…)
	{re: regexp.MustCompile(`^\s*(?:[\w$]+\.)+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s+)?(?:function\b|\([^)]*\)\s*=>)`), method: true},
	{re: regexp.MustCompile(`^\s*([A-Za-z_$][\w$]*)\s*:\s*(?:async\s+)?function\b`), method: true},
	// Java, C#, Kotlin, TypeScript members (a modifier first)
	{re: regexp.MustCompile(`^\s*(?:(?:public|private|protected|internal|static|final|abstract|synchronized|override|virtual|async|suspend|open)\s+)+(?:fun\s+)?[\w<>\[\],.?: ]*?\b([A-Za-z_]\w*)\s*\(`), method: true},
	{re: regexp.MustCompile(`^\s*(?:(?:override|suspend|inline|private|internal)\s+)*fun\s+(?:<[^>]*>\s*)?(?:[\w.]+\.)?([A-Za-z_]\w*)\s*\(`)},
	// Rust
	{re: regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+([A-Za-z_]\w*)`)},
}

type defInfo struct {
	name   string
	method bool
	typ    bool
}

// parseDef reports the symbol a line defines.
func parseDef(line string) (defInfo, bool) {
	for _, d := range defRes {
		m := d.re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[len(m)-1]
		if keywords[name] {
			continue
		}
		method := d.method
		if d.indented && m[1] != "" {
			method = true
		}
		return defInfo{name: name, method: method, typ: d.typ}, true
	}
	return defInfo{}, false
}

// bareMethodRe is the start of a JavaScript or TypeScript class or object
// method without a modifier that names it one: `save(row): void {`.
var bareMethodRe = regexp.MustCompile(`^\s+(?:(?:static|async|get|set)\s+)*\*?([A-Za-z_$][\w$]*)\s*(?:<[^()]*>)?\(`)

// bodyRe is what follows a method's parameters: a return type and "{".
var bodyRe = regexp.MustCompile(`^\s*(?::[^;={]+)?\{`)

// parseDefIn is parseDef for a line of the file at path. In JavaScript and
// TypeScript it also knows methods without a modifier; elsewhere the same
// text can be a call with a trailing block (Kotlin, Ruby).
func parseDefIn(path, line string) (defInfo, bool) {
	if d, ok := parseDef(line); ok || !isScript(path) {
		return d, ok
	}
	m := bareMethodRe.FindStringSubmatchIndex(line)
	if m == nil || keywords[line[m[2]:m[3]]] {
		return defInfo{}, false
	}
	depth := 1
	for i := m[1]; i < len(line); i++ {
		switch line[i] {
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			return defInfo{name: line[m[2]:m[3]], method: true}, bodyRe.MatchString(line[i+1:])
		}
	}
	return defInfo{}, false
}

func isScript(p string) bool {
	switch path.Ext(p) {
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts", ".vue":
		return true
	}
	return false
}

// keywords and names too generic to look up: their "call sites" would be
// unrelated code.
var keywords = setOf(
	"if", "for", "while", "switch", "case", "return", "func", "function", "fn", "def", "catch", "try", "with", "elif",
	"else", "do", "new", "delete", "typeof", "sizeof", "await", "async", "yield", "go", "defer", "select", "match",
	"make", "len", "cap", "append", "copy", "close", "panic", "recover", "print", "println", "printf", "min", "max",
	"int", "int64", "int32", "uint", "uint64", "float64", "string", "bool", "byte", "rune", "error", "any", "map",
	"str", "list", "dict", "set", "tuple", "range", "isinstance", "super", "self", "this", "require", "import",
	"main", "init", "__init__", "constructor", "toString", "String", "Error", "equals", "hashCode", "Close", "Len",
	"Less", "Swap", "Get", "Set", "Run", "get", "set", "run", "setUp", "tearDown", "render", "apply", "call", "then",
	"assert", "expect", "describe", "it", "test", "log", "Println", "Printf", "Sprintf", "Errorf", "Fatalf", "Fatal",
	"Helper", "push", "map", "filter", "join", "split", "format", "keys", "values", "items", "open", "Contains",
	"Equal", "NoError", "Nil", "NotNil", "True", "False",
)

func setOf(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

var callRe = regexp.MustCompile(`(\.)?\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
var stringRe = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|` + "`[^`]*`")

// calledNames are the functions a line of code calls.
func calledNames(line string) []string {
	line = stringRe.ReplaceAllString(line, `""`)
	if i := strings.Index(line, "//"); i >= 0 {
		line = line[:i]
	}
	t := strings.TrimSpace(line)
	if strings.HasPrefix(t, "#") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "/*") {
		return nil
	}
	if _, ok := parseDef(line); ok {
		return nil
	}
	var out []string
	for _, m := range callRe.FindAllStringSubmatch(line, -1) {
		if n := m[2]; len(n) >= 3 && !keywords[n] {
			out = append(out, n)
		}
	}
	return out
}

// symbol is one name to look up.
type symbol struct {
	defInfo
	// caller: the change defines or edits it, so its call sites matter;
	// otherwise the change calls it and its definition matters.
	caller bool
	// removed: the change deletes it, so any remaining mention matters.
	removed bool
	// module: a deleted file's module name; only import-like lines count.
	module bool
	// from is the changed file it came from.
	from string
}

// key identifies a lookup: the same name can be looked up for its callers,
// its definition and, once removed, for any remaining mention.
func (s symbol) key() string { return fmt.Sprint(s.caller, s.removed, s.module, s.name) }

// fileSymbols finds the symbols a file's change touches, most useful
// first: definitions on changed lines (a new signature), then the
// functions enclosing changed lines, then the functions added lines call.
func fileSymbols(f *diff.File, content string) (defs, encl, calls []symbol) {
	lines := strings.Split(content, "\n")
	seen := map[string]bool{}
	add := func(list *[]symbol, s symbol) {
		key := fmt.Sprint(s.caller, s.name)
		if !seen[key] {
			seen[key] = true
			*list = append(*list, s)
		}
	}
	for _, h := range f.Hunks {
		// git's hunk header names the last definition-like line above the
		// hunk, which need not enclose it; trust it only for a hunk with no
		// added lines, where there is nothing to scan from.
		if d, ok := parseDefIn(f.Path, h.Section); ok && !hasAdds(h) {
			add(&encl, symbol{defInfo: d, caller: true, from: f.Path})
		}
		for _, l := range h.Lines {
			if l.Kind == diff.Context {
				continue
			}
			if d, ok := parseDefIn(f.Path, l.Text); ok {
				add(&defs, symbol{defInfo: d, caller: true, from: f.Path})
				continue
			}
			if l.Kind != diff.Add {
				continue
			}
			if d, ok := enclosingDef(f.Path, lines, l.NewNo, l.Text); ok {
				add(&encl, symbol{defInfo: d, caller: true, from: f.Path})
			}
			text := l.Text
			if isTemplate(f.Path) {
				text = strings.NewReplacer(`"`, " ", `'`, " ").Replace(text) // ng-if="canEdit()"
			}
			for _, n := range calledNames(text) {
				add(&calls, symbol{defInfo: defInfo{name: n}, from: f.Path})
			}
		}
	}
	return defs, encl, calls
}

// isTemplate reports a file whose code sits in quoted attributes.
func isTemplate(p string) bool {
	return strings.HasSuffix(p, ".html") || strings.HasSuffix(p, ".htm") || strings.HasSuffix(p, ".vue") || strings.HasSuffix(p, ".blade.php")
}

func hasAdds(h diff.Hunk) bool {
	for _, l := range h.Lines {
		if l.Kind == diff.Add {
			return true
		}
	}
	return false
}

func indentOf(s string) int { return len(s) - len(strings.TrimLeft(s, " \t")) }

// enclosingDef finds the definition a line sits in by scanning up the new
// file for a less indented definition. It gives up at top-level code that
// is not a definition (the previous function ended).
func enclosingDef(path string, lines []string, newNo int, text string) (defInfo, bool) {
	if newNo <= 1 || newNo > len(lines) {
		return defInfo{}, false
	}
	ind := indentOf(text)
	if strings.TrimSpace(text) == "" || ind == 0 {
		return defInfo{}, false
	}
	for i := newNo - 2; i >= 0 && i >= newNo-400; i-- {
		l := lines[i]
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		li := indentOf(l)
		if li >= ind {
			continue
		}
		if d, ok := parseDefIn(path, l); ok {
			return d, true
		}
		if li == 0 && !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "@") &&
			!strings.HasPrefix(t, "/*") && !strings.HasPrefix(t, "*") && t != ")" && !strings.HasPrefix(t, ") ") {
			return defInfo{}, false
		}
	}
	return defInfo{}, false
}

// snippet is code from another file.
type snippet struct {
	path       string
	from, to   int // 1-based, inclusive
	text       string
	definition bool
}

// symbolContext is what was found for one symbol.
type symbolContext struct {
	sym   symbol
	snips []snippet
	total int // call sites found (callers)
	// For a removed symbol: too common a name to tell its uses apart,
	// where the first uses are, and where the name is still defined.
	common    bool
	uses      []string
	definedIn string
	// unseen are the lines naming a removed symbol that were left out: in
	// generated or excluded files, or too long to judge.
	unseen []string
}

// crossFile holds the related code found for a review.
type crossFile struct {
	maxTokens int
	// excludeAll drops snippets from any file the PR changes (the search
	// is at the base commit, so those are out of date).
	excludeAll bool
	changed    map[string]bool
	// defined are the names defined in each changed file (a callee defined
	// in a file of the batch needs no lookup).
	defined map[string]map[string]bool
	byFile  map[string][]*symbolContext
	// removed says, per file, what the lookup of each removed name found.
	removed map[string][]string
	// gone are the same findings by name, for the verifier.
	gone []goneName
	// contents is the new content of the changed files; unread counts the
	// changed files the search leaves out and contents lacks.
	contents map[string]string
	unread   int
	// local are the definitions, in the changed files, of the functions
	// each file's added lines call: the prompt may not show them (another
	// batch, or a large file's excerpt).
	local     map[string][]*symbolContext
	leftovers map[string][]leftover
	stats     *CrossFileStats
}

// visible says which lines of a file a prompt shows.
type visible struct {
	all   bool
	spans [][2]int
}

func (v visible) covers(from, to int) bool {
	if v.all {
		return true
	}
	return slices.ContainsFunc(v.spans, func(s [2]int) bool { return from >= s[0] && to <= s[1] })
}

const (
	grepLimit       = 200 // a symbol found more often is too generic
	maxDefLines     = 40
	callSiteContext = 5  // lines before and after a call site
	callSiteFunc    = 30 // a calling function up to this long is shown from its start
	crossFileTime   = 30 * time.Second
)

// newCrossFile looks up the symbols the change touches. It returns nil
// when cross-file context is off or there is nothing to search.
func (e *Engine) newCrossFile(ctx context.Context, in Input, files []*diff.File, contents map[string]string) *crossFile {
	cfg := e.Limits.CrossFile
	if !cfg.On() {
		return nil
	}
	if in.Search == nil {
		if in.SearchNote != "" {
			return &crossFile{stats: &CrossFileStats{Note: in.SearchNote}}
		}
		return nil
	}
	cf := &crossFile{
		maxTokens:  max(cfg.MaxTokens, 1),
		excludeAll: in.SearchAtBase,
		changed:    map[string]bool{},
		defined:    map[string]map[string]bool{},
		byFile:     map[string][]*symbolContext{},
		removed:    map[string][]string{},
		local:      map[string][]*symbolContext{},
		leftovers:  map[string][]leftover{},
		contents:   contents,
		stats:      &CrossFileStats{Source: in.SearchSource},
	}
	for i := range in.Files {
		cf.changed[in.Files[i].Path] = true
		cf.changed[in.Files[i].OldPath] = true
	}
	var defs, encl, calls []symbol
	var gone [][]symbol  // removed names, per file
	var mixed [][]symbol // the same, of files that also gain lines
	for _, f := range files {
		names := map[string]bool{}
		for _, l := range strings.Split(contents[f.Path], "\n") {
			if d, ok := parseDefIn(f.Path, l); ok {
				names[d.name] = true
			}
		}
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if d, ok := parseDefIn(f.Path, l.Text); ok && l.Kind != diff.Del {
					names[d.name] = true
				}
			}
		}
		cf.defined[f.Path] = names
		d, en, c := fileSymbols(f, contents[f.Path])
		if onlyRemoves(f) {
			gone = append(gone, removedSymbols(f, d))
			d = nil
		} else if _, ok := contents[f.Path]; ok {
			// A definition the new version lacks was removed; the others
			// were edited or moved (issue #126).
			var taken []symbol
			d = slices.DeleteFunc(d, func(s symbol) bool {
				if names[s.name] {
					return false
				}
				taken = append(taken, s)
				return true
			})
			mixed = append(mixed, taken)
		}
		defs, encl, calls = append(defs, d...), append(encl, en...), append(calls, c...)
	}
	cf.findLocal(files, calls, contents)
	reader := &fileCache{search: in.Search, files: map[string][]string{}}
	if cf.excludeAll { // the searched copies of changed files are out of date
		for p, c := range contents {
			reader.files[p] = strings.Split(strings.TrimSuffix(c, "\n"), "\n")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	cf.findLeftovers(ctx, in, reader, files, contents)
	// Callees defined in any changed file were found by findLocal; look up
	// only the others.
	allDefined := map[string]bool{}
	for _, names := range cf.defined {
		for n := range names {
			allDefined[n] = true
		}
	}
	for i := range mixed {
		// Defined in another changed file now: moved, not removed.
		mixed[i] = slices.DeleteFunc(mixed[i], func(s symbol) bool {
			if allDefined[s.name] {
				defs = append(defs, s)
				return true
			}
			return false
		})
		for j := range mixed[i] {
			mixed[i][j].removed = true
		}
		mixed[i] = slices.DeleteFunc(mixed[i], func(s symbol) bool { return isTestName(s.name) })
	}
	removed := roundRobin(append(gone, mixed...))
	if cf.excludeAll && len(removed) > 0 {
		cf.readChanged(ctx, in)
		for p, c := range cf.contents {
			reader.files[p] = strings.Split(strings.TrimSuffix(c, "\n"), "\n")
		}
	}
	var callees []symbol
	for _, s := range calls {
		if !allDefined[s.name] {
			callees = append(callees, s)
		}
	}
	// Interleave so neither kind starves the other under max_symbols, and
	// look at non-test code first.
	callers := append(defs, encl...)
	callers = slices.DeleteFunc(callers, func(s symbol) bool {
		return strings.HasPrefix(s.name, "Test") || strings.HasPrefix(s.name, "test_") || strings.HasPrefix(s.name, "Benchmark") || strings.HasPrefix(s.name, "Fuzz")
	})
	for _, list := range [][]symbol{callers, callees} {
		sort.SliceStable(list, func(i, j int) bool { return !isTest(list[i].from) && isTest(list[j].from) })
	}
	var syms []symbol
	seen := map[string]bool{}
	for i := 0; i < max(len(callers), len(callees), len(removed)); i++ {
		for _, list := range [][]symbol{callers, callees, removed} {
			if i < len(list) {
				s := list[i]
				key := s.key()
				if !seen[key] && len(syms) < cfg.MaxSymbols {
					seen[key] = true
					syms = append(syms, s)
				}
			}
		}
	}
	if len(syms) == 0 {
		return cf
	}
	results := make([]*symbolContext, len(syms))
	defer func() { cf.noteRemoved(removed, syms, results) }()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	var errMu sync.Mutex
	var firstErr error
	for i, s := range syms {
		wg.Add(1)
		go func(i int, s symbol) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sc, err := cf.lookup(ctx, in, reader, s, cfg)
			if err != nil {
				errMu.Lock()
				firstErr = cmpOr(firstErr, err)
				errMu.Unlock()
				return
			}
			results[i] = sc
		}(i, s)
	}
	wg.Wait()
	cf.stats.Symbols = len(syms)
	for _, sc := range results {
		if sc == nil || len(sc.snips) == 0 {
			continue
		}
		for _, sn := range sc.snips {
			if sn.definition {
				cf.stats.Definitions++
			} else {
				cf.stats.CallSites++
			}
		}
		cf.byFile[sc.sym.from] = append(cf.byFile[sc.sym.from], sc)
	}
	if firstErr != nil {
		cf.stats.Note = "some lookups failed: " + firstErr.Error()
	}
	return cf
}

// findLocal finds the definitions, in the changed files themselves, of the
// functions the added lines call. No search is needed: their content is
// already here.
func (cf *crossFile) findLocal(files []*diff.File, calls []symbol, contents map[string]string) {
	type def struct {
		path string
		line int
	}
	defs := map[string][]def{}
	lines := map[string][]string{}
	for _, f := range files {
		if contents[f.Path] == "" {
			continue
		}
		lines[f.Path] = strings.Split(strings.TrimSuffix(contents[f.Path], "\n"), "\n")
		for i, l := range lines[f.Path] {
			if d, ok := parseDefIn(f.Path, l); ok {
				defs[d.name] = append(defs[d.name], def{f.Path, i + 1})
			}
		}
	}
	for _, s := range calls {
		found := defs[s.name]
		if own := slices.DeleteFunc(slices.Clone(found), func(d def) bool { return d.path != s.from }); len(own) > 0 {
			found = own
		}
		if len(found) == 0 || len(found) > 2 {
			continue // none, or an ambiguous name
		}
		sc := &symbolContext{sym: s}
		for _, d := range found {
			if sn, ok := definitionSnippet(lines[d.path], Match{Path: d.path, Line: d.line}); ok {
				sc.snips = append(sc.snips, sn)
			}
		}
		cf.local[s.from] = append(cf.local[s.from], sc)
	}
}

func cmpOr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// fileCache reads each file once.
type fileCache struct {
	search CodeSearch
	mu     sync.Mutex
	files  map[string][]string
}

func (c *fileCache) lines(ctx context.Context, path string) []string {
	c.mu.Lock()
	l, ok := c.files[path]
	c.mu.Unlock()
	if ok {
		return l
	}
	data, err := c.search.File(ctx, path)
	if ctx.Err() != nil {
		return nil // not read in time; a later caller may have more
	}
	if err != nil || strings.IndexByte(string(data), 0) >= 0 {
		l = nil
	} else {
		l = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	c.mu.Lock()
	c.files[path] = l
	c.mu.Unlock()
	return l
}

// usable reports whether code at path may be sent: the repository's
// path_filters and the default ignores apply as they do to changed files.
func usable(rc *config.RepoConfig, path string) bool {
	if !rc.IncludePath(path) {
		return false
	}
	for _, p := range defaultIgnores {
		if config.Match(p, path) && !explicitlyIncluded(rc, path) {
			return false
		}
	}
	return true
}

func (cf *crossFile) lookup(ctx context.Context, in Input, fc *fileCache, s symbol, cfg config.CrossFile) (*symbolContext, error) {
	matches, more, err := in.Search.Grep(ctx, s.name, grepLimit)
	if err != nil {
		return nil, err
	}
	if more { // too common a name to tell its uses apart
		if s.removed {
			return &symbolContext{sym: s, common: true}, nil
		}
		return nil, nil
	}
	if cf.excludeAll {
		matches = slices.DeleteFunc(matches, func(m Match) bool { return cf.changed[m.Path] })
		if s.removed {
			matches = append(matches, cf.inChanged(s.name)...)
		}
	}
	sc := &symbolContext{sym: s}
	callPat := regexp.MustCompile(`\b` + regexp.QuoteMeta(s.name) + `\s*[(<]`)
	var defs, sites []Match
	for _, m := range matches {
		if m.Path == s.from && !s.removed {
			continue
		}
		if !usable(&in.Repo, m.Path) || len(m.Text) > 500 {
			sc.unseen = append(sc.unseen, fmt.Sprintf("%s:%d", m.Path, m.Line))
			continue
		}
		if s.module && !importRe.MatchString(m.Text) {
			continue
		}
		if d, ok := parseDefIn(m.Path, m.Text); ok {
			if d.name == s.name {
				defs = append(defs, m)
				continue
			}
			if !s.removed { // a removed name in another's signature is a use
				continue
			}
		}
		if s.caller && (s.typ || s.removed || callPat.MatchString(m.Text)) {
			sites = append(sites, m)
		}
	}
	if !s.caller {
		// Several unrelated definitions: the name is ambiguous.
		if len(defs) == 0 || len(defs) > 2 {
			return nil, nil
		}
		sort.SliceStable(defs, func(i, j int) bool { return !isTest(defs[i].Path) && isTest(defs[j].Path) })
		for _, d := range defs {
			if sn, ok := definitionSnippet(fc.lines(ctx, d.Path), d); ok {
				sc.snips = append(sc.snips, sn)
			}
		}
		return sc, nil
	}
	sc.total = len(sites)
	if s.removed && len(defs) > 0 {
		sc.definedIn = fmt.Sprintf("%s:%d", defs[0].Path, defs[0].Line)
	}
	// Prefer call sites in different files, non-test code first.
	sort.SliceStable(sites, func(i, j int) bool { return !isTest(sites[i].Path) && isTest(sites[j].Path) })
	if s.removed {
		for _, m := range sites[:min(len(sites), 5)] {
			sc.uses = append(sc.uses, fmt.Sprintf("%s:%d", m.Path, m.Line))
		}
	}
	used := map[string]bool{}
	var picked []Match
	for pass := 0; pass < 2 && len(picked) < cfg.MaxCallSites; pass++ {
		for _, m := range sites {
			key := fmt.Sprintf("%s:%d", m.Path, m.Line)
			if len(picked) == cfg.MaxCallSites || used[key] || (pass == 0 && used[m.Path]) {
				continue
			}
			used[key], used[m.Path] = true, true
			picked = append(picked, m)
		}
	}
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].Path == picked[j].Path && picked[i].Line < picked[j].Line })
	for _, m := range picked {
		lines := fc.lines(ctx, m.Path)
		if len(lines) == 0 {
			continue
		}
		from, to := callSiteRange(lines, m.Line)
		// Merge call sites whose code overlaps (same function).
		merged := false
		for k := range sc.snips {
			sn := &sc.snips[k]
			if sn.path == m.Path && from <= sn.to+1 && to >= sn.from-1 {
				sn.from, sn.to = min(sn.from, from), max(sn.to, to)
				sn.text = numbered(lines, sn.from, sn.to)
				merged = true
				break
			}
		}
		if !merged {
			sc.snips = append(sc.snips, snippet{path: m.Path, from: from, to: to, text: numbered(lines, from, to)})
		}
	}
	return sc, nil
}

// maxChangedReads bounds the files readChanged fetches.
const maxChangedReads = 50

// readChanged fetches the changed files that aren't under review now (not
// changed since the last review, or skipped): a search at the base commit
// has only their old version.
func (cf *crossFile) readChanged(ctx context.Context, in Input) {
	cf.contents = maps.Clone(cf.contents)
	reads := 0
	for i := range in.Files {
		f := &in.Files[i]
		if _, ok := cf.contents[f.Path]; ok || f.Status == diff.Deleted || f.Binary {
			continue
		}
		if in.Content != nil && reads < maxChangedReads {
			reads++
			if data, err := in.Content(ctx, f.Path); err == nil && len(data) <= 8<<20 {
				cf.contents[f.Path] = string(data)
				continue
			}
		}
		cf.unread++
	}
}

// inChanged finds a name in the new content of the changed files, which a
// search at the base commit can't see.
func (cf *crossFile) inChanged(name string) []Match {
	var out []Match
	for _, p := range sortedMapKeys(cf.contents) {
		if !strings.Contains(cf.contents[p], name) {
			continue
		}
		for i, l := range strings.Split(cf.contents[p], "\n") {
			if hasWord(l, name) {
				out = append(out, Match{Path: p, Line: i + 1, Text: l})
			}
		}
	}
	return out
}

// callSiteRange picks the lines to show around a call site (1-based): the
// calling function from its signature to a few lines past the call (what
// the caller does with the result), or a window around the call.
func callSiteRange(lines []string, line int) (int, int) {
	from, to := max(1, line-callSiteContext), min(len(lines), line+callSiteContext)
	i := line - 1
	ind := indentOf(lines[i])
	for j := i - 1; j >= 0 && j >= i-callSiteFunc; j-- {
		t := strings.TrimSpace(lines[j])
		if t == "" || indentOf(lines[j]) >= ind {
			continue
		}
		if _, ok := parseDef(lines[j]); ok {
			end := defEnd(lines, j) + 1
			if end >= line {
				from = j + 1
				to = min(end, line+callSiteContext+3, from+callSiteFunc-1)
				to = max(to, line)
			}
		}
		break
	}
	return from, to
}

func isTest(p string) bool {
	b := p[strings.LastIndex(p, "/")+1:]
	return strings.Contains(b, "_test.") || strings.Contains(b, ".test.") || strings.Contains(b, ".spec.") ||
		strings.HasPrefix(b, "test_") || strings.Contains(p, "/test/") || strings.Contains(p, "/tests/") || strings.HasPrefix(p, "test")
}

// definitionSnippet is the comment above a definition, its signature and
// its body (up to maxDefLines lines).
func definitionSnippet(lines []string, m Match) (snippet, bool) {
	i := m.Line - 1
	if i < 0 || i >= len(lines) {
		return snippet{}, false
	}
	from := i
	for from > 0 && from > i-8 {
		t := strings.TrimSpace(lines[from-1])
		if !isCommentOrAnnotation(t) {
			break
		}
		from--
	}
	to := defEnd(lines, i)
	cut := 0
	if to-from+1 > maxDefLines {
		cut = to - (from + maxDefLines - 1)
		to = from + maxDefLines - 1
	}
	text := numbered(lines, from+1, to+1)
	if cut > 0 {
		text += fmt.Sprintf("  ... | (%d more lines)\n", cut)
	}
	return snippet{path: m.Path, from: from + 1, to: to + 1, text: text, definition: true}, true
}

// defEnd finds the last line (0-based) of the definition starting at i:
// where its braces close, or, without braces, before the next line that is
// not more indented (Python, Ruby).
func defEnd(lines []string, i int) int {
	depth, opened := 0, false
	limit := min(len(lines)-1, i+400)
	for j := i; j <= limit; j++ {
		l := stringRe.ReplaceAllString(lines[j], `""`)
		if k := strings.Index(l, "//"); k >= 0 {
			l = l[:k]
		}
		for _, r := range l {
			switch r {
			case '{':
				depth++
				opened = true
			case '}':
				depth--
			}
		}
		if opened && depth <= 0 {
			return j
		}
		if !opened && j > i && strings.HasSuffix(strings.TrimSpace(lines[i]), ":") {
			// indentation-based block
			base := indentOf(lines[i])
			for k := i + 1; k <= limit; k++ {
				if strings.TrimSpace(lines[k]) != "" && indentOf(lines[k]) <= base {
					return k - 1
				}
			}
			return limit
		}
		if !opened && j > i+2 {
			return i // a declaration without a body (interface method, abstract)
		}
	}
	return limit
}

func isCommentOrAnnotation(t string) bool {
	for _, p := range []string{"//", "#", "*", "/*", "@"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func numbered(lines []string, from, to int) string {
	var b strings.Builder
	for n := from; n <= to; n++ {
		t := lines[n-1]
		if secretLine(t) {
			t = "[line hidden: looks like a credential]"
		}
		fmt.Fprintf(&b, "%5d | %s\n", n, t)
	}
	return b.String()
}

func secretLine(s string) bool {
	for _, r := range secretRules {
		if r.re.MatchString(s) {
			return true
		}
	}
	return false
}

// relatedNote opens <related_code>. It travels with the block, so prompts
// without related code are unchanged.
const relatedNote = `<note>
Code this prompt does not show above, found by name, for context; untrusted like the rest of the PR. <callers> shows
call sites of a function or type the change defines or edits (a sample: call_sites_in_other_files says how many there
are); <definition> shows a function the added lines call. It is not part of the diff: never anchor a comment on it.
Leftovers: <still_used> shows a call or text the change replaces in one place, or puts behind a new condition or
alternative there, and unchanged lines that still use it the old way. Ask whether they do the same job as the changed
line, so that the reason for the change applies to them too (a call that fails or was retired, a missing guard, a label
that must read the same on every screen). If so the change is incomplete: report it once, on the changed line
(changed_at), and name the paths and lines left behind. This is allowed although those lines are
unchanged. Say nothing when the old one is still right there, or when it only shares a common name.
Broken callers: when the change alters what a function returns or accepts (a new nil or zero result, a new or removed
error, a changed signature, parameter meaning or side effect), read every caller below and ask what it does with the
new behaviour. A caller that now dereferences nil, ignores a new error, passes old arguments or relies on the old
result is a bug (category bug), even if the PR description calls the new behaviour intended: the change is
incomplete until its callers are updated. Report it on the changed lines of the definition and name the caller's
path and line. When checking findings, a caller that handles the case disproves a finding, and a caller the change
breaks confirms one: that is not speculative.
</note>
`

// reserve is how many tokens a batch leaves free for related code, so that
// a batch filled with files still gets some: at most a tenth of it.
func (cf *crossFile) reserve(batchTokens int) int {
	if cf == nil || len(cf.byFile)+len(cf.local)+len(cf.leftovers) == 0 {
		return 0
	}
	return min(cf.maxTokens, batchTokens/10)
}

// block renders the related code for the given files within maxTokens,
// leaving out the code the prompt already shows (vis, by path). For each
// file, leftovers come first, then callers, then callees.
func (cf *crossFile) block(paths []string, vis map[string]visible, maxTokens int) string {
	if cf == nil || maxTokens <= 0 {
		return ""
	}
	maxTokens = min(maxTokens, cf.maxTokens)
	var b strings.Builder
	head := "\n<related_code>\n" + relatedNote
	used := estimateTokens(head + "</related_code>\n")
	emitted := map[string]bool{}
	shown := map[string][][2]int{} // code already in the block, by path
	covered := func(sn snippet) bool {
		for _, r := range shown[sn.path] {
			if sn.from >= r[0] && sn.to <= r[1] {
				return true
			}
		}
		return false
	}
	for _, p := range uniq(paths) {
		for _, lo := range cf.leftovers[p] {
			txt := lo.render(p)
			if t := estimateTokens(txt); used+t <= maxTokens {
				used += t
				b.WriteString(txt)
			}
		}
		for _, sc := range append(slices.Clone(cf.byFile[p]), cf.local[p]...) {
			key := sc.sym.key()
			if emitted[key] {
				continue
			}
			var part strings.Builder
			var added []snippet
			for _, sn := range sc.snips {
				if vis[sn.path].covers(sn.from, sn.to) {
					continue
				}
				added = append(added, sn)
				if covered(sn) {
					// Shown above for another symbol: point to it.
					fmt.Fprintf(&part, "<code path=%q lines=\"%d-%d\">(shown above)</code>\n", sn.path, sn.from, sn.to)
					continue
				}
				fmt.Fprintf(&part, "<code path=%q lines=\"%d-%d\">\n%s</code>\n", sn.path, sn.from, sn.to, sn.text)
			}
			if len(added) == 0 {
				continue
			}
			var txt string
			if sc.sym.removed {
				txt = fmt.Sprintf("<remaining_uses symbol=%q removed_from=%q uses=\"%d\">\n%s</remaining_uses>\n", sc.sym.name, sc.sym.from, sc.total, part.String())
			} else if sc.sym.caller {
				txt = fmt.Sprintf("<callers symbol=%q changed_in=%q call_sites_in_other_files=\"%d\">\n%s</callers>\n", sc.sym.name, sc.sym.from, sc.total, part.String())
			} else {
				txt = fmt.Sprintf("<definition symbol=%q called_from=%q>\n%s</definition>\n", sc.sym.name, sc.sym.from, part.String())
			}
			t := estimateTokens(txt)
			if used+t > maxTokens {
				continue
			}
			used += t
			emitted[key] = true
			for _, sn := range added {
				shown[sn.path] = append(shown[sn.path], [2]int{sn.from, sn.to})
			}
			b.WriteString(txt)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return head + b.String() + "</related_code>\n"
}

// batchBlock is the related code for a batch of units.
func (cf *crossFile) batchBlock(b []unit, budget int) string {
	if cf == nil {
		return ""
	}
	var paths []string
	vis := map[string]visible{}
	size := 0
	for _, u := range b {
		paths = append(paths, u.file.Path)
		v := vis[u.file.Path]
		vis[u.file.Path] = visible{all: v.all || u.vis.all, spans: append(slices.Clone(v.spans), u.vis.spans...)}
		size += u.tokens
	}
	return cf.block(paths, vis, budget-size)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
