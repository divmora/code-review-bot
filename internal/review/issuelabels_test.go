package review

import (
	"strings"
	"testing"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func TestIssueCovered(t *testing.T) {
	cands := []labelCandidate{{Label: vcs.Label{Name: "type::bug"}}, {Label: vcs.Label{Name: "type::feature"}}, {Label: vcs.Label{Name: "area::ui"}}}
	if issueCovered(cands, []string{"type::bug"}) {
		t.Error("area scope is open")
	}
	if !issueCovered(cands, []string{"type::feature", "area::ui"}) {
		t.Error("all scopes set")
	}
	if issueCovered(append(cands, labelCandidate{Label: vcs.Label{Name: "backend"}}), []string{"type::feature", "area::ui"}) {
		t.Error("an unscoped candidate is never covered")
	}
	if issueCovered(nil, nil) {
		t.Error("no candidates")
	}
}

func TestIssueInputHash(t *testing.T) {
	is := &vcs.Issue{Title: "a", Body: "b"}
	c := []labelCandidate{{Label: vcs.Label{Name: "x"}}, {Label: vcs.Label{Name: "y"}}}
	h := issueInputHash(is, c, "")
	if h != issueInputHash(is, []labelCandidate{c[1], c[0]}, "") {
		t.Error("order of candidates changed the hash")
	}
	if h == issueInputHash(&vcs.Issue{Title: "a", Body: "b2"}, c, "") || h == issueInputHash(is, c[:1], "") || h == issueInputHash(is, c, "i") {
		t.Error("hash ignores an input")
	}
}

func TestIssueLabelsComment(t *testing.T) {
	lr := &LabelResult{Mode: config.LabelsSuggest, Suggested: []LabelPick{{Name: "type::bug", Reason: "crash\non save"}}}
	body := IssueLabelsComment(lr, IssueLabelState{Input: "h"})
	if !strings.HasPrefix(body, vcs.IssueLabelsMarker+"\n") || !strings.Contains(body, "`type::bug` (crash on save)") || !strings.Contains(body, "<!-- codereview:state=") {
		t.Errorf("body:\n%s", body)
	}
	empty := IssueLabelsComment(&LabelResult{Mode: config.LabelsApply}, IssueLabelState{})
	if !strings.Contains(empty, "No project label fits") {
		t.Errorf("empty:\n%s", empty)
	}
}
