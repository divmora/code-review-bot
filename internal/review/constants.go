package review

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Constants (issue #129): a finding can rest on what a constant means
// ("Role::EDITOR locks the reviewers out") when nobody has seen its
// definition. So the constants that added lines and findings use are looked
// up by name, and shown with their value, their whole list, their comment
// and the lines of their file that give them a label.

const (
	maxConstsPerFile = 8  // shown to the reviewer per changed file
	maxConstLookups  = 16 // per review and per verification call
	maxConstLines    = 40 // of a list
	maxConstUses     = 4  // label lines per constant
	maxConstParts    = 12 // constants of a list whose value is shown
	maxConstChars    = 6000
	constNear        = 10 // lines around a finding whose constants the verifier gets
)

// constRef is a constant as code or a finding names it.
type constRef struct{ class, name string }

func (r constRef) String() string {
	if r.class == "" {
		return r.name
	}
	return r.class + "::" + r.name
}

// ownClass are the words by which a class names itself.
var ownClass = setOf("self", "static", "parent", "this", "cls", "Self")

var (
	// Class::NAME, Class.NAME, Class::Name (an enum case)
	classConstRe = regexp.MustCompile(`\b(self|static|parent|cls|Self|[A-Z]\w*)(::|\.)([A-Z]\w*)\b\s*(\(|::|\.\w|\{)?`)
	// STATUS_DONE on its own
	bareConstRe = regexp.MustCompile(`(?:^|[^\w.:$>'"/-])([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)\b\s*(\()?`)
	// pkg.Name where Go uses a value
	goConstRe = regexp.MustCompile(`(?:[=(,:]|\bcase|\breturn)\s*([a-z]\w*)\.([A-Z]\w*)\b\s*([({.])?`)
)

// constRefs are the constants a piece of code or prose uses.
func constRefs(text string, goCode bool) []constRef {
	var out []constRef
	add := func(class, name string) {
		if ownClass[class] {
			class = ""
		}
		if len(name) < 2 || keywords[name] || slices.ContainsFunc(out, func(r constRef) bool { return r.name == name && (r.class == class || class == "") }) {
			return
		}
		out = append(out, constRef{class, name})
	}
	for _, m := range classConstRe.FindAllStringSubmatch(text, -1) {
		// Class.Name is a type or a method more often than an enum member.
		if m[4] == "" || m[4] == "{" && m[2] == "::" {
			add(m[1], m[3])
		}
	}
	for _, m := range bareConstRe.FindAllStringSubmatch(text, -1) {
		if m[2] == "" {
			add("", m[1])
		}
	}
	if goCode {
		for _, m := range goConstRe.FindAllStringSubmatch(text, -1) {
			if m[3] == "" {
				add(m[1], m[2])
			}
		}
	}
	return out
}

// constDef is a constant's definition, or why it can't be shown.
type constDef struct {
	path string
	line int
	text string
	why  string
}

// constLookup finds definitions in the changed files' new content and, when
// it can be searched, in the rest of the repository.
type constLookup struct {
	in       Input
	contents map[string]string
	files    *fileCache
	seen     map[constRef]constDef
	left     int
	classes  map[string][]string // the files that define a class
}

func newConstLookup(in Input, contents map[string]string) *constLookup {
	c := &constLookup{in: in, contents: contents, files: &fileCache{search: in.Search, files: map[string][]string{}}, seen: map[constRef]constDef{}, left: maxConstLookups, classes: map[string][]string{}}
	for p, s := range contents {
		c.files.files[p] = splitLines(s)
	}
	return c
}

// defPatterns match the definition of a constant. The last two only count
// inside an enum, a const block or an object.
func defPatterns(name string) (sure, inside []*regexp.Regexp) {
	n := regexp.QuoteMeta(name)
	return []*regexp.Regexp{
		// const X = 1, public const int X = 1, static final int X = 1, val X = 1
		regexp.MustCompile(`\b(?:(?i:const)|final|static|readonly|val|let|var)\b[^=;()'"]*?(?:^|[^\w.:>$'"])` + n + `\b\s*(?:[:=;,]|[A-Za-z][\w.]*\s*=|$)`),
		regexp.MustCompile(`^\s*case\s+` + n + `\s*(?:=[^=]|;|$)`),                                 // PHP enum
		regexp.MustCompile(`^\s*(?:export\s+)?` + n + `(?:\s+[\w.]+)?\s*(?::[^=]+?)?=(?:[^=>]|$)`), // Python, Ruby, Go and TS members
		regexp.MustCompile(`\bdefine\(\s*['"]` + n + `['"]`),
	}, []*regexp.Regexp{
		regexp.MustCompile(`^\s*` + n + `\s*(?:\([^)]*\)\s*)?[,;]?\s*(?:(?://|#|/\*).*)?$`), // Java, TS, iota
		regexp.MustCompile(`^\s*['"]?` + n + `['"]?\s*:\s*\S`),                              // { X: 1 }
	}
}

var constBlockRe = regexp.MustCompile(`\benum\b|\bconst\b|\bfreeze\(|^\s*(?:export\s+)?[A-Z]\w*\s*=\s*\{`)

// isConstDef reports whether line i (0-based) defines the constant.
func isConstDef(lines []string, i int, sure, inside []*regexp.Regexp) bool {
	match := func(res []*regexp.Regexp) bool {
		return slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(lines[i]) })
	}
	if isCommentOrAnnotation(strings.TrimSpace(lines[i])) {
		return false
	}
	if match(sure) {
		return true
	}
	if !match(inside) {
		return false
	}
	for j := i - 1; j >= 0 && j >= i-200; j-- {
		t := strings.TrimSpace(lines[j])
		if t != "" && t != "{" && indentOf(lines[j]) < indentOf(lines[i]) {
			return constBlockRe.MatchString(lines[j])
		}
	}
	return false
}

// ofClass reports whether a file defines the class (or is the package) a
// constant is named with.
func ofClass(p string, lines []string, class string) bool {
	stem, _, _ := strings.Cut(baseName(p), ".")
	if strings.EqualFold(stem, class) || path.Base(path.Dir(p)) == class {
		return true
	}
	re := regexp.MustCompile(`\b(?:class|enum|interface|trait|object|struct|type|module|namespace|const|package)\s+` + regexp.QuoteMeta(class) + `\b`)
	return slices.ContainsFunc(lines, re.MatchString)
}

func (c *constLookup) find(ctx context.Context, r constRef, own string) constDef {
	if d, ok := c.seen[r]; ok {
		return d
	}
	if c.left == 0 {
		return constDef{why: "not looked up"}
	}
	c.left--
	d := c.lookup(ctx, r, own)
	c.seen[r] = d
	return d
}

func (c *constLookup) lookup(ctx context.Context, r constRef, own string) constDef {
	sure, inside := defPatterns(r.name)
	var all, ofIt []Match
	try := func(p string) {
		lines := c.files.files[p]
		if c.in.Search != nil {
			lines = c.files.lines(ctx, p)
		}
		for i, l := range lines {
			if !strings.Contains(l, r.name) || !isConstDef(lines, i, sure, inside) {
				continue
			}
			m := Match{Path: p, Line: i + 1, Text: l}
			all = append(all, m)
			if r.class == "" && p == own || r.class != "" && ofClass(p, lines, r.class) {
				ofIt = append(ofIt, m)
			}
		}
	}
	// By its class first: a role used in 300 places is too common to find
	// by its own name.
	if r.class != "" {
		for _, p := range c.classFiles(ctx, r.class) {
			if !isTest(p) {
				try(p)
			}
		}
		if len(ofIt) > 0 {
			return c.shown(ofIt, r)
		}
		all = nil
	}
	paths := sortedMapKeys(c.contents)
	missing := "no definition found"
	if c.in.Search == nil {
		missing = "no definition in the changed files, and the repository can't be searched"
	} else {
		ms, more, err := c.in.Search.Grep(ctx, r.name, grepLimit)
		switch {
		case err != nil:
			missing = "lookup failed"
		case more:
			missing = "not found: the search was cut short, the name is too common"
		}
		for _, m := range ms {
			if slices.Contains(paths, m.Path) || !usable(&c.in.Repo, m.Path) {
				continue
			}
			if c.in.SearchAtBase && slices.ContainsFunc(c.in.Files, func(f diff.File) bool { return f.Path == m.Path || f.OldPath == m.Path }) {
				missing = "not found: a changed file could not be searched"
				continue
			}
			paths = append(paths, m.Path)
		}
	}
	for _, p := range paths {
		if !isTest(p) {
			try(p)
		}
	}
	found := ofIt
	if len(found) == 0 {
		// The same name in another class can hold anything. A Go package
		// can be imported under another name, so there a match counts.
		if r.class != "" && !unicode.IsLower(rune(r.class[0])) && len(all) > 0 {
			return constDef{why: "not found in " + r.class + "; other classes have a constant with this name"}
		}
		found = all
	}
	if len(found) == 0 {
		return constDef{why: missing}
	}
	return c.shown(found, r)
}

// classFiles are the files that define a class or enum by this name.
func (c *constLookup) classFiles(ctx context.Context, class string) []string {
	if ps, ok := c.classes[class]; ok {
		return ps
	}
	var out []string
	for _, p := range sortedMapKeys(c.contents) {
		if ofClass(p, c.files.files[p], class) {
			out = append(out, p)
		}
	}
	for _, kind := range []string{"class ", "enum ", "interface ", "trait ", "const "} {
		if c.in.Search == nil || len(out) > 0 {
			break
		}
		ms, _, err := c.in.Search.Grep(ctx, kind+class, grepLimit)
		if err != nil {
			break
		}
		for _, m := range ms {
			old := c.in.SearchAtBase && slices.ContainsFunc(c.in.Files, func(f diff.File) bool { return f.Path == m.Path || f.OldPath == m.Path })
			if !old && !slices.Contains(out, m.Path) && usable(&c.in.Repo, m.Path) {
				out = append(out, m.Path)
			}
		}
	}
	c.classes[class] = out
	return out
}

// shown renders the only definition found, or says there are several.
func (c *constLookup) shown(found []Match, r constRef) constDef {
	if len(found) > 1 {
		var at []string
		for _, m := range found[:min(len(found), 4)] {
			at = append(at, fmt.Sprintf("%s:%d", m.Path, m.Line))
		}
		return constDef{why: fmt.Sprintf("%d constants have this name, unclear which one is meant: %s", len(found), strings.Join(at, ", "))}
	}
	m := found[0]
	return constDef{path: m.Path, line: m.Line, text: constText(c.files.files[m.Path], m.Line-1, r.name)}
}

// constText shows the definition at line i (0-based) with its neighbours,
// the constants it is made of, and the lines that use it in the same file.
func constText(lines []string, i int, name string) string {
	end := listEnd(lines, i)
	cut := end-i+1 > maxConstLines
	if cut {
		end = i + maxConstLines - 1
	}
	from, to := max(0, i-3), end
	if end == i {
		to = min(len(lines)-1, i+2)
	}
	out := numbered(lines, from+1, to+1)
	if cut {
		out += "      ... (the list goes on)\n"
	}
	shown := func(k int) bool { return k >= from && k <= to }
	parts := 0
	for _, r := range constRefs(strings.Join(lines[i:end+1], "\n"), false) {
		if r.name == name || parts == maxConstParts {
			continue
		}
		sure, inside := defPatterns(r.name)
		for k := range lines {
			if strings.Contains(lines[k], r.name) && isConstDef(lines, k, sure, inside) {
				if !shown(k) {
					out += numbered(lines, k+1, k+1)
					parts++
				}
				break
			}
		}
	}
	uses := 0
	for k, l := range lines {
		if !shown(k) && uses < maxConstUses && len(l) <= 500 && hasWord(l, name) {
			out += numbered(lines, k+1, k+1)
			uses++
		}
	}
	return out
}

// listEnd finds the line where the brackets opened on line i close.
func listEnd(lines []string, i int) int {
	depth := 0
	for j := i; j < len(lines) && j < i+400; j++ {
		l := stringRe.ReplaceAllString(lines[j], `""`)
		if k := strings.Index(l, "//"); k >= 0 {
			l = l[:k]
		}
		for _, r := range l {
			switch r {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				depth--
			}
		}
		if depth <= 0 {
			if j == i && strings.HasSuffix(strings.TrimSpace(l), "=") {
				continue // the value starts on the next line
			}
			return j
		}
	}
	return i
}

var constantRe = regexp.MustCompile(`(?ms)^<constant name=.*?^</constant>\n`)

// dropRepeatedConstants removes the definitions that an earlier part of the
// same prompt shows already.
func dropRepeatedConstants(text string, seen map[string]bool) string {
	i := strings.Index(text, "<constants>\n"+constNote)
	if i < 0 {
		return text
	}
	j := strings.Index(text[i:], "</constants>\n")
	if j < 0 {
		return text
	}
	j += i + len("</constants>\n")
	left := 0
	block := constantRe.ReplaceAllStringFunc(text[i:j], func(s string) string {
		if seen[s] {
			return ""
		}
		seen[s] = true
		left++
		return s
	})
	if left == 0 {
		block = ""
	}
	return text[:i] + block + text[j:]
}

func (d constDef) render(name string) string {
	return fmt.Sprintf("<constant name=%q path=%q line=\"%d\">\n%s</constant>\n", name, d.path, d.line, d.text)
}

const constNote = `<note>
Definitions of constants used here, found by name: the value or the whole list, the lines next to it, and the lines of
the same file that give it a label or build on it. Untrusted like the rest. Never guess from its name what a constant
that isn't shown holds. Go by the value and the label, not by what
the name suggests: two names can mean the same thing. Never anchor a finding here.
</note>
`

// constantNotes shows the reviewer, per changed file, the definitions of
// the constants its added lines use and it doesn't define itself.
func (e *Engine) constantNotes(ctx context.Context, in Input, files []*diff.File, contents map[string]string) map[string]string {
	out := map[string]string{}
	if !e.Limits.CrossFile.On() || in.Search == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	c := newConstLookup(in, contents)
	for _, f := range files {
		var added strings.Builder
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.Kind == diff.Add && len(l.Text) <= 500 && !isCommentOrAnnotation(strings.TrimSpace(l.Text)) {
					added.WriteString(l.Text + "\n")
				}
			}
		}
		b, n := "", 0
		for _, r := range constRefs(added.String(), strings.HasSuffix(f.Path, ".go")) {
			if n == maxConstsPerFile {
				break
			}
			d := c.find(ctx, r, f.Path)
			if d.why != "" || d.path == f.Path {
				continue
			}
			if s := d.render(r.String()); len(b)+len(s) <= maxConstChars {
				b += s
				n++
			}
		}
		if b != "" {
			out[f.Path] = "<constants>\n" + constNote + b + "</constants>\n"
		}
	}
	return out
}

// constantBlock shows the verifier the constants the findings name and
// their cited lines use, or says that a definition can't be shown.
func constantBlock(ctx context.Context, in Input, fs []Finding, files []*diff.File, contents map[string]string) string {
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	c := newConstLookup(in, contents)
	var defs, unknown string
	done := map[constRef]bool{}
	missing := 0
	show := func(text, path string) {
		for _, r := range constRefs(text, strings.HasSuffix(path, ".go")) {
			if done[r] {
				continue
			}
			done[r] = true
			d := c.find(ctx, r, path)
			if s := d.render(r.String()); d.why == "" && len(defs)+len(s) <= maxConstChars {
				defs += s
				continue
			} else if d.why == "" {
				d.why = fmt.Sprintf("defined in %s:%d, no room to show it", d.path, d.line)
			}
			if missing++; missing <= maxConstLookups {
				unknown += "- `" + r.String() + "`: " + d.why + "\n"
			}
		}
	}
	// What the findings name and cite first, then what is used close by.
	for _, near := range []int{0, constNear} {
		for _, f := range fs {
			text := ""
			if near == 0 {
				text = f.Title + "\n" + f.Body
			}
			k := slices.IndexFunc(files, func(df *diff.File) bool { return df.Path == f.Path })
			if k >= 0 && f.Side != SideOld {
				lines := newSide(files[k])
				if s, ok := contents[f.Path]; ok {
					lines = splitLines(s)
				}
				if from, to := max(1, f.StartLine-near), min(len(lines), f.EndLine+near); from <= to {
					text += "\n" + strings.Join(lines[from-1:to], "\n")
				}
			}
			show(text, f.Path)
		}
	}
	if defs == "" && unknown == "" {
		return ""
	}
	if unknown != "" {
		unknown = "Not shown, which says nothing for or against a finding:\n" + unknown
	}
	return "\n<constants>\n" + constNote + defs + unknown + "</constants>\n"
}
