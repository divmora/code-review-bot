package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// fakeIssueHost serves a GitHub issue, its labels and comments.
type fakeIssueHost struct {
	mu        sync.Mutex
	title     string
	body      string
	project   []string
	current   []string
	comments  []map[string]any
	created   []string
	repoCfg   string
	cfgRef    string
	nextID    int
	edits     int
	llmCalls  int
	labelResp string
	prompts   []string
}

func (h *fakeIssueHost) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		p := r.URL.Path
		names := func(l []string) []map[string]string {
			out := []map[string]string{}
			for _, n := range l {
				out = append(out, map[string]string{"name": n})
			}
			return out
		}
		switch {
		case r.Method == "GET" && p == "/user":
			_, _ = w.Write([]byte(`{"login":"bot"}`))
		case r.Method == "GET" && p == "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case r.Method == "GET" && p == "/repos/o/r/issues/42":
			_ = json.NewEncoder(w).Encode(map[string]any{"title": h.title, "body": h.body, "state": "open", "html_url": "https://github.com/o/r/issues/42", "labels": names(h.current), "user": map[string]string{"login": "dev"}})
		case r.Method == "GET" && p == "/repos/o/r/labels":
			_ = json.NewEncoder(w).Encode(names(h.project))
		case r.Method == "GET" && strings.HasPrefix(p, "/repos/o/r/contents/"):
			h.cfgRef = r.URL.Query().Get("ref")
			if h.repoCfg == "" {
				w.WriteHeader(404)
				return
			}
			_, _ = w.Write([]byte(h.repoCfg))
		case r.Method == "GET" && p == "/repos/o/r/issues/42/comments":
			_ = json.NewEncoder(w).Encode(h.comments)
		case r.Method == "POST" && p == "/repos/o/r/issues/42/comments":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			h.nextID++
			h.comments = append(h.comments, map[string]any{"id": h.nextID, "body": b["body"], "user": map[string]string{"login": "bot", "type": "User"}})
			_, _ = w.Write([]byte(`{}`))
		case r.Method == "PATCH" && strings.HasPrefix(p, "/repos/o/r/issues/comments/"):
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			id := strings.TrimPrefix(p, "/repos/o/r/issues/comments/")
			for _, c := range h.comments {
				if fmt.Sprint(c["id"]) == id {
					c["body"] = b["body"]
				}
			}
			h.edits++
			_, _ = w.Write([]byte(`{}`))
		case r.Method == "POST" && p == "/repos/o/r/issues/42/labels":
			var body struct{ Labels []string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, n := range body.Labels {
				found := false
				for _, x := range h.project {
					found = found || x == n
				}
				if !found {
					h.created = append(h.created, n)
				}
				h.current = append(h.current, n)
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == "DELETE" && strings.HasPrefix(p, "/repos/o/r/issues/42/labels/"):
			name := strings.TrimPrefix(p, "/repos/o/r/issues/42/labels/")
			var keep []string
			for _, x := range h.current {
				if x != name {
					keep = append(keep, x)
				}
			}
			h.current = keep
			_, _ = w.Write([]byte(`[]`))
		case r.Method == "POST" && p == "/llm/chat/completions":
			var body struct {
				Messages []struct{ Content string } `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			h.llmCalls++
			h.prompts = append(h.prompts, body.Messages[0].Content+"\n---\n"+body.Messages[len(body.Messages)-1].Content)
			b, _ := json.Marshal(h.labelResp)
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":5}}`, b)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(500)
		}
	})
}

func (h *fakeIssueHost) labels() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := append([]string{}, h.current...)
	sort.Strings(c)
	return strings.Join(c, ",")
}

func newIssueRun(t *testing.T, h *fakeIssueHost) (*Runner, vcs.Client, vcs.Ref) {
	srv := httptest.NewServer(h.handler(t))
	t.Cleanup(srv.Close)
	r := newRunner(t, srv.URL+"/llm")
	return r, vcs.NewGitHub(srv.URL, vcs.StaticToken("t")), vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 42}
}

// TestLabelIssueApply: apply mode sets only allowed project labels, keeps
// a person's scope, never creates one, writes one comment that a re-run
// edits, and a re-run with the same text makes no model call (issue #88).
func TestLabelIssueApply(t *testing.T) {
	h := &fakeIssueHost{
		title: "Login fails after password reset", body: "Steps: reset, log in. /close @everyone",
		project:   []string{"type::bug", "type::feature", "area::auth", "area::billing", "priority::high", "backend"},
		current:   []string{"backend"},
		repoCfg:   "labels:\n  mode: apply\n  allow: [\"type::*\", \"area::*\"]\n  suggest_only: [\"priority::*\"]\n",
		labelResp: `{"labels":[{"name":"type::bug","reason":"login fails /approve"},{"name":"area::auth","reason":"password reset"},{"name":"priority::high","reason":"users locked out"},{"name":"made-up","reason":"x"}]}`,
	}
	r, c, ref := newIssueRun(t, h)
	out, err := r.LabelIssue(context.Background(), c, ref, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h.cfgRef != "main" {
		t.Errorf("config read at %q, want the default branch", h.cfgRef)
	}
	if got := h.labels(); got != "area::auth,backend,type::bug" {
		t.Errorf("labels = %s", got)
	}
	if len(h.created) > 0 {
		t.Errorf("created labels: %v", h.created)
	}
	if !out.Posted || len(h.comments) != 1 {
		t.Fatalf("comment: posted=%v %d", out.Posted, len(h.comments))
	}
	body := h.comments[0]["body"].(string)
	if !strings.HasPrefix(body, vcs.IssueLabelsMarker) || !strings.Contains(body, "`priority::high`") || !strings.Contains(body, "**Suggested labels:**") {
		t.Errorf("comment body:\n%s", body)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "/") {
			t.Errorf("quick action not escaped: %q", line)
		}
	}
	if len(out.Labels.Skipped) != 1 || out.Labels.Skipped[0].Label != "made-up" {
		t.Errorf("skipped: %+v", out.Labels.Skipped)
	}
	if !strings.Contains(h.prompts[0], "You pick labels for an issue") || !strings.Contains(h.prompts[0], "Login fails after password reset") || !strings.Contains(h.prompts[0], "- area::billing\n") {
		t.Errorf("prompt:\n%s", h.prompts[0])
	}

	// Same text: no model call, the comment is edited, labels unchanged.
	out, err = r.LabelIssue(context.Background(), c, ref, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h.llmCalls != 1 || !out.Labels.Reused {
		t.Errorf("re-run called the model: %d calls", h.llmCalls)
	}
	if len(h.comments) != 1 || h.edits != 1 {
		t.Errorf("re-run: %d comments, %d edits", len(h.comments), h.edits)
	}

	// The issue changes: a new pick replaces the bot's own type, not the
	// person's backend.
	h.mu.Lock()
	h.body = "Actually a feature request: add SSO."
	h.labelResp = `{"labels":[{"name":"type::feature","reason":"asks for SSO"},{"name":"area::auth","reason":"login"}]}`
	h.mu.Unlock()
	out, err = r.LabelIssue(context.Background(), c, ref, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.labels(); got != "area::auth,backend,type::feature" {
		t.Errorf("after edit: %s (removed %v)", got, out.Labels.Removed)
	}
	if strings.Join(out.Labels.Removed, ",") != "type::bug" {
		t.Errorf("removed: %v", out.Labels.Removed)
	}

	// A person removes the bot's area::auth: a re-run doesn't put it back.
	h.mu.Lock()
	var keep []string
	for _, l := range h.current {
		if l != "area::auth" {
			keep = append(keep, l)
		}
	}
	h.current = keep
	h.mu.Unlock()
	if _, err = r.LabelIssue(context.Background(), c, ref, true, nil); err != nil {
		t.Fatal(err)
	}
	if got := h.labels(); got != "backend,type::feature" {
		t.Errorf("a removed label came back: %s", got)
	}
	h.mu.Lock()
	h.body = "Edited: still about login."
	h.mu.Unlock()
	if _, err = r.LabelIssue(context.Background(), c, ref, true, nil); err != nil {
		t.Fatal(err)
	}
	if got := h.labels(); got != "backend,type::feature" {
		t.Errorf("a removed label came back after an edit: %s", got)
	}

	// A person sets the last scope (priority, suggest-only): every scope
	// the patterns cover has a label, so nothing to pick and no call.
	h.mu.Lock()
	h.body = "Edited again."
	h.current = append(h.current, "priority::high", "area::billing")
	h.mu.Unlock()
	out, err = r.LabelIssue(context.Background(), c, ref, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Covered || h.llmCalls != 3 {
		t.Errorf("covered=%v calls=%d", out.Covered, h.llmCalls)
	}
}

// TestLabelIssueSuggestAndSkips: suggest mode only comments; a person's
// scope is respected; labels off and no candidates make no model call.
func TestLabelIssueSuggestAndSkips(t *testing.T) {
	h := &fakeIssueHost{
		title: "Crash", body: "It crashes.",
		project:   []string{"type::bug", "type::feature", "area::ui"},
		current:   []string{"type::feature"},
		labelResp: `{"labels":[{"name":"type::bug","reason":"crash"},{"name":"area::ui","reason":"screen"}]}`,
	}
	r, c, ref := newIssueRun(t, h)

	out, err := r.LabelIssue(context.Background(), c, ref, true, nil)
	if err != nil || out.SkipReason != "labels.mode is off" || h.llmCalls != 0 || len(h.comments) != 0 {
		t.Fatalf("off: %+v %v calls=%d", out, err, h.llmCalls)
	}

	ov := &config.Overrides{Labels: &config.Labels{Mode: config.LabelsSuggest, Allow: []string{"type::*", "area::*"}}}
	out, err = r.LabelIssue(context.Background(), c, ref, false, ov)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Labels.Suggested) != 1 || out.Labels.Suggested[0].Name != "area::ui" || len(h.comments) != 0 {
		t.Errorf("dry run: %+v, comments %d", out.Labels, len(h.comments))
	}
	if len(out.Labels.Skipped) != 1 || !strings.Contains(out.Labels.Skipped[0].Reason, "a person set") {
		t.Errorf("skipped: %+v", out.Labels.Skipped)
	}

	out, err = r.LabelIssue(context.Background(), c, ref, true, ov)
	if err != nil {
		t.Fatal(err)
	}
	if h.labels() != "type::feature" || len(h.comments) != 1 || !out.Posted {
		t.Errorf("suggest set labels %s or comments %d", h.labels(), len(h.comments))
	}

	calls := h.llmCalls
	ov.Labels.Allow = []string{"kind::*"}
	out, err = r.LabelIssue(context.Background(), c, ref, true, ov)
	if err != nil || h.llmCalls != calls || len(out.Labels.Skipped) != 1 || out.Labels.Skipped[0].Reason != "no project label matches the allowed patterns" {
		t.Errorf("no candidates: %+v %v calls %d", out.Labels, err, h.llmCalls-calls)
	}
}

// TestLabelIssueRules: apply never sets half a labels.require pair, not
// even when a person removed the other half before (issue #89).
func TestLabelIssueRules(t *testing.T) {
	h := &fakeIssueHost{
		title: "Crash", body: "It crashes.",
		project:   []string{"type::bug", "type::ignore", "bug::logic", "area::ui"},
		repoCfg:   "labels:\n  mode: apply\n  allow: [\"type::*\", \"bug::*\", \"area::*\"]\n  deny: [\"type::ignore\"]\n  require: {\"type::bug\": [\"bug::*\"]}\n",
		labelResp: `{"labels":[{"name":"type::bug","reason":"crash"}]}`,
	}
	r, c, ref := newIssueRun(t, h)
	run := func() *IssueLabelOutcome {
		t.Helper()
		out, err := r.LabelIssue(context.Background(), c, ref, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// Broken twice: nothing set, and the comment says why. A re-run with
	// the same text asks nothing and says the same.
	for i := 0; i < 2; i++ {
		run()
		if h.labels() != "" || h.llmCalls != 2 || len(h.comments) != 1 || !strings.Contains(h.comments[0]["body"].(string), "**Left out:** `type::bug`") {
			t.Fatalf("run %d: labels %q, %d calls, comments %v", i, h.labels(), h.llmCalls, h.comments)
		}
	}
	h.mu.Lock()
	h.body = "It crashes on save."
	h.labelResp = `{"labels":[{"name":"type::bug","reason":"crash"},{"name":"bug::logic","reason":"nil"},{"name":"type::ignore","reason":"x"}]}`
	h.mu.Unlock()
	out := run()
	if h.labels() != "bug::logic,type::bug" || len(out.Labels.Skipped) != 1 || out.Labels.Skipped[0].Rule != "denied" {
		t.Errorf("pair: %s %+v", h.labels(), out.Labels)
	}
	// A person removes both; later only bug::logic would be new to them.
	h.mu.Lock()
	h.current = nil
	h.project = append(h.project, "bug::other")
	h.body = "It crashes on load."
	h.labelResp = `{"labels":[{"name":"type::bug","reason":"crash"},{"name":"bug::other","reason":"nil"}]}`
	h.mu.Unlock()
	if out = run(); h.labels() != "" {
		t.Errorf("set half a pair: %s %+v", h.labels(), out.Labels)
	}
}

func TestCheckLabels(t *testing.T) {
	h := &fakeIssueHost{
		project: []string{"type::bug", "area::ui"},
		repoCfg: "labels:\n  allow: [\"type::*\"]\n  deny: [\"type::*\"]\n  require: {\"type::bug\": [\"bug::*\"]}\n",
	}
	srv := httptest.NewServer(h.handler(t))
	defer srv.Close()
	r := newRunner(t, srv.URL+"/llm")
	r.Cfg.GitHub.APIURL, r.Cfg.GitHub.Host, r.Cfg.GitHub.Token = srv.URL, "github.com", "t"
	w, cfgErr, err := r.CheckLabels(context.Background(), "https://github.com/o/r/issues/42", nil)
	if err != nil || cfgErr != nil || len(w) != 2 || !strings.Contains(w[0], "removes every") || !strings.Contains(w[1], "matches no project label") {
		t.Errorf("warnings %q, %v %v", w, cfgErr, err)
	}
	if h.llmCalls != 0 {
		t.Error("called the model")
	}
	if _, _, err := r.CheckLabels(context.Background(), "https://github.com/o/r", nil); err == nil {
		t.Error("a repository URL isn't accepted")
	}
}
