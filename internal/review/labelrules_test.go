package review

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

var ruleLabels = []vcs.Label{
	{Name: "type::bug"}, {Name: "type::feature"}, {Name: "type::maintenance"}, {Name: "type::ignore"},
	{Name: "bug::performance"}, {Name: "bug::logic"}, {Name: "maintenance::deps"}, {Name: "backend"}, {Name: "docs"},
}

func ruleConfig() config.Labels {
	return config.Labels{
		Mode: config.LabelsApply, Allow: []string{"type::*", "bug::*", "maintenance::*", "backend", "docs"},
		Deny:    []string{"type::ignore"},
		Require: map[string][]string{"type::bug": {"bug::*"}, "type::maintenance": {"maintenance::*"}},
	}
}

func picks(names ...string) []LabelPick {
	var out []LabelPick
	for _, n := range names {
		out = append(out, LabelPick{Name: n})
	}
	return out
}

func pickNames(p []LabelPick, suggestOnly bool) string {
	var out []string
	for _, l := range p {
		if l.SuggestOnly == suggestOnly {
			out = append(out, l.Name)
		}
	}
	return strings.Join(out, ",")
}

func TestLabelRules(t *testing.T) {
	for _, c := range []struct {
		name    string
		picked  string
		li      LabelInput
		edit    func(*config.Labels)
		want    string // set
		suggest string // suggest-only
		skipped string // label=rule
		ask     bool
	}{
		{name: "whole pair", picked: "type::bug,bug::logic,backend", want: "type::bug,bug::logic,backend"},
		{name: "companion first", picked: "bug::logic,type::bug", want: "bug::logic,type::bug"},
		{name: "no companion", picked: "type::bug,backend", want: "backend", skipped: "type::bug=companion_missing", ask: true},
		{name: "another type's companion", picked: "type::feature,bug::performance", want: "type::feature", skipped: "bug::performance=companion_missing", ask: true},
		{name: "crossed pair", picked: "type::bug,maintenance::deps", skipped: "type::bug=companion_missing,maintenance::deps=companion_missing", ask: true},
		{name: "denied", picked: "Type::Ignore,made-up,backend", want: "backend", skipped: "Type::Ignore=denied,made-up=not_allowed"},
		{name: "two of a scope", picked: "type::bug,bug::logic,bug::performance", want: "type::bug,bug::logic", skipped: "bug::performance=scope_taken"},
		{name: "a person's parent", picked: "bug::logic", li: LabelInput{Current: []string{"type::bug"}}, want: "bug::logic"},
		{name: "a person's companion", picked: "type::bug", li: LabelInput{Current: []string{"bug::logic"}}, want: "type::bug"},
		{name: "a person's other type", picked: "type::bug,bug::logic", li: LabelInput{Current: []string{"type::feature"}}, skipped: "type::bug=set_by_person,bug::logic=companion_missing", ask: true},
		{name: "the bot's own label isn't a person's", picked: "bug::logic", li: LabelInput{Current: []string{"type::bug"}, BotAdded: []string{"type::bug"}}, skipped: "bug::logic=companion_missing", ask: true},
		{name: "the limit doesn't split a pair", picked: "backend,type::bug,bug::logic", edit: func(l *config.Labels) { l.Max = 2 }, want: "backend", skipped: "bug::logic=over_limit,type::bug=companion_missing"},
		{name: "suggest-only companion", picked: "type::bug,bug::logic,backend", edit: func(l *config.Labels) { l.SuggestOnly = []string{"bug::*"} }, want: "backend", suggest: "type::bug,bug::logic"},
		{name: "suggest-only parent", picked: "type::bug,bug::logic", edit: func(l *config.Labels) { l.SuggestOnly = []string{"type::*"} }, suggest: "type::bug,bug::logic"},
		{name: "no candidate companion: not asked again", picked: "type::bug", edit: func(l *config.Labels) { l.Require = map[string][]string{"type::bug": {"severity::*"}} }, skipped: "type::bug=companion_missing"},
		{name: "unscoped companions", picked: "type::feature,backend,docs", edit: func(l *config.Labels) { l.Require = map[string][]string{"type::f*": {"*c*"}} }, want: "type::feature,backend", skipped: "docs=scope_taken"},
		{name: "one missing breaks the other pair", picked: "type::bug,bug::logic", edit: func(l *config.Labels) {
			l.Require = map[string][]string{"type::bug": {"bug::*", "maintenance::*"}}
		}, skipped: "type::bug=companion_missing,bug::logic=companion_missing", ask: true},
		{name: "shared companion", picked: "type::feature,bug::logic", edit: func(l *config.Labels) {
			l.Require = map[string][]string{"type::bug": {"bug::*"}, "type::feature": {"bug::*"}}
		}, want: "type::feature,bug::logic"},
	} {
		t.Run(c.name, func(t *testing.T) {
			lc := ruleConfig()
			if c.edit != nil {
				c.edit(&lc)
			}
			got, skipped, broken := filterLabels(picks(strings.Split(c.picked, ",")...), labelCandidates(lc, ruleLabels), &c.li, lc)
			var sk []string
			for _, s := range skipped {
				sk = append(sk, s.Label+"="+s.Rule)
				if s.Reason == "" {
					t.Errorf("%s has no reason", s.Label)
				}
			}
			if pickNames(got, false) != c.want || pickNames(got, true) != c.suggest || strings.Join(sk, ",") != c.skipped || (len(broken) > 0) != c.ask {
				t.Errorf("set %q suggest %q skipped %q broken %q", pickNames(got, false), pickNames(got, true), sk, broken)
			}
		})
	}
	for _, c := range labelCandidates(ruleConfig(), ruleLabels) {
		if c.Name == "type::ignore" {
			t.Error("a denied label is a candidate")
		}
	}
}

// answers replies to the label calls in turn and records the prompts.
type answers struct {
	*scripted
	replies []any // string or error
	prompts []string
}

func (a *answers) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	if req.Schema != labelSchema {
		return a.scripted.Complete(ctx, req)
	}
	a.prompts = append(a.prompts, req.Messages[0].Content)
	switch r := a.replies[len(a.prompts)-1].(type) {
	case error:
		return nil, r
	default:
		return &llm.Response{JSON: json.RawMessage(r.(string)), Usage: llm.Usage{InputTokens: 100}}, nil
	}
}

func TestLabelsAskedAgain(t *testing.T) {
	broken := `{"labels":[{"name":"type::bug","reason":"crash"},{"name":"backend","reason":"server"}]}`
	run := func(t *testing.T, replies ...any) (*answers, *Result, Input) {
		a := &answers{scripted: labelReviewFake("", nil).scripted, replies: replies}
		rc := defaults()
		rc.Labels = ruleConfig()
		in := Input{PR: &vcs.PR{HeadSHA: "h1"}, Files: testFiles(t), Repo: rc, Labels: &LabelInput{Available: ruleLabels, Current: []string{"docs"}, CanApply: true}}
		res, err := (&Engine{LLM: a, Limits: limits(), Logger: quiet}).Run(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		return a, res, in
	}

	a, res, _ := run(t, broken, `{"labels":[{"name":"type::bug","reason":"crash"},{"name":"bug::logic","reason":"nil"}]}`)
	if pickNames(res.Labels.Suggested, false) != "type::bug,bug::logic" || !res.Labels.AskedAgain || len(res.Labels.Skipped) != 0 || res.LabelsUsage.InputTokens != 200 {
		t.Errorf("fixed: %+v usage %+v", res.Labels, res.LabelsUsage)
	}
	if !strings.Contains(a.prompts[0], "- with type::bug, also pick exactly one label matching bug::*") || !strings.Contains(a.prompts[0], "count for these rules): docs") || strings.Contains(a.prompts[0], "type::ignore") {
		t.Errorf("first prompt:\n%s", a.prompts[0])
	}
	if !strings.Contains(a.prompts[1], "You answered: type::bug, backend") || !strings.Contains(a.prompts[1], "`type::bug` needs a `bug::*` label with it") {
		t.Errorf("second prompt:\n%s", a.prompts[1])
	}

	// Still broken: only twice, the valid part stays, the rest is shown and
	// survives a re-run on the same commit without a call.
	a, res, in := run(t, broken, broken)
	if len(a.prompts) != 2 || pickNames(res.Labels.Suggested, false) != "backend" || len(LeftOutPairs(res.Labels)) != 1 {
		t.Errorf("still broken: %d calls %+v", len(a.prompts), res.Labels)
	}
	line := "**Left out:** `type::bug` (needs a `bug::*` label with it)"
	if body := SummaryMarkdown(res, SummaryOptions{}); !strings.Contains(body, line) {
		t.Errorf("summary:\n%s", body)
	}
	in.Labels.Prev, in.Labels.PrevLeftOut, in.Labels.PrevSHA = res.Labels.Suggested, LeftOutPairs(res.Labels), "h1"
	none := &answers{scripted: labelReviewFake("", nil).scripted}
	res, _ = (&Engine{LLM: none, Limits: limits(), Logger: quiet}).Run(context.Background(), in)
	if len(none.prompts) != 0 || !res.Labels.Reused || !strings.Contains(labelsLine(res.Labels), line) {
		t.Errorf("re-run: %+v", res.Labels)
	}

	// The second call fails: the first answer's valid part and a warning.
	_, res, _ = run(t, broken, errors.New("overloaded"))
	if pickNames(res.Labels.Suggested, false) != "backend" || !strings.Contains(strings.Join(res.Errors, " "), "overloaded") {
		t.Errorf("second call failed: %+v %v", res.Labels, res.Errors)
	}
}

func TestIssueCoveredWithRules(t *testing.T) {
	lc := ruleConfig()
	lc.Allow = []string{"type::*", "bug::*", "maintenance::*"}
	cands := labelCandidates(lc, ruleLabels)
	if !issueCovered(cands, []string{"type::bug", "bug::logic"}, lc.Rules()) {
		t.Error("maintenance::* can't be picked next to type::bug")
	}
	if !issueCovered(cands, []string{"type::feature"}, lc.Rules()) {
		t.Error("no companion goes with type::feature")
	}
	if issueCovered(cands, []string{"type::bug"}, lc.Rules()) || issueCovered(cands, []string{"bug::logic"}, lc.Rules()) {
		t.Error("the other half of the pair is open")
	}
	is := &vcs.Issue{Title: "a"}
	h := issueInputHash(is, cands, lc)
	lc.Require = nil
	if h == issueInputHash(is, cands, lc) {
		t.Error("hash ignores the rules")
	}
}
