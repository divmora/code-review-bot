package review

import (
	"context"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// Finding major upgrades. The old and the new version of a library are often
// in different files (issue #159): a PR deletes the vendored copy and adds
// the new version to a manifest. So versions are read from every changed
// file, those path_filters exclude too, and matched over the whole change.
//
// Across files, an old and a new version can also be two that live side by
// side. An upgrade therefore needs the old version to be gone: removed by the
// change, not added by it elsewhere, and no longer loaded by what is left.

// unknownVersion is UpgradeCheck.From when the change adds a library whose
// old copy can't be found.
const unknownVersion = "unknown"

const (
	bannerLines     = 15 // the lines of a file that can have its banner
	maxWithheld     = 20 // files read because the code host didn't show their diff
	maxOldCopies    = 20 // copies of a library read for their version
	maxCompatLoads  = 3  // places shown that load a compatibility layer
	maxCompatSets   = 6  // lines shown that set the condition it is behind
	compatContext   = 5  // lines shown before a line that loads it
	maxCompatTokens = 800
)

// nothingKnown: an upgrade that is only supposed, with nothing found to
// support it. Most new libraries are just new.
func (u UpgradeCheck) nothingKnown() bool {
	return u.From == unknownVersion && len(u.StillUsed)+len(u.ChangedUsed)+u.NotDone == 0
}

// libKey is what the names of a library in manifests, file names and
// banners have in common.
func libKey(name string) string {
	k := strings.TrimSuffix(strings.ToLower(name), ".js")
	if k == "angularjs" {
		return "angular"
	}
	return k
}

// builtInList reports whether knownRemoved or knownChanged has the library.
func builtInList(key string) bool { return knownRemoved[key] != nil || knownChanged[key] != nil }

// libVersion is a version of a library that a file has.
type libVersion struct {
	key, name string
	version   string
	major     int
	path      string
	line      int    // 0 when it is known from the path or not shown
	eco       string // where the library's name is from
}

func (v libVersion) lib() string { return v.eco + " " + v.key }

// ecosystem tells packages of the same name apart.
func ecosystem(p string) string {
	switch base := path.Base(p); {
	case base == "composer.json":
		return "php"
	case strings.HasSuffix(base, ".txt"), base == "pyproject.toml", base == "Pipfile":
		return "python"
	case base == "Gemfile", strings.HasSuffix(base, ".gemspec"):
		return "ruby"
	}
	return "web"
}

var (
	projectManifests = setOf("package.json", "bower.json", "composer.json", "pyproject.toml", "Pipfile", "Gemfile")

	vendorDirRe   = regexp.MustCompile(`(?:^|/)(?:vendor|bower_components|node_modules|third_party)/`)
	bowerRe       = regexp.MustCompile(`(?:^|/)bower_components/([^/]+)/`)
	assetFileRe   = regexp.MustCompile(`(?i)\.(?:js|mjs|cjs|css)$`)
	nameVersionRe = regexp.MustCompile(`^([A-Za-z][A-Za-z.-]*?)(?:\.js)?[-@.]v?(\d+\.\d+(?:\.\d+)?)(?:[.-](?:slim|min|custom|bundle|full))*\.(?:js|mjs|cjs|css)$`)
	versionDir    = regexp.MustCompile(`(?:^|/)([A-Za-z][\w.-]*?)/v?(\d+\.\d+(?:\.\d+)?)/(?:[^/]+/)*([^/]+)$`)
	// /*! jQuery v3.7.1 | ..., " * jQuery JavaScript Library v2.1.4",
	// " * Bootstrap v4.6.2 (https://...)", "/*! jQuery UI - v1.12.1 - ...".
	bannerRe  = regexp.MustCompile(`^\s*(?:/\*[*!]*|\*|//!?)?\s*(?:@license\s+)?([A-Za-z][A-Za-z.-]*(?: [A-Za-z][A-Za-z.-]*){0,3}?)(?: JavaScript Library)?(?: -)?\s+v?(\d+\.\d+(?:\.\d+)?[\w.-]*)(?:[\s|(,;*]|$)`)
	fileRefRe = regexp.MustCompile(`[\w.@/-]+\.(?:js|mjs|css)\b`)
)

func isLockfile(p string) bool {
	return slices.ContainsFunc(lockfiles, func(pat string) bool { return config.Match(pat, p) })
}

// pathVersion reads a library's version from the path of its file:
// jquery-3.7.1.min.js, jquery/3.7.1/jquery.min.js.
func pathVersion(p string) (name, version string, ok bool) {
	if !assetFileRe.MatchString(p) {
		return "", "", false
	}
	if m := nameVersionRe.FindStringSubmatch(path.Base(p)); m != nil {
		return m[1], m[2], true
	}
	if m := versionDir.FindStringSubmatch(p); m != nil && isCopy(m[3], m[1]) {
		return m[1], m[2], true
	}
	return "", "", false
}

// bannerVersion reads a library's version from a line at the top of its
// file. The file has to have the library's name, so that what a plugin's
// banner says it needs, or a bundle holds, doesn't count.
func bannerVersion(p, line string) (name, version string, ok bool) {
	if !assetFileRe.MatchString(p) {
		return "", "", false
	}
	m := bannerRe.FindStringSubmatch(line[:min(len(line), 300)])
	if m == nil {
		return "", "", false
	}
	name = libKey(strings.ReplaceAll(m[1], " ", "-"))
	return name, m[2], isCopy(p, name)
}

// isCopy reports whether the file at p has the name of the library:
// jquery.min.js, jquery-2.1.4.js.
func isCopy(p, library string) bool {
	// ownCopy takes jquery-migrate.js for a part of jQuery.
	migrate := strings.Contains(strings.ToLower(path.Base(p)), "migrate") && !strings.Contains(strings.ToLower(library), "migrate")
	return !migrate && ownCopy(path.Base(p), library)
}

// lineVersion is the version that line no of the file at p gives, if any.
func lineVersion(p, line string, no int) (v libVersion, ok bool) {
	own := vendoredRe.MatchString(p) && !strings.Contains(p, "node_modules/")
	if !vendorDirRe.MatchString(p) || own {
		if len(line) <= 500 {
			v.name, v.version, ok = depVersion(p, line)
		}
	}
	if !ok && no <= bannerLines {
		v.name, v.version, ok = bannerVersion(p, line)
	}
	return v.filled(p, no, ok)
}

func (v libVersion) filled(p string, line int, ok bool) (libVersion, bool) {
	if !ok {
		return v, false
	}
	v.key, v.path, v.line, v.eco = libKey(v.name), p, line, ecosystem(p)
	// What a vendored package holds of other libraries is its own business.
	if m := bowerRe.FindStringSubmatch(p); m != nil && libKey(m[1]) != v.key {
		return v, false
	}
	v.major, ok = majorOf(v.version)
	return v, ok
}

func versionOfPath(p string) (v libVersion, ok bool) {
	if strings.Contains(p, "node_modules/") {
		return v, false
	}
	v.name, v.version, ok = pathVersion(p)
	return v.filled(p, 0, ok)
}

// fileVersions are the versions f removes and adds.
func fileVersions(f *diff.File) (old, added []libVersion) {
	if isLockfile(f.Path) {
		return nil, nil
	}
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			switch l.Kind {
			case diff.Del:
				if v, ok := lineVersion(firstNonEmpty(f.OldPath, f.Path), l.Text, l.OldNo); ok {
					old = append(old, v)
				}
			case diff.Add:
				if v, ok := lineVersion(f.Path, l.Text, l.NewNo); ok {
					added = append(added, v)
				}
			}
		}
	}
	// A new, deleted or renamed file whose name has the version.
	if f.Status == diff.Deleted || f.Status == diff.Renamed {
		if v, ok := versionOfPath(firstNonEmpty(f.OldPath, f.Path)); ok {
			old = append(old, v)
		}
	}
	if f.Status == diff.Added || f.Status == diff.Renamed {
		if v, ok := versionOfPath(f.Path); ok {
			// On its first line, when the diff has it.
			for _, h := range f.Hunks {
				if len(h.Lines) > 0 && h.Lines[0].Kind == diff.Add {
					v.line = h.Lines[0].NewNo
					break
				}
			}
			added = append(added, v)
		}
	}
	return old, added
}

// highest picks of vs, for each library, the highest version.
func highest(vs []libVersion) map[string]libVersion {
	out := map[string]libVersion{}
	for _, v := range vs {
		if o, ok := out[v.lib()]; !ok || v.major > o.major {
			out[v.lib()] = v
		}
	}
	return out
}

func newUpgrade(old, to libVersion) UpgradeCheck {
	u := UpgradeCheck{Library: to.name, From: old.version, To: to.version, Path: to.path, Line: to.line}
	if old.path != to.path {
		u.FromPath = old.path
	}
	return u
}

// upgradeFinder finds the major upgrades of a change.
type upgradeFinder struct {
	in       Input
	excluded map[string]bool // changed files that aren't reviewed
	old      []libVersion    // what the change removes
	added    []libVersion    // and adds
	perFile  []UpgradeCheck  // both in one file, each library once

	before  []string // the files before the change, or after it without a checkout of the base
	head    []string // the files after the change
	headSet map[string]bool
	copies  map[string]string // versions read, by "base " or "head " and path
}

// rank orders the places that can stand for an upgrade: a manifest that is
// reviewed first, a file that isn't reviewed last.
func (uf *upgradeFinder) rank(p string, line int) int {
	r := 1
	if projectManifests[path.Base(p)] && !vendorDirRe.MatchString(p) {
		r = 0
	}
	if uf.excluded[p] {
		r += 2
	}
	if line == 0 {
		r += 4
	}
	return r
}

// scan reads the versions in files.
func (uf *upgradeFinder) scan(files []*diff.File) {
	at := map[string]int{}
	for _, f := range files {
		old, added := fileVersions(f)
		uf.old, uf.added = append(uf.old, old...), append(uf.added, added...)
		from := highest(old)
		for _, v := range added {
			o, ok := from[v.lib()]
			if !ok || v.major <= o.major {
				continue
			}
			u := newUpgrade(o, v)
			u.FromPath = "" // the same file, if renamed
			i, seen := at[v.lib()]
			if !seen {
				at[v.lib()] = len(uf.perFile)
				uf.perFile = append(uf.perFile, u)
			} else if have := uf.perFile[i]; uf.rank(u.Path, u.Line) < uf.rank(have.Path, have.Line) {
				uf.perFile[i] = u
			}
		}
	}
}

// majorUpgrades finds the libraries whose major version one of files raises,
// each once: a project manifest says it better than a script tag.
func majorUpgrades(files []*diff.File) []UpgradeCheck {
	uf := &upgradeFinder{}
	uf.scan(files)
	return uf.perFile
}

// findUpgrades finds the libraries whose major version the change raises,
// each once. Those that turn out to live side by side with the old version
// have a note.
func (e *Engine) findUpgrades(ctx context.Context, in Input) []UpgradeCheck {
	if !e.Limits.CrossFile.On() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	uf := &upgradeFinder{in: in, excluded: map[string]bool{}, copies: map[string]string{}}
	files := make([]*diff.File, len(in.Files))
	for i := range in.Files {
		files[i] = &in.Files[i]
		uf.excluded[files[i].Path] = skipReason(files[i], &in.Repo) != ""
	}
	uf.scan(files)
	uf.readWithheld(ctx, files)

	out := slices.Clone(uf.perFile)
	done := map[string]bool{}
	for i, u := range out {
		lib := ecosystem(u.Path) + " " + libKey(u.Library)
		done[lib] = true
		// A place that is reviewed can stand for one that isn't.
		if best, ok := uf.place(lib); ok && uf.excluded[u.Path] && uf.rank(best.path, best.line) < uf.rank(u.Path, u.Line) {
			if from, _ := majorOf(u.From); best.major > from {
				out[i] = newUpgrade(libVersion{version: u.From, path: u.Path}, best)
			}
		}
	}
	for _, v := range uf.added {
		lib := v.lib()
		if done[lib] {
			continue
		}
		done[lib] = true
		if u, ok := uf.acrossFiles(ctx, lib); ok {
			out = append(out, u)
		}
	}
	for i := range out {
		out[i].excluded = uf.excluded[out[i].Path]
	}
	return out
}

// place is where the change adds the library's newest major version.
func (uf *upgradeFinder) place(lib string) (best libVersion, ok bool) {
	for _, v := range uf.added {
		if v.lib() != lib {
			continue
		}
		if !ok || v.major > best.major || v.major == best.major && uf.rank(v.path, v.line) < uf.rank(best.path, best.line) {
			best, ok = v, true
		}
	}
	return best, ok
}

// acrossFiles is the upgrade to a library version that the change adds
// without removing an older one in the same file.
func (uf *upgradeFinder) acrossFiles(ctx context.Context, lib string) (UpgradeCheck, bool) {
	to, _ := uf.place(lib)
	var from libVersion
	found := false
	for _, o := range uf.old {
		if o.lib() != lib {
			continue
		}
		if o.major >= to.major {
			return UpgradeCheck{}, false // the project was there already
		}
		again := slices.ContainsFunc(uf.added, func(a libVersion) bool { return a.lib() == lib && a.major == o.major })
		if !again && (!found || o.major > from.major) {
			from, found = o, true
		}
	}
	if !found && slices.ContainsFunc(uf.old, func(o libVersion) bool { return o.lib() == lib }) {
		return UpgradeCheck{}, false // the old version only moved
	}
	if found {
		u := newUpgrade(from, to)
		if at := uf.loadedAt(ctx, to, from.major, from.path); at != "" {
			u.Note = "not checked: version " + from.version + " is still loaded in " + escapeInline(at)
		}
		return u, true
	}
	return uf.newlyAdded(ctx, to)
}

// newlyAdded looks for the old copy of a library that the change adds, in
// the files it doesn't show.
func (uf *upgradeFinder) newlyAdded(ctx context.Context, to libVersion) (UpgradeCheck, bool) {
	no := UpgradeCheck{}
	if uf.in.Search == nil {
		return no, false // nothing could be checked
	}
	if to.eco == "web" {
		read, side := uf.in.SearchBase, "base"
		if read == nil {
			read, side = uf.in.Search, "head"
		}
		if uf.before == nil {
			var err error
			if uf.before, err = read.Paths(ctx); err != nil {
				return no, false
			}
		}
		var old libVersion
		n := 0
		for _, p := range uf.before {
			if !uf.copyOf(p, to.key) || slices.ContainsFunc(uf.added, func(a libVersion) bool { return a.path == p }) {
				continue
			}
			if n++; n > maxOldCopies {
				break
			}
			version := uf.copyVersion(ctx, read, side, p, to.key)
			major, ok := majorOf(version)
			switch {
			case !ok:
				continue
			case major >= to.major: // the project was there already
				return no, false
			case uf.inHead(ctx, p) && (!uf.loadRemoved(p) || uf.loadedAt(ctx, to, major, p) != ""): // side by side
				return no, false
			case old.path == "" || major > old.major:
				old = libVersion{version: version, major: major, path: p}
			}
		}
		if old.path != "" {
			return newUpgrade(old, to), true
		}
	}
	// No old copy. For a library whose removed functions are known the code
	// can still tell, when nothing says that another version is in use.
	if !builtInList(to.key) || uf.loadedAt(ctx, to, -1, "") != "" || ctx.Err() != nil {
		return no, false
	}
	return newUpgrade(libVersion{version: unknownVersion, path: to.path}, to), true
}

// copyOf reports whether p is a file that a copy of the library has its
// version in.
func (uf *upgradeFinder) copyOf(p, key string) bool {
	if strings.Contains(p, "node_modules/") {
		return false
	}
	if m := bowerRe.FindStringSubmatch(p); m != nil {
		return libKey(m[1]) == key && (isCopy(p, key) || path.Base(p) == ".bower.json" && vendoredRe.MatchString(p))
	}
	return assetFileRe.MatchString(p) && isCopy(p, key)
}

// copyVersion reads the version of a copy of the library, "" when it
// doesn't say.
func (uf *upgradeFinder) copyVersion(ctx context.Context, s CodeSearch, side, p, key string) string {
	if v, ok := versionOfPath(p); ok && v.key == key {
		return v.version
	}
	id := side + " " + p
	if v, ok := uf.copies[id]; ok {
		return v
	}
	version := ""
	if v, ok := readVersion(ctx, s, p); ok && v.key == key {
		version = v.version
	}
	uf.copies[id] = version
	return version
}

// readVersion reads what a vendored file says its library's version is.
func readVersion(ctx context.Context, s CodeSearch, p string) (libVersion, bool) {
	data, err := s.File(ctx, p)
	if err != nil {
		return libVersion{}, false
	}
	manifest := strings.HasSuffix(p, ".json")
	for i, l := range strings.SplitN(string(data[:min(len(data), 256<<10)]), "\n", 2000) {
		if i >= bannerLines && !manifest {
			break
		}
		if v, ok := lineVersion(p, strings.TrimSuffix(l, "\r"), i+1); ok {
			return v, true
		}
	}
	return libVersion{}, false
}

// readWithheld reads the versions in vendored files whose diff the code host
// left out, from the checkout.
func (uf *upgradeFinder) readWithheld(ctx context.Context, files []*diff.File) {
	n := 0
	for _, f := range files {
		old := firstNonEmpty(f.OldPath, f.Path)
		if len(f.Hunks) > 0 || f.Status == diff.Renamed || strings.Contains(f.Path, "node_modules/") || uf.in.Search == nil ||
			!assetFileRe.MatchString(f.Path) && path.Base(f.Path) != ".bower.json" {
			continue
		}
		if n++; n > maxWithheld {
			return
		}
		if f.Status != diff.Added && uf.in.SearchBase != nil {
			if v, ok := readVersion(ctx, uf.in.SearchBase, old); ok {
				v.line = 0
				uf.old = append(uf.old, v)
			}
		}
		if f.Status != diff.Deleted && !uf.in.SearchAtBase {
			if v, ok := readVersion(ctx, uf.in.Search, f.Path); ok {
				v.line = 0 // the diff doesn't have it
				uf.added = append(uf.added, v)
			}
		}
	}
}

// inHead reports whether p is still there after the change.
func (uf *upgradeFinder) inHead(ctx context.Context, p string) bool {
	if uf.headSet == nil {
		uf.headSet = map[string]bool{}
		paths, err := uf.in.Search.Paths(ctx)
		if err != nil {
			return true // when in doubt, nothing was replaced
		}
		uf.head, uf.headSet = paths, setOf(paths...)
		if uf.in.SearchAtBase {
			for i := range uf.in.Files {
				f := &uf.in.Files[i]
				if f.Status == diff.Deleted || f.Status == diff.Renamed {
					delete(uf.headSet, firstNonEmpty(f.OldPath, f.Path))
				}
				if f.Status != diff.Deleted {
					uf.headSet[f.Path] = true
				}
			}
		}
	}
	return uf.headSet[p]
}

// fileRefs are the script and style files a line names, without what can't
// be matched to a path in the repository.
func fileRefs(line string) []string {
	var out []string
	for _, r := range fileRefRe.FindAllString(line, -1) {
		if strings.HasPrefix(r, "//") {
			continue // on another host
		}
		for strings.HasPrefix(r, "./") || strings.HasPrefix(r, "../") || strings.HasPrefix(r, "/") {
			_, r, _ = strings.Cut(r, "/")
		}
		out = append(out, r)
	}
	return out
}

// namesFile reports whether line names the file at p.
func namesFile(line, p string) bool {
	return slices.ContainsFunc(fileRefs(line), func(r string) bool { return r == p || strings.HasSuffix(p, "/"+r) })
}

// loadRemoved reports whether the change removes a line that loads p.
func (uf *upgradeFinder) loadRemoved(p string) bool {
	for i := range uf.in.Files {
		for _, h := range uf.in.Files[i].Hunks {
			for _, l := range h.Lines {
				if l.Kind == diff.Del && len(l.Text) <= 500 && namesFile(l.Text, p) {
					return true
				}
			}
		}
	}
	return false
}

// loadedAt is a place that the change leaves as it is and that loads the
// library in the given major version (-1: in any), or "". gone is the file
// that had the old version.
func (uf *upgradeFinder) loadedAt(ctx context.Context, lib libVersion, major int, gone string) string {
	if uf.in.Search == nil {
		return ""
	}
	added := map[string]bool{}
	changed := map[string]bool{}
	for i := range uf.in.Files {
		f := &uf.in.Files[i]
		changed[f.Path], changed[f.OldPath] = true, true
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if l.Kind == diff.Add {
					added[fmt.Sprintf("%s:%d", f.Path, l.NewNo)] = true
				}
			}
		}
	}
	word := path.Base(lib.key)
	at := ""
	copies := map[string]bool{} // by path, whether its version is the one looked for
	// Errors leave it at "not loaded": the check then runs, and what it finds
	// is judged with the code.
	_ = uf.in.Search.GrepWords(ctx, []string{word}, true, func(m Match) bool {
		p := m.Path
		ext := path.Ext(p)
		if len(m.Text) > 500 || added[fmt.Sprintf("%s:%d", p, m.Line)] || uf.in.SearchAtBase && changed[p] ||
			ext == ".md" || ext == ".rst" || ext == ".map" || isTest(p) || vendorDirRe.MatchString(p) ||
			!usable(&uf.in.Repo, p) || ownCopy(p, lib.key) {
			return true
		}
		// A bower.json that is left after its bower_components are deleted
		// installs nothing.
		if path.Base(p) == "bower.json" && bowerRe.MatchString(gone) {
			return true
		}
		t := strings.TrimSpace(m.Text)
		if strings.HasPrefix(t, "//") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "/*") || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "<!--") || strings.HasPrefix(t, "{{--") {
			return true
		}
		here := fmt.Sprintf("%s:%d", p, m.Line)
		if v, ok := lineVersion(p, m.Text, bannerLines+1); ok && v.lib() == lib.lib() && (major < 0 || v.major == major) &&
			!strings.HasPrefix(strings.TrimSpace(v.version), ">") && !uf.dangling(ctx, m.Text) {
			at = here
			return false
		}
		if lib.eco != "web" {
			return true
		}
		// A local copy whose name doesn't say its version.
		for _, r := range fileRefs(m.Text) {
			if !isCopy(r, lib.key) {
				continue
			}
			uf.inHead(ctx, "")
			for _, c := range uf.head {
				if !uf.copyOf(c, lib.key) || !uf.headSet[c] || !namesFile(r, c) {
					continue
				}
				is, done := copies[c]
				if !done && len(copies) < maxOldCopies {
					n, ok := majorOf(uf.copyVersion(ctx, uf.in.Search, "head", c, lib.key))
					is = !changed[c] && (major < 0 || ok && n == major)
					copies[c] = is
				}
				if is {
					at = here
					return false
				}
			}
		}
		return true
	})
	return at
}

// dangling: the line loads a local file that is gone.
func (uf *upgradeFinder) dangling(ctx context.Context, line string) bool {
	refs := fileRefs(line)
	if len(refs) == 0 {
		return false
	}
	for i := range uf.in.Files {
		f := &uf.in.Files[i]
		old := firstNonEmpty(f.OldPath, f.Path)
		if (f.Status == diff.Deleted || f.Status == diff.Renamed) && namesFile(line, old) && !uf.inHead(ctx, old) {
			return true
		}
	}
	return false
}

// reviewUpgrades has the file that makes an upgrade reviewed again when the
// push changed only where the old version was: without that the review
// wouldn't look at it.
func (in *Input) reviewUpgrades(ups []UpgradeCheck) {
	if in.OnlyPaths == nil {
		return
	}
	cloned := false
	for _, u := range ups {
		if u.FromPath != "" && in.OnlyPaths[u.FromPath] && !in.OnlyPaths[u.Path] {
			if !cloned {
				in.OnlyPaths, cloned = maps.Clone(in.OnlyPaths), true
			}
			in.OnlyPaths[u.Path] = true
		}
	}
}

// upgradesOf are the upgrades to check in a review of files: those the files
// make, and those in files that aren't reviewed but changed.
func (in *Input) upgradesOf(ups []UpgradeCheck, files []*diff.File) []UpgradeCheck {
	reviewed := map[string]bool{}
	for _, f := range files {
		reviewed[f.Path] = true
	}
	return slices.DeleteFunc(slices.Clone(ups), func(u UpgradeCheck) bool {
		changed := u.excluded && (in.OnlyPaths == nil || in.OnlyPaths[u.Path])
		return !reviewed[u.Path] && !changed
	})
}

// upgradeAnchors are the files that aren't reviewed but have a note about an
// upgrade, each cut down to the line with the version.
func (in *Input) upgradeAnchors(ups []UpgradeCheck, notes map[string]string) []*diff.File {
	var out []*diff.File
	for _, u := range ups {
		if !u.excluded || notes[u.Path] == "" {
			continue
		}
		i := slices.IndexFunc(in.Files, func(f diff.File) bool { return f.Path == u.Path })
		if i < 0 {
			continue
		}
		for _, h := range in.Files[i].Hunks {
			for _, l := range h.Lines {
				if l.Kind != diff.Add || l.NewNo != u.Line {
					continue
				}
				l.Text = truncate(l.Text, 300)
				hunk := diff.Hunk{OldStart: h.OldStart, NewStart: l.NewNo, NewLines: 1, Lines: []diff.Line{l}}
				if at := slices.IndexFunc(out, func(f *diff.File) bool { return f.Path == u.Path }); at >= 0 {
					out[at].Hunks = append(out[at].Hunks, hunk)
				} else {
					f := in.Files[i]
					f.Hunks = []diff.Hunk{hunk}
					out = append(out, &f)
				}
			}
		}
	}
	return out
}

// compatLayers bring back what a new major version of a library removed: the
// word to search for, and what a line that names the layer has.
var compatLayers = map[string]struct {
	word string
	re   *regexp.Regexp
}{
	"jquery": {"migrate", regexp.MustCompile(`(?i)\bjquery[-./]migrate\b`)},
	"vue":    {"compat", regexp.MustCompile(`@vue/compat\b`)},
}

var (
	conditionRe = regexp.MustCompile(`(?i)\b(?:if|unless|when|elsif|elif)\b|&&|\?|\bv-if\b`)
	settingRe   = regexp.MustCompile(`(?i)\b(?:true|false|null|on|off|yes|no|0|1|env|getenv|default)\b|=`)
)

// compatLayer says for the prompt where the repository loads the library's
// compatibility layer and what sets the condition it is loaded under, "" when
// it isn't loaded. A model that sees only the script tag takes a layer behind
// a switched-off flag for one that is there (issue #159).
func (l *apiLookup) compatLayer(ctx context.Context, library string) string {
	layer, ok := compatLayers[libKey(library)]
	if !ok {
		return ""
	}
	skip := func(m Match) bool {
		ext := path.Ext(m.Path)
		return len(m.Text) > 500 || ext == ".md" || ext == ".rst" || isTest(m.Path) || !usable(&l.in.Repo, m.Path) || l.in.SearchAtBase && l.changed[m.Path]
	}
	var loads []Match
	if err := l.in.Search.GrepWords(ctx, []string{layer.word}, true, func(m Match) bool {
		if !skip(m) && !ownCopy(m.Path, library) && layer.re.MatchString(m.Text) {
			loads = append(loads, m)
		}
		return len(loads) < maxCompatLoads
	}); err != nil || len(loads) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<compat_layer>\n")
	var flags []string
	shown := map[string]bool{}
	for _, m := range loads {
		lines := l.reader.lines(ctx, m.Path)
		if m.Line > len(lines) {
			continue
		}
		from := max(1, m.Line-compatContext)
		fmt.Fprintf(&b, "<loaded at=\"%s:%d\">\n%s</loaded>\n", m.Path, m.Line, clipped(lines, from, min(len(lines), m.Line+1)))
		for n := from; n <= m.Line; n++ {
			shown[fmt.Sprintf("%s:%d", m.Path, n)] = true
			if !conditionRe.MatchString(lines[n-1]) {
				continue
			}
			for _, w := range wordRe.FindAllString(lines[n-1], -1) {
				// A flag's name, not a keyword or a helper: use_migrate, jqueryMigrate.
				if len(w) >= 6 && len(flags) < upgradeGrepNames && !slices.Contains(flags, w) && (strings.Contains(w, "_") || strings.ToLower(w[1:]) != w[1:] || strings.Contains(strings.ToLower(w), layer.word)) {
					flags = append(flags, w)
				}
			}
		}
	}
	sets := 0
	if len(flags) > 0 {
		_ = l.in.Search.GrepWords(ctx, flags, true, func(m Match) bool {
			at := fmt.Sprintf("%s:%d", m.Path, m.Line)
			if !skip(m) && !shown[at] && settingRe.MatchString(m.Text) {
				fmt.Fprintf(&b, "<set at=%q>%s</set>\n", at, truncate(strings.TrimSpace(m.Text), 200))
				sets++
			}
			return sets < maxCompatSets && estimateTokens(b.String()) < maxCompatTokens
		})
	}
	b.WriteString("</compat_layer>\n")
	return b.String()
}
