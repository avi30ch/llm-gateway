package retry

import (
	"context"
	"math/rand"
	"time"
)

func Do(ctx context.Context, attempts int, base time.Duration, fn func() error, retryable func(error) bool) error {
	if attempts < 1 {
		attempts = 1
	}
	if base <= 0 {
		base = 80 * time.Millisecond
	}
	var last error
	for i := 0; i < attempts; i++ {
		last = fn()
		if last == nil {
			return nil
		}
		if retryable != nil && !retryable(last) {
			return last
		}
		if i == attempts-1 {
			break
		}
		sleep := base * time.Duration(1<<i)
		jitter := time.Duration(rand.Int63n(int64(sleep/2 + 1)))
		timer := time.NewTimer(sleep + jitter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return last
}
