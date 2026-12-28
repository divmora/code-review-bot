package review

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// Deleted files that no model reads (issue #149): images and other
// binaries, minified, generated and vendored files. With
// review.approve.unused_deletions the bot looks for what still names each
// one in the head commit: its file name, the name a script or stylesheet is
// imported by, its folder, and what generated or vendored code defined.
// Without any mention left the deletion counts as checked. In every other
// case (a mention, a failed lookup, no checkout) it stays unreviewed, with
// the reason, and keeps the bot from approving.

const (
	unusedTime     = 60 * time.Second // for all lookups of a review
	unusedWords    = 20               // names per git grep (see issue #146)
	maxUnusedDefs  = 500              // definitions looked up
	maxUnusedNamed = 3                // uses named per file
)

// nameOnly are the files that are used by name and define nothing that
// other code could name.
var nameOnly = []string{
	"*.min.js", "*.min.css", "*.map", "*.snap",
	"*.svg", "*.png", "*.jpg", "*.jpeg", "*.gif", "*.webp", "*.ico", "*.pdf", "*.woff", "*.woff2", "*.ttf", "*.eot",
	"*.avif", "*.bmp", "*.tif", "*.tiff", "*.heic", "*.cur", "*.psd", "*.ai", "*.eps", "*.otf", "*.swf",
	"*.mp3", "*.mp4", "*.m4a", "*.m4v", "*.mov", "*.avi", "*.wav", "*.ogg", "*.ogv", "*.webm", "*.flac",
	"*.doc", "*.docx", "*.xls", "*.xlsx", "*.ppt", "*.pptx", "*.odt", "*.ods",
	"*.zip", "*.gz", "*.tgz", "*.bz2", "*.xz", "*.7z", "*.rar", "*.tar",
}

func matchesAny(globs []string, p string) bool {
	return slices.ContainsFunc(globs, func(g string) bool { return config.Match(g, path.Base(p)) })
}

// checkedByName reports whether a deleted file, skipped for reason, can be
// checked by name instead of being read. A lockfile can't: deleting it
// changes what gets installed. Neither can code whose content isn't shown,
// nor a "binary" of a kind that isn't known to be one: .gitattributes, which
// the PR's author controls, can make any source file count as binary.
func checkedByName(f *diff.File, reason string) bool {
	if f.Status != diff.Deleted || matchesAny(lockfiles, f.Path) {
		return false
	}
	if matchesAny(nameOnly, strings.ToLower(f.Path)) {
		return true
	}
	return (reason == skipIgnoredByDefault || reason == skipGenerated) && len(f.Hunks) > 0
}

// unusedDeletions counts the deletions that were checked by name.
func unusedDeletions(skipped []SkippedFile) int {
	n := 0
	for _, s := range skipped {
		if s.Reason == SkipDeletedUnused {
			n++
		}
	}
	return n
}

// goneFile is a deleted file being looked up.
type goneFile struct {
	uses []string // path:line
	// unknown says why the lookup can't tell ("" when it can).
	unknown string
}

func (g *goneFile) use(m Match) {
	if at := fmt.Sprintf("%s:%d", m.Path, m.Line); !slices.Contains(g.uses, at) {
		g.uses = append(g.uses, at)
	}
}

// target is a path that a mention in the code can mean. Paths are compared
// in lower case: some file systems and web servers ignore it.
type target struct {
	file *goneFile
	segs []string
	// imported: the name alone says little, so only lines that load a module
	// count (a script without its extension).
	imported bool
	// module: segs are without the extension.
	module bool
	// gone: nothing is left in the folder. A folder that has other files is
	// used for this one only where the file's name is put together.
	gone bool
}

// unusedLookup finds what still names the deleted files.
type unusedLookup struct {
	names, folders map[string][]target // by last segment
	odd            []string            // names with characters pathRe doesn't take
	// What the head commit has, by last segment.
	files, stems, dirs map[string][][]string
	exists             map[string]bool
}

// checkUnused looks up the deleted files and rewrites why they are skipped.
func checkUnused(ctx context.Context, in Input, res *Result, files []*diff.File) {
	if len(files) == 0 {
		return
	}
	gone := make(map[string]*goneFile, len(files))
	for _, f := range files {
		gone[f.Path] = &goneFile{}
	}
	why := ""
	switch {
	case in.Search == nil:
		why = firstNonEmpty(in.SearchNote, "cross-file lookups are off (review.cross_file)")
	case in.SearchAtBase:
		why = "the git checkout doesn't have the PR's head commit"
	default:
		ctx, cancel := context.WithTimeout(ctx, unusedTime)
		defer cancel()
		if err := lookUpUnused(ctx, in.Search, files, gone); err != nil {
			why = "the lookup failed"
			if ctx.Err() != nil {
				why = "the lookup took too long"
			}
		}
	}
	for i := range res.Skipped {
		s := &res.Skipped[i]
		g := gone[s.Path]
		if g == nil {
			continue
		}
		unknown := firstNonEmpty(why, g.unknown)
		switch n := len(g.uses); {
		case n > 0:
			s.used = true
			s.Reason += "; deleted, but still named in " + strings.Join(g.uses[:min(n, maxUnusedNamed)], ", ")
			if n > maxUnusedNamed {
				s.Reason += fmt.Sprintf(" and %s", plural(n-maxUnusedNamed, "other place", "other places"))
			}
		case unknown != "":
			s.Reason += "; deleted, but the bot can't tell whether something still uses it: " + unknown
		default:
			s.Reason = SkipDeletedUnused
		}
	}
}

func lookUpUnused(ctx context.Context, search CodeSearch, files []*diff.File, gone map[string]*goneFile) error {
	paths, err := search.Paths(ctx)
	if err != nil {
		return err
	}
	l := newUnusedLookup(paths)
	words := map[string]bool{}
	defs := map[string][]*goneFile{}
	for _, f := range files {
		g := gone[f.Path]
		if l.exists[strings.ToLower(f.Path)] {
			g.unknown = "the head commit still has a file with this path"
			continue
		}
		l.add(f.Path, g, words)
		if matchesAny(nameOnly, strings.ToLower(f.Path)) {
			continue
		}
		for _, h := range f.Hunks {
			for _, ln := range h.Lines {
				// A method is only reached through what has it.
				d, ok := parseDefIn(f.Path, ln.Text)
				if ok && !d.method && len(d.name) >= 3 && !slices.Contains(defs[d.name], g) {
					defs[d.name] = append(defs[d.name], g)
				}
			}
		}
	}
	cut := ""
	err = grepBatches(ctx, search, sortedKeys(words), true, func(_ []string, m Match) {
		if m.Cut {
			cut = m.Path
		}
		if !listsPaths(m.Path) {
			l.match(m)
		}
	})
	if err != nil {
		return err
	}
	if cut != "" {
		for _, g := range gone {
			g.unknown = firstNonEmpty(g.unknown, "a line in "+cut+" is too long to search")
		}
	}
	if len(defs) > maxUnusedDefs {
		for _, gs := range defs {
			for _, g := range gs {
				g.unknown = firstNonEmpty(g.unknown, "the deleted files define too many names to look up")
			}
		}
		return nil
	}
	// A name that is still defined somewhere was moved or generated anew.
	uses, defined := map[string][]Match{}, map[string]bool{}
	err = grepBatches(ctx, search, sortedKeys(keysOf(defs)), false, func(batch []string, m Match) {
		if listsPaths(m.Path) {
			return
		}
		for _, w := range batch {
			if !hasWord(m.Text, w) {
				continue
			}
			if d, ok := parseDefIn(m.Path, m.Text); ok && d.name == w {
				defined[w] = true
			} else if len(uses[w]) <= maxUnusedNamed {
				uses[w] = append(uses[w], Match{Path: m.Path, Line: m.Line})
			}
		}
	})
	if err != nil {
		return err
	}
	for _, w := range sortedKeys(keysOf(defs)) {
		if defined[w] {
			continue
		}
		for _, g := range defs[w] {
			for _, m := range uses[w] {
				g.use(m)
			}
		}
	}
	return nil
}

// grepBatches searches all files for words, some at a time.
func grepBatches(ctx context.Context, search CodeSearch, words []string, fold bool, each func(batch []string, m Match)) error {
	for batch := range slices.Chunk(words, unusedWords) {
		if err := search.GrepAll(ctx, batch, fold, func(m Match) bool { each(batch, m); return ctx.Err() == nil }); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// listsPaths: a file that names paths without using what is there.
func listsPaths(p string) bool {
	b := path.Base(p)
	return b == ".gitattributes" || b == "CODEOWNERS" || (strings.HasPrefix(b, ".") && strings.HasSuffix(b, "ignore"))
}

func newUnusedLookup(paths []string) *unusedLookup {
	l := &unusedLookup{names: map[string][]target{}, folders: map[string][]target{},
		files: map[string][][]string{}, stems: map[string][][]string{}, dirs: map[string][][]string{}, exists: map[string]bool{}}
	put := func(m map[string][][]string, segs []string) {
		last := segs[len(segs)-1]
		m[last] = append(m[last], segs)
	}
	for _, p := range paths {
		p = strings.ToLower(p)
		l.exists[p] = true
		put(l.files, strings.Split(p, "/"))
		put(l.stems, strings.Split(strings.TrimSuffix(p, path.Ext(p)), "/"))
		for d := path.Dir(p); d != "." && !l.exists[d+"/"]; d = path.Dir(d) {
			l.exists[d+"/"] = true
			put(l.dirs, strings.Split(d, "/"))
		}
	}
	return l
}

// add registers what a mention of the deleted file p looks like, and in
// words what to search for.
func (l *unusedLookup) add(p string, g *goneFile, words map[string]bool) {
	p = strings.ToLower(p)
	segs := strings.Split(p, "/")
	base := segs[len(segs)-1]
	l.names[base] = append(l.names[base], target{file: g, segs: segs})
	if pathRe.FindString(base) != base {
		l.odd = append(l.odd, base)
	}
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	switch {
	case ext == "" || stem == "" || ext == ".":
		words[base] = true
	case ext == ".map":
		words[strings.TrimPrefix(path.Ext(stem)+ext, ".")] = true // "css.map": "map" is in every program
	default:
		words[ext[1:]] = true
	}
	if moduleExts[ext] && stem != "" {
		module := append(slices.Clone(segs[:len(segs)-1]), stem)
		if stem == "index" || stem == "__init__" || stem == "mod" {
			module = module[:len(module)-1] // imported by the folder's name
		}
		l.addModule(module, g, words)
	}
	if i := slices.Index(segs, "node_modules"); i >= 0 && i+2 < len(segs) {
		end := i + 2
		if strings.HasPrefix(segs[i+1], "@") && end+1 < len(segs) {
			end++
		}
		l.addModule(segs[:end], g, words)
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		gone := !l.exists[d+"/"]
		if !gone && d != path.Dir(p) {
			break // it and the ones above have other files
		}
		segs := strings.Split(d, "/")
		last := segs[len(segs)-1]
		l.folders[last] = append(l.folders[last], target{file: g, segs: segs, gone: gone})
		words[last] = true
	}
}

func (l *unusedLookup) addModule(segs []string, g *goneFile, words map[string]bool) {
	if len(segs) == 0 {
		return
	}
	last := segs[len(segs)-1]
	l.names[last] = append(l.names[last], target{file: g, segs: segs, module: true, imported: !strings.Contains(last, ".")})
	words[last] = true
}

var (
	pathRe = regexp.MustCompile(`[\p{L}\p{N}_.@%+~/-]+`)
	// verbRe is a placeholder in a format string.
	verbRe = regexp.MustCompile(`%[sdv]`)
	// builtRe follows a folder where a file name is put together:
	// 'flags/' + code, "flags/{$code}.png", flags/*.png.
	builtRe = regexp.MustCompile("^(?:[*{$#<]|[\"'`]\\s*[.+~&])")
)

// match records the deleted files that a line of the repository names.
func (l *unusedLookup) match(m Match) {
	line := strings.ToLower(m.Text)
	line = strings.ReplaceAll(strings.ReplaceAll(line, `\/`, "/"), `\`, "/")
	line = strings.ReplaceAll(line, "&amp;", "&")
	from := strings.Split(strings.ToLower(path.Dir(m.Path)), "/")
	if from[0] == "." {
		from = nil
	}
	imports := importRe.MatchString(line)
	for _, at := range pathRe.FindAllStringIndex(line, -1) {
		tok := line[at[0]:at[1]]
		if un, err := url.PathUnescape(tok); err == nil {
			tok = un
		} else if verbRe.MatchString(tok) {
			// "flags/%s.png" names a folder and builds the rest.
			parts := verbRe.Split(tok, -1)
			l.matchPath(m, parts[0], "{", from, imports)
			tok = parts[len(parts)-1]
		}
		l.matchPath(m, tok, line[at[1]:], from, imports)
	}
	for _, name := range l.odd {
		if strings.Contains(line, name) {
			for _, t := range l.names[name] {
				t.file.use(m)
			}
		}
	}
}

// matchPath checks one path in a line; rest is what follows it and from the
// folder of the file it is in.
func (l *unusedLookup) matchPath(m Match, tok, rest string, from []string, imports bool) {
	if !strings.HasSuffix(tok, "/..") && !strings.HasSuffix(tok, "/.") {
		tok = strings.TrimRight(tok, ".") // the end of a sentence
	}
	segs := splitPath(nil, tok)
	if len(segs) == 0 {
		return
	}
	last := segs[len(segs)-1]
	names, folders := l.names[last], l.folders[last]
	if len(names) == 0 && len(folders) == 0 {
		return
	}
	near := splitPath(from, tok) // read as relative to the file it is in
	slash := strings.HasSuffix(tok, "/")
	if !slash {
		for _, t := range names {
			left := l.files[last]
			if t.module {
				left = l.stems[last]
			}
			if (!t.imported || imports) && means(segs, near, t.segs, left) {
				t.file.use(m)
			}
		}
	}
	for _, t := range folders {
		if !t.gone && (!slash || !builtRe.MatchString(rest)) {
			continue
		}
		n := commonTail(segs, t.segs)
		if len(segs) == 1 && !slash {
			continue // just a word
		}
		if n < 2 && n < len(segs) && n < len(t.segs) {
			continue // another folder of that name
		}
		others := slices.DeleteFunc(slices.Clone(l.dirs[last]), func(d []string) bool { return slices.Equal(d, t.segs) })
		if n == 1 && len(others) > 0 && !slices.Equal(near, t.segs) {
			continue
		}
		if means(segs, near, t.segs, others) {
			t.file.use(m)
		}
	}
}

// means reports whether a path in the code can mean the deleted one rather
// than one of those left with the same name. When it fits both, it counts:
// the lookup must not miss a use.
func means(segs, near, deleted []string, left [][]string) bool {
	if slices.Equal(near, deleted) {
		return true
	}
	own := commonTail(segs, deleted)
	return !slices.ContainsFunc(left, func(p []string) bool { return slices.Equal(near, p) || commonTail(segs, p) > own })
}

// commonTail counts the segments two paths end with alike.
func commonTail(a, b []string) int {
	n := 0
	for n < len(a) && n < len(b) && a[len(a)-1-n] == b[len(b)-1-n] {
		n++
	}
	return n
}

// splitPath is the segments of p seen from the folder from, without "." and
// "..".
func splitPath(from []string, p string) []string {
	out := slices.Clone(from)
	for s := range strings.SplitSeq(p, "/") {
		switch s {
		case "", ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, s)
		}
	}
	return out
}
