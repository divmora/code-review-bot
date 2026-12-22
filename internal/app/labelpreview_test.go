package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// TestPreviewLabels: new label settings are tried on a reviewed pull
// request, at the same head, without writing anything to it.
func TestPreviewLabels(t *testing.T) {
	labels := `{"labels":[{"name":"type::bug","reason":"panics on input"}]}`
	llmSrv := fakeLLMLabels(t, &labels)
	gh := &fakeGitHub{head: "head1"}
	lh := &labelHost{project: []string{"type::bug", "type::feature", "area::api", "area::ui", "backend"}, current: []string{"area::ui"}}
	var writes atomic.Int32
	inner := lh.wrap(gh.handler(t))
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		inner.ServeHTTP(w, r)
	}))
	defer ghSrv.Close()
	r := newRunner(t, llmSrv.URL)
	client := vcs.NewGitHub(ghSrv.URL, vcs.StaticToken("t"))
	ref := vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}
	ctx := context.Background()
	ov := func(allow ...string) *config.Overrides {
		return &config.Overrides{Labels: &config.Labels{Mode: config.LabelsApply, Allow: allow}}
	}

	if _, err := r.PreviewLabels(ctx, client, ref, ov("type::*")); err == nil || !strings.Contains(err.Error(), "review the pull request first") {
		t.Fatalf("before any review: %v", err)
	}
	if _, err := r.Review(ctx, client, ref, Options{Post: true, Overrides: ov("type::*")}); err != nil {
		t.Fatal(err)
	}
	writes.Store(0)

	// Other settings, same head: a fresh choice, not the review's.
	labels = `{"labels":[{"name":"type::feature","reason":"adds a handler"},{"name":"area::api","reason":"handler"},{"name":"backend","reason":"server code"}]}`
	out, err := r.PreviewLabels(ctx, client, ref, ov("type::*", "area::*", "backend"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range out.Labels.Suggested {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "type::feature,backend" || out.Labels.Reused || len(out.Labels.Applied) != 0 {
		t.Errorf("picked %v: %+v", names, out.Labels)
	}
	if len(out.Labels.Skipped) != 1 || out.Labels.Skipped[0].Label != "area::api" {
		t.Errorf("a person's area:: label wins: %+v", out.Labels.Skipped)
	}
	if out.LabelsUsage.InputTokens == 0 || out.Model == "" {
		t.Errorf("usage %+v, model %q", out.LabelsUsage, out.Model)
	}

	if out, err = r.PreviewLabels(ctx, client, ref, nil); err != nil || out.SkipReason == "" {
		t.Errorf("labels off: %+v, %v", out, err)
	}
	if out, err = r.PreviewLabels(ctx, client, ref, ov("nope::*")); err != nil || len(out.Labels.Suggested) != 0 || len(out.Labels.Skipped) != 1 {
		t.Errorf("no candidate: %+v, %v", out, err)
	}
	if n := writes.Load(); n != 0 {
		t.Errorf("the preview wrote %d times", n)
	}
}
