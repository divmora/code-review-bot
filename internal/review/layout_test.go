package review

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
)

// cachingFake answers like a model that caches prompts: every answer
// reports cache use unless noCache is set. It finds one problem per file and
// disputes the findings in b.go.
type cachingFake struct {
	mu       sync.Mutex
	noCache  bool
	caches   bool
	requests []llm.Request
}

func (f *cachingFake) Name() string        { return "fake:caching" }
func (f *cachingFake) CachesPrompts() bool { return f.caches }
func (f *cachingFake) Complete(_ context.Context, req llm.Request) (*llm.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	u := llm.Usage{InputTokens: 1000, OutputTokens: 10, CachedInputTokens: 600, CacheWriteInputTokens: 400}
	if f.noCache {
		u.CachedInputTokens, u.CacheWriteInputTokens = 0, 0
	}
	text := req.Prefix
	for _, m := range req.Messages {
		text += m.Content
	}
	var out string
	switch req.Schema {
	case reviewSchema:
		var cs []string
		for _, p := range []string{"a.go", "b.go"} {
			if strings.Contains(text, `<file path="`+p+`"`) {
				cs = append(cs, `{"path":"`+p+`","start_line":2,"end_line":2,"severity":"minor","category":"bug","title":"problem in `+p+`","body":"x","confidence":0.9}`)
			}
		}
		out = `{"files":[],"comments":[` + strings.Join(cs, ",") + `]}`
	case verifySchema:
		verdict := "confirmed"
		if strings.Contains(text, "1. [minor/bug] b.go") {
			verdict = "false_positive"
		}
		second := ""
		if strings.Contains(text, "2. [minor/bug] b.go") {
			second = `,{"id":2,"verdict":"false_positive","reason":"r","confidence":0.9}`
		}
		out = `{"verdicts":[{"id":1,"verdict":"` + verdict + `","reason":"r","confidence":0.9}` + second + `],"missed":[]}`
	case summarySchema:
		out = `{"summary":"s","cohorts":[],"effort":2,"scores":{"quality":95,"security":97,"maintainability":90}}`
	default:
		return &llm.Response{Text: "answer", Usage: u}, nil
	}
	return &llm.Response{JSON: json.RawMessage(out), Usage: u}, nil
}

func (f *cachingFake) bySchema(s *llm.Schema) []llm.Request {
	var out []llm.Request
	for _, r := range f.requests {
		if r.Schema == s {
			out = append(out, r)
		}
	}
	return out
}

// twoFiles changes two Go files; with batchTokens 60 each is a batch (41 tokens each).
func twoFiles(t *testing.T) []diff.File {
	t.Helper()
	var files []diff.File
	for _, p := range []string{"a.go", "b.go"} {
		h, err := diff.ParsePatch("@@ -1,3 +1,3 @@\n package x\n-var v = 1\n+var v = 2\n func f() {}")
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, diff.File{Path: p, OldPath: p, Status: diff.Modified, Hunks: h})
	}
	return files
}

func TestSharedLayout(t *testing.T) {
	fake := &cachingFake{caches: true}
	lim := limits()
	lim.BatchTokens = 60
	e := &Engine{LLM: fake, Limits: lim, Logger: quiet}
	res, err := e.Run(context.Background(), Input{Files: twoFiles(t), Repo: defaults()})
	if err != nil {
		t.Fatal(err)
	}
	if res.PromptLayout != "shared" {
		t.Fatalf("layout = %q", res.PromptLayout)
	}
	reviews := fake.bySchema(reviewSchema)
	if len(reviews) != 2 || reviews[0].Prefix == reviews[1].Prefix {
		t.Fatalf("want two review batches with their own prefixes, got %d", len(reviews))
	}
	// The first batch runs alone, before the others.
	if fake.requests[0].Schema != reviewSchema || !strings.Contains(fake.requests[0].Prefix, `"a.go"`) {
		t.Errorf("first call is not batch 1: %q", fake.requests[0].Prefix)
	}
	for _, r := range fake.requests {
		if r.Schema == summarySchema {
			continue
		}
		if r.System != fake.requests[0].System || !r.SchemaInPrompt || r.Prefix == "" {
			t.Errorf("request for %s does not share the system prompt and prefix: system same=%v schemaInPrompt=%v prefix=%d chars",
				r.Schema.Name, r.System == fake.requests[0].System, r.SchemaInPrompt, len(r.Prefix))
		}
		if !strings.HasPrefix(strings.TrimSpace(r.Messages[0].Content), "<task>") {
			t.Errorf("%s: message does not start with the task: %.60q", r.Schema.Name, r.Messages[0].Content)
		}
	}
	// One verification per batch, on that batch's prefix.
	verifies := fake.bySchema(verifySchema)
	if len(verifies) != 2 {
		t.Fatalf("verification calls = %d, want 2", len(verifies))
	}
	prefixes := map[string]bool{reviews[0].Prefix: true, reviews[1].Prefix: true}
	for _, v := range verifies {
		if !prefixes[v.Prefix] {
			t.Errorf("verification prefix is not a review batch's prefix")
		}
	}
	if w := fake.bySchema(summarySchema); len(w) != 1 || w[0].Prefix != "" || w[0].System == reviews[0].System {
		t.Errorf("the walkthrough keeps its own per-step prompt")
	}
	// Verdicts map back to the right findings: b.go's was disputed.
	var titles []string
	for _, f := range res.Findings {
		titles = append(titles, f.Title)
	}
	if strings.Join(titles, ",") != "problem in a.go" {
		t.Errorf("findings = %v", titles)
	}
	if res.Verification == nil || !res.Verification.Ran || res.Verification.Confirmed != 1 || res.Verification.FalsePositives != 1 {
		t.Errorf("verification = %+v", res.Verification)
	}
	for _, c := range res.LLMCalls {
		if c.Step == "verification batch 1" || c.Step == "verification batch 2" {
			continue
		}
		if strings.HasPrefix(c.Step, "verification") {
			t.Errorf("unexpected step name %q", c.Step)
		}
	}
}

func TestPerStepLayout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		layout  string
		caches  bool
		noCache bool
		other   bool
		// wantReview: review batches use the shared layout; wantLater:
		// verification does too. The walkthrough never does.
		wantReview, wantLater bool
	}{
		{"auto, model without cache", "", false, false, false, false, false},
		{"per_step on a caching model", "per_step", true, false, false, false, false},
		{"auto, first call shows no caching", "auto", true, true, false, true, false},
		{"shared forced on any model", "shared", false, true, false, true, true},
		{"separate verifier", "shared", true, false, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &cachingFake{caches: tc.caches, noCache: tc.noCache}
			lim := limits()
			lim.PromptLayout = tc.layout
			e := &Engine{LLM: fake, Limits: lim, Logger: quiet}
			verifier := &cachingFake{}
			if tc.other {
				e.VerifyLLM = verifier
			}
			res, err := e.Run(context.Background(), Input{Files: twoFiles(t), Repo: defaults()})
			if err != nil {
				t.Fatal(err)
			}
			if got := res.PromptLayout == "shared"; got != tc.wantReview {
				t.Errorf("layout = %q", res.PromptLayout)
			}
			for _, r := range fake.requests {
				want := tc.wantLater
				switch r.Schema {
				case reviewSchema:
					want = tc.wantReview
				case summarySchema:
					want = false
				}
				if got := r.Prefix != ""; got != want {
					t.Errorf("%s: shared = %v, want %v", r.Schema.Name, got, want)
				}
			}
			if tc.other {
				if len(verifier.requests) != 1 || verifier.requests[0].Prefix != "" {
					t.Errorf("a separate verifier gets one per-step call, got %+v", verifier.requests)
				}
			}
		})
	}
}

func TestBatchFor(t *testing.T) {
	h1, _ := diff.ParsePatch("@@ -1,2 +1,2 @@\n a\n-b\n+c")
	h2, _ := diff.ParsePatch("@@ -50,2 +50,2 @@\n a\n-b\n+c")
	f := &diff.File{Path: "big.go", Hunks: append(h1, h2...)}
	sh := &sharedLayout{batches: [][]unit{
		{{file: &diff.File{Path: "other.go"}}},
		{{file: f, hunks: h1}},
		{{file: f, hunks: h2}},
	}}
	for _, tc := range []struct {
		path string
		line int
		want int
	}{
		{"big.go", 51, 2},
		{"big.go", 2, 1},
		{"big.go", 30, 1}, // no hunk: the first batch with the file
		{"gone.go", 1, 0},
	} {
		if got := sh.batchFor(Finding{Path: tc.path, EndLine: tc.line}); got != tc.want {
			t.Errorf("%s:%d in batch %d, want %d", tc.path, tc.line, got, tc.want)
		}
	}
}

// schemaFake caches prompts, but takes its JSON schema apart from them.
type schemaFake struct{ cachingFake }

func (f *schemaFake) SchemaOutsidePrompt() bool { return true }

// Claude on Bedrock gets the schema apart from the prompt, which needs the
// per-step layout; "shared" still puts it in the prompt.
func TestSchemaOutsidePromptLayout(t *testing.T) {
	for layout, want := range map[string]string{"auto": "per_step", "shared": "shared"} {
		fake := &schemaFake{cachingFake{caches: true}}
		lim := limits()
		lim.PromptLayout = layout
		res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), Input{Files: twoFiles(t), Repo: defaults()})
		if err != nil {
			t.Fatal(err)
		}
		if res.PromptLayout != want {
			t.Errorf("%s: layout = %q, want %q", layout, res.PromptLayout, want)
		}
		for _, r := range fake.bySchema(reviewSchema) {
			if r.SchemaInPrompt != (want == "shared") {
				t.Errorf("%s: schema in prompt = %v", layout, r.SchemaInPrompt)
			}
		}
	}
}
