package sync

import (
	"context"
	gosync "sync"
)

type Meta struct {
	Name    string
	Default string
}

type Fetcher interface {
	Fetch(ctx context.Context, repo string) (Meta, error)
}

func FetchAll(ctx context.Context, f Fetcher, repos []string) (map[string]Meta, error) {
	out := make(map[string]Meta, len(repos))
	var wg gosync.WaitGroup
	var firstErr error
	for _, r := range repos {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := f.Fetch(ctx, r)
			if err != nil {
				firstErr = err
				return
			}
			out[r] = m
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}
