package app

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/review"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

const threeFiles = `[{"filename":"a.go","status":"modified","changes":2,"patch":"@@ -1 +1 @@\n-a\n+one()"},` +
	`{"filename":"auth.go","status":"modified","changes":2,"patch":"@@ -1 +1 @@\n-b\n+two()"},` +
	`{"filename":"c.go","status":"modified","changes":2,"patch":"@@ -1 +1 @@\n-c\n+three()"}]`

func reviewLimited(t *testing.T, gh *fakeGitHub) func(Options) *Outcome {
	t.Helper()
	llmSrv, _ := fakeLLM(t, `{"files":[],"comments":[]}`)
	srv := httptest.NewServer(gh.handler(t))
	t.Cleanup(srv.Close)
	r := newRunner(t, llmSrv.URL)
	r.Cfg.Review.MaxFiles = 2
	c := vcs.NewGitHub(srv.URL, vcs.StaticToken("t"))
	return func(o Options) *Outcome {
		t.Helper()
		o.Post, o.Approval = true, &Approval{Block: review.Major, Withdraw: true}
		out, err := r.Review(context.Background(), c, vcs.Ref{Platform: vcs.GitHub, Host: "github.com", Repo: "o/r", Number: 7}, o)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
}

// Issue #137: no approval until every file has been reviewed, over as many
// reviews as that takes, on the same commit or after a push.
func TestOverLimitApprovedOnceAllReviewed(t *testing.T) {
	for name, next := range map[string]func(*fakeGitHub){
		"same commit": func(*fakeGitHub) {},
		"a push":      func(gh *fakeGitHub) { gh.head, gh.compare = "h2", []string{"a.go"} },
	} {
		gh := &fakeGitHub{head: "h1", files: threeFiles}
		run := reviewLimited(t, gh)
		out := run(Options{})
		if out.Approval != ApprovalUnchanged || gh.approvals != 0 || !strings.Contains(out.ApprovalReason, "c.go (over max_files") {
			t.Fatalf("%s: approval = %s (%s)", name, out.Approval, out.ApprovalReason)
		}
		if got := statusLine(out.Result, 0); got[:24] != "Reviewed 2 of 3 files: 0" {
			t.Errorf("%s: status %q", name, got)
		}
		next(gh)
		out = run(Options{})
		if out.Approval != ApprovalApproved || out.Result.Coverage.Reviewed != 3 || strings.Join(out.Result.Reviewed, " ") == "auth.go" {
			t.Errorf("%s: approval = %s (%s), reviewed %v, %s", name, out.Approval, out.ApprovalReason, out.Result.Reviewed, out.Result.Coverage)
		}
	}
}

// --full starts over. A re-run once nothing is left reviews the riskiest
// files again, and what was read of the same commit still counts.
func TestOverLimitReruns(t *testing.T) {
	gh := &fakeGitHub{head: "h1", files: threeFiles}
	run := reviewLimited(t, gh)
	run(Options{})
	if out := run(Options{Full: true}); out.Result.IncrementalOf != "" || len(out.Result.Reviewed) != 2 {
		t.Errorf("full: incremental of %q, reviewed %v", out.Result.IncrementalOf, out.Result.Reviewed)
	}
	run(Options{})
	if out := run(Options{}); out.Result.IncrementalOf != "" || len(out.Result.Reviewed) != 2 {
		t.Errorf("after all were reviewed: incremental of %q, reviewed %v", out.Result.IncrementalOf, out.Result.Reviewed)
	} else if out.Result.Coverage.Reviewed != 3 || out.Approval != ApprovalAlreadyApproved && out.Approval != ApprovalApproved {
		t.Errorf("after all were reviewed: %s, approval %s (%s)", out.Result.Coverage, out.Approval, out.ApprovalReason)
	}
}

// Older versions recorded a PR over max_files as reviewed though they had
// read none of it: its files must not pass as unchanged.
func TestOldTooLargeSummaryIsNoReview(t *testing.T) {
	state, _ := json.Marshal(map[string]any{"file_summaries": map[string]string{}})
	old := vcs.SummaryMarker + "\nThis pull request changes 400 reviewable files, above the limit of 150, so it was not reviewed automatically.\n"
	for _, sha := range []string{"h0", "h1"} { // a push since, and none
		gh := &fakeGitHub{head: "h1", files: threeFiles, compare: []string{"a.go"}, summaryID: 99, summary: old + vcs.ReviewedSHATag(sha) + "\n" + vcs.StateTag(state)}
		if out := reviewLimited(t, gh)(Options{Auto: true}); out.Result == nil || out.Result.IncrementalOf != "" || len(out.Result.Reviewed) != 2 || gh.approvals != 0 {
			t.Errorf("from %s: %+v", sha, out)
		}
	}
}

// A summary from before reviewed files were kept: a file it has no summary
// for may never have been read.
func TestOldSummaryCountsOnlySummarisedFiles(t *testing.T) {
	gh := &fakeGitHub{head: "h1", files: threeFiles, compare: []string{"a.go"}, summaryID: 99,
		summary: vcs.SummaryMarker + "\n" + vcs.ReviewedSHATag("h0") + "\n" + vcs.StateTag([]byte(`{"file_summaries":{"auth.go":"s"}}`))}
	out := reviewLimited(t, gh)(Options{})
	if got := strings.Join(out.Result.Reviewed, " "); got != "a.go c.go" || out.Result.IncrementalOf != "h0" || strings.Join(out.Result.Unchanged, " ") != "auth.go" {
		t.Errorf("reviewed %s, unchanged %v", got, out.Result.Unchanged)
	}
}

// Issue #146: upgrade lookups the last review left are passed on to the next
// one, which keeps them while it has no checkout to do them in.
func TestUndoneUpgradeLookupsArePassedOn(t *testing.T) {
	var zipped bytes.Buffer
	w := gzip.NewWriter(&zipped)
	_, _ = w.Write([]byte(`[{"library":"jquery","from":"^2.1.4","to":"^3.7.1","path":"package.json","names":[{"name":"andSelf","member":true}]}]`))
	_ = w.Close()
	state, _ := json.Marshal(review.State{FileSummaries: map[string]string{"package.json": "s", "a.go": "s"}, Upgrades: zipped.Bytes()})
	gh := &fakeGitHub{head: "h1", compare: []string{"a.go"}, summaryID: 99, summary: vcs.SummaryMarker + "\n" + vcs.ReviewedSHATag("h0") + "\n" + vcs.StateTag(state),
		files: `[{"filename":"a.go","status":"modified","changes":2,"patch":"@@ -1 +1 @@\n-a\n+one()"},` +
			`{"filename":"package.json","status":"modified","changes":2,"patch":"@@ -7 +7 @@\n-\"jquery\": \"^2.1.4\",\n+\"jquery\": \"^3.7.1\","}]`}
	if out := reviewLimited(t, gh)(Options{}); strings.Join(out.Result.Reviewed, " ") != "a.go" {
		t.Errorf("reviewed %v", out.Result.Reviewed)
	}
	m := regexp.MustCompile(`codereview:state=(\S+) -->`).FindStringSubmatch(gh.summary)
	if m == nil {
		t.Fatal(gh.summary)
	}
	raw, _ := base64.StdEncoding.DecodeString(m[1])
	var st review.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if left, err := st.UndoneUpgrades(); err != nil || len(left) != 1 || left[0].Library != "jquery" || len(left[0].Names) != 1 {
		t.Errorf("left %+v, %v", left, err)
	}
}
