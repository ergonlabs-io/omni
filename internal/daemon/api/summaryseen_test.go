package api

import (
	"context"
	"maps"
	"reflect"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func appendItems(t *testing.T, store sessionlog.Store, id event.SessionID, items ...event.Item) {
	t.Helper()
	ctx := context.Background()
	lease, err := store.Acquire(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	l, err := store.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, item := range items {
		if _, err := l.Append(ctx, lease.Epoch(), item); err != nil {
			t.Fatal(err)
		}
	}
}

// An update that adds no client item shares the table of client items with the
// summary it came from, instead of copying it; one that adds one has a table of its
// own, and the one before keeps what it had.
func TestASummaryUpdateCopiesClientItemsOnlyToAddOne(t *testing.T) {
	h := newHarness(t)
	newSession(t, h, "ses_a")
	client := func(n string) event.ItemID { return event.ItemID(sessionlog.ClientItemPrefix + n) }
	appendItems(t, h.store, "ses_a", event.Item{ID: client("one"), Body: humanSays("one")})
	sums := newSummaries(h.store, "", nil)
	ctx := context.Background()
	first, err := sums.latest(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.seen) != 1 {
		t.Fatalf("seen %v", first.seen)
	}
	appendItems(t, h.store, "ses_a", event.Item{ID: "own_1", Body: event.Notice{Level: "info", Code: "x", Text: "x"}})
	second, err := sums.latest(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if second == first {
		t.Fatal("no update")
	}
	if reflect.ValueOf(second.seen).UnsafePointer() != reflect.ValueOf(first.seen).UnsafePointer() {
		t.Error("an update with no client item copied the table")
	}
	was := maps.Clone(first.seen)
	appendItems(t, h.store, "ses_a", event.Item{ID: client("two"), Body: humanSays("two")})
	third, err := sums.latest(ctx, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if len(third.seen) != 2 || third.seen[client("two")] == 0 {
		t.Errorf("third has %v", third.seen)
	}
	if !maps.Equal(first.seen, was) {
		t.Errorf("an update changed a summary in use: %v", first.seen)
	}
}
