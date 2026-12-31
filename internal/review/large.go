package review

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/divmora/code-review-bot/pkg/diff"
)

// Large PRs (issue #137). Above review.max_files a review takes the
// riskiest files that fit and reports the rest as skipped, which keeps the
// bot from approving. The summary's state records which files were
// reviewed at which commit, so the next review continues with the others
// instead of taking them for unchanged ones.
//
// A framework upgrade often makes the same small edit in hundreds of files.
// One file of each such group is reviewed like any other; for the rest only
// the changed lines are sent.

const (
	// minSameEdit is how many files must make an edit for it to count as
	// mechanical.
	minSameEdit = 5
	// maxFileEdits bounds the different edits of a mechanical change, and
	// maxEditTokens the changed part of a line that is compared by token.
	maxFileEdits  = 12
	maxEditTokens = 120
	// maxCoverageState bounds the decoded coverage of a summary's state.
	maxCoverageState = 16 << 20
)

// Coverage says how much of the PR has been reviewed, over all reviews that
// built on each other.
type Coverage struct {
	Files    int `json:"files"`    // changed files
	Reviewed int `json:"reviewed"` // of them reviewed, at their current content
	// OverLimit are the files left out because of max_files.
	OverLimit int `json:"over_limit,omitempty"`
	// Incomplete: the PR has more changed files than Files, which the code
	// host didn't list.
	Incomplete bool `json:"incomplete,omitempty"`
	// Commits are the commits the files were reviewed at, the latest last.
	Commits []CommitCoverage `json:"commits,omitempty"`
}

// CommitCoverage counts the files reviewed at a commit.
type CommitCoverage struct {
	SHA   string `json:"sha"`
	Files int    `json:"files"`
}

// changeSet is what a review takes of a large PR.
type changeSet struct {
	files []*diff.File // to review, in the order of the PR
	left  []*diff.File // over the limit, riskiest first
	// compact are the files to send as changed lines only.
	compact map[string]bool
}

// selectFiles picks at most limit of files, the riskiest first. all are the
// PR's reviewable files, with those an earlier review covered: they decide
// whether the PR is a large one and which edits are mechanical. first are
// the paths that go before the others whatever their risk (nil for none):
// what was pushed since the last review. ups are the PR's major upgrades.
func selectFiles(files, all []*diff.File, first map[string]bool, ups []UpgradeCheck, limit int) changeSet {
	if len(all) <= limit {
		return changeSet{files: files}
	}
	risk := map[string]int{}
	for _, f := range files {
		risk[f.Path] = riskOf(f)
	}
	for _, u := range ups {
		risk[u.Path] = riskUpgrade
	}
	ranked := slices.Clone(files)
	byRisk := func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if first[a.Path] != first[b.Path] {
			return first[a.Path]
		}
		if risk[a.Path] != risk[b.Path] {
			return risk[a.Path] > risk[b.Path]
		}
		if x, y := a.AddedCount()+a.DeletedCount(), b.AddedCount()+b.DeletedCount(); x != y {
			return x > y
		}
		return a.Path < b.Path
	}
	sort.SliceStable(ranked, byRisk)

	// The riskiest file of each group stands for it; the others go last.
	groups := sameEdits(all)
	cs := changeSet{compact: map[string]bool{}}
	seen := map[string]bool{}
	var alone, repeats []*diff.File
	for _, f := range ranked {
		g := groups[f.Path]
		if g == "" || !seen[g] {
			seen[g] = true
			alone = append(alone, f)
			continue
		}
		cs.compact[f.Path] = true
		repeats = append(repeats, f)
	}
	ranked = append(alone, repeats...)
	sort.SliceStable(ranked, func(i, j int) bool { return first[ranked[i].Path] && !first[ranked[j].Path] })

	n := min(limit, len(ranked))
	taken := map[string]bool{}
	for _, f := range ranked[:n] {
		taken[f.Path] = true
	}
	for _, f := range files {
		if taken[f.Path] {
			cs.files = append(cs.files, f)
		}
	}
	cs.left = ranked[n:]
	return cs
}

// Risk classes, highest first.
const (
	riskUpgrade    = 110 // makes a major upgrade: its note goes into the prompt
	riskManifest   = 100
	riskAuth       = 90
	riskPayment    = 80
	riskController = 70
	riskSQL        = 60
	riskMigration  = 50
	riskConfig     = 40
	riskCode       = 30
	riskTest       = 10
	riskText       = 5
)

var (
	manifestNames = setOf("package.json", "bower.json", "composer.json", "pyproject.toml", "pipfile", "gemfile", "go.mod", "cargo.toml", "pom.xml",
		"build.gradle", "build.gradle.kts", "libs.versions.toml", "packages.config", "directory.packages.props", "mix.exs", "pubspec.yaml", "setup.py")
	requirementsRe = regexp.MustCompile(`(?i)^requirements.*\.(?:txt|in)$|\.(?:cs|fs|vb)proj$|\.gemspec$`)

	authWords = setOf("auth", "authentication", "authenticate", "authorization", "authorisation", "authorize", "login", "logout", "password", "permission", "policy",
		"policies", "acl", "rbac", "guard", "middleware", "token", "session", "oauth", "oauth2", "oidc", "saml", "sso", "jwt", "role", "security", "crypto",
		"encryption", "credential", "secret", "csrf", "cors", "otp", "mfa", "impersonate")
	paymentWords = setOf("payment", "billing", "invoice", "checkout", "refund", "payout", "wallet", "transaction", "ledger", "bank", "charge", "subscription",
		"price", "pricing", "salary", "payroll", "cheque", "tax")
	controllerWords = setOf("controller", "handler", "route", "router", "api", "endpoint", "webhook", "resolver", "servlet")
	testWords       = setOf("test", "spec", "fixture", "mock", "e2e", "snapshot")
	textExts        = setOf(".md", ".mdx", ".txt", ".rst", ".adoc", ".css", ".scss", ".sass", ".less", ".po", ".pot")
	configExts      = setOf(".yml", ".yaml", ".toml", ".ini", ".conf", ".env", ".tf", ".json", ".xml", ".sh")

	rawSQLRe = regexp.MustCompile(`(?i)\b(?:select\b.{1,200}\bfrom|insert\s+into|update\s+\S+\s+set|delete\s+from|(?:alter|drop|create)\s+table)\b|` +
		`\b(?:DB::(?:raw|select|statement|unprepared)|(?:where|select|having|orderBy|groupBy)Raw|createNativeQuery|executeQuery|executeUpdate|\$queryRawUnsafe|\$executeRawUnsafe)\b`)
)

// riskOf ranks a file by what its path and changed lines say it does.
func riskOf(f *diff.File) int {
	base := strings.ToLower(path.Base(f.Path))
	ext := path.Ext(base)
	if manifestNames[base] || requirementsRe.MatchString(base) {
		return riskManifest
	}
	words := pathWords(f.Path)
	has := func(set map[string]bool) bool {
		return slices.ContainsFunc(words, func(w string) bool { return set[w] || set[strings.TrimSuffix(w, "s")] })
	}
	switch {
	case has(testWords):
		return riskTest
	case textExts[ext]:
		return riskText
	case has(authWords):
		return riskAuth
	case has(paymentWords):
		return riskPayment
	case has(controllerWords):
		return riskController
	case ext != ".sql" && changesSQL(f):
		return riskSQL
	case ext == ".sql" || has(setOf("migration", "migrate")):
		return riskMigration
	case configExts[ext] || strings.HasPrefix(base, ".env") || strings.HasPrefix(base, "dockerfile"):
		return riskConfig
	}
	return riskCode
}

func changesSQL(f *diff.File) bool {
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if l.Kind != diff.Context && len(l.Text) <= 2000 && rawSQLRe.MatchString(l.Text) {
				return true
			}
		}
	}
	return false
}

// pathWords splits a path into lower-case words, also at camelCase humps.
func pathWords(p string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	rs := []rune(p)
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && i > 0 && (unicode.IsLower(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1])) {
			flush()
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// sameEdits finds the files whose every edit is one that at least
// minSameEdit files make. The value is the group: files with the same edits.
func sameEdits(files []*diff.File) map[string]string {
	edits := map[string][]string{}
	count := map[string]int{}
	for _, f := range files {
		es := fileEdits(f)
		edits[f.Path] = es
		for _, e := range es {
			count[e]++
		}
	}
	out := map[string]string{}
	for p, es := range edits {
		if len(es) > 0 && !slices.ContainsFunc(es, func(e string) bool { return count[e] < minSameEdit }) {
			out[p] = strings.Join(es, "\x00")
		}
	}
	return out
}

// fileEdits are the different edits f's change is made of, sorted: what is
// replaced by what, without the rest of the line. nil when it can't be a
// mechanical change: a new or deleted file, too many edits, or a line of
// which only the white space changes (it can mean something).
func fileEdits(f *diff.File) []string {
	if f.Status == diff.Added || f.Status == diff.Deleted {
		return nil
	}
	set := map[string]bool{}
	for _, h := range f.Hunks {
		for i := 0; i < len(h.Lines); {
			var del, add []string
			for ; i < len(h.Lines) && h.Lines[i].Kind != diff.Context; i++ {
				if h.Lines[i].Kind == diff.Del {
					del = append(del, h.Lines[i].Text)
				} else {
					add = append(add, h.Lines[i].Text)
				}
			}
			if len(del)+len(add) == 0 {
				i++
				continue
			}
			var es []string
			if len(del) == len(add) {
				for k := range del {
					e := lineEdits(del[k], add[k])
					if len(e) == 0 {
						return nil
					}
					es = append(es, e...)
				}
			} else {
				es = []string{strings.Join(normCode(del), "\n") + "\x01" + strings.Join(normCode(add), "\n")}
			}
			for _, e := range es {
				set[e] = true
			}
			if len(set) > maxFileEdits {
				return nil
			}
		}
	}
	return sortedKeys(set)
}

var editTokenRe = regexp.MustCompile(`[\pL\pN_-]+|[^\s\pL\pN_-]`)

// lineEdits are the token runs that differ between two versions of a line,
// as old, a separator and new.
func lineEdits(before, after string) []string {
	a, b := editTokenRe.FindAllString(before, -1), editTokenRe.FindAllString(after, -1)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	if len(a)+len(b) == 0 {
		return nil
	}
	edit := func(x, y []string) string { return strings.Join(x, " ") + "\x01" + strings.Join(y, " ") }
	if len(a) == 0 || len(b) == 0 || len(a) > maxEditTokens || len(b) > maxEditTokens {
		return []string{edit(a, b)}
	}
	// Longest common subsequence: several replacements on one line are
	// several edits.
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	i, j, fromA, fromB := 0, 0, 0, 0
	flush := func() {
		if i > fromA || j > fromB {
			out = append(out, edit(a[fromA:i], b[fromB:j]))
		}
	}
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			flush()
			i, j = i+1, j+1
			fromA, fromB = i, j
		case lcs[i+1][j] >= lcs[i][j+1]:
			i++
		default:
			j++
		}
	}
	i, j = len(a), len(b)
	flush()
	return out
}

const sameEditNote = `<note>
At least 5 files of this pull request make the same small edit as this one, and another file with it is reviewed in
full. Only the changed lines of this file are shown. Report a problem only when these lines show it: that the edit is
wrong here, incomplete or unlike the others. Don't guess about the code around them.
</note>
`

// changedLines are the hunks without their context lines.
func changedLines(hunks []diff.Hunk) []diff.Hunk {
	out := slices.Clone(hunks)
	for i := range out {
		out[i].Lines = slices.DeleteFunc(slices.Clone(out[i].Lines), func(l diff.Line) bool { return l.Kind == diff.Context })
	}
	return out
}

// overLimitNote travels with the changed-files list of a review that leaves
// files out.
func overLimitNote(left int) string {
	if left == 0 {
		return ""
	}
	return fmt.Sprintf("\n%s of them, listed last, didn't fit in this review and nobody reviews them now. They are part of the change all the same.", plural(left, "file", "files"))
}

// keepReviewed counts a file as reviewed by an earlier review.
func (r *Result) keepReviewed(in Input, f *diff.File) {
	if onlyRemoves(f) {
		r.deletions = append(r.deletions, f.Path)
	}
	r.Unchanged = append(r.Unchanged, f.Path)
	r.earlier = append(r.earlier, f)
	if s, ok := in.PrevFileSummaries[f.Path]; ok {
		r.FileSummaries[f.Path] = s
	}
}

// readsOn reports whether a file was read in part and the next review goes
// on with it.
func readsOn(reason string) bool {
	return strings.HasPrefix(reason, SkipDeletionTooLarge+";") || strings.HasPrefix(reason, SkipChangeTooLarge+";")
}

// keepPart keeps for the next review how far a deleted file or a large change
// was read.
func (r *Result) keepPart(path string, p ReadPart) {
	if p.Lines == 0 {
		return
	}
	if r.parts == nil {
		r.parts = map[string]ReadPart{}
	}
	r.parts[path] = p
}

// cover records which files have been reviewed at which commit: the ones
// this review read (all but unread), and the unchanged ones at the commit
// they were read at.
func (r *Result) cover(in Input, unread map[string]bool) {
	r.covered = map[string]string{}
	for _, p := range r.Unchanged {
		r.covered[p] = firstNonEmpty(in.PrevCovered[p], in.IncrementalFrom)
	}
	for _, p := range r.Reviewed {
		if !unread[p] {
			r.covered[p] = r.HeadSHA
		}
	}
	c := &Coverage{Files: len(in.Files), Reviewed: len(r.covered), Incomplete: r.FilesIncomplete != ""}
	r.pending = len(unread)
	for _, s := range r.Skipped {
		switch s.Reason {
		case SkipOverLimit:
			c.OverLimit++
			r.pending++
		case SkipTooManyDeletions:
			r.pending++
		default:
			if readsOn(s.Reason) {
				r.pending++
			}
		}
	}
	counts := map[string]int{}
	for _, sha := range r.covered {
		if sha != "" {
			counts[sha]++
		}
	}
	for _, sha := range sortedKeys(keysOf(counts)) {
		c.Commits = append(c.Commits, CommitCoverage{sha, counts[sha]})
	}
	sort.SliceStable(c.Commits, func(i, j int) bool {
		a, b := c.Commits[i], c.Commits[j]
		if (a.SHA == r.HeadSHA) != (b.SHA == r.HeadSHA) {
			return b.SHA == r.HeadSHA
		}
		return a.Files > b.Files
	})
	r.Coverage = c
}

// maxCoverageCommits bounds the commits named in the summary.
const maxCoverageCommits = 5

// String is the coverage in words: "270 of 400 changed files reviewed (120
// at `abc12345`, 150 at `def67890`)".
func (c *Coverage) String() string {
	s := fmt.Sprintf("%d of %s reviewed", c.Reviewed, c.of(c.Files))
	cs := c.Commits
	var parts []string
	if n := len(cs) - maxCoverageCommits; n > 0 {
		files := 0
		for _, x := range cs[:n] {
			files += x.Files
		}
		parts = append(parts, fmt.Sprintf("%d at %s", files, plural(n, "other commit", "other commits")))
		cs = cs[n:]
	}
	for _, x := range cs {
		parts = append(parts, fmt.Sprintf("%d at `%s`", x.Files, short(x.SHA)))
	}
	if len(parts) == 0 {
		return s
	}
	return s + " (" + strings.Join(parts, ", ") + ")"
}

// of is n changed files in words, "at least" n when some aren't listed.
func (c *Coverage) of(n int) string {
	s := plural(n, "changed file", "changed files")
	if c.Incomplete {
		return "at least " + s
	}
	return s
}

// filesMissing tells the PR's readers that the code host didn't list all of
// its files ("" when it did).
func (r *Result) filesMissing() string {
	if r.FilesIncomplete == "" {
		return ""
	}
	return escapeInline(r.FilesIncomplete) + ". The missing files weren't reviewed and aren't among the skipped files. The bot doesn't approve this pull request while files are missing, whatever `path_filters` exclude. Splitting it up helps."
}

// partlyReviewed tells the PR's readers that files were left out ("" when
// none were), and how they get reviewed.
func (r *Result) partlyReviewed() string {
	if r.Coverage == nil || r.Coverage.OverLimit == 0 {
		return ""
	}
	s := fmt.Sprintf("This pull request is too large for one review (`max_files`: %d). Reviewed so far, riskiest first: %s. %s not reviewed yet",
		r.maxFiles, r.Coverage, plural(r.Coverage.OverLimit, "file is", "files are"))
	if !r.continues {
		return s + ". Split the pull request up, or exclude files with `path_filters`."
	}
	return s + "; the next review continues with them."
}

// scoresCover says that the scores rest on a part of the change only (""
// when all of it was reviewed). Files the repository excludes and pure
// renames don't count.
func (r *Result) scoresCover() string {
	if r.Scores == nil || r.Coverage == nil {
		return ""
	}
	files := r.Coverage.Files
	for _, s := range r.Skipped {
		if !s.Unreviewed() {
			files--
		}
	}
	if r.Coverage.Reviewed >= files && !r.Coverage.Incomplete {
		return ""
	}
	return fmt.Sprintf("Based on %d of %s; the others weren't reviewed.", r.Coverage.Reviewed, r.Coverage.of(files))
}

// encodeCovered packs the covered files for the summary's state: grouped by
// commit and compressed, since a large PR has many long paths.
func encodeCovered(covered map[string]string) []byte {
	bySHA := map[string][]string{}
	for _, p := range sortedKeys(keysOf(covered)) {
		bySHA[covered[p]] = append(bySHA[covered[p]], p)
	}
	return packState(bySHA)
}

// packState compresses a part of the summary's state.
func packState(v any) []byte {
	raw, _ := json.Marshal(v)
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write(raw)
	_ = w.Close()
	return b.Bytes()
}

// unpackState reads what packState wrote.
func unpackState(data []byte, v any) error {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxCoverageState+1))
	if err != nil {
		return err
	}
	if len(raw) > maxCoverageState {
		return errors.New("too large")
	}
	return json.Unmarshal(raw, v)
}

// CoveredFiles are the files reviewed so far, with the commit each was
// reviewed at. nil without an error: the summary is from before this was
// kept.
func (s *State) CoveredFiles() (map[string]string, error) {
	if len(s.Covered) == 0 {
		return nil, nil
	}
	var bySHA map[string][]string
	if err := unpackState(s.Covered, &bySHA); err != nil {
		return nil, fmt.Errorf("reviewed files in the summary: %w", err)
	}
	out := map[string]string{}
	for sha, ps := range bySHA {
		for _, p := range ps {
			out[p] = sha
		}
	}
	return out, nil
}
