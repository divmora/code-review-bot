package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakeLLM is an OpenAI-compatible server. Review calls get a comment on
// line 3 of app.go; walkthrough calls get a summary.
func fakeLLM(t *testing.T, reviewJSON string) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var prompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys, user := body.Messages[0].Content, body.Messages[len(body.Messages)-1].Content
		mu.Lock()
		prompts = append(prompts, sys+"\n---\n"+user)
		mu.Unlock()
		content := `{"summary":"Adds a handler.","cohorts":[{"label":"App","files":["app.go"],"summary":"New handler."}],"effort":2,"poem":""}`
		if strings.Contains(sys, "senior software engineer doing a code review") {
			content = reviewJSON
		}
		b, _ := json.Marshal(content)
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":5}}`, b)
	}))
	t.Cleanup(srv.Close)
	return srv, &prompts
}

const appPatch = "@@ -1,3 +1,6 @@\n package app\n \n-func A() {}\n+func A() {\n+\tpanic(\"todo\")\n+}\n+// trailing\n"

// fakeGitHub serves the endpoints the runner uses and records writes.
type fakeGitHub struct {
	mu          sync.Mutex
	head        string
	reviews     []map[string]any
	singles     []map[string]any
	issueNotes  []string
	patched     []string
	rejectBatch bool
	summaryID   int
	summary     string
	inline      []string
	compare     []string
	diverged    bool // the head was force-pushed: it doesn't build on the last one
	prPatches   []map[string]any
	statuses    []map[string]any
	state       string // "" = open
	merged      bool
	// From the pushAt-th read of the PR on, its head is pushedHead (a push
	// during the review).
	prReads    int
	pushAt     int
	pushedHead string
	// From the endAt-th read of the PR on, it is closed (merged with
	// endMerged): merged or closed during the review (issue #84).
	endAt     int
	endMerged bool
	// approveStatus makes an approving review fail with that HTTP status;
	// with endOnApprove the PR is merged as the call arrives.
	approveStatus int
	endOnApprove  bool
	approvals     int
	files         string // the PR's files; "" is app.go and go.sum
	appContent    string // app.go at the head; "" is the default
	repoConfig    string // added to .codereview.yaml
	title         string // "" is "feat: handler"
	branch        string // the source branch; "" is feat
	retitleAt     int    // from this read of the PR on, its title is newTitle
	newTitle      string
}

// configRef is where the repository's settings must be read: main's head,
// or the PR's base commit once it is merged.
func (g *fakeGitHub) configRef() string {
	if g.merged {
		return "base1"
	}
	return "main1"
}

func (g *fakeGitHub) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/repos/o/r/pulls/7":
			state := g.state
			if state == "" {
				state = "open"
			}
			g.prReads++
			head := g.head
			if g.pushAt > 0 && g.prReads >= g.pushAt {
				head = g.pushedHead
			}
			merged := g.merged
			if g.endAt > 0 && g.prReads >= g.endAt {
				state, merged = "closed", g.endMerged
			}
			if g.retitleAt > 0 && g.prReads >= g.retitleAt {
				g.title = g.newTitle
			}
			title, branch := "feat: handler", "feat"
			if g.title != "" {
				title = g.title
			}
			if g.branch != "" {
				branch = g.branch
			}
			_, _ = fmt.Fprintf(w, `{"title":%q,"body":"adds A","draft":false,"state":%q,"merged":%v,"html_url":"https://github.com/o/r/pull/7","user":{"login":"dev"},"head":{"ref":%q,"sha":%q},"base":{"ref":"main","sha":"base1"}}`, title, state, merged, branch, head)
		case r.Method == "GET" && p == "/repos/o/r/pulls/7/reviews":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == "POST" && p == "/repos/o/r/pulls/7/reviews" && body["event"] == "APPROVE":
			if g.endOnApprove {
				g.endAt, g.endMerged = 1, true
			}
			if g.approveStatus != 0 {
				w.WriteHeader(g.approveStatus)
				_, _ = io.WriteString(w, `{"message":"401 Unauthorized"}`)
				return
			}
			g.approvals++
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "GET" && p == "/repos/o/r/git/ref/heads/main":
			_, _ = io.WriteString(w, `{"object":{"sha":"main1"}}`)
		case r.Method == "GET" && p == "/repos/o/r/pulls/7/commits":
			_, _ = io.WriteString(w, `[{"sha":"head1","commit":{"message":"feat: A panics until B lands"},"parents":[{}]}]`)
		case r.Method == "GET" && p == "/user":
			_, _ = io.WriteString(w, `{"login":"review-bot"}`)
		case r.Method == "GET" && p == "/repos/o/r/pulls/7/files" && g.files != "":
			_, _ = io.WriteString(w, g.files)
		case r.Method == "GET" && p == "/repos/o/r/pulls/7/files":
			b, _ := json.Marshal(appPatch)
			_, _ = fmt.Fprintf(w, `[{"filename":"app.go","status":"modified","patch":%s,"changes":4},{"filename":"go.sum","status":"modified","patch":"@@ -1 +1 @@\n-a\n+b","changes":2}]`, b)
		case r.Method == "GET" && strings.HasPrefix(p, "/repos/o/r/contents/"):
			if strings.HasSuffix(p, ".codereview.yaml") {
				if r.URL.Query().Get("ref") != g.configRef() {
					t.Errorf("repo config must be read from %s, got ref=%s", g.configRef(), r.URL.Query().Get("ref"))
				}
				_, _ = io.WriteString(w, "profile: assertive\ninstructions: Never panic in library code.\n"+g.repoConfig)
				return
			}
			if strings.HasSuffix(p, "/AGENTS.md") && !strings.Contains(p, "/contents/app/") {
				if r.URL.Query().Get("ref") != g.configRef() {
					t.Errorf("guidelines must come from %s, got ref=%s", g.configRef(), r.URL.Query().Get("ref"))
				}
				_, _ = io.WriteString(w, "Library code must never panic; return errors.")
				return
			}
			if !strings.HasSuffix(p, "/app.go") {
				w.WriteHeader(404)
				return
			}
			if g.appContent != "" {
				_, _ = io.WriteString(w, g.appContent)
				return
			}
			_, _ = io.WriteString(w, "package app\n\nfunc A() {\n\tpanic(\"todo\")\n}\n// trailing\n")
		case r.Method == "GET" && p == "/repos/o/r/issues/7/comments":
			if g.summary != "" {
				b, _ := json.Marshal(g.summary)
				_, _ = fmt.Fprintf(w, `[{"id":1,"body":"hello","user":{"login":"dev","type":"User"}},{"id":%d,"body":%s,"user":{"login":"review-bot","type":"User"}}]`, g.summaryID, b)
			} else {
				_, _ = io.WriteString(w, `[]`)
			}
		case r.Method == "GET" && p == "/repos/o/r/pulls/7/comments":
			var items []string
			for _, b := range g.inline {
				j, _ := json.Marshal(b)
				items = append(items, `{"id":5,"body":`+string(j)+`,"user":{"login":"review-bot","type":"User"}}`)
			}
			_, _ = io.WriteString(w, "["+strings.Join(items, ",")+"]")
		case r.Method == "GET" && strings.HasPrefix(p, "/repos/o/r/compare/"):
			var items []string
			for _, f := range g.compare {
				items = append(items, fmt.Sprintf(`{"filename":%q}`, f))
			}
			status := "ahead"
			if g.diverged {
				status = "diverged"
			}
			_, _ = io.WriteString(w, `{"status":"`+status+`","files":[`+strings.Join(items, ",")+`]}`)
		case r.Method == "POST" && p == "/repos/o/r/pulls/7/reviews":
			if g.rejectBatch {
				w.WriteHeader(422)
				_, _ = io.WriteString(w, `{"message":"Unprocessable"}`)
				return
			}
			g.reviews = append(g.reviews, body)
			for _, c := range body["comments"].([]any) {
				g.inline = append(g.inline, c.(map[string]any)["body"].(string))
			}
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "POST" && p == "/repos/o/r/pulls/7/comments":
			if body["line"].(float64) == 6 {
				w.WriteHeader(422)
				return
			}
			g.singles = append(g.singles, body)
			g.inline = append(g.inline, body["body"].(string))
			_, _ = fmt.Fprintf(w, `{"html_url":"https://github.com/o/r/pull/7#discussion_r%d"}`, len(g.singles))
		case r.Method == "POST" && p == "/repos/o/r/issues/7/comments":
			g.issueNotes = append(g.issueNotes, body["body"].(string))
			g.summary, g.summaryID = body["body"].(string), 99
			_, _ = io.WriteString(w, `{"id":99}`)
		case r.Method == "PATCH" && p == fmt.Sprintf("/repos/o/r/issues/comments/%d", g.summaryID):
			g.patched = append(g.patched, body["body"].(string))
			g.summary = body["body"].(string)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "POST" && strings.HasPrefix(p, "/repos/o/r/statuses/"):
			body["sha"] = strings.TrimPrefix(p, "/repos/o/r/statuses/")
			g.statuses = append(g.statuses, body)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "PATCH" && p == "/repos/o/r/pulls/7":
			g.prPatches = append(g.prPatches, body)
			if t, ok := body["title"].(string); ok {
				g.title = t
			}
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
}

func newRunner(t *testing.T, llmURL string) *Runner {
	t.Setenv("CODEREVIEW_CONFIG", "")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Models = map[string]llm.ModelConfig{"fake": {Provider: "openai-compatible", Model: "m", BaseURL: llmURL, MaxRetries: -1}}
	cfg.Model = "fake"
	return &Runner{Cfg: cfg, Logger: quiet}
}

func TestGitHubEndToEnd(t *testing.T) {
	reviewJSON := `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[
		{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic in library code","body":"Return an error instead.","suggestion":"\treturn errors.New(\"todo\")","confidence":0.9},
		{"path":"app.go","start_line":6,"end_line":6,"severity":"nitpick","category":"style","title":"stray comment","body":"Remove it.","confidence":0.9}
	]}`
	llmSrv, prompts := fakeLLM(t, reviewJSON)
	gh := &fakeGitHub{head: "head1"}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()

	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}

	out, err := r.Review(context.Background(), client, ref, Options{Auto: true, Post: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.SkipReason != "" {
		t.Fatalf("skipped: %s", out.SkipReason)
	}
	// assertive profile from repo config keeps the nitpick.
	if out.Posted != 2 || len(gh.reviews) != 1 {
		t.Fatalf("posted=%d reviews=%d", out.Posted, len(gh.reviews))
	}
	if !strings.Contains((*prompts)[0], "Never panic in library code") && !strings.Contains((*prompts)[0], "app.go") {
		t.Errorf("prompt missing context")
	}
	if strings.Contains((*prompts)[0], `<file path="go.sum"`) {
		t.Errorf("lockfile sent to model")
	}
	if !strings.Contains((*prompts)[0], "- go.sum (") || !strings.Contains((*prompts)[0], "- feat: A panics until B lands") {
		t.Errorf("the skipped lockfile's name or the commit messages did not reach the model")
	}
	if !strings.Contains((*prompts)[0], "Library code must never panic") {
		t.Errorf("AGENTS.md rules did not reach the model")
	}
	if got := out.Result.Guidelines; len(got) != 1 || got[0] != "AGENTS.md" {
		t.Errorf("guidelines used = %v", got)
	}
	first := gh.reviews[0]["comments"].([]any)[0].(map[string]any)
	if first["side"] != "RIGHT" || first["line"].(float64) != 4 || !strings.Contains(first["body"].(string), "```suggestion\n\treturn errors.New") {
		t.Errorf("inline comment wrong: %v", first)
	}
	if len(gh.issueNotes) != 1 || !strings.HasPrefix(gh.issueNotes[0], vcs.SummaryMarker) || !strings.Contains(gh.issueNotes[0], "reviewed_sha=head1") {
		t.Fatalf("summary not posted correctly: %v", gh.issueNotes)
	}
	// The summary block is appended to the description; the author's text stays.
	if len(gh.prPatches) != 1 {
		t.Fatalf("description not updated: %v", gh.prPatches)
	}
	desc, _ := gh.prPatches[0]["body"].(string)
	if !strings.HasPrefix(desc, "adds A\n\n<!-- codereview:description:start -->") || gh.prPatches[0]["title"] != nil {
		t.Errorf("description patch = %v (title must stay without the placeholder)", gh.prPatches[0])
	}

	// Same commit again: auto review skips.
	out, err = r.Review(context.Background(), client, ref, Options{Auto: true, Post: true})
	if err != nil || !strings.Contains(out.SkipReason, "already reviewed") {
		t.Fatalf("want already-reviewed skip, got %+v %v", out, err)
	}

	// New commit that does not touch app.go: incremental review skips the
	// model, keeps the old summary for app.go and edits the summary in place.
	gh.head = "head2"
	gh.compare = []string{"README.md"}
	n := len(*prompts)
	out, err = r.Review(context.Background(), client, ref, Options{Auto: true, Post: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(*prompts) != n {
		t.Errorf("incremental review with no relevant changes should not call the model for review")
	}
	if len(gh.patched) != 1 || !strings.Contains(gh.patched[0], "reviewed_sha=head2") || out.Result.FileSummaries["app.go"] != "A now panics." {
		t.Errorf("summary not updated in place: patched=%d summaries=%v", len(gh.patched), out.Result.FileSummaries)
	}

	// A force-push that drops a commit to app.go: GitHub's comparison lists
	// only README.md, but app.go is not what was reviewed (issue #157).
	gh.head, gh.diverged = "head2b", true
	n = len(*prompts)
	if _, err = r.Review(context.Background(), client, ref, Options{Auto: true, Post: true}); err != nil {
		t.Fatal(err)
	}
	if len(*prompts) == n || !strings.Contains((*prompts)[n], `<file path="app.go"`) {
		t.Errorf("after a force-push every file must be reviewed again")
	}
	gh.diverged = false

	// Full review: identical findings are recognised as already posted.
	gh.head = "head3"
	out, err = r.Review(context.Background(), client, ref, Options{Full: true, Post: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Result.AlreadyPosted != 2 || out.Posted != 0 || len(gh.reviews) != 1 {
		t.Errorf("duplicates should not be reposted: already=%d posted=%d reviews=%d", out.Result.AlreadyPosted, out.Posted, len(gh.reviews))
	}
}

func TestGitHubRejectedCommentsGoToSummary(t *testing.T) {
	reviewJSON := `{"files":[],"comments":[
		{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"one","body":"x","confidence":0.9},
		{"path":"app.go","start_line":6,"end_line":6,"severity":"major","category":"bug","title":"two","body":"y","confidence":0.9}
	]}`
	llmSrv, _ := fakeLLM(t, reviewJSON)
	gh := &fakeGitHub{head: "h", rejectBatch: true}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}, Options{Post: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Posted != 1 || len(out.Rejected) != 1 || out.Rejected[0].Title != "two" {
		t.Fatalf("posted=%d rejected=%+v", out.Posted, out.Rejected)
	}
	if !strings.Contains(gh.summary, "Additional comments (1)") || !strings.Contains(gh.summary, "two") {
		t.Errorf("rejected comment should be listed in summary:\n%s", gh.summary)
	}
	// The posted finding links to its comment; the rejected one has none.
	for _, f := range out.Result.Findings {
		want := ""
		if f.Title != "two" {
			want = "https://github.com/o/r/pull/7#discussion_r1"
		}
		if f.URL != want {
			t.Errorf("%s: url = %q, want %q", f.Title, f.URL, want)
		}
	}
}

func TestLocalReview(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nfunc A() {}\n"), 0o644)
	run("add", ".")
	run("commit", "-q", "-m", "init")
	_ = os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nfunc A() {\n\tpanic(\"todo\")\n}\n// trailing\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "new.go"), []byte("package app\n\nvar k = \"AKIA"+"ABCDEFGHIJKLMNOP\"\n"), 0o644)

	llmSrv, prompts := fakeLLM(t, `{"files":[{"path":"app.go","summary":"panics"}],"comments":[{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic","body":"no","confidence":0.9}]}`)
	r := newRunner(t, llmSrv.URL)
	client := &vcs.LocalClient{Dir: dir}
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.Local, Host: "local", Repo: dir}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, f := range out.Result.Findings {
		titles = append(titles, f.Path+":"+f.Title)
	}
	got := strings.Join(titles, ",")
	if got != "new.go:Possible hard-coded AWS access key ID,app.go:panic" {
		t.Errorf("findings = %s", got)
	}
	if !strings.Contains((*prompts)[0], `path="new.go" status="added"`) {
		t.Errorf("untracked file not reviewed")
	}
}

func TestVerifyModelResolution(t *testing.T) {
	r := newRunner(t, "http://127.0.0.1:1")
	if c, err := r.VerifyLLM(); err != nil || c != nil {
		t.Fatalf("unset verify_model should use the review model: %v %v", c, err)
	}
	r.Cfg.Review.VerifyModel = "fake" // a profile
	c, err := r.VerifyLLM()
	if err != nil || c == nil || c.Name() != "openai-compatible:m" {
		t.Fatalf("profile: %v %v", c, err)
	}
	r.VerifyModelOverride = "ollama:qwen:7b" // a spec, overriding the config
	if c, err := r.VerifyLLM(); err != nil || c.Name() != "ollama:qwen:7b" {
		t.Fatalf("override: %v %v", c, err)
	}
	r.VerifyModelOverride = "no-such-profile"
	if _, err := r.VerifyLLM(); err == nil || !strings.Contains(err.Error(), "verify_model") {
		t.Errorf("bad ref should fail clearly: %v", err)
	}
}

func TestCommitStatusLifecycle(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[],"comments":[{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic","body":"x","confidence":0.9}]}`)
	gh := &fakeGitHub{head: "head1"}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}

	r := newRunner(t, llmSrv.URL)
	if _, err := r.Review(context.Background(), client, ref, Options{Post: true, CommitStatus: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if len(gh.statuses) != 2 || gh.statuses[0]["state"] != "pending" || gh.statuses[1]["state"] != "success" || gh.statuses[1]["sha"] != "head1" {
		t.Fatalf("statuses = %v", gh.statuses)
	}
	// The fake model answers the walkthrough with review JSON: no scores, none guessed.
	if d, _ := gh.statuses[1]["description"].(string); d != "Reviewed: 1 comment" {
		t.Errorf("success description = %q", d)
	}

	// A failing review (model unreachable) on a fresh PR must not leave the
	// commit "running".
	gh2 := &fakeGitHub{head: "head9"}
	ghSrv2 := httptest.NewServer(gh2.handler(t))
	defer ghSrv2.Close()
	broken := newRunner(t, "http://127.0.0.1:1")
	if _, err := broken.Review(context.Background(), vcs.NewGitHub(ghSrv2.URL, vcs.StaticToken("t")), ref, Options{Post: true, CommitStatus: ptr(true)}); err == nil {
		t.Fatal("expected the review to fail")
	}
	if len(gh2.statuses) != 2 || gh2.statuses[0]["state"] != "pending" || gh2.statuses[1]["state"] != "failure" {
		t.Errorf("failed review statuses = %v", gh2.statuses)
	}
}

func TestBitbucketEndToEnd(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"A panics."}],"comments":[{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic in library code","body":"Return an error.","suggestion":"\treturn errors.New(\"todo\")","confidence":0.9}]}`)
	var mu sync.Mutex
	var comments, puts, statuses []map[string]any
	bb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/repositories/acme/web/pullrequests/7":
			_, _ = io.WriteString(w, `{"title":"Add A","description":"adds A","source":{"branch":{"name":"feat"},"commit":{"hash":"1111111111111111111111111111111111111111"}},"destination":{"branch":{"name":"main"},"commit":{"hash":"2222222222222222222222222222222222222222"}},"author":{"nickname":"dev"},"links":{"html":{"href":"https://bitbucket.org/acme/web/pull-requests/7"}}}`)
		case r.Method == "GET" && p == "/repositories/acme/web/refs/branches/main":
			_, _ = io.WriteString(w, `{"target":{"hash":"3333333333333333333333333333333333333333"}}`)
		case r.Method == "GET" && p == "/repositories/acme/web/pullrequests/7/diffstat":
			_, _ = io.WriteString(w, `{"values":[]}`)
		case r.Method == "GET" && p == "/repositories/acme/web/pullrequests/7/diff":
			_, _ = io.WriteString(w, "diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n"+appPatch)
		case r.Method == "GET" && strings.HasPrefix(p, "/repositories/acme/web/src/"):
			if strings.HasSuffix(p, "/app.go") {
				_, _ = io.WriteString(w, "package app\n\nfunc A() {\n\tpanic(\"todo\")\n}\n// trailing\n")
				return
			}
			w.WriteHeader(404)
		case r.Method == "GET" && p == "/user":
			w.WriteHeader(403) // repository access tokens have no user: fall back to @codereview
		case r.Method == "GET" && p == "/repositories/acme/web/pullrequests/7/commits":
			w.WriteHeader(500) // the review goes on without the messages
		case r.Method == "GET" && p == "/repositories/acme/web/pullrequests/7/comments":
			_, _ = io.WriteString(w, `{"values":[]}`)
		case r.Method == "POST" && p == "/repositories/acme/web/pullrequests/7/comments":
			comments = append(comments, body)
			_, _ = io.WriteString(w, `{"id":1}`)
		case r.Method == "PUT" && p == "/repositories/acme/web/pullrequests/7":
			puts = append(puts, body)
			_, _ = io.WriteString(w, `{}`)
		case r.Method == "POST" && strings.HasSuffix(p, "/statuses/build"):
			statuses = append(statuses, body)
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	}))
	defer bb.Close()

	r := newRunner(t, llmSrv.URL)
	client := vcs.NewBitbucket(bb.URL, vcs.BitbucketAuth{Token: "t"})
	ref := vcs.Ref{Platform: vcs.Bitbucket, Host: "bitbucket.org", Repo: "acme/web", Number: 7}
	out, err := r.Review(context.Background(), client, ref, Options{Post: true, CommitStatus: ptr(true), ScoreLabels: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if out.Posted != 1 || len(comments) != 2 {
		t.Fatalf("posted=%d comments=%d", out.Posted, len(comments))
	}
	inline := comments[0]
	raw := inline["content"].(map[string]any)["raw"].(string)
	if inline["inline"].(map[string]any)["path"] != "app.go" || !strings.Contains(raw, "**Suggested change:**") || strings.Contains(raw, "```suggestion") {
		t.Errorf("inline comment = %v", inline)
	}
	summary := comments[1]["content"].(map[string]any)["raw"].(string)
	if !strings.HasPrefix(summary, "[//]: # (codereview:summary)") || strings.Contains(summary, "<details>") {
		t.Errorf("summary not converted for Bitbucket:\n%s", summary)
	}
	if len(puts) != 1 || puts[0]["title"] != "Add A" || !strings.Contains(puts[0]["description"].(string), "[//]: # (codereview:description:start)") {
		t.Errorf("description update = %v", puts)
	}
	if len(statuses) != 2 || statuses[0]["state"] != "INPROGRESS" || statuses[1]["state"] != "SUCCESSFUL" {
		t.Errorf("build statuses = %v", statuses)
	}
}

func TestClosedPullRequests(t *testing.T) {
	llmSrv, prompts := fakeLLM(t, `{"files":[],"comments":[]}`)
	for _, c := range []struct {
		state  string
		merged bool
		want   string
	}{{"closed", false, "pull request is closed"}, {"closed", true, "pull request is merged"}} {
		gh := &fakeGitHub{head: "head1", state: c.state, merged: c.merged}
		srv := httptest.NewServer(gh.handler(t))
		r := newRunner(t, llmSrv.URL)
		client := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
		ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
		out, err := r.Review(context.Background(), client, ref, Options{Auto: true, Post: true})
		srv.Close()
		if err != nil || out.SkipReason != c.want {
			t.Errorf("%s/merged=%v: skip=%q err=%v", c.state, c.merged, out.SkipReason, err)
		}
		if len(gh.reviews)+len(gh.issueNotes) != 0 || len(gh.prPatches) != 0 {
			t.Errorf("nothing may be posted on a %s PR", c.want)
		}
	}
	if len(*prompts) != 0 {
		t.Errorf("no model calls for closed PRs, got %d", len(*prompts))
	}
}

func TestNoDescriptionBlockWhenNothingReviewed(t *testing.T) {
	gh := &fakeGitHub{head: "head1"}
	srv := httptest.NewServer(gh.handler(t))
	defer srv.Close()
	r := newRunner(t, "http://127.0.0.1:1")
	client := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	r.updatePR(context.Background(), client, ref, &review.Result{Summary: "too many files", Skipped: []review.SkippedFile{{Path: "a.go", Reason: review.SkipOverLimit}}}, "codereview", "@codereview summary", true)
	r.updatePR(context.Background(), client, ref, &review.Result{Summary: "nothing new"}, "codereview", "@codereview summary", true)
	if len(gh.prPatches) != 0 {
		t.Errorf("the description must not change when nothing was reviewed: %v", gh.prPatches)
	}
}

func TestBotNameFromToken(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"x"}],"comments":[]}`)
	gh := &fakeGitHub{head: "head1"}
	srv := httptest.NewServer(gh.handler(t))
	defer srv.Close()
	r := newRunner(t, llmSrv.URL)
	r.Cfg.BotName = ""
	r.Cfg.Review.Commands = true
	client := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	if _, err := r.Review(context.Background(), client, ref, Options{Post: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gh.summary, "`@review-bot review`") || strings.Contains(gh.summary, "@codereview") {
		t.Errorf("command hints should mention the token's user: %s", gh.summary)
	}
	r.Cfg.BotName = "acme-review"
	if got := r.botName(context.Background(), client, "github.com"); got != "acme-review" {
		t.Errorf("an explicit bot_name wins: %s", got)
	}
}

// Without review.commands the footer doesn't advertise commands nobody
// answers (issue #47).
func TestCommandsFooterOffByDefault(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"x"}],"comments":[]}`)
	gh := &fakeGitHub{head: "head1"}
	srv := httptest.NewServer(gh.handler(t))
	defer srv.Close()
	r := newRunner(t, llmSrv.URL)
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	if _, err := r.Review(context.Background(), vcs.NewGitHub(srv.URL, vcs.StaticToken("t")), ref, Options{Post: true}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gh.summary, "Commands:") || !strings.Contains(gh.summary, "Reviewed by code-review-bot") {
		t.Errorf("footer without review.commands: %s", gh.summary)
	}
}

const staleReviewJSON = `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[
	{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic in library code","body":"Return an error instead.","confidence":0.9}
]}`

// A push lands while the model runs: nothing is written to the PR, the
// running status of the reviewed commit becomes canceled, and the outcome
// says the review is stale.
func TestReviewNotPostedWhenHeadMoved(t *testing.T) {
	llmSrv, _ := fakeLLM(t, staleReviewJSON)
	gh := &fakeGitHub{head: "head1", pushAt: 2, pushedHead: "head2"}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	on := true
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
		Options{Post: true, CommitStatus: &on, Approval: &Approval{Block: review.Major, Withdraw: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Stale || out.CurrentHead != "head2" || out.Posted != 0 {
		t.Fatalf("stale=%v head=%q posted=%d", out.Stale, out.CurrentHead, out.Posted)
	}
	if len(out.Result.Findings) != 1 || out.Result.HeadSHA != "head1" {
		t.Errorf("the result should still report the review of head1: %+v", out.Result)
	}
	if out.Approval != ApprovalStale || !strings.Contains(out.ApprovalReason, "head2") {
		t.Errorf("approval = %q %q", out.Approval, out.ApprovalReason)
	}
	if len(gh.reviews)+len(gh.singles)+len(gh.issueNotes)+len(gh.patched)+len(gh.prPatches) != 0 {
		t.Errorf("wrote to a PR whose head moved: reviews=%d singles=%d notes=%d patched=%d pr=%d",
			len(gh.reviews), len(gh.singles), len(gh.issueNotes), len(gh.patched), len(gh.prPatches))
	}
	if len(gh.statuses) != 2 || gh.statuses[0]["state"] != "pending" || gh.statuses[1]["state"] != "error" ||
		gh.statuses[1]["sha"] != "head1" || !strings.Contains(gh.statuses[1]["description"].(string), "newer commit") {
		t.Errorf("statuses = %v", gh.statuses)
	}
}

// The head is unchanged before posting but moves before the approval: the
// review stays posted and the approval is left for the new head's review.
func TestApprovalSkippedWhenHeadMovedAfterPosting(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[]}`)
	// Reads: the review, the check before posting, the description
	// update, then the check before approving.
	gh := &fakeGitHub{head: "head1", pushAt: 4, pushedHead: "head2"}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
		Options{Post: true, Approval: &Approval{Block: review.Major, Withdraw: true}})
	if err != nil {
		t.Fatal(err)
	}
	if len(gh.issueNotes) != 1 {
		t.Fatalf("summary should be posted: %v", gh.issueNotes)
	}
	if !out.Stale || out.CurrentHead != "head2" || out.Approval != ApprovalStale {
		t.Errorf("stale=%v head=%q approval=%q", out.Stale, out.CurrentHead, out.Approval)
	}
	if len(gh.reviews) != 0 {
		t.Errorf("approved an outdated head: %v", gh.reviews)
	}
}

// Without a push the head check changes nothing.
func TestReviewPostsWhenHeadUnchanged(t *testing.T) {
	llmSrv, _ := fakeLLM(t, staleReviewJSON)
	gh := &fakeGitHub{head: "head1"}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}, Options{Post: true})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stale || out.Posted != 1 || len(gh.issueNotes) != 1 {
		t.Errorf("stale=%v posted=%d notes=%d", out.Stale, out.Posted, len(gh.issueNotes))
	}
}

// Issue #84: the PR is merged or closed while the model runs. The findings
// are still posted, with a note in the summary, and the bot doesn't try
// to approve: the outcome is not_needed, not failed.
func TestApprovalNotNeededWhenMergedDuringReview(t *testing.T) {
	for _, c := range []struct {
		name   string
		merged bool
		state  string
	}{
		{"merged", true, vcs.StateMerged},
		{"closed without merging", false, vcs.StateClosed},
	} {
		t.Run(c.name, func(t *testing.T) {
			llmSrv, _ := fakeLLM(t, staleReviewJSON)
			gh := &fakeGitHub{head: "head1", endAt: 2, endMerged: c.merged}
			ghSrv := httptest.NewServer(gh.handler(t))
			defer ghSrv.Close()
			r := newRunner(t, llmSrv.URL)
			client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
			out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
				Options{Post: true, Approval: &Approval{}})
			if err != nil {
				t.Fatal(err)
			}
			if out.Stale || out.Posted != 1 || len(gh.issueNotes) != 1 {
				t.Fatalf("findings should still be posted: stale=%v posted=%d notes=%d", out.Stale, out.Posted, len(gh.issueNotes))
			}
			if out.EndedDuringReview != c.state || out.Approval != ApprovalNotNeeded || out.ApprovalReason != c.state+" before the review finished" {
				t.Errorf("ended=%q approval=%q %q", out.EndedDuringReview, out.Approval, out.ApprovalReason)
			}
			if gh.approvals != 0 {
				t.Errorf("approved a %s PR", c.state)
			}
			if !strings.Contains(gh.summary, "This pull request was "+c.state+" before this review finished.") {
				t.Errorf("summary should say why there's no approval: %s", gh.summary)
			}
		})
	}
}

// approvableConfig lets a clean review approve (go.sum isn't unreviewed).
const approvableConfig = "path_filters: [\"!go.sum\"]\n"

// Merged after the last check, as the approval call arrives: GitLab answers
// 401 there. One more read turns failed into not_needed.
func TestApprovalNotNeededWhenMergedDuringApproveCall(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[]}`)
	gh := &fakeGitHub{head: "head1", repoConfig: approvableConfig, approveStatus: 401, endOnApprove: true}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
		Options{Post: true, Approval: &Approval{}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Approval != ApprovalNotNeeded || out.EndedDuringReview != vcs.StateMerged {
		t.Errorf("approval=%q %q ended=%q", out.Approval, out.ApprovalReason, out.EndedDuringReview)
	}
}

// A real 401 on an open PR is still a failure.
func TestApprovalFailedOnOpenPR(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[]}`)
	gh := &fakeGitHub{head: "head1", repoConfig: approvableConfig, approveStatus: 401}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
		Options{Post: true, Approval: &Approval{}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Approval != ApprovalFailed || !strings.Contains(out.ApprovalReason, "401") || out.EndedDuringReview != "" {
		t.Errorf("approval=%q %q ended=%q", out.Approval, out.ApprovalReason, out.EndedDuringReview)
	}
	if strings.Contains(gh.summary, "before this review finished") {
		t.Errorf("no merge note for an open PR: %s", gh.summary)
	}
}

// Reviewing a PR that was already merged (by hand, not --auto): no approval
// call, and it isn't counted as merged during the review.
func TestApprovalNotNeededForMergedPR(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[]}`)
	gh := &fakeGitHub{head: "head1", state: "closed", merged: true}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	out, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7},
		Options{Post: true, Approval: &Approval{}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Approval != ApprovalNotNeeded || out.ApprovalReason != "the pull request is merged" || out.EndedDuringReview != "" || gh.approvals != 0 {
		t.Errorf("approval=%q %q ended=%q approvals=%d", out.Approval, out.ApprovalReason, out.EndedDuringReview, gh.approvals)
	}
}
