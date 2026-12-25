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

// fakeLLMLabels is fakeLLM that also answers the label call.
func fakeLLMLabels(t *testing.T, labelsJSON *string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sys := body.Messages[0].Content
		content := `{"summary":"Adds a handler.","cohorts":[{"label":"App","files":["app.go"],"summary":"New handler."}],"effort":2,"poem":"","scores":{"quality":80,"security":90,"maintainability":85}}`
		switch {
		case strings.Contains(sys, "senior software engineer doing a code review"):
			content = `{"files":[{"path":"app.go","summary":"A now panics."}],"comments":[]}`
		case strings.Contains(sys, "You pick labels"):
			content = *labelsJSON
		}
		b, _ := json.Marshal(content)
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":5}}`, b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// labelHost adds GitHub's label endpoints to fakeGitHub.
type labelHost struct {
	mu      sync.Mutex
	project []string
	current []string
	created []string
}

func (l *labelHost) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch p := r.URL.Path; {
		case r.Method == "GET" && p == "/repos/o/r/labels":
			var out []map[string]string
			for _, n := range l.project {
				out = append(out, map[string]string{"name": n})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == "GET" && p == "/repos/o/r/issues/7/labels":
			var out []map[string]string
			for _, n := range l.current {
				out = append(out, map[string]string{"name": n})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == "POST" && p == "/repos/o/r/issues/7/labels":
			var body struct{ Labels []string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, n := range body.Labels {
				found := false
				for _, x := range l.project {
					found = found || x == n
				}
				if !found {
					l.created = append(l.created, n) // GitHub would create it
				}
				l.current = append(l.current, n)
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == "DELETE" && strings.HasPrefix(p, "/repos/o/r/issues/7/labels/"):
			name := strings.TrimPrefix(p, "/repos/o/r/issues/7/labels/")
			var keep []string
			for _, x := range l.current {
				if x != name {
					keep = append(keep, x)
				}
			}
			l.current = keep
			_, _ = w.Write([]byte(`[]`))
		default:
			l.mu.Unlock()
			next.ServeHTTP(w, r)
			l.mu.Lock()
		}
	})
}

// TestApplyLabels: apply mode sets only the project's allowed labels,
// keeps a person's, never creates one, removes only the bot's own on a new
// head, and a re-run on the same head changes nothing (issue #35).
func TestApplyLabels(t *testing.T) {
	labels := `{"labels":[{"name":"type::bug","reason":"panics on input"},{"name":"priority::high","reason":"crash"},{"name":"made-up","reason":"x"}]}`
	llmSrv := fakeLLMLabels(t, &labels)
	gh := &fakeGitHub{head: "head1"}
	lh := &labelHost{project: []string{"type::bug", "type::feature", "priority::high", "backend"}, current: []string{"backend"}}
	ghSrv := httptest.NewServer(lh.wrap(gh.handler(t)))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	ov := &config.Overrides{Labels: &config.Labels{Mode: config.LabelsApply, Allow: []string{"type::*", "backend"}, SuggestOnly: []string{"priority::*"}}}

	out, err := r.Review(context.Background(), client, ref, Options{Post: true, Overrides: ov})
	if err != nil {
		t.Fatal(err)
	}
	cur := func() string {
		lh.mu.Lock()
		defer lh.mu.Unlock()
		c := append([]string{}, lh.current...)
		sort.Strings(c)
		return strings.Join(c, ",")
	}
	if cur() != "backend,type::bug" || len(lh.created) != 0 {
		t.Fatalf("labels %s, created %v (priority is suggest-only; made-up isn't a project label)", cur(), lh.created)
	}
	lr := out.Result.Labels
	if lr == nil || strings.Join(lr.Applied, ",") != "type::bug" {
		t.Errorf("result: %+v", lr)
	}
	if !strings.Contains(gh.issueNotes[0], "**Labels:** `type::bug` (panics on input)") || !strings.Contains(gh.issueNotes[0], "**Suggested labels:** `priority::high`") {
		t.Errorf("summary:\n%s", gh.issueNotes[0])
	}

	// Same head again: nothing changes, and no new choice is asked for.
	labels = `{"labels":[{"name":"type::feature","reason":"would flip"}]}`
	out, err = r.Review(context.Background(), client, ref, Options{Post: true, Full: true, Overrides: ov})
	if err != nil {
		t.Fatal(err)
	}
	if cur() != "backend,type::bug" || !out.Result.Labels.Reused {
		t.Errorf("same head: %s %+v", cur(), out.Result.Labels)
	}

	// A new head where the change is now a feature: the bot swaps its own
	// type::bug, and the person's backend stays.
	gh.head = "head2"
	out, err = r.Review(context.Background(), client, ref, Options{Post: true, Full: true, Overrides: ov})
	if err != nil {
		t.Fatal(err)
	}
	if cur() != "backend,type::feature" || strings.Join(out.Result.Labels.Removed, ",") != "type::bug" {
		t.Errorf("new head: %s %+v", cur(), out.Result.Labels)
	}
}

// Issue #140: the score labels of an earlier review go when the new commit
// couldn't be reviewed, and stay when there is nothing new to review.
func TestScoreLabelsOfUnreviewedCommit(t *testing.T) {
	const file = `{"filename":%q,"status":"modified","changes":2%s}`
	const patch = `,"patch":"@@ -1 +1 @@\n-a\n+b"`
	reviewed, _ := json.Marshal(map[string]any{"file_summaries": map[string]string{"a.go": "s"}, "scores": map[string]int{"quality": 95, "security": 100, "maintainability": 90}, "scores_sha": "h1"})
	scored := []string{"bug", "Risk Score: 5", "Quality Score: 95", "Security Score: 100"}
	for _, c := range []struct {
		name    string
		files   string
		changed string
		head    string
		llmDown bool
		want    string
		note    string
	}{
		{"the push changed a file the host doesn't show", fmt.Sprintf(file, "a.go", patch) + "," + fmt.Sprintf(file, "big.go", ""), "big.go", "h2", false, "bug,Risk Score: 5", "the changes couldn't be reviewed"},
		{"the push changed an excluded file", fmt.Sprintf(file, "a.go", patch) + "," + fmt.Sprintf(file, "docs/x.md", patch), "docs/x.md", "h2", false, strings.Join(scored, ","), "nothing new to review; scores are unchanged from the last review"},
		{"the review failed", fmt.Sprintf(file, "a.go", patch), "a.go", "h2", true, "bug,Risk Score: 5", ""},
		{"the review of the same commit failed", fmt.Sprintf(file, "a.go", patch), "", "h1", true, strings.Join(scored, ","), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			llmSrv, _ := fakeLLM(t, `{"files":[],"comments":[]}`)
			if c.llmDown {
				llmSrv.Close()
			}
			gh := &fakeGitHub{head: c.head, files: "[" + c.files + "]", compare: []string{c.changed}, repoConfig: "path_filters: [\"!docs/**\"]\n",
				summaryID: 99, summary: vcs.SummaryMarker + "\n" + vcs.ReviewedSHATag("h1") + "\n" + vcs.StateTag(reviewed)}
			lh := &labelHost{current: append([]string{}, scored...)}
			srv := httptest.NewServer(lh.wrap(gh.handler(t)))
			defer srv.Close()
			_, err := newRunner(t, llmSrv.URL).Review(context.Background(), vcs.NewGitHub(srv.URL, vcs.StaticToken("t")),
				vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}, Options{Post: true, ScoreLabels: ptr(true)})
			if (err != nil) != c.llmDown {
				t.Fatal(err)
			}
			if got := strings.Join(lh.current, ","); got != c.want {
				t.Errorf("labels %s, want %s", got, c.want)
			}
			if !strings.Contains(gh.summary, c.note) {
				t.Errorf("summary without %q:\n%s", c.note, gh.summary)
			}
		})
	}
}
