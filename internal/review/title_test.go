package review

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/divmora/code-review-bot/internal/config"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

func TestKeepTitleParts(t *testing.T) {
	yes := true
	const s = "feat(auth): add login"
	for _, c := range []struct {
		current, suggested, branch string
		fromBranch                 bool
		want                       string
	}{
		{"fix", s, "x", false, s},
		{"ABC-123", s, "x", false, "ABC-123 " + s},
		{"ABC-123: fix", s, "x", false, "ABC-123: " + s},
		{"[ABC-123] fix", s, "x", false, "[ABC-123] " + s},
		{"ABC-123 - fix", s, "x", false, "ABC-123 - " + s},
		{"ABC-123-fix-login", s, "x", false, "ABC-123 " + s},
		{"ABC-1, ABC-2: fix", s, "x", false, "ABC-1, ABC-2: " + s},
		{"fix login (ABC-123)", s, "x", false, s + " (ABC-123)"},
		{"fix(ABC-1): login ABC-2 ABC-1", s, "x", false, s + " (ABC-1, ABC-2)"},
		{"ABC-1: fix ABC-2", s, "x", false, "ABC-1: " + s + " (ABC-2)"},
		// The model kept it: not twice. ABC-1 isn't in ABC-12, though.
		{"ABC-1: fix", s + " ABC-1", "x", false, s + " ABC-1"},
		{"fix ABC-1", s + " ABC-12", "x", false, s + " ABC-12 (ABC-1)"},
		// The draft state is the current title's alone.
		{"Draft: fix", s, "x", false, "Draft: " + s},
		{"[draft] ABC-1: fix", "Draft: " + s, "x", false, "[draft] ABC-1: " + s},
		{"fix", "Draft: " + s, "x", false, s},
		{"Drafts: list them", s, "x", false, s},
		{"fix", s, "feature/ABC-9-login", false, s},
		{"fix", s, "feature/ABC-9-login", true, "ABC-9 " + s},
		{"ABC-1 fix", s, "feature/ABC-9-login", true, "ABC-1 " + s},
	} {
		tc := config.Title{}
		if c.fromBranch {
			tc.TicketFromBranch = &yes
		}
		got := KeepTitleParts(c.current, c.suggested, c.branch, tc)
		if got != c.want {
			t.Errorf("%q: %q, want %q", c.current, got, c.want)
		}
		if again := KeepTitleParts(c.current, got, c.branch, tc); again != got {
			t.Errorf("%q: a second time gives %q", c.current, again)
		}
	}
	long := KeepTitleParts("ABC-1: x", strings.Repeat("é", 300), "x", config.Title{})
	if n := utf8.RuneCountInString(long); n != maxTitle || !utf8.ValidString(long) {
		t.Errorf("long title: %d characters", n)
	}
}

func TestNewTitle(t *testing.T) {
	const good = "fix(auth): refuse expired tokens"
	apply := config.RepoConfig{Title: config.Title{Mode: config.TitleApply}, AutoReview: config.AutoReview{IgnoreTitleKeywords: []string{"WIP"}}}
	suggest := config.RepoConfig{Title: config.Title{Mode: config.TitleSuggest}}
	for _, c := range []struct {
		name, title, branch string
		accurate            bool
		rc                  config.RepoConfig
		set, was, next      string // title set before; title as reviewed ("" is title); suggestion ("" is good)
		want                string
	}{
		{"nothing said", "changes", "b", true, apply, "", "", "", good},
		{"only a key", "ABC-123", "b", true, apply, "", "", "", "ABC-123 " + good},
		{"draft", "Draft: Fix bug #12", "b", false, apply, "", "", "", "Draft: " + good},
		{"raw branch name", "fix_expired-tokens", "fix_expired-tokens", true, apply, "", "", "", good},
		{"branch name in words, wrong", "Feature/login page", "feature/login-page", false, apply, "", "", "", good},
		{"branch name in words, right", "Login page", "feature/login-page", true, apply, "", "", "", ""},
		{"branch may hold a key", "abc-123-login", "abc-123-login", false, apply, "", "", "", ""},
		{"worded differently", "Refuse old tokens", "b", false, apply, "", "", "", ""},
		{"a word that says something", "Fix login", "b", false, apply, "", "", "", ""},
		{"a standard isn't a key", "SHA-256", "b", false, apply, "", "", "", ""},
		{"WIP is a marker", "WIP", "b", false, apply, "", "", "", ""},
		{"would stop reviews", "fix", "b", false, apply, "", "", "fix: wipe the cache", ""},
		{"set before, then a person's", "fix", "b", false, apply, good, "", "", ""},
		{"changed during the review", "fix", "b", false, apply, "", "changes", "", ""},
		{"suggest", "fix", "b", false, suggest, "", "", "", ""},
		{"placeholder in suggest", "Draft: ABC-1 @CodeReview", "b", true, suggest, "", "", "", "Draft: ABC-1 " + good},
		{"placeholder after a set title", "@codereview", "b", true, apply, good, "x", "", good},
	} {
		was, next := c.title, good
		if c.was != "" {
			was = c.was
		}
		if c.next != "" {
			next = c.next
		}
		res := &Result{SuggestedTitle: next, TitleAccurate: c.accurate, Reviewed: []string{"a.go"}}
		ch := NewTitle(res, &vcs.PR{Title: was}, &vcs.PR{Title: c.title, HeadBranch: c.branch, BaseBranch: "main"}, c.rc, "@codereview", c.set)
		got := ""
		if ch != nil {
			got = ch.To
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	merged := &vcs.PR{Title: "fix", State: vcs.StateMerged}
	if NewTitle(&Result{SuggestedTitle: good, Reviewed: []string{"a.go"}}, merged, merged, apply, "", "") != nil {
		t.Error("a merged PR's title must stay")
	}
}
