package retry

import (
	"context"
	"time"
)

const (
	baseDelay = 100 * time.Millisecond
	maxDelay  = 5 * time.Second
)

// Do calls fn until it succeeds, ctx is done or attempts run out.
func Do(ctx context.Context, attempts int, fn func() error) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff(i)):
		}
	}
	return err
}

// backoff is the wait after the given failed attempt (0-based): exponential
// from baseDelay, capped at maxDelay.
func backoff(attempt int) time.Duration {
	if attempt >= 6 {
		return maxDelay
	}
	return min(time.Duration(1<<attempt)*baseDelay, maxDelay)
}
