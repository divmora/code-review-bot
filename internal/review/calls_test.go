package review

import (
	"testing"

	"github.com/divmora/code-review-bot/internal/llm"
)

func TestStepUsages(t *testing.T) {
	calls := []LLMCall{
		{Step: "review batch 1", InputTokens: 100, OutputTokens: 10, CacheReadTokens: 40, CacheWriteTokens: 5},
		{Step: "review batch 2 pass 2", InputTokens: 200, OutputTokens: 20, CacheReadTokens: 40},
		{Step: "verification", InputTokens: 50, OutputTokens: 5, CacheWriteTokens: 30},
		{Step: "walkthrough", InputTokens: 30, OutputTokens: 3},
	}
	got := StepUsages(calls)
	want := []StepUsage{
		{Step: "review", Calls: 2, Usage: llm.Usage{InputTokens: 300, OutputTokens: 30, CachedInputTokens: 80, CacheWriteInputTokens: 5}},
		{Step: "verification", Calls: 1, Usage: llm.Usage{InputTokens: 50, OutputTokens: 5, CacheWriteInputTokens: 30}},
		{Step: "walkthrough", Calls: 1, Usage: llm.Usage{InputTokens: 30, OutputTokens: 3}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("step %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if n := cacheNote(got[2].Usage); n != "" {
		t.Errorf("no cache use should add nothing, got %q", n)
	}
	if n := cacheNote(got[0].Usage); n != " (80 cache read, 5 cache write)" {
		t.Errorf("cacheNote = %q", n)
	}
}
