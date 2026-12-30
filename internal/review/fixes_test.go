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

const (
	queryBad = "<?php\nclass Repo {\n    public function find($id)\n    {\n        $sql = \"SELECT *\n            FROM bills\n            WHERE deleted = 0\n" +
		"            AND id = $id\";\n        return $this->db->select($sql);\n    }\n}\n"
	queryLine = `        $sql = "SELECT *`
)

var queryFixed = strings.NewReplacer("id = $id", "id = ?", "select($sql)", "select($sql, [$id])").Replace(queryBad)

func queryFinding() PrevFinding {
	return PrevFinding{Path: "app/Repo.php", Start: 5, End: 5, Severity: Critical, Category: "security", Title: "SQL injection in find",
		Fingerprint: "aaa", CodeHash: HashCode(queryLine), CodeLines: 1}
}

func TestNearChange(t *testing.T) {
	p := queryFinding()
	far := strings.Repeat("// line\n", 200)
	got := NearChange([]byte(queryBad), []byte(queryFixed), p)
	for _, want := range []string{"    5   | " + queryLine, "      - |             AND id = $id\";", "    8 + |             AND id = ?\";", "    9 + |         return $this->db->select($sql, [$id]);"} {
		if !strings.Contains(got, want+"\n") {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	// In a function longer than the lines around the finding.
	long := strings.Replace(queryBad, "WHERE", strings.Repeat("JOIN x\n", 30)+"WHERE", 1)
	longFixed := strings.Replace(long, "id = $id", "id = ?", 1)
	twice := queryBad + strings.Repeat("\n// between", 60) + "\n" + queryBad
	for name, c := range map[string]struct {
		before, now string
		want        bool
	}{
		"same":                       {queryBad, queryBad, false},
		"changed far away":           {queryBad + far + "a();\n", queryBad + far + "b();\n", false},
		"moved down and re-indented": {far + queryBad, "\n\n" + far + far + strings.ReplaceAll(queryBad, "        ", "\t"), false},
		"blank line added":           {queryBad, strings.Replace(queryBad, "        return", "\n        return", 1), false},
		"end of a long function":     {long, longFixed, true},
		"code gone":                  {queryBad, "<?php\n", false},
		"old file unknown":           {"", queryFixed, false},
		"another copy fixed":         {twice, queryBad + strings.TrimPrefix(twice, queryBad)[:len(twice)-2*len(queryBad)] + queryFixed, false},
	} {
		if got := NearChange([]byte(c.before), []byte(c.now), p); (got != "") != c.want {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}

// fixFake answers the fix check with the given answers in turn; "" fails.
type fixFake struct {
	scripted
	answers []string
	prompts []string
}

func (f *fixFake) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	if req.Schema != fixSchema {
		return f.scripted.Complete(ctx, req)
	}
	f.prompts = append(f.prompts, req.Messages[0].Content)
	a := f.answers[min(len(f.prompts), len(f.answers))-1]
	if a == "" {
		return nil, errors.New("model unavailable")
	}
	return &llm.Response{JSON: json.RawMessage(a)}, nil
}

func fixAnswer(verdict, evidence, confidence, lookUp string) string {
	return `{"checks":[{"id":1,"verdict":"` + verdict + `","reason":"The id is bound now.","evidence":"` + evidence + `","confidence":` + confidence + `,"look_up":[` + lookUp + `]}]}`
}

func fixInput(t *testing.T) Input {
	p := queryFinding()
	p.Near, p.CheckFrom = NearChange([]byte(queryBad), []byte(queryFixed), p), "old"
	return Input{
		Files: []diff.File{mod(t, "app/Repo.php", "@@ -7,2 +7,3 @@\n             WHERE deleted = 0\n+            AND id = ?\";\n         return $this->db->select($sql, [$id]);")},
		Repo:  defaults(), PR: &vcs.PR{HeadSHA: "new"}, OnlyPaths: map[string]bool{"app/Repo.php": true},
		PrevScores: &Scores{Quality: 90, Security: 35, Maintainability: 90}, PrevScoresSHA: "old", PrevFindings: []PrevFinding{p},
		Existing: []vcs.PostedComment{{Path: "app/Repo.php", Line: 5, Title: p.Title, Fingerprint: "aaa", Resolved: true, Body: "`$id` is put into the query."}},
		Content:  func(context.Context, string) ([]byte, error) { return []byte(queryFixed), nil },
		Search:   MapSearch{"app/Db.php": []byte("<?php\nclass Db {\n    public function bindAll($v)\n    {\n        return $this->pdo->prepare($v);\n    }\n}\n")},
	}
}

func runFixes(t *testing.T, in Input, mode string, answers ...string) (*fixFake, *Result) {
	t.Helper()
	fake := &fixFake{answers: answers}
	fake.review = func(llm.Request) (string, error) { return `{"files":[],"comments":[]}`, nil }
	fake.summary = `{"summary":"s","cohorts":[],"effort":1,"scores":{"quality":90,"security":95,"maintainability":90},"score_reasons":{}}`
	lim := limits()
	lim.VerifyCanDrop = mode
	res, err := (&Engine{LLM: fake, Limits: lim, Logger: quiet}).Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return fake, res
}

// Issue #169: a critical finding on the first line of a query, fixed further
// down, its thread resolved.
func TestFixNearTheFinding(t *testing.T) {
	in := fixInput(t)
	fake, res := runFixes(t, in, "", fixAnswer("fixed", "id = ?", "0.95", ""))
	if len(fake.prompts) != 1 || !strings.Contains(fake.prompts[0], "is put into the query") || !strings.Contains(fake.prompts[0], "+ |             AND id = ?") {
		t.Fatalf("prompts: %q", fake.prompts)
	}
	if p := res.Previous; p.Fixed != 1 || p.Dismissed+p.StillOpen != 0 || len(res.Carried)+len(res.open) != 0 {
		t.Errorf("previous %+v, carried %+v", p, res.Carried)
	}
	if res.Scores.Security != 95 || len(res.ScoreChanges) != 1 || res.ScoreChanges[0].Reason != "1 finding(s) fixed" {
		t.Errorf("scores %+v %+v", res.Scores, res.ScoreChanges)
	}
	if body := SummaryMarkdown(res, SummaryOptions{}); !strings.Contains(body, "- Fixed: SQL injection in find (critical, `app/Repo.php:5`). The id is bound now.") {
		t.Errorf("summary:\n%s", body)
	}
	if in.PrevFindings[0].Changed {
		t.Error("the caller's findings were changed")
	}
}

func TestUnconfirmedFixKeepsTheFinding(t *testing.T) {
	for name, c := range map[string]struct {
		answer, verdict, checkFrom, says string
	}{
		"still there":     {fixAnswer("still_there", "", "0.9", ""), "still_there", "", "- Still there: "},
		"unclear":         {fixAnswer("unclear", "", "0.9", ""), "unclear", "", "- Kept, the fix couldn't be confirmed: "},
		"not sure enough": {fixAnswer("fixed", "id = ?", "0.6", ""), "fixed", "", "- Kept, the fix couldn't be confirmed: "},
		"no evidence":     {fixAnswer("fixed", "", "1", ""), "fixed", "", "- Kept, the fix couldn't be confirmed: "},
		"failed":          {"", "", "old", "- Not checked, the next review tries again: "},
		"no answer":       {`{"checks":[]}`, "", "old", "- Not checked, the next review tries again: "},
	} {
		t.Run(name, func(t *testing.T) {
			_, res := runFixes(t, fixInput(t), "", c.answer)
			if len(res.FixChecks) != 1 || res.FixChecks[0].Fixed || res.FixChecks[0].Verdict != c.verdict {
				t.Fatalf("checks: %+v", res.FixChecks)
			}
			if len(res.Carried) != 1 || res.Previous.Dismissed != 1 || res.Scores.Security > 40 {
				t.Errorf("carried %+v, previous %+v, scores %+v", res.Carried, res.Previous, res.Scores)
			}
			if len(res.open) != 1 || res.open[0].CheckFrom != c.checkFrom || res.open[0].Near != "" {
				t.Errorf("state: %+v", res.open)
			}
			body := SummaryMarkdown(res, SummaryOptions{})
			if !strings.Contains(body, c.says) || !strings.Contains(body, "To clear one, change the code it is about, or ask for a full review") {
				t.Errorf("summary:\n%s", body)
			}
		})
	}
}

func TestFixCheckLooksUpCode(t *testing.T) {
	fake, res := runFixes(t, fixInput(t), "", fixAnswer("unclear", "", "0.9", `"bindAll"`), fixAnswer("fixed", "bindAll", "0.9", ""))
	if len(fake.prompts) != 2 || !strings.Contains(fake.prompts[1], "$this->pdo->prepare($v)") || res.Previous.Fixed != 1 {
		t.Errorf("%d calls, %+v", len(fake.prompts), res.FixChecks)
	}
}

func TestNoFixCheck(t *testing.T) {
	yes := fixAnswer("fixed", "id = ?", "1", "")
	same := fixInput(t)
	same.PrevFindings[0].Near, same.PrevFindings[0].CheckFrom = "", ""
	if fake, res := runFixes(t, same, "", yes); len(fake.prompts) != 0 || len(res.Carried) != 1 {
		t.Errorf("nothing changed near it: %d calls", len(fake.prompts))
	}
	// The operator doesn't let a model clear major findings.
	if fake, res := runFixes(t, fixInput(t), "minor", yes); len(fake.prompts) != 0 || len(res.Carried) != 1 || res.open[0].CheckFrom != "" {
		t.Errorf("verify_can_drop minor: %d calls, %+v", len(fake.prompts), res.open)
	}
}

// The check failed at the last review; the same commit is reviewed again,
// with nothing left to review.
func TestFixCheckAgainOnTheSameCommit(t *testing.T) {
	in := fixInput(t)
	in.PrevScoresSHA, in.OnlyPaths = "new", map[string]bool{}
	fake, res := runFixes(t, in, "", fixAnswer("fixed", "id = ?", "0.95", ""))
	if len(fake.prompts) != 1 || len(res.Reviewed) != 0 || res.Previous.Fixed != 1 || res.Scores == nil || res.Scores.Security <= 40 || res.Scores.Quality != 90 {
		t.Errorf("%d calls, previous %+v, scores %+v", len(fake.prompts), res.Previous, res.Scores)
	}
}
