package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
)

func TestDecodeAnswer(t *testing.T) {
	one := `[{"path":"a.go","start_line":3,"end_line":"4","severity":"major","title":"t","confidence":0.9}]`
	quoted, _ := json.Marshal(one)
	for _, tc := range []struct {
		name, raw string
		comments  int
		fails     bool
	}{
		{"as asked", `{"files":[],"comments":` + one + `}`, 1, false},
		{"list as text", `{"files":"[]","comments":` + string(quoted) + `}`, 1, false},
		{"empty text", `{"files":[],"comments":""}`, 0, false},
		{"object as text", `{"comments":["{\"path\":\"a.go\",\"start_line\":3}"]}`, 1, false},
		{"text that is no list", `{"files":[],"comments":"no problems found"}`, 0, true},
		{"list of the wrong things", `{"files":[],"comments":[1]}`, 0, true},
		{"only one comment of a bare list", `{"path":"a.go","title":"t"}`, 0, true},
	} {
		var out reviewOutput
		err := decodeAnswer([]byte(tc.raw), reviewSchema, &out)
		if (err != nil) != tc.fails || len(out.Comments) != tc.comments {
			t.Errorf("%s: err=%v out=%+v", tc.name, err, out)
		}
		if tc.comments == 1 && (out.Comments[0].Path != "a.go" || out.Comments[0].StartLine != 3) {
			t.Errorf("%s: %+v", tc.name, out.Comments[0])
		}
	}
}

type scriptedAnswers struct {
	give []any // string: JSON, error: failure
	reqs []llm.Request
}

func (a *scriptedAnswers) Name() string { return "scripted" }

func (a *scriptedAnswers) Complete(_ context.Context, req llm.Request) (*llm.Response, error) {
	a.reqs = append(a.reqs, req)
	g := a.give[len(a.reqs)-1]
	if err, ok := g.(error); ok {
		return nil, err
	}
	return &llm.Response{JSON: json.RawMessage(g.(string)), Usage: llm.Usage{InputTokens: 10}}, nil
}

func TestCompleteJSONAsksAgain(t *testing.T) {
	bad, good := `{"files":[],"comments":"none"}`, `{"files":[{"path":"a.go","summary":"s"}],"comments":[]}`
	down := errors.New("down")
	for _, tc := range []struct {
		name  string
		give  []any
		input int
		err   bool
	}{
		{"good answer", []any{good}, 10, false},
		{"bad answer, then good", []any{bad, good}, 20, false},
		{"no JSON, then good", []any{llm.ErrNoJSON, good}, 10, false},
		{"bad twice", []any{bad, bad}, 20, true},
		{"bad, then down", []any{bad, down}, 10, true},
		{"other failures aren't asked again", []any{down}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &scriptedAnswers{give: tc.give}
			log := &callLog{}
			var out reviewOutput
			req := llm.Request{Prefix: "PR", Messages: []llm.Message{{Role: llm.User, Content: "review"}}, Schema: reviewSchema}
			resp, err := completeJSON(withCallLog(context.Background(), log), c, "review batch 1", req, &out)
			input := 0
			if resp != nil {
				input = resp.Usage.InputTokens
			}
			if (err != nil) != tc.err || input != tc.input || len(c.reqs) != len(tc.give) || (!tc.err && len(out.Files) != 1) {
				t.Errorf("err=%v input=%d calls=%d out=%+v", err, input, len(c.reqs), out)
			}
			if len(c.reqs) == 2 {
				again := c.reqs[1]
				if again.Prefix != "PR" || !strings.HasPrefix(again.Messages[0].Content, "review\n\nYour previous answer") || req.Messages[0].Content != "review" {
					t.Errorf("again = %+v", again)
				}
			}
			if u := StepUsages(log.calls); len(u) != 1 {
				t.Errorf("both calls belong to one step: %+v", u)
			}
		})
	}
}
