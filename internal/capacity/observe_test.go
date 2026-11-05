package capacity

import (
	"context"
	"testing"
	"time"
)

func TestWaitObserverIsRequestLocal(t *testing.T) {
	var got time.Duration
	one := ObserveWait(context.Background(), func(wait time.Duration) { got = wait })
	RecordWait(context.Background(), time.Hour)
	if got != 0 {
		t.Fatal("another request reported a wait")
	}
	RecordWait(one, 6*time.Minute)
	if got != 6*time.Minute {
		t.Fatalf("wait=%v", got)
	}
}
