package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/diff"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// replyFake answers the reply check with reply; everything else is scripted.
type replyFake struct {
	scripted
	reply   string
	second  string // the answer from the second call on
	prompts []string
}

func (r *replyFake) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	if req.Schema != replySchema {
		return r.scripted.Complete(ctx, req)
	}
	r.prompts = append(r.prompts, req.Messages[0].Content)
	if r.reply == "" {
		return nil, errors.New("model unavailable")
	}
	if len(r.prompts) > 1 && r.second != "" {
		return &llm.Response{JSON: json.RawMessage(r.second)}, nil
	}
	return &llm.Response{JSON: json.RawMessage(r.reply)}, nil
}

func check(verdict, evidence, confidence string) string {
	return `{"checks":[{"id":1,"verdict":"` + verdict + `","reason":"Nothing loads the old bundle.","evidence":"` + evidence + `","confidence":` + confidence + `}]}`
}

const staleTitle = "Stale bundle still deployed"

// replyInput is a push that leaves a file with an earlier finding alone;
// people answered the comment.
func replyInput(t *testing.T, category string, replies ...string) Input {
	return Input{
		Files: []diff.File{mod(t, "app/pay.php", "@@ -1,2 +1,3 @@\n x\n+pay();\n y"), mod(t, "public/old-bundle.js", "@@ -1,2 +1,3 @@\n a\n+call();\n b")},
		Repo:  defaults(), PR: &vcs.PR{HeadSHA: "new"}, OnlyPaths: map[string]bool{"app/pay.php": true},
		PrevScores: &Scores{Quality: 58, Security: 95, Maintainability: 90}, PrevScoresSHA: "old",
		PrevFindings: []PrevFinding{{Path: "public/old-bundle.js", End: 2, Severity: Major, Category: category, Title: staleTitle,
			Fingerprint: "aaa", CodeHash: HashCode("call();"), CodeLines: 1}},
		Existing: []vcs.PostedComment{{Path: "public/old-bundle.js", Line: 2, Title: staleTitle, Fingerprint: "aaa", Resolved: true,
			Body: "The old bundle still calls the removed endpoint.", Replies: replies}},
		Content: func(_ context.Context, p string) ([]byte, error) { return []byte("a\ncall();\nb\n"), nil },
		Search: MapSearch{"public/old-bundle.js": []byte("a\ncall();\nb\n"), "app/pay.php": []byte("x\npay();\ny\n"),
			"views/page.blade.php": []byte("<html>\n<script src=\"new-bundle.js\"></script>\n")},
	}
}

const goodReply = "Nothing loads old-bundle.js any more, the page uses `new-bundle.js`."

func runReplies(t *testing.T, in Input, reply string) (*replyFake, *Result) {
	t.Helper()
	fake := &replyFake{reply: reply}
	fake.review = func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }
	fake.summary = `{"summary":"s","cohorts":[],"effort":1,"scores":{"quality":60,"security":95,"maintainability":90},"score_reasons":{}}`
	res, err := (&Engine{LLM: fake, Limits: limits(), Logger: quiet}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return fake, res
}

func TestRightReplyDropsTheFinding(t *testing.T) {
	fake, res := runReplies(t, replyInput(t, "bug", goodReply), check("right", "nothing found for old-bundle.js", "0.95"))
	if len(fake.prompts) != 1 {
		t.Fatalf("%d reply checks", len(fake.prompts))
	}
	for _, want := range []string{
		staleTitle, "still calls the removed endpoint", "<reply>\n" + goodReply, "call();",
		"\"old-bundle.js\": nothing found", "\"new-bundle.js\": 1 line", "views/page.blade.php",
	} {
		if !strings.Contains(fake.prompts[0], want) {
			t.Errorf("the prompt lacks %q:\n%s", want, fake.prompts[0])
		}
	}
	if len(res.Carried) != 0 || len(res.open) != 0 || res.Scores == nil || res.Scores.Quality < 85 {
		t.Errorf("the finding stops counting: carried %+v, open %+v, %+v", res.Carried, res.open, res.Scores)
	}
	if len(res.ScoreChanges) != 1 || res.ScoreChanges[0].Reason != "1 finding(s) dropped after a reply" {
		t.Errorf("score changes: %+v", res.ScoreChanges)
	}
	if p := res.Previous; p.Answered != 1 || p.Dismissed+p.StillOpen+p.Fixed != 0 {
		t.Errorf("previous: %+v", p)
	}
	body := SummaryMarkdown(res, SummaryOptions{})
	for _, want := range []string{"1 dropped after a reply.", "- Dropped, the reply is right: " + staleTitle, "Nothing loads the old bundle."} {
		if !strings.Contains(body, want) {
			t.Errorf("the summary lacks %q:\n%s", want, body)
		}
	}
}

func TestOtherRepliesKeepTheFinding(t *testing.T) {
	for name, tc := range map[string]struct{ category, reply, answer string }{
		"wrong":                    {"bug", goodReply, check("wrong", "app/pay.php:2 loads it", "0.95")},
		"no reason":                {"bug", "We will fix this one later on", check("no_reason", "", "0.95")},
		"unclear":                  {"bug", goodReply, check("unclear", "", "0.9")},
		"not sure enough":          {"bug", goodReply, check("right", "x", "0.6")},
		"nothing to show for it":   {"bug", goodReply, check("right", " ", "0.99")},
		"serious security":         {"security", goodReply, check("right", "x", "0.99")},
		"the check failed":         {"bug", goodReply, ""},
		"no answer":                {"bug", goodReply, `{"checks":[]}`},
		"an answer for no finding": {"bug", goodReply, `{"checks":[{"id":7,"verdict":"right","reason":"r","evidence":"e","confidence":1}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, res := runReplies(t, replyInput(t, tc.category, tc.reply), tc.answer)
			if len(res.Carried) != 1 || len(res.open) != 1 || res.Previous.Answered != 0 || res.Previous.Dismissed != 1 {
				t.Errorf("carried %+v, previous %+v", res.Carried, res.Previous)
			}
			if tc.category == "bug" && res.Scores.Quality != 58 {
				t.Errorf("scores: %+v", res.Scores)
			}
			if len(res.Replies) != 1 || res.Replies[0].Accepted || !strings.Contains(SummaryMarkdown(res, SummaryOptions{}), "- Kept, ") {
				t.Errorf("checks: %+v", res.Replies)
			}
		})
	}
}

func TestNothingToCheckCostsNoCall(t *testing.T) {
	changed := replyInput(t, "bug", goodReply)
	changed.PrevFindings[0].Changed = true
	for name, in := range map[string]Input{
		"no reply": replyInput(t, "bug"), "resolved": replyInput(t, "bug", "resolved", "Fixed now."), "fixed": changed,
	} {
		if fake, res := runReplies(t, in, check("right", "x", "1")); len(fake.prompts) != 0 || len(res.Replies) != 0 {
			t.Errorf("%s: %d calls, %+v", name, len(fake.prompts), res.Replies)
		}
	}
}

// The same commit reviewed again, as after "@bot review": the model reports
// the finding again, and the reply still clears it. Other scores stay.
func TestReplyOnTheSameCommit(t *testing.T) {
	in := replyInput(t, "bug", goodReply)
	in.OnlyPaths, in.PrevScoresSHA = nil, "new"
	fake := &replyFake{reply: check("right", "nothing found", "0.95")}
	fake.review = func(llm.Request) (string, error) {
		return `{"files":[],"comments":[{"path":"public/old-bundle.js","start_line":2,"end_line":2,"severity":"major","category":"bug","title":"Stale bundle is still deployed","body":"b","confidence":0.9}]}`, nil
	}
	fake.summary = `{"summary":"s","cohorts":[],"effort":1,"scores":{"quality":92,"security":70,"maintainability":99},"score_reasons":{}}`
	res, err := (&Engine{LLM: fake, Limits: limits(), Logger: quiet}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Repeated) != 0 || len(res.open) != 0 || res.Previous.Answered != 1 || len(fake.prompts) != 1 {
		t.Errorf("repeated %+v, previous %+v, %d calls", res.Repeated, res.Previous, len(fake.prompts))
	}
	if *res.Scores != (Scores{Quality: 92, Security: 95, Maintainability: 90}) || len(res.ScoreChanges) != 1 {
		t.Errorf("scores %+v, changes %+v", res.Scores, res.ScoreChanges)
	}
}

// A push with nothing to review still clears a finding whose reply is right.
func TestReplyWithNothingToReview(t *testing.T) {
	in := replyInput(t, "bug", goodReply)
	in.OnlyPaths = map[string]bool{}
	_, res := runReplies(t, in, check("right", "nothing found", "0.95"))
	if len(res.Reviewed) != 0 || res.Previous.Answered != 1 || res.Scores == nil || res.Scores.Quality != 85 || res.Scores.Security != 95 {
		t.Errorf("reviewed %v, previous %+v, scores %+v", res.Reviewed, res.Previous, res.Scores)
	}
}

// Without a checkout the prompt says so, and a search of the base commit
// leaves out the old copies of changed files.
func TestReplyLookupLimits(t *testing.T) {
	in := replyInput(t, "bug", goodReply)
	in.Search = nil
	if fake, _ := runReplies(t, in, check("unclear", "", "1")); !strings.Contains(fake.prompts[0], "could not be searched") {
		t.Error("no checkout: not said")
	}
	in = replyInput(t, "bug", "The function `payOldBundle` was removed from the page.")
	in.SearchAtBase = true
	in.Search = MapSearch{"app/pay.php": []byte("payOldBundle();\n")}
	if fake, _ := runReplies(t, in, check("unclear", "", "1")); !strings.Contains(fake.prompts[0], "\"payOldBundle\": nothing found") {
		t.Errorf("an old copy was searched:\n%s", fake.prompts[0])
	}
}

// The function a reply names is shown whole, the one of the class it names
// first, and code the model asks for is looked up once.
func TestReplyShowsDefinitions(t *testing.T) {
	in := replyInput(t, "bug", "`BillRepo::saveFile()` stores the key, which the open-file directive takes.")
	body := strings.Repeat("        $x++;\n", 20)
	in.Search = MapSearch{
		"app/AOther.php":   []byte("<?php\nclass AOther {\n    public function saveFile($f)\n    {\n        other();\n    }\n}\n"),
		"app/BillRepo.php": []byte("<?php\nclass BillRepo {\n    public function saveFile($f)\n    {\n" + body + "        return base64_encode($key);\n    }\n}\n"),
		"js/app.js":        []byte("app.directive('openFile', function () {\n" + strings.Repeat("  a();\n", 10) + "  location = attrs.hash;\n});\n"),
		"app/Store.php":    []byte("<?php\nclass Store {\n    public function put($k)\n    {\n        return remote($k);\n    }\n}\n"),
	}
	fake := &replyFake{reply: `{"checks":[{"id":1,"verdict":"unclear","reason":"put is not shown","evidence":"","confidence":0.9,"look_up":["Store::put()"]}]}`,
		second: check("right", "Store::put", "0.9")}
	fake.review = func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }
	res, err := (&Engine{LLM: fake, Limits: limits(), Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.prompts) != 2 || len(res.Replies) != 1 || !res.Replies[0].Accepted || res.Previous.Answered != 1 {
		t.Fatalf("%d calls, %+v", len(fake.prompts), res.Replies)
	}
	first := fake.prompts[0]
	if !strings.Contains(first, "return base64_encode($key);") || !strings.Contains(first, "location = attrs.hash;") ||
		strings.Index(first, "app/BillRepo.php") > strings.Index(first, "app/AOther.php") {
		t.Errorf("definitions:\n%s", first)
	}
	if strings.Contains(first, "return remote($k);") || !strings.Contains(fake.prompts[1], "return remote($k);") {
		t.Errorf("the second call shows what was asked for:\n%s", fake.prompts[1])
	}
}
