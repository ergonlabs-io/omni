package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// stillLocked is a log the last holder hasn't closed yet, however long it is asked.
type stillLocked struct {
	sessionlog.Store
	tries   atomic.Int32
	refused chan struct{} // closed at the first refusal
}

func (s *stillLocked) Open(context.Context, event.SessionID) (sessionlog.Log, error) {
	if s.tries.Add(1) == 1 {
		close(s.refused)
	}
	return nil, sessionlog.ErrLocked
}

type heldLease struct{}

func (heldLease) Epoch() uint64  { return 1 }
func (heldLease) Renew() error   { return nil }
func (heldLease) Release() error { return nil }

func waitingIdle(t *testing.T) (*idle, *stillLocked) {
	t.Helper()
	store := &stillLocked{Store: sessionlog.NewStore(t.TempDir()), refused: make(chan struct{})}
	return &idle{id: "ses_i", store: store, fold: foldOf(nil), lease: heldLease{}, woke: make(chan struct{})}, store
}

// A first write waiting for the log to be free stops waiting when its caller does.
func TestAnOpenStopsWaitingWithItsCaller(t *testing.T) {
	i, store := waitingIdle(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := i.writer(ctx)
		done <- err
	}()
	<-store.refused
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

// A first write waiting for the log to be free doesn't hold up a read meanwhile.
func TestAnOpenWaitsWithoutTheLock(t *testing.T) {
	was := lockRetries
	lockRetries = int(testTimeout / lockRetryWait)
	t.Cleanup(func() { lockRetries = was })
	i, store := waitingIdle(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := i.writer(ctx)
		done <- err
	}()
	<-store.refused
	start := time.Now()
	if _, _, _, err := i.snapshot(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if tries := store.tries.Load(); int(tries) >= lockRetries {
		t.Fatalf("the read waited out all %d tries, %v", tries, time.Since(start))
	}
	cancel()
	<-done
}

// A session closed while its first write waits for the log opens nothing after:
// its lease is given up, and a writer on it would hold the log for nobody.
func TestAnOpenStopsWhenTheSessionCloses(t *testing.T) {
	i, store := waitingIdle(t)
	done := make(chan error, 1)
	go func() {
		_, err := i.writer(context.Background())
		done <- err
	}()
	<-store.refused
	i.close()
	tried := store.tries.Load()
	if err := <-done; !errors.Is(err, errIdleClosed) {
		t.Fatalf("got %v", err)
	}
	if n := store.tries.Load(); n != tried {
		t.Errorf("tried %d more opens after the close", n-tried)
	}
}
