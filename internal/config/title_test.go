package config

import (
	"strings"
	"testing"
)

func TestTitleConfig(t *testing.T) {
	var defaults RepoConfig
	defaults.fillDefaults()
	if m := defaults.Title.ModeFor("main"); m != TitleSuggest {
		t.Errorf("default mode %q", m)
	}
	rc, err := ParseRepoConfig([]byte("title:\n  mode: apply\n  base_branches: [main, \"release/*\", \"!release/old\"]\n  ticket_from_branch: true\n"), defaults)
	if err != nil {
		t.Fatal(err)
	}
	for b, want := range map[string]string{"main": TitleApply, "release/1": TitleApply, "release/old": TitleOff, "staging": TitleOff} {
		if m := rc.Title.ModeFor(b); m != want {
			t.Errorf("%s: %q, want %q", b, m, want)
		}
	}
	if rc.Title.TicketPattern != DefaultTicketPattern {
		t.Errorf("pattern %q", rc.Title.TicketPattern)
	}

	// The console's fields win; what it leaves out stays.
	rc.AutoTitleInstructions = "from the repository"
	ov := &Overrides{Title: &Title{Mode: "off"}, AutoTitleInstructions: "from the console"}
	if err := ov.Validate(nil); err != nil {
		t.Fatal(err)
	}
	ov.Apply(&rc)
	if rc.Title.Mode != TitleOff || len(rc.Title.BaseBranches) != 3 || !*rc.Title.TicketFromBranch || rc.AutoTitleInstructions != "from the console" {
		t.Errorf("overrides: %+v", rc.Title)
	}
	// Only an exclusion: every other branch counts.
	if m := (Title{Mode: TitleApply, BaseBranches: []string{"!staging*"}}).ModeFor("main"); m != TitleApply {
		t.Errorf("exclusion only: %q", m)
	}
}

func TestTitleConfigErrors(t *testing.T) {
	for in, want := range map[string]string{"{mode: always}": "title.mode", `{ticket_pattern: "("}`: "title.ticket_pattern", `{ticket_pattern: "x*"}`: "empty text"} {
		if _, err := ParseRepoConfig([]byte("title: "+in), RepoConfig{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
		if _, err := Strict("x", []byte("model: ollama/q\nreview:\n  defaults:\n    title: "+in)); err == nil || !strings.Contains(err.Error(), "review.defaults."+strings.Split(want, " ")[0]) && !strings.Contains(err.Error(), want) {
			t.Errorf("operator %s: %v", in, err)
		}
	}
	if err := (&Overrides{Title: &Title{Mode: "x"}}).Validate(nil); err == nil {
		t.Error("overrides: a wrong mode must be rejected")
	}
}

func TestTickets(t *testing.T) {
	for _, c := range []struct{ pattern, in, want string }{
		{"", "ABC-123: fix, see PAY2-7", "ABC-123,PAY2-7"},
		{"", "feature/ABC-123-login", "ABC-123"},
		{"", "use SHA-256 and UTF-8 (CVE-2026-1234)", ""},
		{"", "abc-123 aABC-1", ""},
		{"(?i)[a-z]+-\\d+", "abc-123", "abc-123"},
		{"#\\d+", "fix #12", "#12"},
		{"none", "ABC-123", ""},
	} {
		var got []string
		for _, m := range (Title{TicketPattern: c.pattern}).Tickets(c.in) {
			got = append(got, c.in[m[0]:m[1]])
		}
		if s := strings.Join(got, ","); s != c.want {
			t.Errorf("%q in %q: %q, want %q", c.pattern, c.in, s, c.want)
		}
	}
}
