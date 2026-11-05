package capacity

import (
	"context"
	"time"
)

type observerKey struct{}

// ObserveWait connects a request's limiter wait to its recorder without putting
// internal timing headers on the wire. The callback runs before sending upstream.
func ObserveWait(ctx context.Context, record func(time.Duration)) context.Context {
	return context.WithValue(ctx, observerKey{}, record)
}

// RecordWait reports one completed capacity wait, including soft-limit bypasses.
// It is a no-op for requests that aren't being recorded.
func RecordWait(ctx context.Context, wait time.Duration) {
	if record, ok := ctx.Value(observerKey{}).(func(time.Duration)); ok {
		record(wait)
	}
}
