package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func TestParseDef(t *testing.T) {
	cases := []struct {
		line, name   string
		method, typ_ bool
	}{
		{"func Load(path string) (*Config, error) {", "Load", false, false},
		{"func (s *Store) Fetch(ctx context.Context, id string) (*Item, error) {", "Fetch", true, false},
		{"func Map[T any](xs []T) []T {", "Map", false, false},
		{"  $scope.save = function (bill) {", "save", true, false},
		{"  vm.api.load = async (id) => {", "load", true, false},
		{"    remove: function (id) {", "remove", true, false},
		{"type Store struct {", "Store", false, true},
		{"def load_config(path):", "load_config", false, false},
		{"    async def fetch(self, url):", "fetch", true, false},
		{"class Store(Base):", "Store", false, true},
		{"export async function loadUser(id: string): Promise<User> {", "loadUser", false, false},
		{"export const parseDate = (s: string): Date => {", "parseDate", false, false},
		{"public class OrderService {", "OrderService", false, true},
		{"    public static Optional<Order> findOrder(String id) throws IOException {", "findOrder", true, false},
		{"    override suspend fun refresh(id: Long): Item {", "refresh", true, false},
		{"pub async fn connect(addr: &str) -> Result<Conn> {", "connect", false, false},
	}
	for _, c := range cases {
		d, ok := parseDef(c.line)
		if !ok || d.name != c.name || d.method != c.method || d.typ != c.typ_ {
			t.Errorf("parseDef(%q) = %+v, %v; want %s method=%v type=%v", c.line, d, ok, c.name, c.method, c.typ_)
		}
	}
	for _, l := range []string{"x := load(path)", "return fmt.Errorf(\"x\")", "if err != nil {", "private final Foo foo = new Foo(1);", "func main() {"} {
		if d, ok := parseDef(l); ok {
			t.Errorf("parseDef(%q) = %+v, want no definition", l, d)
		}
	}
}

func TestCalledNames(t *testing.T) {
	got := calledNames(`	user, err := store.FindUser(ctx, "lookup(x)") // fetch(y)`)
	if strings.Join(got, ",") != "FindUser" {
		t.Errorf("calledNames = %v, want [FindUser]", got)
	}
	if got := calledNames(`	if len(xs) > 0 { return append(xs, x) }`); len(got) != 0 {
		t.Errorf("builtins should be skipped, got %v", got)
	}
}

// The change makes FindUser return (nil, nil) for a missing user. The
// caller in handler.go dereferences the result; the added code calls
// Normalize, defined in util.go.
const xfPatch = `@@ -10,6 +10,9 @@ func FindUser(db *DB, id string) (*User, error) {
 	row, err := db.Query(id)
 	if err != nil {
 		return nil, err
 	}
+	if row == nil {
+		return nil, nil
+	}
+	id = Normalize(id)
 	return &User{ID: id, Name: row.Name}, nil
 }
`

var xfRepo = map[string]string{
	"store/user.go": `package store

// User is an account.
type User struct{ ID, Name string }

// FindUser loads a user.
func FindUser(db *DB, id string) (*User, error) {
	// look it up
	row, err := db.Query(id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	id = Normalize(id)
	return &User{ID: id, Name: row.Name}, nil
}
`,
	"api/handler.go": `package api

func profile(w Writer, db *store.DB, id string) {
	u, err := store.FindUser(db, id)
	if err != nil {
		w.Fail(err)
		return
	}
	w.Write(u.Name)
}
`,
	"store/util.go": `package store

// Normalize lower-cases an id.
func Normalize(id string) string {
	return strings.ToLower(id)
}
`,
	"secret/keys.go": `package secret

func use() { _, _ = store.FindUser(nil, "x") }
`,
	"vendor/x/y.go": `package y

func z() { store.FindUser(nil, "") }
`,
}

func xfFiles(t *testing.T) []diff.File {
	t.Helper()
	h, err := diff.ParsePatch(xfPatch)
	if err != nil {
		t.Fatal(err)
	}
	return []diff.File{{Path: "store/user.go", OldPath: "store/user.go", Status: diff.Modified, Hunks: h}}
}

func xfInput(t *testing.T, search CodeSearch) Input {
	rc := defaults()
	rc.PathFilters = []string{"!secret/**"}
	return Input{
		PR: &vcs.PR{Title: "fix: missing users", HeadSHA: "abc"}, Files: xfFiles(t), Repo: rc,
		Content: func(_ context.Context, p string) ([]byte, error) { return []byte(xfRepo[p]), nil },
		Search:  search, SearchSource: "test",
	}
}

func xfLimits() config.Review {
	l := limits()
	l.CrossFile = config.CrossFile{MaxSymbols: 16, MaxCallSites: 3, MaxTokens: 6000}
	return l
}

func xfMap() MapSearch {
	m := MapSearch{}
	for p, s := range xfRepo {
		m[p] = []byte(s)
	}
	return m
}

func TestCrossFileContextInPrompts(t *testing.T) {
	fake := &scripted{
		review: func(llm.Request) (string, error) {
			return `{"files":[],"comments":[{"path":"store/user.go","start_line":14,"end_line":14,"severity":"major","category":"bug","title":"callers dereference nil user","body":"api/handler.go:9 reads u.Name.","confidence":0.9}]}`, nil
		},
	}
	e := &Engine{LLM: fake, Limits: xfLimits(), Logger: quiet, FindingsOnly: true}
	res, err := e.Run(context.Background(), xfInput(t, xfMap()))
	if err != nil {
		t.Fatal(err)
	}
	var reviewPrompt, verifyPrompt string
	for _, r := range fake.requests {
		switch r.Schema {
		case reviewSchema:
			reviewPrompt = r.Messages[0].Content
		case verifySchema:
			verifyPrompt = r.Messages[0].Content
		}
	}
	for _, want := range []string{
		"<related_code>",
		`<callers symbol="FindUser" changed_in="store/user.go" call_sites_in_other_files="1">`,
		`<code path="api/handler.go" lines="3-10">`,
		"    9 | \tw.Write(u.Name)",
		"    4 | \tu, err := store.FindUser(db, id)",
		`<definition symbol="Normalize" called_from="store/user.go">`,
		"    3 | // Normalize lower-cases an id.",
		"    5 | \treturn strings.ToLower(id)",
		"    6 | }",
	} {
		if !strings.Contains(reviewPrompt, want) {
			t.Errorf("review prompt lacks %q:\n%s", want, reviewPrompt)
		}
	}
	for _, unwanted := range []string{"secret/keys.go", "vendor/x/y.go"} {
		if strings.Contains(reviewPrompt, unwanted) {
			t.Errorf("review prompt includes %s (excluded by path_filters / default ignores)", unwanted)
		}
	}
	if !strings.Contains(verifyPrompt, `<callers symbol="FindUser"`) {
		t.Errorf("verifier prompt lacks the callers:\n%s", verifyPrompt)
	}
	if res.CrossFile == nil || res.CrossFile.Source != "test" || res.CrossFile.CallSites != 1 || res.CrossFile.Definitions != 1 {
		t.Errorf("stats = %+v", res.CrossFile)
	}
}

func TestCrossFileOffAndBudget(t *testing.T) {
	run := func(l config.Review, in Input) (string, *Result) {
		fake := &scripted{review: func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }}
		e := &Engine{LLM: fake, Limits: l, Logger: quiet, FindingsOnly: true}
		res, err := e.Run(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		return fake.requests[0].Messages[0].Content, res
	}
	off := xfLimits()
	f := false
	off.CrossFile.Enabled = &f
	if p, res := run(off, xfInput(t, xfMap())); strings.Contains(p, "<related_code>") || res.CrossFile != nil {
		t.Error("cross_file.enabled: false still added related code")
	}
	tiny := xfLimits()
	tiny.CrossFile.MaxTokens = 50
	if p, _ := run(tiny, xfInput(t, xfMap())); strings.Contains(p, "<related_code>") {
		t.Error("related code went over max_tokens")
	}
	in := xfInput(t, nil)
	in.SearchNote = "no checkout"
	if p, res := run(xfLimits(), in); strings.Contains(p, "<related_code>") || res.CrossFile == nil || res.CrossFile.Note != "no checkout" {
		t.Errorf("without a search: stats = %+v", res.CrossFile)
	}
	// At the base commit, files the PR changes are out of date: none of
	// their code is used.
	in = xfInput(t, xfMap())
	in.SearchAtBase = true
	in.Files = append(in.Files, diff.File{Path: "api/handler.go", OldPath: "api/handler.go", Status: diff.Deleted})
	if p, _ := run(xfLimits(), in); strings.Contains(p, "api/handler.go\" lines") {
		t.Error("used a changed file's code from the base commit")
	}
}

func TestGitSearch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_COUNT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for p, s := range xfRepo {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	git("commit", "-qm", "base")
	base := git("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "api/new.go"), []byte("package api\n\nfunc x() { store.FindUser(nil, \"\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-qm", "head")
	head := git("rev-parse", "HEAD")

	ctx := context.Background()
	s, atBase, note := FindGitSearch(ctx, dir, head, base)
	if s == nil || atBase || s.Rev != head {
		t.Fatalf("FindGitSearch = %+v, %v, %q", s, atBase, note)
	}
	ms, more, err := s.Grep(ctx, "FindUser", 100)
	if err != nil || more {
		t.Fatal(err, more)
	}
	var paths []string
	for _, m := range ms {
		paths = append(paths, m.Path)
	}
	got := strings.Join(paths, ",")
	if !strings.Contains(got, "api/new.go") || !strings.Contains(got, "api/handler.go") || strings.Contains(got, "vendor/") {
		t.Errorf("grep paths = %s", got)
	}
	if ms, more, _ := s.Grep(ctx, "FindUser", 1); len(ms) != 1 || !more {
		t.Errorf("limit 1: %d matches, more=%v", len(ms), more)
	}
	if ms, _, err := s.Grep(ctx, "NoSuchSymbol", 10); err != nil || len(ms) != 0 {
		t.Errorf("no match: %v %v", ms, err)
	}
	if b, err := s.File(ctx, "store/util.go"); err != nil || !strings.Contains(string(b), "Normalize") {
		t.Errorf("File: %v", err)
	}
	if _, err := s.File(ctx, "../etc/passwd"); err == nil {
		t.Error("File read outside the repository")
	}

	if s, atBase, _ := FindGitSearch(ctx, dir, "0123456789abcdef0123456789abcdef01234567", base); s == nil || !atBase || s.Rev != base {
		t.Errorf("base fallback: %+v %v", s, atBase)
	}
	if s, _, note := FindGitSearch(ctx, dir, "0123456789abcdef0123456789abcdef01234567", ""); s != nil || note == "" {
		t.Errorf("no commit: %+v %q", s, note)
	}
	if s, _, note := FindGitSearch(ctx, t.TempDir(), head, base); s != nil || note == "" {
		t.Errorf("no repository: %+v %q", s, note)
	}
	// Working tree search.
	wt := &GitSearch{Dir: dir}
	if ms, _, err := wt.Grep(ctx, "Normalize", 10); err != nil || len(ms) == 0 {
		t.Errorf("working tree grep: %v %v", ms, err)
	}
}
