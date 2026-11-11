package sessionlog

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A process that looks at a session while its holder removes it must not put the
// lease file back: the holder's removal of the directory would then find it not
// empty. The daemon looks at every session it hears of, and a session that took no
// traffic is removed by its launcher as it ends.
func TestLookingAtASessionBeingRemovedLeavesNothingBehind(t *testing.T) {
	for round := range 60 {
		root := t.TempDir()
		s := NewStore(root).(*fileStore)
		l, lease, err := s.Create(ctx, event.SessionMeta{ID: leaseID, Kind: "native"})
		if err != nil {
			t.Fatal(err)
		}
		dir, err := Dir(root, leaseID)
		if err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}
					if h, err := s.Hold(ctx, leaseID); err == nil {
						h.Release()
					}
					_, _ = s.Holder(ctx, leaseID)
				}
			})
		}
		l.Close()
		err = RemoveSession(dir)
		close(stop)
		wg.Wait()
		lease.Release()
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
}

// A session from before leases has meta.json and no lease file. Looking at it still
// works, and makes the file as it always did.
func TestASessionWithNoLeaseFileCanStillBeHeld(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root).(*fileStore)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: leaseID, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	dir, _ := Dir(root, leaseID)
	if err := os.Remove(filepath.Join(dir, leaseFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Holder(ctx, leaseID); !errors.Is(err, ErrNoHolder) {
		t.Fatalf("holder: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, leaseFile)); err != nil {
		t.Fatal(err)
	}
	h, err := s.Hold(ctx, leaseID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(ctx, leaseID); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("second hold: %v", err)
	}
	h.Release()
	if l2, err := s.Acquire(ctx, leaseID); err != nil {
		t.Fatal(err)
	} else {
		l2.Release()
	}
}

// One being removed is not found, and what looking made goes again.
func TestAnUnlistedSessionIsNotFoundAndGetsNoLeaseFile(t *testing.T) {
	root := t.TempDir()
	s := NewStore(root).(*fileStore)
	l, lease, err := s.Create(ctx, event.SessionMeta{ID: leaseID, Kind: "native"})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	dir, _ := Dir(root, leaseID)
	if err := os.Remove(filepath.Join(dir, metaFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hold(ctx, leaseID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	lease.Release()
}
