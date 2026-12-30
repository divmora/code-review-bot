package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// TestTitleModes: what each mode writes on the PR, and that a title a person
// changed after the bot set it stays (issue #166).
func TestTitleModes(t *testing.T) {
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		content := `{"summary":"s","cohorts":[],"effort":1,"scores":{"quality":80,"security":90,"maintainability":85},"title":"feat(app): add handler A","title_ok":false}`
		if strings.Contains(body.Messages[0].Content, "senior software engineer doing a code review") {
			content = `{"files":[{"path":"app.go","summary":"x"}],"comments":[]}`
		}
		b, _ := json.Marshal(content)
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":%s},"finish_reason":"stop"}]}`, b)
	}))
	defer llmSrv.Close()
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	review := func(t *testing.T, gh *fakeGitHub, post bool, title config.Title) *Outcome {
		t.Helper()
		srv := httptest.NewServer(gh.handler(t))
		defer srv.Close()
		out, err := newRunner(t, llmSrv.URL).Review(context.Background(), vcs.NewGitHub(srv.URL, vcs.StaticToken("t")), ref,
			Options{Post: post, Full: true, Overrides: &config.Overrides{Title: &title}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	t.Run("apply", func(t *testing.T) {
		gh := &fakeGitHub{head: "h1", title: "ABC-123: changes"}
		apply := config.Title{Mode: config.TitleApply}
		if review(t, gh, false, apply); len(gh.prPatches) != 0 {
			t.Fatal("a dry run must not change the title")
		}
		out := review(t, gh, true, apply)
		const set = "ABC-123: feat(app): add handler A"
		if gh.title != set || out.Result.TitleChange == nil {
			t.Fatalf("title %q, change %+v", gh.title, out.Result.TitleChange)
		}
		if !strings.Contains(gh.summary, "Title changed to `"+set+"` (it was `ABC-123: changes`).") || strings.Contains(gh.summary, "Suggested title") {
			t.Errorf("summary:\n%s", gh.summary)
		}
		// A person's title stays from then on, over several reviews.
		gh.title = "changes"
		for _, head := range []string{"h2", "h3"} {
			gh.head = head
			if review(t, gh, true, apply); gh.title != "changes" {
				t.Fatalf("at %s: %q", head, gh.title)
			}
		}
		if !strings.Contains(gh.summary, "Suggested title: `feat(app): add handler A`") {
			t.Errorf("summary:\n%s", gh.summary)
		}
	})
	t.Run("changed during the review", func(t *testing.T) {
		gh := &fakeGitHub{head: "h1", title: "changes", retitleAt: 2, newTitle: "fix"}
		if review(t, gh, true, config.Title{Mode: config.TitleApply}); gh.title != "fix" {
			t.Errorf("title %q", gh.title)
		}
	})
	t.Run("suggest", func(t *testing.T) {
		gh := &fakeGitHub{head: "h1", title: "Draft: changes for ABC-123"}
		review(t, gh, true, config.Title{Mode: config.TitleSuggest})
		if gh.title != "Draft: changes for ABC-123" || !strings.Contains(gh.summary, "Suggested title: `Draft: feat(app): add handler A (ABC-123)`") {
			t.Errorf("title %q, summary:\n%s", gh.title, gh.summary)
		}
	})
	t.Run("off", func(t *testing.T) {
		for _, tc := range []config.Title{{Mode: config.TitleOff}, {Mode: config.TitleApply, BaseBranches: []string{"!main"}}} {
			gh := &fakeGitHub{head: "h1", title: "changes"}
			out := review(t, gh, true, tc)
			if gh.title != "changes" || strings.Contains(gh.summary, "uggested title") || out.Result.SuggestedTitle != "" {
				t.Errorf("%+v: title %q, summary:\n%s", tc, gh.title, gh.summary)
			}
			// The author asked for it.
			gh = &fakeGitHub{head: "h1", title: "Draft: ABC-1 @review-bot"}
			if review(t, gh, true, tc); gh.title != "Draft: ABC-1 feat(app): add handler A" {
				t.Errorf("%+v: placeholder gave %q", tc, gh.title)
			}
		}
	})
}
