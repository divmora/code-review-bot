package review

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/divmora/code-review-bot/internal/llm"
	"github.com/divmora/code-review-bot/pkg/vcs"
)

// slowSearch takes some time for each search, or fails.
type slowSearch struct {
	MapSearch
	takes    time.Duration
	err      error
	searches *int
}

func (s slowSearch) GrepWords(ctx context.Context, words []string, fold bool, each func(Match) bool) error {
	if s.searches != nil {
		*s.searches++
	}
	if s.err != nil {
		return s.err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(s.takes):
	}
	return s.MapSearch.GrepWords(ctx, words, fold, each)
}

// twoUpgrades upgrades jquery and laravel, each in its own manifest.
func twoUpgrades(t *testing.T, s CodeSearch) Input {
	in := upgradeInput(t, nil)
	in.Files = append(in.Files, laravelInput(t, "^10.0", nil).Files...)
	in.Search = s
	return in
}

var twoUpgradesRepo = MapSearch{"a.js": []byte("x.andSelf();\n"), "b.php": []byte("<?php\nDB::select(DB::raw('x'));\n")}

// Issue #146: 30 seconds for all lookups together left most of the second
// library's undone.
func TestUpgradeTimeLimitPerLibrary(t *testing.T) {
	for _, c := range []struct {
		name               string
		takes              time.Duration
		err                error
		jqNote, laraNote   string
		jqDone, laraDone   int
		jqFound, laraFound string
	}{
		{name: "slow but done", takes: 20 * time.Second, jqDone: 3, laraDone: 14, jqFound: "andSelf a.js:1", laraFound: "DB::select(DB::raw()) b.php:2"},
		{name: "too slow", takes: time.Minute, jqNote: "3 of 3 lookups not done: time limit, left for the next review", laraNote: "14 of 14 lookups not done: time limit, left for the next review"},
		{name: "fails", err: errors.New("no git"), jqNote: "3 of 3 lookups not done: the search failed, left for the next review", laraNote: "14 of 14 lookups not done: the search failed, left for the next review"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in := twoUpgrades(t, slowSearch{MapSearch: twoUpgradesRepo, takes: c.takes, err: c.err})
				l := xfLimits()
				res, err := (&Engine{LLM: &upgradeLLM{answer: `{"libraries":[]}`}, Limits: l, Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
				if err != nil || len(res.Upgrades) != 2 {
					t.Fatalf("%v, %+v", err, res)
				}
				jq, lara := res.Upgrades[0], res.Upgrades[1]
				if jq.Note != c.jqNote || lara.Note != c.laraNote || jq.LookedUp != c.jqDone || lara.ChangedLookedUp != c.laraDone ||
					jq.NotDone != 3-c.jqDone || lara.NotDone != 14-c.laraDone {
					t.Errorf("jquery %+v\nlaravel %+v", jq, lara)
				}
				if usesOf(jq.StillUsed) != c.jqFound || usesOf(lara.ChangedUsed) != c.laraFound {
					t.Errorf("found %q, %q", usesOf(jq.StillUsed), usesOf(lara.ChangedUsed))
				}
				if c.laraNote != "" && !strings.Contains(SummaryMarkdown(res, SummaryOptions{}), "`laravel/framework` ^9.0 → ^10.0: "+c.laraNote) {
					t.Errorf("summary:\n%s", SummaryMarkdown(res, SummaryOptions{}))
				}
			})
		})
	}
}

// reportingLLM finds a problem on the upgrade line of composer.json.
type reportingLLM struct{ upgradeLLM }

func (r *reportingLLM) Complete(ctx context.Context, req llm.Request) (*llm.Response, error) {
	resp, err := r.upgradeLLM.Complete(ctx, req)
	if req.Schema == reviewSchema {
		resp.JSON = []byte(`{"files":[],"comments":[{"path":"composer.json","start_line":7,"end_line":7,"severity":"major","category":"bug","kind":"issue","title":"Laravel 10 upgrade breaks calls","body":"DB::select(DB::raw()) at b.php:2","confidence":0.9}]}`)
	}
	return resp, err
}

// stateAfter is what the next review gets from the summary.
func stateAfter(t *testing.T, res *Result, in *Input) {
	t.Helper()
	var st State
	body := SummaryMarkdown(res, SummaryOptions{})
	if err := json.Unmarshal(stateOf(t, body), &st); err != nil {
		t.Fatalf("%v in:\n%s", err, body)
	}
	var err error
	if in.PrevUpgrades, err = st.UndoneUpgrades(); err != nil {
		t.Fatal(err)
	}
	if in.PrevCovered, err = st.CoveredFiles(); err != nil {
		t.Fatal(err)
	}
}

func TestUndoneLookupsAreFinishedByTheNextReview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := func(m llm.Client, in Input) *Result {
			t.Helper()
			res, err := (&Engine{LLM: m, Limits: xfLimits(), Logger: quiet, FindingsOnly: true}).Run(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		first := twoUpgrades(t, slowSearch{MapSearch: twoUpgradesRepo, takes: time.Minute})
		next := twoUpgrades(t, nil)
		stateAfter(t, run(&upgradeLLM{answer: `{"libraries":[{"library":"jquery","removed":[{"name":".live"}],"changed":[{"name":"$.parseJSON","pattern":"\\bparseJSON\\(\\)","change":"c","replacement":"r"}]}]}`}, first), &next)
		if len(next.PrevUpgrades) != 2 || len(next.PrevUpgrades[0].Names) != 5 {
			t.Fatalf("kept %+v", next.PrevUpgrades)
		}

		// The push changes another file. Only Laravel's calls are in the code.
		searches := 0
		next.Files = append(next.Files, patched(t, "c.go", "@@ -1 +1 @@\n-a\n+b\n"))
		next.OnlyPaths, next.IncrementalFrom = map[string]bool{"c.go": true}, "old"
		repo := maps.Clone(twoUpgradesRepo)
		delete(repo, "a.js")
		next.Search = slowSearch{MapSearch: repo, searches: &searches}
		// The first review commented on the same line, about something else.
		next.Existing = []vcs.PostedComment{{Path: "composer.json", Line: 7, Title: "Laravel 10 upgrade breaks calls"}}
		m := &reportingLLM{}
		res := run(m, next)
		if m.prompt(upgradeSchema) != "" {
			t.Error("the model was asked for the list again")
		}
		if !slices.Equal(res.Reviewed, []string{"composer.json", "c.go"}) || !slices.Equal(res.Unchanged, []string{"package.json"}) || next.OnlyPaths["composer.json"] {
			t.Errorf("reviewed %v, unchanged %v, only %v", res.Reviewed, res.Unchanged, next.OnlyPaths)
		}
		if p := m.prompt(reviewSchema); !strings.Contains(p, `<changed_call name="DB::select(DB::raw())"`) {
			t.Errorf("prompt:\n%s", p)
		}
		if len(res.Upgrades) != 2 || res.Upgrades[0].LookedUp != 4 || res.Upgrades[0].ChangedLookedUp != 1 || res.Upgrades[1].Note != "only what the last review left" {
			t.Errorf("upgrades %+v", res.Upgrades)
		}
		if len(res.Findings) != 1 || len(res.Repeated) != 0 {
			t.Errorf("findings %+v, taken for posted %+v", res.Findings, res.Repeated)
		}

		// All done: the review after that doesn't look again, and the finding
		// is not posted twice.
		last := next
		stateAfter(t, res, &last)
		before := searches
		last.OnlyPaths = map[string]bool{"composer.json": true}
		if res := run(m, last); len(last.PrevUpgrades) != 0 || len(res.Findings) != 0 || len(res.Repeated) != 1 {
			t.Errorf("left %+v, findings %+v", last.PrevUpgrades, res.Findings)
		}
		last.OnlyPaths, searches = map[string]bool{}, before
		if res := run(m, last); len(res.Upgrades) != 0 || searches != before {
			t.Errorf("checked again: %+v", res.Upgrades)
		}

		// Without a checkout they stay for later; a changed upgrade drops them.
		next.Search, next.SearchNote = nil, "none"
		later := next
		stateAfter(t, run(m, next), &later)
		if len(later.PrevUpgrades) != 2 {
			t.Errorf("kept %+v", later.PrevUpgrades)
		}
		next.Search, next.Files = repo, slices.Clone(next.Files)
		next.Files[1] = laravelInput(t, "^11.0", nil).Files[0]
		if res := run(m, next); len(res.Upgrades) != 1 || res.Upgrades[0].Library != "jquery" {
			t.Errorf("upgrades %+v", res.Upgrades)
		}
	})
}

// One search for many names gives what a search for each would.
func TestGrepWordsInGitAndMemory(t *testing.T) {
	dir := t.TempDir()
	repo := MapSearch{
		"a.php": []byte("DB::Select(x);\nselectOne(y)\nselectOnes\n_select\nr\xc3\xa9select é select\nnothing\n"),
		"b.txt": []byte("cursor select\nCURSOR\n"),
	}
	for name, content := range repo {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"commit", "-qm", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	words := []string{"select", "selectOne", "cursor"}
	for _, fold := range []bool{false, true} {
		var got [2][]Match
		for i, s := range []CodeSearch{&GitSearch{Dir: dir, Rev: "HEAD"}, repo} {
			if err := s.GrepWords(context.Background(), words, fold, func(m Match) bool { got[i] = append(got[i], m); return true }); err != nil {
				t.Fatal(err)
			}
		}
		if want := map[bool]int{false: 3, true: 5}[fold]; !slices.Equal(got[0], got[1]) || len(got[0]) != want {
			t.Errorf("fold %v: git %v, memory %v", fold, got[0], got[1])
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	if err := (&GitSearch{Dir: dir}).GrepWords(ctx, words, false, func(Match) bool { return true }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v", err)
	}
}

func TestUndoneUpgradesUnreadable(t *testing.T) {
	if _, err := (&State{Upgrades: []byte("x")}).UndoneUpgrades(); err == nil {
		t.Error("no error")
	}
	u := UndoneLookups{Names: []undoneName{{Name: "a b"}, {Name: "good"}, {Name: "bad", Pattern: "("}}}
	if n := u.lookups(); len(n) != 1 || n[0].name != "good" {
		t.Errorf("got %+v", n)
	}
}
