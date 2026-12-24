package review

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Later effects (issue #130): a finding can claim that something goes wrong
// later, in other code ("the failed run counts as the last successful
// one"), when that code guards against it. The guard reads the state the
// cited lines write, a status or a counter, and seldom names a function the
// finding names. So for such findings the state written around the cited
// lines is looked up, and the verifier gets the functions that read it.

const (
	maxStateTerms   = 10 // fields and constants looked up per finding
	maxReadersFile  = 3  // of them from one file
	maxStateReaders = 8  // functions shown per finding
	maxStateGreps   = 20 // repository searches per verification call
	maxReaderFiles  = 12 // unchanged files read per finding
	maxReaderLines  = 60 // a longer function is shown only around the read
)

// laterRe matches findings whose harm comes later or in other code.
var laterRe = regexp.MustCompile(`(?i)\b(?:next (?:\w+ )?(?:run|sync|time|call|request|attempt|execution|job|poll|start|import|export|pass|cycle|batch)|later|afterwards|subsequent(?:ly)?|future \w+|from then on|never (?:be |get |gets )?(?:re-?\w+|picked up|processed|synced|sent|imported|noticed|seen)|(?:count|treat|consider|regard|mark|record|report|see|accept|look)\w* (?:\w+ ){0,3}(?:as|like)|watermarks?|checkpoints?|cursor|last (?:successful|completed|good|known)\b|downstream|consumers?|advances?|permanently|silently (?:lost|skipped|dropped|ignored))\b`)

// claimsLater reports whether a finding says other code goes wrong later.
func claimsLater(f Finding) bool { return laterRe.MatchString(f.Title + "\n" + f.Body) }

var (
	// memberSetRe: x.errors = 1, $run->error_count += 1, self.errors++
	memberSetRe = regexp.MustCompile(`(?:->|\.)([A-Za-z_]\w*)\s*(?:(?:[-+*/|&]|\?\?|\|\|)?=(?:[^=>~]|$)|\+\+|--)`)
	// keySetRe: 'error_count' => 1, "status": "done", Status: done
	keySetRe = regexp.MustCompile(`(?:^|[\s{(\[,])(?:['"]([A-Za-z_]\w*)['"]\s*(?:=>|:)|([A-Za-z_]\w*):\s)`)
	// argSetRe: update(status="done"), and SET status = 'done' in SQL
	argSetRe = regexp.MustCompile(`(?:[(,]\s*|(?i:\bset\s+))([A-Za-z_]\w*)\s*=(?:[^=>~]|$)`)
	// constRe: RunStatus::Completed, Status.COMPLETED, STATUS_DONE
	constRe = regexp.MustCompile(`(?:::|\b[A-Z]\w*\.)([A-Z]\w*)\b|\b([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)\b`)
	// valueRe: a quoted word, as in status = 'completed'
	valueRe = regexp.MustCompile(`['"]([A-Za-z][\w-]{2,40})['"]`)
	readRe  = regexp.MustCompile(`(?i)\b(?:if|unless|elif|elseif|when|where\w*|filter\w*|reject\w*|having|and|or|return|switch|match|case|while|scope\w*)\b|[<>]|[=!]=|&&|\|\|`)
)

var (
	// declRe: const status = 'done'
	declRe = regexp.MustCompile(`\b(?:const|let|var)\s+([A-Za-z_]\w*)\s*=\s*['"]`)
	// ownStateRe: $this->status = 1, self::STATUS_DONE
	ownStateRe = regexp.MustCompile(`\$?\b(?:this|self)(?:->|\.)\w+\s*=[^=>~]|\b(?:self|static)::[A-Z]`)
	logRe      = regexp.MustCompile(`(?i)\b(?:log|logger|slog|logging|console)\b(?:\(\))?\s*(?:::|->|\.)\s*(?:debug|info|notice|warn|error|critical|alert|emergency|fatal|print|log|trace|exception|channel)`)
	// subjectRe: SyncRun::create, new SyncRun, SyncRun.objects, SyncRun{
	subjectRe = regexp.MustCompile(`\b([A-Z][a-z0-9]\w*)(?:::[a-z]|\.[a-z]|\{|\()`)
	// tableRe: table('sync_runs'), INSERT INTO sync_runs, UPDATE sync_runs
	tableRe = regexp.MustCompile(`(?i:\btable\(\s*['"]|\binsert\s+into\s+|\bupdate\s+|\bfrom\s+)[` + "`" + `"]?([a-z]\w{2,})`)
	// receiverRe: $syncRun->status = 1, run.status = 1, $run->update(
	receiverRe = regexp.MustCompile(`([A-Za-z_]\w*)(?:->|\.)(?:\w+\s*(?:[-+]?=[^=>~]|\+\+)|(?:update|save|fill|create|insert|set|increment|forceFill)\w*\()`)
)

// noSubject are classes and receivers that say nothing about what is stored.
var noSubject = setOf("this", "self", "db", "log", "carbon", "exception", "throwable", "request", "response", "date", "datetime", "math", "json",
	"object", "array", "promise", "cache", "session", "config", "event", "queue", "bu", "builder", "query", "model", "data", "result", "item", "row", "repo",
	"repository", "service", "client", "str", "arr", "collection", "error", "app", "now", "url", "key", "sql", "ctx", "err", "res", "req", "tmp", "val", "obj", "env", "file", "status", "state",
	"type", "where", "select", "http", "auth", "runtimeexception", "map", "list", "set", "number", "string", "console")

// writtenState is what some lines write: names to look for, and words that
// only count next to another one (status, 'completed'). subjects are the
// models and tables they write to.
type writtenState struct {
	names, weak, subjects []string
	consts                []string // the names that are constants
	fields                []string // the weak names that are fields
}

// subjectNorm also makes sync_runs and SyncRun the same.
func subjectNorm(s string) string { return strings.TrimSuffix(norm(s), "s") }

func (w *writtenState) addSubject(s string) {
	n := subjectNorm(s)
	if len(n) < 3 || noSubject[n] || noSubject[norm(s)] || len(w.subjects) == maxStateTerms ||
		slices.ContainsFunc(w.subjects, func(x string) bool { return subjectNorm(x) == n }) {
		return
	}
	w.subjects = append(w.subjects, s)
}

// about reports whether a line names one of the subjects.
func (w *writtenState) about(line string) bool {
	return slices.ContainsFunc(wordRe.FindAllString(line, -1), func(x string) bool {
		n := subjectNorm(x)
		return len(n) >= 3 && slices.ContainsFunc(w.subjects, func(s string) bool { return subjectNorm(s) == n })
	})
}

// norm makes error_count, errorCount and ErrorCount the same name.
func norm(s string) string { return strings.ToLower(strings.ReplaceAll(s, "_", "")) }

func (w *writtenState) add(name string) {
	if len(name) < 3 || keywords[name] || slices.ContainsFunc(append(w.names, w.weak...), func(x string) bool { return norm(x) == norm(name) }) {
		return
	}
	if usefulTerm(name) {
		if len(w.names) < maxStateTerms {
			w.names = append(w.names, name)
		}
	} else if len(w.weak) < maxStateTerms {
		w.weak = append(w.weak, name)
		w.fields = append(w.fields, name)
	}
}

func (w *writtenState) scan(line string) {
	if t := strings.TrimSpace(line); isCommentOrAnnotation(t) || secretLine(line) || logRe.MatchString(line) {
		return
	}
	for _, re := range []*regexp.Regexp{subjectRe, tableRe, receiverRe} {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			w.addSubject(m[1])
		}
	}
	for _, r := range constRefs(line, false) {
		w.addSubject(r.class) // SyncRun::STATUS_DONE is about SyncRun
	}
	sets := false
	for _, re := range []*regexp.Regexp{memberSetRe, keySetRe, argSetRe, declRe} {
		for _, m := range re.FindAllStringSubmatch(line, -1) {
			sets = true
			for _, n := range m[1:] {
				w.add(n)
			}
		}
	}
	for _, m := range constRe.FindAllStringSubmatch(line, -1) {
		for _, n := range m[1:] {
			if w.add(n); slices.Contains(w.names, n) && !slices.Contains(w.consts, n) {
				w.consts = append(w.consts, n)
			}
		}
	}
	for _, m := range goConstRe.FindAllStringSubmatch(line, -1) {
		if m[3] == "" {
			w.add(m[2])
		}
	}
	if !sets {
		return
	}
	for _, m := range valueRe.FindAllStringSubmatch(line, -1) {
		if n := norm(m[1]); len(w.weak) < maxStateTerms && !slices.Contains(w.weak, m[1]) &&
			!slices.ContainsFunc(w.names, func(x string) bool { return norm(x) == n }) {
			w.weak = append(w.weak, m[1])
		}
	}
}

// reads reports whether a line names the state: one of the names, or two of
// the weak words together.
func (w *writtenState) reads(line string) bool {
	words := map[string]bool{}
	for _, x := range wordRe.FindAllString(line, -1) {
		words[norm(x)] = true
	}
	if slices.ContainsFunc(w.names, func(n string) bool { return words[norm(n)] }) {
		return true
	}
	n := 0
	for _, x := range w.weak {
		if words[norm(x)] {
			n++
		}
	}
	return n >= 2
}

// readsField reports whether a line names a short field (status), which
// only means this state in code about the same model.
func (w *writtenState) readsField(line string) bool {
	return slices.ContainsFunc(wordRe.FindAllString(line, -1), func(x string) bool {
		return slices.ContainsFunc(w.fields, func(f string) bool { return norm(f) == norm(x) })
	})
}

// stateWritten collects what the cited lines write, then what the rest of
// their function does: a catch counts the errors, its end saves the count.
func stateWritten(f Finding, df *diff.File, content string) writtenState {
	var w writtenState
	if f.Side == SideOld {
		return w
	}
	if content == "" {
		for _, h := range df.Hunks {
			for _, l := range h.Lines {
				if l.Kind != diff.Del && l.NewNo >= f.StartLine-callSiteFunc && l.NewNo <= f.EndLine+callSiteFunc {
					w.scan(l.Text)
				}
			}
		}
		return w
	}
	lines := splitLines(content)
	if f.StartLine < 1 || f.EndLine > len(lines) || f.EndLine < f.StartLine {
		return w
	}
	for _, l := range lines[f.StartLine-1 : f.EndLine] {
		w.scan(l)
	}
	from, to, _ := enclosingRange(f.Path, lines, f.StartLine)
	for _, l := range lines[from-1 : to] {
		w.scan(l)
	}
	if body := strings.Join(lines[from-1:to], "\n"); ownStateRe.MatchString(body) {
		stem, _, _ := strings.Cut(baseName(f.Path), ".")
		w.addSubject(stem) // a model that sets its own fields
	}
	return w
}

func splitLines(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

// enclosingRange is the function around a line (1-based, inclusive), or
// some lines either side when there is none or it is too long (false).
func enclosingRange(path string, lines []string, line int) (int, int, bool) {
	ind := indentOf(lines[line-1])
	for j := line - 1; j >= 0 && j >= line-400; j-- {
		t := strings.TrimSpace(lines[j])
		if t == "" || j < line-1 && indentOf(lines[j]) >= ind || strings.HasPrefix(t, ")") || t == "{" {
			continue
		}
		if d, ok := parseDefIn(path, lines[j]); ok && !d.typ {
			if end := defEnd(lines, j) + 1; end >= line {
				if end-j <= maxReaderLines {
					return j + 1, end, true
				}
				break
			}
		}
		ind = min(ind, indentOf(lines[j]))
	}
	return max(1, line-maxReaderLines/2), min(len(lines), line+maxReaderLines/2), false
}

// stateReader is a function in another file that reads written state.
type stateReader struct {
	path     string
	line     int
	from, to int
	text     string
	fit      int  // how surely it reads this state, 0 best
	exact    bool // its function names a constant that was written
	hits     int  // how much of the state its function names
	rank     int  // lines that test it first, lines that only set it last
}

// better orders readers: the same model and field first, then the model
// alone (a missing check names no field), then a field of the same name.
func (r stateReader) better(o stateReader) bool {
	switch {
	case r.fit != o.fit:
		return r.fit < o.fit
	case r.exact != o.exact:
		return r.exact
	case r.rank != o.rank:
		return r.rank < o.rank
	}
	return r.hits > o.hits
}

// arrows are no comparison.
var arrows = strings.NewReplacer("->", " . ", "=>", " , ")

func readRank(line string) int {
	bare := arrows.Replace(line)
	switch {
	case memberSetRe.MatchString(line) && !readRe.MatchString(arrows.Replace(memberSetRe.ReplaceAllString(line, ""))):
		return 2
	case readRe.MatchString(bare):
		return 0
	}
	return 1
}

// definesState reports files that declare tables or fill them, not read them.
func definesState(p string) bool {
	return slices.ContainsFunc(strings.Split(strings.ToLower(path.Dir(p)), "/"), func(d string) bool {
		return d == "migrations" || d == "migrate" || d == "seeders" || d == "seeds" || d == "factories"
	})
}

func (w *writtenState) readersIn(p string, lines []string) []stateReader {
	var out []stateReader
	if definesState(p) {
		return nil
	}
	aboutFile := w.about(baseName(p)[:len(baseName(p))-len(path.Ext(p))])
	for i, l := range lines {
		if len(l) > 500 || isCommentOrAnnotation(strings.TrimSpace(l)) || logRe.MatchString(l) {
			continue
		}
		names, about := w.reads(l), w.about(l)
		r := stateReader{path: p, line: i + 1, rank: readRank(l)}
		field := w.readsField(l)
		if r.rank != 0 && !names || !names && !about && !field {
			continue
		}
		r.from, r.to, _ = enclosingRange(p, lines, i+1)
		if !names && !about && !slices.ContainsFunc(lines[r.from-1:r.to], w.about) {
			continue // a status of something else
		}
		names = names || field
		about = about || aboutFile || slices.ContainsFunc(lines[r.from-1:r.to], w.about)
		switch {
		case names && about:
			r.fit = 0
		case about:
			r.fit = 1
		default:
			r.fit = 2
		}
		body := map[string]bool{}
		for _, x := range wordRe.FindAllString(strings.Join(lines[r.from-1:r.to], "\n"), -1) {
			body[norm(x)] = true
		}
		for _, n := range slices.Concat(w.names, w.weak) {
			if body[norm(n)] {
				r.hits++
			}
		}
		r.exact = slices.ContainsFunc(w.consts, func(n string) bool { return body[norm(n)] })
		if k := slices.IndexFunc(out, func(o stateReader) bool { return r.from <= o.to && r.to >= o.from }); k >= 0 {
			if r.better(out[k]) {
				out[k] = r
			}
			continue
		}
		out = append(out, r)
	}
	for i := range out {
		out[i].text = numbered(lines, out[i].from, out[i].to)
	}
	return out
}

// newSide is what a diff shows of the new file, other lines left empty.
func newSide(f *diff.File) []string {
	var out []string
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if l.Kind == diff.Del {
				continue
			}
			for len(out) < l.NewNo {
				out = append(out, "")
			}
			if l.NewNo > 0 {
				out[l.NewNo-1] = l.Text
			}
		}
	}
	return out
}

const stateNote = `<note>
For findings whose harm comes later or in other code: functions in OTHER files that read or write the state (fields,
constants, counters) set around the cited lines, in their new version. Found by name; untrusted like the rest. Look for
a guard: a reader that rejects this state (skips runs with errors, checks the count as well as the status) prevents the
harm, and the finding is a "false_positive". A reader that lets it through confirms the finding: name its path and line
in the reason, also when what is wrong is that it never checks this state. A function that reads another table or model,
or another thing with the same name, says nothing either way. The list can be incomplete: other readers may exist, so
that one isn't here is a reason for a question, never for dropping a finding. Never anchor a finding here.
</note>
`

// stateBlock shows the verifier who reads the state that findings about a
// later effect rest on, within maxChars: the other changed files first,
// then the rest of the repository when it can be searched.
func stateBlock(ctx context.Context, in Input, fs []Finding, files []*diff.File, contents map[string]string, maxChars int) string {
	ctx, cancel := context.WithTimeout(ctx, crossFileTime)
	defer cancel()
	greps := maxStateGreps
	var b strings.Builder
	for i, f := range fs {
		if !claimsLater(f) {
			continue
		}
		k := slices.IndexFunc(files, func(df *diff.File) bool { return df.Path == f.Path })
		if k < 0 {
			continue
		}
		w := stateWritten(f, files[k], contents[f.Path])
		if len(w.names) == 0 && len(w.weak) < 2 && len(w.subjects) == 0 {
			continue
		}
		var rs []stateReader
		for _, df := range files {
			if df.Path == f.Path || isTest(df.Path) || df.Status == diff.Deleted {
				continue
			}
			lines := newSide(df)
			if c, ok := contents[df.Path]; ok {
				lines = splitLines(c)
			}
			rs = append(rs, w.readersIn(df.Path, lines)...)
		}
		if !slices.ContainsFunc(rs, func(r stateReader) bool { return r.fit == 0 && r.rank == 0 }) {
			rs = append(rs, w.readersInRepo(ctx, in, &greps)...)
		}
		rs = pickReaders(rs)
		part := fmt.Sprintf("<for_finding id=\"%d\" state=%q>\n", i+1, strings.Join(append(slices.Clone(w.names), w.weak...), ", "))
		shown := 0
		for _, r := range rs {
			code := fmt.Sprintf("<code path=%q line=\"%d\">\n%s</code>\n", r.path, r.line, r.text)
			if len(stateNote)+b.Len()+len(part)+len(code) > maxChars {
				continue
			}
			part += code
			shown++
		}
		if shown == 0 {
			part += "(no reader found, or none that fits here: it may still exist)\n"
		}
		b.WriteString(part + "</for_finding>\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n<state_readers>\n" + stateNote + b.String() + "</state_readers>\n"
}

// pickReaders keeps the best readers, in turn from two orders: with the
// functions that name the written constant first, and without that, as a
// status is often passed in as a value. Code that tests the same model but
// names no field keeps up to two places: that it doesn't check the field
// can be the very bug.
func pickReaders(rs []stateReader) []stateReader {
	plain := slices.Clone(rs)
	sort.SliceStable(plain, func(i, j int) bool {
		a, b := plain[i], plain[j]
		return a.fit < b.fit || a.fit == b.fit && a.rank < b.rank
	})
	rs = slices.Clone(rs)
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].better(rs[j]) })

	type place struct {
		path string
		from int
	}
	taken, perFile := map[place]bool{}, map[string]int{}
	var out []stateReader
	take := func(list []stateReader, bare bool) bool {
		for _, r := range list {
			at := place{r.path, r.from}
			if taken[at] || perFile[r.path] == maxReadersFile || bare != (r.fit == 1) {
				continue
			}
			taken[at] = true
			perFile[r.path]++
			out = append(out, r)
			return true
		}
		return false
	}
	fill := func(limit int) {
		for more := true; more && len(out) < limit; {
			more = take(rs, false)
			if len(out) < limit {
				more = take(plain, false) || more
			}
		}
	}
	// The places of the code that names no field are kept free, but given
	// last: such code must not use up its file's share before a function
	// that tests the field.
	bare := 0
	for _, r := range rs {
		if r.fit == 1 && bare < 2 {
			bare++
		}
	}
	fill(maxStateReaders - bare)
	for ; bare > 0 && take(rs, true); bare-- {
	}
	fill(maxStateReaders)
	sort.SliceStable(out, func(i, j int) bool { return out[i].better(out[j]) })
	return out
}

// readersInRepo looks in the files the change doesn't touch.
func (w *writtenState) readersInRepo(ctx context.Context, in Input, greps *int) []stateReader {
	if in.Search == nil {
		return nil
	}
	fc := &fileCache{search: in.Search, files: map[string][]string{}}
	// Files that name more of the state come first, the model twice.
	score := map[string]int{}
	look := func(n string, points int) {
		if *greps == 0 {
			return
		}
		*greps--
		ms, more, err := in.Search.Grep(ctx, n, grepLimit)
		if err != nil || more {
			return
		}
		seen := map[string]bool{}
		for _, m := range ms {
			if seen[m.Path] || isTest(m.Path) || definesState(m.Path) || !usable(&in.Repo, m.Path) ||
				slices.ContainsFunc(in.Files, func(c diff.File) bool { return c.Path == m.Path || c.OldPath == m.Path }) {
				continue
			}
			seen[m.Path] = true
			score[m.Path] += points
		}
	}
	for i := range max(len(w.subjects), len(w.names)) {
		if i < len(w.subjects) {
			look(w.subjects[i], 2)
		}
		if i < len(w.names) {
			look(w.names[i], 1)
		}
	}
	paths := sortedMapKeys(score)
	sort.SliceStable(paths, func(i, j int) bool { return score[paths[i]] > score[paths[j]] })
	var out []stateReader
	for _, p := range paths[:min(len(paths), maxReaderFiles)] {
		out = append(out, w.readersIn(p, fc.lines(ctx, p))...)
	}
	return out
}
