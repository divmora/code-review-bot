package app

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// prevClient serves only what previousFindings uses.
type prevClient struct {
	vcs.Client
	changed  []string
	files    map[string]string // path → content at head; missing: gone
	fetched  []string
	noCompar bool              // a force-push dropped the old commit
	old      map[string]string // path → content at the last review, where it differs
}

func (c *prevClient) ChangedPaths(context.Context, *vcs.PR, string, string) ([]string, error) {
	if c.noCompar {
		return nil, vcs.ErrNotFound
	}
	return c.changed, nil
}

func (c *prevClient) FileContent(_ context.Context, _ *vcs.PR, path, ref string) ([]byte, error) {
	c.fetched = append(c.fetched, path)
	if b, ok := c.old[path]; ok && ref == "old" {
		return []byte(b), nil
	}
	b, ok := c.files[path]
	if !ok {
		return nil, vcs.ErrNotFound
	}
	return []byte(b), nil
}

func TestPreviousFindingsChanged(t *testing.T) {
	keep := review.PrevFinding{Path: "auth.go", End: 2, Severity: review.Major, Category: "security", Title: "t1"}
	fixed := review.PrevFinding{Path: "retry.go", End: 2, Severity: review.Major, Category: "bug", Title: "t2"}
	untouched := review.PrevFinding{Path: "jobs.go", End: 2, Severity: review.Major, Category: "bug", Title: "t3"}
	gone := review.PrevFinding{Path: "old.go", End: 2, Severity: review.Minor, Category: "bug", Title: "t4"}
	keep.CodeHash, keep.CodeLines = review.HashCode("if token == want {"), 1
	fixed.CodeHash, fixed.CodeLines = review.HashCode("for {", "retry()"), 2
	untouched.CodeHash, untouched.CodeLines = review.HashCode("m[k] = v"), 1
	st, _ := json.Marshal(review.State{Findings: []review.PrevFinding{keep, fixed, untouched, gone}})
	state := &vcs.BotState{ReviewedSHA: "old", State: st}
	c := &prevClient{changed: []string{"auth.go", "retry.go", "old.go"}, files: map[string]string{
		"auth.go":  "package a\n\n// a comment added above\n    if token == want {\n",
		"retry.go": "for i := 0; i < 3; i++ {\n\tretry()\n}\n",
	}}
	r := &Runner{Logger: quiet}
	out := r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, state)
	got := map[string]bool{}
	for _, p := range out {
		got[p.Path] = p.Changed
	}
	if len(out) != 4 || got["auth.go"] || !got["retry.go"] || got["jobs.go"] || !got["old.go"] {
		t.Errorf("changed = %v", got)
	}
	for _, p := range c.fetched {
		if p == "jobs.go" {
			t.Error("a file that didn't change isn't fetched")
		}
	}
	// Without the compare (force-push), every file with a finding is
	// checked; a file that didn't change keeps its code.
	c.noCompar, c.fetched = true, nil
	c.files["jobs.go"] = "m[k] = v\n"
	out = r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, state)
	if out[2].Changed || len(c.fetched) != 6 { // and the old version of the two whose code is still there
		t.Errorf("force-push: %+v %v", out, c.fetched)
	}
	c.noCompar = false

	// Same head as the last review: nothing changed, nothing fetched.
	c.fetched = nil
	state.ReviewedSHA = "new"
	if out := r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, state); len(out) != 4 || out[1].Changed || len(c.fetched) != 0 {
		t.Errorf("same head: %+v %v", out, c.fetched)
	}
	// Older summaries without findings: unknown.
	st, _ = json.Marshal(review.State{FileSummaries: map[string]string{}})
	if out := r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, &vcs.BotState{ReviewedSHA: "old", State: st}); out != nil {
		t.Errorf("no findings kept: %+v", out)
	}
}

// A duplicate fixed by deleting one copy counts as fixed, though the other
// copy still holds the same code.
func TestPreviousFindingsDuplicateRemoved(t *testing.T) {
	dup := review.PrevFinding{Path: "pdf.go", Start: 3, End: 3, Severity: review.Minor, Category: "maintainability", Title: "saved twice",
		CodeHash: review.HashCode("save(p)"), CodeLines: 1}
	st, _ := json.Marshal(review.State{Findings: []review.PrevFinding{dup}})
	c := &prevClient{changed: []string{"pdf.go"},
		old:   map[string]string{"pdf.go": "func f() {\n\tsave(p)\n\tsave(p)\n}\n"},
		files: map[string]string{"pdf.go": "func f() {\n\tsave(p)\n}\n"}}
	r := &Runner{Logger: quiet}
	out := r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, &vcs.BotState{ReviewedSHA: "old", State: st})
	if len(out) != 1 || !out[0].Changed {
		t.Errorf("one copy deleted: %+v", out)
	}
	c.files["pdf.go"] = "// f saves.\n" + c.old["pdf.go"]
	out = r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, &vcs.BotState{ReviewedSHA: "old", State: st})
	if len(out) != 1 || out[0].Changed {
		t.Errorf("both copies left: %+v", out)
	}
}

// CODEREVIEW_STATE_KEY reaches the client: what the bot posts is signed.
func TestStateKeySignsPostedComments(t *testing.T) {
	llmSrv, _ := fakeLLM(t, `{"files":[],"comments":[{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic","body":"x","confidence":0.9}]}`)
	gh := &fakeGitHub{head: "head1"}
	ghSrv := httptest.NewServer(gh.handler(t))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	r.Cfg.StateKey = "secret"
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	if _, err := r.Review(context.Background(), client, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}, Options{Post: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gh.summary, "<!-- codereview:sig=") || len(gh.inline) == 0 || !strings.Contains(gh.inline[0], "<!-- codereview:sig=") {
		t.Errorf("signed summary and comments:\n%s\n%v", gh.summary, gh.inline)
	}
}

// Code near a finding changed, its own line didn't (issue #169): the change
// is handed to the engine, and again when the last review couldn't check it.
func TestPreviousFindingsNearChange(t *testing.T) {
	const old, fixed = "func f(id string) {\n\tq := `SELECT *\n\tWHERE id = ` + id\n\trun(q)\n}\n", "func f(id string) {\n\tq := `SELECT *\n\tWHERE id = ?`\n\trun(q, id)\n}\n"
	p := review.PrevFinding{Path: "db.go", Start: 2, End: 2, Severity: review.Critical, Category: "security", Title: "SQL injection",
		CodeHash: review.HashCode("q := `SELECT *"), CodeLines: 1}
	r := &Runner{Logger: quiet}
	run := func(c *prevClient, p review.PrevFinding, last string) review.PrevFinding {
		t.Helper()
		st, _ := json.Marshal(review.State{Findings: []review.PrevFinding{p}})
		out := r.previousFindings(context.Background(), c, &vcs.PR{HeadSHA: "new"}, &vcs.BotState{ReviewedSHA: last, State: st})
		if len(out) != 1 || out[0].Changed {
			t.Fatalf("findings: %+v", out)
		}
		return out[0]
	}
	files := map[string]string{"db.go": fixed}
	c := &prevClient{changed: []string{"db.go"}, old: map[string]string{"db.go": old}, files: files}
	if got := run(c, p, "old"); !strings.Contains(got.Near, "WHERE id = ?") || got.CheckFrom != "old" {
		t.Errorf("changed near it: %+v", got)
	}
	if got := run(&prevClient{changed: []string{"db.go"}, files: files}, p, "old"); got.Near != "" || got.CheckFrom != "" {
		t.Errorf("not changed near it: %+v", got)
	}
	// Not checked last time: a later push elsewhere, and the same commit.
	p.CheckFrom = "old"
	c.changed = []string{"other.go"}
	for _, last := range []string{"mid", "new"} {
		if got := run(c, p, last); got.Near == "" || got.CheckFrom != "old" {
			t.Errorf("left from an earlier review, last %s: %+v", last, got)
		}
	}
}
