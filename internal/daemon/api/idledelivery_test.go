package api

import (
	"context"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/nudge"
)

// A message that reaches a wrapped session's log while its agent sits idle is
// announced on that log once, whatever clients are attached, and nothing is typed
// unless a person opted in.
func TestWaitingMessageIsAnnouncedOnTheWrappedLogByDefault(t *testing.T) {
	h := newHarness(t)
	w := h.wrap("wrapped")

	polls := make(chan struct{}, 64)
	n := nudge.New(nudge.Config{Monitor: nudge.NewMonitor(nil), Log: w.host.Notify, Polled: func() {
		select {
		case polls <- struct{}{}:
		default:
		}
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- nudge.Follow(ctx, w.host, n, 20*time.Millisecond) }()

	w.append(t, event.PeerMessage{From: "ses_a", Type: "chat", Body: []byte(`"hello"`)})

	waitUntil(t, "the notice", func() bool {
		entries, err := w.host.Read(context.Background(), 1, 100)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if note, ok := e.Item.Body.(event.Notice); ok && note.Code == nudge.CodeWaiting {
				return true
			}
		}
		return false
	})
	// The message's own poll is over, so the polls from here on are the timer's: let
	// several of them look at the waiting message before counting.
	for len(polls) > 0 {
		<-polls
	}
	for range 5 {
		select {
		case <-polls:
		case <-time.After(10 * time.Second):
			t.Fatal("no poll came")
		}
	}
	count := 0
	entries, err := w.host.Read(context.Background(), 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if note, ok := e.Item.Body.(event.Notice); ok {
			if note.Code != nudge.CodeWaiting {
				t.Fatalf("unexpected notice %+v", note)
			}
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d notices, want 1", count)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
