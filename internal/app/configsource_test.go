package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

const (
	cfgBase = "ba5eba5eba5eba5eba5eba5eba5eba5eba5eba5e" // the PR's base commit
	cfgTip  = "71b71b71b71b71b71b71b71b71b71b71b71b71b7" // main's head
	cfgHead = "4ead4ead4ead4ead4ead4ead4ead4ead4ead4ead" // the PR's head
)

// cfgHost is a code host with a PR on app.go and gen/x.go, opened before
// main got a path_filters entry for gen/. The PR's own .codereview.yaml
// excludes app.go.
type cfgHost struct {
	mu          sync.Mutex
	platform    string
	merged      bool
	noBranch    bool
	branchReads int
	posted      []string
	refs        map[string]bool // commits .codereview.yaml and AGENTS.md were read at
}

func (h *cfgHost) file(w http.ResponseWriter, path, ref string) {
	if path == ".codereview.yaml" || path == "AGENTS.md" {
		h.refs[ref] = true
	}
	switch {
	case path == ".codereview.yaml" && ref == cfgTip:
		_, _ = io.WriteString(w, "path_filters: [\"!gen/**\"]\n")
	case path == ".codereview.yaml" && ref == cfgBase:
		_, _ = io.WriteString(w, "profile: balanced\n")
	case path == ".codereview.yaml":
		_, _ = io.WriteString(w, "path_filters: [\"!app.go\"]\n")
	case path == "AGENTS.md":
		_, _ = io.WriteString(w, "Rules as of "+ref+".")
	default:
		w.WriteHeader(404)
	}
}

func (h *cfgHost) client(t *testing.T) (vcs.Client, vcs.Ref) {
	h.refs = map[string]bool{}
	patch, _ := json.Marshal(appPatch)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		p, get := r.URL.Path, r.Method == "GET"
		if !get {
			b, _ := io.ReadAll(r.Body)
			h.posted = append(h.posted, string(b))
			_, _ = io.WriteString(w, `{}`)
			return
		}
		branch := func(body string) {
			h.branchReads++
			if h.noBranch {
				w.WriteHeader(403)
				return
			}
			_, _ = fmt.Fprintf(w, body, cfgTip)
		}
		switch {
		// GitHub
		case p == "/repos/o/r/pulls/7":
			_, _ = fmt.Fprintf(w, `{"title":"feat: x","state":"open","merged":%v,"head":{"ref":"feat","sha":%q},"base":{"ref":"main","sha":%q}}`, h.merged, cfgHead, cfgBase)
		case p == "/repos/o/r/git/ref/heads/main":
			branch(`{"object":{"sha":%q}}`)
		case p == "/repos/o/r/pulls/7/files":
			_, _ = fmt.Fprintf(w, `[{"filename":"app.go","status":"modified","patch":%s,"changes":4},{"filename":"gen/x.go","status":"modified","patch":%s,"changes":4}]`, patch, patch)
		case strings.HasPrefix(p, "/repos/o/r/contents/"):
			h.file(w, strings.TrimPrefix(p, "/repos/o/r/contents/"), r.URL.Query().Get("ref"))
		// GitLab
		case strings.HasSuffix(p, "/merge_requests/7"):
			state := "opened"
			if h.merged {
				state = "merged"
			}
			_, _ = fmt.Fprintf(w, `{"title":"feat: x","state":%q,"target_branch":"main","sha":%q,"diff_refs":{"base_sha":%q,"head_sha":%q,"start_sha":%q}}`, state, cfgHead, cfgBase, cfgHead, cfgBase)
		case strings.HasSuffix(p, "/repository/branches/main"):
			branch(`{"commit":{"id":%q}}`)
		case strings.HasSuffix(p, "/merge_requests/7/diffs"):
			_, _ = fmt.Fprintf(w, `[{"old_path":"app.go","new_path":"app.go","diff":%s},{"old_path":"gen/x.go","new_path":"gen/x.go","diff":%s}]`, patch, patch)
		case strings.Contains(p, "/repository/files/"):
			_, f, _ := strings.Cut(p, "/repository/files/")
			h.file(w, strings.TrimSuffix(f, "/raw"), r.URL.Query().Get("ref"))
		// Bitbucket
		case p == "/repositories/o/r/pullrequests/7":
			state := "OPEN"
			if h.merged {
				state = "MERGED"
			}
			_, _ = fmt.Fprintf(w, `{"title":"feat: x","state":%q,"source":{"branch":{"name":"feat"},"commit":{"hash":%q}},"destination":{"branch":{"name":"main"},"commit":{"hash":%q}}}`, state, cfgHead, cfgBase)
		case p == "/repositories/o/r/refs/branches/main":
			branch(`{"target":{"hash":%q}}`)
		case p == "/repositories/o/r/pullrequests/7/diffstat":
			_, _ = io.WriteString(w, `{"values":[]}`)
		case p == "/repositories/o/r/pullrequests/7/diff":
			for _, f := range []string{"app.go", "gen/x.go"} {
				_, _ = fmt.Fprintf(w, "diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n%[2]s", f, appPatch)
			}
		case strings.HasPrefix(p, "/repositories/o/r/src/"):
			ref, f, _ := strings.Cut(strings.TrimPrefix(p, "/repositories/o/r/src/"), "/")
			h.file(w, f, ref)
		case strings.HasPrefix(p, "/repositories/"):
			_, _ = io.WriteString(w, `{"values":[]}`)
		case strings.HasSuffix(p, "/user"):
			_, _ = io.WriteString(w, `{"id":1,"username":"review-bot","login":"review-bot","uuid":"{1}"}`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	t.Cleanup(srv.Close)
	ref := vcs.Ref{Platform: h.platform, Host: "git.example.com", Repo: "o/r", Number: 7}
	switch h.platform {
	case vcs.GitHub:
		return vcs.NewGitHub(srv.URL, vcs.StaticToken("t")), ref
	case vcs.GitLab:
		return vcs.NewGitLab(srv.URL, "t", false), ref
	}
	return vcs.NewBitbucket(srv.URL, vcs.BitbucketAuth{Token: "t"}), ref
}

// Issue #152: the repository's settings come from the target branch's
// current head, on every code host, also for a PR opened before they
// changed there. The PR's own version never counts.
func TestConfigFromTargetBranchHead(t *testing.T) {
	const finding = `{"files":[],"comments":[{"path":"app.go","start_line":4,"end_line":4,"severity":"major","category":"bug","title":"panic in library code","body":"Return an error.","confidence":0.9}]}`
	for _, platform := range []string{vcs.GitHub, vcs.GitLab, vcs.Bitbucket} {
		for _, tc := range []struct {
			name             string
			merged, noBranch bool
			sha, reviewed    string
			details          string
			branchReads      int
		}{
			{"target branch moved on", false, false, cfgTip, "app.go", "- **Config:** from `main@71b71b71`\n", 1},
			{"branch can't be read", false, true, cfgBase, "app.go,gen/x.go", "- **Config:** from `base commit ba5eba5e` (the target branch's head could not be read)\n", 1},
			// main has the PR's own changes by now.
			{"already merged", true, false, cfgBase, "app.go,gen/x.go", "- **Config:** from `base commit ba5eba5e` (the pull request is already merged)\n", 0},
		} {
			t.Run(platform+"/"+tc.name, func(t *testing.T) {
				llmSrv, prompts := fakeLLM(t, finding)
				h := &cfgHost{platform: platform, merged: tc.merged, noBranch: tc.noBranch}
				c, ref := h.client(t)
				out, err := newRunner(t, llmSrv.URL).Review(context.Background(), c, ref, Options{Post: true, Full: true})
				if err != nil {
					t.Fatal(err)
				}
				res := out.Result
				if got := strings.Join(res.Reviewed, ","); got != tc.reviewed {
					t.Errorf("reviewed %s, want %s (skipped %v)", got, tc.reviewed, res.Skipped)
				}
				if len(h.refs) != 1 || !h.refs[tc.sha] {
					t.Errorf("settings read at %v, want only %s", h.refs, tc.sha)
				}
				if h.branchReads != tc.branchReads {
					t.Errorf("the branch was read %d times, want %d", h.branchReads, tc.branchReads)
				}
				if !strings.Contains((*prompts)[0], "Rules as of "+tc.sha) {
					t.Error("AGENTS.md of that commit isn't in the prompt")
				}
				for _, e := range res.Errors { // the fake model can't verify
					if !strings.HasPrefix(e, "verification: ") {
						t.Errorf("a fallback must not count as a failed review: %s", e)
					}
				}
				if md := review.SummaryMarkdown(res, review.SummaryOptions{}); !strings.Contains(md, tc.details) {
					t.Errorf("review details lack %q:\n%s", tc.details, md)
				}
				// The diff and the comments stay on the PR's base commit.
				if res.BaseSHA != cfgBase || out.Posted != 1 || res.Findings[0].EndLine != 4 {
					t.Errorf("base %s, posted %d, findings %+v", res.BaseSHA, out.Posted, res.Findings)
				}
				if platform == vcs.GitLab && !strings.Contains(strings.Join(h.posted, "\n"), `"base_sha":"`+cfgBase+`"`) {
					t.Errorf("the comment's position must keep the merge base: %v", h.posted)
				}
			})
		}
	}
}
