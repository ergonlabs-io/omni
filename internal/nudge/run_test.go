package nudge

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// feedLog is a log that serves what a test sends it.
type feedLog struct {
	sessionlog.Log
	entries chan event.Entry
}

type feedSub struct{ c chan event.Entry }

func (s feedSub) Entries() <-chan event.Entry { return s.c }
func (s feedSub) Err() error                  { return nil }

func (l feedLog) Subscribe(context.Context, uint64) (sessionlog.Subscription, error) {
	return feedSub{l.entries}, nil
}

func TestFollowTellsTheOwnerOfEachWaitingMessageAndStopsWhenTheyAreRead(t *testing.T) {
	var mu sync.Mutex
	var notes []event.ItemID
	n := New(Config{
		Monitor: NewMonitor(nil),
		Log: func(_ context.Context, id event.ItemID, _ event.Notice) error {
			mu.Lock()
			defer mu.Unlock()
			notes = append(notes, id)
			return nil
		},
	})
	log := feedLog{entries: make(chan event.Entry)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Follow(ctx, log, n, time.Hour) }()

	msg := event.Entry{Seq: 1, Item: event.Item{ID: "m1", Body: event.PeerMessage{From: "ses_a", Type: "chat", Body: []byte(`"hi"`)}}}
	log.entries <- msg
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(notes) == 1 })
	mu.Lock()
	if notes[0] != "waiting:m1" {
		t.Fatalf("notes = %v", notes)
	}
	mu.Unlock()

	// The agent reads it, and a later message is announced alone.
	log.entries <- event.Entry{Seq: 2, Item: event.Item{ID: inbox.DeliveryID("m1"), Body: event.UserMessage{Source: event.SourcePeer}}}
	log.entries <- event.Entry{Seq: 3, Item: event.Item{ID: "m2", Body: event.PeerMessage{From: "ses_a", Type: "chat", Body: []byte(`"again"`)}}}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(notes) == 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
