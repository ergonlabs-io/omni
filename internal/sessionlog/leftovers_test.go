package sessionlog

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// A delete cut short after the meta went leaves a directory nothing lists. Once it's
// old it goes; a live session, one being made, and a directory that was never a
// session's all stay.
func TestRemoveLeftovers(t *testing.T) {
	s, _ := newStore(t)
	secretLog(t, s, "ses_live", 1)
	secretLog(t, s, "ses_cut", 1)
	crashing(t, "delete.unlisted", 1)
	func() {
		defer func() { recover() }()
		h, err := s.Hold(ctx, "ses_cut")
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release()
		h.Delete()
	}()
	SetCrashHook(nil)
	if _, err := s.Get(ctx, "ses_cut"); err == nil {
		t.Fatal("the cut-short delete left a session")
	}
	if err := os.MkdirAll(filepath.Join(s.root, "not_a_session"), 0o700); err != nil {
		t.Fatal(err)
	}
	// One being made right now: it has the lock.
	making := filepath.Join(s.root, "ses_making")
	if err := os.MkdirAll(making, 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := lockFile(filepath.Join(making, leaseFile), ErrLeaseHeld)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)

	if got, err := s.RemoveLeftovers(ctx, time.Now().Add(-time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("young leftovers went: %v, %v", got, err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, dir := range []string{"ses_cut", "ses_making", "not_a_session", "ses_live"} {
		filepath.Walk(filepath.Join(s.root, dir), func(p string, _ os.FileInfo, _ error) error {
			return os.Chtimes(p, old, old)
		})
	}
	got, err := s.RemoveLeftovers(ctx, time.Now().Add(-time.Hour))
	if err != nil || !slices.Equal(got, []event.SessionID{"ses_cut"}) {
		t.Fatalf("removed %v, %v", got, err)
	}
	for _, dir := range []string{"ses_making", "not_a_session", "ses_live"} {
		if _, err := os.Stat(filepath.Join(s.root, dir)); err != nil {
			t.Errorf("%s: %v", dir, err)
		}
	}
	if _, err := s.Peek(ctx, "ses_live", 0); err != nil {
		t.Errorf("the live session: %v", err)
	}
}
