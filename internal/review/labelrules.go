package review

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/internal/llm"
)

// Label rules (issue #89): labels.require pairs a label with companions
// ("type::bug" with one "bug::*"). The prompt states the rules, but they
// are enforced here: an answer that breaks one is asked for once more, and
// what still breaks it is left out.

// Rules that leave a label out (LabelSkip.Rule).
const (
	LabelNotAllowed       = "not_allowed"
	LabelDenied           = "denied"
	LabelScopeTaken       = "scope_taken"
	LabelSetByPerson      = "set_by_person"
	LabelCompanionMissing = "companion_missing"
	LabelOverLimit        = "over_limit"
	LabelRemovedByPerson  = "removed_by_person"
)

// labelSet are the labels around a pick: the other picks and a person's.
type labelSet []string

func (s labelSet) has(pattern string) bool {
	for _, n := range s {
		if config.LabelGlob(pattern, n) {
			return true
		}
	}
	return false
}

// around is every label next to picks[i]: a person's and the other picks
// (only those that will be set, with setOnly).
func around(picks []LabelPick, i int, person []string, setOnly bool) labelSet {
	out := append(labelSet{}, person...)
	for j, p := range picks {
		if j != i && (!setOnly || !p.SuggestOnly) {
			out = append(out, p.Name)
		}
	}
	return out
}

func patternList(patterns []string) string {
	out := make([]string, len(patterns))
	for i, p := range patterns {
		out[i] = "`" + strings.ReplaceAll(strings.TrimSpace(p), "`", "'") + "`"
	}
	return strings.Join(out, " or ")
}

// missingCompanion says what name lacks among others: a companion it
// needs, or the label it is a companion of. pattern is the companion
// missing ("" when it is the parent); reason is "" when nothing is.
func missingCompanion(rules []config.LabelRule, name string, others labelSet) (pattern, reason string) {
	var parents []string
	paired := false
	for _, r := range rules {
		if config.LabelGlob(r.Parent, name) {
			for _, c := range r.Companions {
				if !others.has(c) {
					return c, "needs a " + patternList([]string{c}) + " label with it"
				}
			}
		}
		if config.LabelGlobAny(r.Companions, name) {
			parents = append(parents, r.Parent)
			paired = paired || others.has(r.Parent)
		}
	}
	if len(parents) > 0 && !paired {
		return "", "goes only with " + patternList(parents)
	}
	return "", ""
}

// extraCompanion is the companion pattern that picks[i] matches and that
// an earlier pick or a person's label already fills ("" without one).
func extraCompanion(rules []config.LabelRule, picks []LabelPick, i int, person []string) string {
	all, earlier := around(picks, i, person, false), around(picks[:i], -1, person, false)
	for _, r := range rules {
		if !all.has(r.Parent) || config.LabelGlob(r.Parent, picks[i].Name) {
			continue
		}
		for _, c := range r.Companions {
			if !config.LabelGlob(c, picks[i].Name) {
				continue
			}
			for _, n := range earlier {
				if config.LabelGlob(c, n) && !config.LabelGlob(r.Parent, n) {
					return c
				}
			}
		}
	}
	return ""
}

// pairLabels leaves out picks that break a require rule. Leaving one out
// can break another's pair, so it repeats until every pick is whole.
func pairLabels(rules []config.LabelRule, picks []LabelPick, person []string) (out []LabelPick, skipped []LabelSkip) {
	out = append(out, picks...)
	for i := 0; i < len(out); {
		skip := LabelSkip{Label: out[i].Name}
		if c := extraCompanion(rules, out, i, person); c != "" {
			skip.Rule, skip.Reason = LabelScopeTaken, "only one "+patternList([]string{c})+" label"
		} else if _, reason := missingCompanion(rules, out[i].Name, around(out, i, person, false)); reason != "" {
			skip.Rule, skip.Reason = LabelCompanionMissing, reason
		} else {
			i++
			continue
		}
		skipped = append(skipped, skip)
		out = append(out[:i:i], out[i+1:]...)
		i = 0
	}
	return out, skipped
}

// brokenPairs names the rules an answer breaks that another answer could
// keep. A companion no candidate can fill isn't worth asking about.
func brokenPairs(rules []config.LabelRule, picks []LabelPick, person []string, cands []labelCandidate) []string {
	var out []string
	for i, p := range picks {
		pattern, reason := missingCompanion(rules, p.Name, around(picks, i, person, false))
		if reason == "" {
			continue
		}
		possible := pattern == ""
		for _, c := range cands {
			possible = possible || (config.LabelGlob(pattern, c.Name) && c.Name != p.Name)
		}
		if possible {
			out = append(out, "`"+p.Name+"` "+reason)
		}
	}
	return out
}

// demoteHalfPairs makes a pick suggest-only when its companion (or the
// label it goes with) will only be suggested, so apply never sets half a
// pair. A label already on the PR or issue stays as it is.
func demoteHalfPairs(rules []config.LabelRule, picks []LabelPick, person, current []string) {
	for again := len(rules) > 0; again; {
		again = false
		for i := range picks {
			if picks[i].SuggestOnly || contains(current, picks[i].Name) {
				continue
			}
			if _, reason := missingCompanion(rules, picks[i].Name, around(picks, i, person, true)); reason != "" {
				picks[i].SuggestOnly, again = true, true
			}
		}
	}
}

// KeepPairs drops from add the labels whose pair won't be set after some
// picks became suggest-only (a person had removed them).
func KeepPairs(lc config.Labels, lr *LabelResult, li *LabelInput, add []string) []string {
	demoteHalfPairs(lc.Rules(), lr.Suggested, personLabels(li), li.Current)
	var out []string
	for _, l := range add {
		for _, p := range lr.Suggested {
			if p.Name == l && !p.SuggestOnly {
				out = append(out, l)
			}
		}
	}
	return out
}

// LeftOutPairs are the skipped labels that lacked their counterpart: shown
// to people, and kept in the state for a re-run that reuses the picks.
func LeftOutPairs(lr *LabelResult) []LabelSkip {
	if lr == nil {
		return nil
	}
	var out []LabelSkip
	for _, s := range lr.Skipped {
		if s.Rule == LabelCompanionMissing && s.Label != "" {
			out = append(out, s)
		}
	}
	return out
}

// labelRulesPrompt states the require rules ("" without any).
func labelRulesPrompt(rules []config.LabelRule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nLabels that go together (* is any text):\n")
	for _, r := range rules {
		for _, c := range r.Companions {
			fmt.Fprintf(&b, "- with %s, also pick exactly one label matching %s\n", strings.TrimSpace(r.Parent), strings.TrimSpace(c))
		}
	}
	b.WriteString("Pick such a companion only together with the label it goes with. If no companion fits, leave out both.\n")
	return b.String()
}

// askLabels asks the model for labels and checks the answer, asking once
// more when it breaks a require rule. A failed second call is a warning
// and keeps the valid part of the first answer.
func (e *Engine) askLabels(ctx context.Context, system, prompt string, cands []labelCandidate, li *LabelInput, lc config.Labels, lr *LabelResult) (usage llm.Usage, warning, err error) {
	ask := func(step, content string) ([]LabelPick, error) {
		resp, err := complete(ctx, e.LLM, step, llm.Request{
			System:    system,
			Messages:  []llm.Message{{Role: llm.User, Content: content}},
			Schema:    labelSchema,
			MaxTokens: 1024,
		})
		if err != nil {
			return nil, err
		}
		usage = usage.Add(resp.Usage)
		var out struct {
			Labels []LabelPick `json:"labels"`
		}
		if err := json.Unmarshal(resp.JSON, &out); err != nil {
			return nil, err
		}
		return out.Labels, nil
	}
	picked, err := ask("labels", prompt)
	if err != nil {
		return usage, nil, err
	}
	var broken []string
	lr.Suggested, lr.Skipped, broken = filterLabels(picked, cands, li, lc)
	if len(broken) == 0 {
		return usage, nil, nil
	}
	lr.AskedAgain = true
	names := make([]string, 0, len(picked))
	for _, p := range picked {
		names = append(names, cleanLabel(p.Name, 60))
	}
	picked, err = ask("labels (rules)", prompt+"\nYou answered: "+strings.Join(names, ", ")+"\nThat breaks these rules:\n- "+
		strings.Join(broken, "\n- ")+"\nAnswer again with the complete list of labels, keeping every rule.\n")
	if err != nil {
		return usage, fmt.Errorf("asking again for %s: %w", strings.Join(broken, "; "), err), nil
	}
	lr.Suggested, lr.Skipped, _ = filterLabels(picked, cands, li, lc)
	return usage, nil, nil
}

// reuseLabels keeps the last run's picks, checked against today's rules,
// and what it left out for lack of a counterpart.
func reuseLabels(cands []labelCandidate, li *LabelInput, lc config.Labels, lr *LabelResult) {
	lr.Reused = true
	lr.Suggested, lr.Skipped, _ = filterLabels(li.Prev, cands, li, lc)
	seen := map[string]bool{}
	for _, p := range lr.Suggested {
		seen[p.Name] = true
	}
	for _, s := range lr.Skipped {
		seen[s.Label] = true
	}
	for _, s := range li.PrevLeftOut {
		if !seen[s.Label] {
			lr.Skipped = append(lr.Skipped, s)
		}
	}
}
