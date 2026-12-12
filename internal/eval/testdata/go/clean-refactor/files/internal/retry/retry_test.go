package retry

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	for attempt, want := range []time.Duration{
		100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond,
		800 * time.Millisecond, 1600 * time.Millisecond, 3200 * time.Millisecond,
		5 * time.Second, 5 * time.Second,
	} {
		if got := backoff(attempt); got != want {
			t.Errorf("backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
	if got := backoff(100); got != maxDelay {
		t.Errorf("backoff(100) = %v, want %v", got, maxDelay)
	}
}
