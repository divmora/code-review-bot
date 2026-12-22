package config

import (
	"strings"
	"testing"
)

func TestRepoConfigLabels(t *testing.T) {
	var d RepoConfig
	d.fillDefaults()
	rc, err := ParseRepoConfig(nil, d)
	if err != nil || rc.Labels.Mode != LabelsOff || rc.Labels.Max != 4 {
		t.Fatalf("defaults: %+v %v", rc.Labels, err)
	}
	yaml := "labels:\n  mode: Suggest\n  allow: [\"type::*\"]\n  suggest_only: [\"priority::*\"]\n  max: 3\n  instructions: be careful\n"
	if rc, err = ParseRepoConfig([]byte(yaml), d); err != nil || rc.Labels.Mode != LabelsSuggest || rc.Labels.Max != 3 || len(rc.Labels.Allow) != 1 || rc.Labels.Instructions != "be careful" {
		t.Fatalf("parsed: %+v %v", rc.Labels, err)
	}
	for _, bad := range []string{"labels:\n  mode: always\n", "labels:\n  max: 50\n"} {
		if _, err := ParseRepoConfig([]byte(bad), d); err == nil || !strings.Contains(err.Error(), "labels") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	ov := &Overrides{Labels: &Labels{Mode: LabelsApply, Allow: []string{"bug::*"}}}
	if err := ov.Validate(nil); err != nil {
		t.Fatal(err)
	}
	ov.Apply(&rc)
	if rc.Labels.Mode != LabelsApply || strings.Join(rc.Labels.Allow, ",") != "bug::*" || rc.Labels.SuggestOnly[0] != "priority::*" || rc.Labels.Max != 3 {
		t.Errorf("override keeps unset fields: %+v", rc.Labels)
	}
	if err := (&Overrides{Labels: &Labels{Mode: "maybe"}}).Validate(nil); err == nil {
		t.Error("invalid override mode")
	}
}

func TestLabelRulesConfig(t *testing.T) {
	var d RepoConfig
	d.fillDefaults()
	d.Labels.Deny = []string{"old"}
	rc, err := ParseRepoConfig([]byte("labels:\n  deny: [\"type::ignore\"]\n  require:\n    \"type::bug\": [\"bug::*\"]\n    \"a\": [\"b\"]\n"), d)
	if err != nil || strings.Join(rc.Labels.Deny, ",") != "type::ignore" {
		t.Fatalf("parsed: %+v %v", rc.Labels, err)
	}
	if r := rc.Labels.Rules(); len(r) != 2 || r[0].Parent != "a" || r[1].Companions[0] != "bug::*" {
		t.Errorf("rules: %+v", r)
	}
	for _, bad := range []string{"labels:\n  require: {\"type::bug\": []}\n", "labels:\n  require: {\"\": [\"x\"]}\n", "labels:\n  require: {\"a\": [\" \"]}\n"} {
		if _, err := ParseRepoConfig([]byte(bad), d); err == nil || !strings.Contains(err.Error(), "labels.require") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	// An override replaces a list as a whole; an empty one clears it.
	(&Overrides{Labels: &Labels{Deny: []string{}, Require: map[string][]string{"x": {"y"}}}}).Apply(&rc)
	if len(rc.Labels.Deny) != 0 || len(rc.Labels.Require) != 1 {
		t.Errorf("override: %+v", rc.Labels)
	}
	if _, err := Strict("t", []byte("model: openai:m\nreview:\n  defaults:\n    labels:\n      require: {\"type::bug\": []}\n")); err == nil || !strings.Contains(err.Error(), "review.defaults.labels.require") {
		t.Errorf("strict: %v", err)
	}
}

func TestLabelWarnings(t *testing.T) {
	project := []string{"type::bug", "type::feature", "bug::logic", "other"}
	for _, c := range []struct {
		name    string
		l       Labels
		project []string
		want    []string // a part of each warning
	}{
		{"no rules", Labels{Allow: []string{"nope"}}, project, nil},
		{"fine", Labels{Allow: []string{"type::*", "bug::*"}, Deny: []string{"type::feature"}, Require: map[string][]string{"type::bug": {"bug::*"}}}, project, nil},
		{"fine, unknown project", Labels{Allow: []string{"type::*", "bug::*"}, Deny: []string{"type::ignore"}, Require: map[string][]string{"type::bug": {"bug::*"}}}, nil, nil},
		{"deny removes all", Labels{Allow: []string{"type::*"}, Deny: []string{"type::bug", "type::f*"}}, project, []string{"deny removes every"}},
		{"deny covers all", Labels{Allow: []string{"type::*"}, Deny: []string{"T*"}}, nil, []string{"deny covers everything"}},
		{"unmatched", Labels{Allow: []string{"*"}, Require: map[string][]string{"typo": {"bug::*"}, "type::bug": {"bgu::*"}}}, project, []string{`"bgu::*" matches no project label`, `"typo" matches no project label`}},
		{"not allowed", Labels{Allow: []string{"type::*"}, Require: map[string][]string{"type::bug": {"bug::*"}}}, project, []string{`matching "bug::*" may be picked`}},
		{"not allowed, unknown project", Labels{Allow: []string{"type::*"}, Require: map[string][]string{"type::bug": {"bug::*"}}}, nil, []string{`matching "bug::*" may be picked`}},
		{"allow set elsewhere", Labels{Require: map[string][]string{"type::bug": {"bug::*"}}}, nil, nil},
		{"over max", Labels{Max: 1, Allow: []string{"*"}, Require: map[string][]string{"type::bug": {"bug::*"}}}, nil, []string{"over labels.max 1"}},
	} {
		got := c.l.Warnings(c.project)
		ok := len(got) == len(c.want)
		for i := range c.want {
			ok = ok && strings.Contains(got[i], c.want[i])
		}
		if !ok {
			t.Errorf("%s: %q", c.name, got)
		}
	}
}

func TestGlobCompare(t *testing.T) {
	for _, c := range []struct {
		a, b            string
		overlap, covers bool
	}{
		{"type::*", "type::bug", true, true}, {"type::bug", "type::*", true, false}, {"type::*", "bug::*", false, false},
		{"a*c", "ab*", true, false}, {"?", "*", true, false}, {"*", "a?b*", true, true}, {"a?", "aB", true, true}, {"", "a", false, false},
	} {
		if globsOverlap(c.a, c.b) != c.overlap || globsOverlap(c.b, c.a) != c.overlap || globCovers(c.a, c.b) != c.covers {
			t.Errorf("%s ~ %s: overlap %v covers %v", c.a, c.b, globsOverlap(c.a, c.b), globCovers(c.a, c.b))
		}
	}
}
