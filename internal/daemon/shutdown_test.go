package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// Shutdown stops the session GC and waits for it to finish before it closes what
// the GC works on: run doesn't return while a sweep is still going.
func TestShutdownWaitsForTheSessionGC(t *testing.T) {
	stopping, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	sweepSessionsEvery = func(_ *api.Server, ctx context.Context, _ func(string, ...any)) {
		defer close(finished)
		<-ctx.Done()
		close(stopping)
		<-release // a sweep still deleting a tree
	}
	t.Cleanup(func() { sweepSessionsEvery = (*api.Server).SweepSessionsEvery })

	home := testHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx, home, quiet, 5*time.Millisecond) }()
	waitFor(t, func() bool { return Ready(home) })

	cancel()
	<-stopping
	deadline := time.Now().Add(5 * time.Second)
	for !waitingInRun() {
		select {
		case err := <-done:
			t.Fatalf("run returned (%v) with the session GC still going", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("run never waited for the session GC")
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	default:
		t.Fatal("run returned before the session GC did")
	}
}

// waitingInRun says whether run is parked on a WaitGroup of its own, which is
// where it waits for its background work.
func waitingInRun() bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for _, g := range strings.Split(string(buf), "\n\n") {
		lines := strings.Split(g, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, "sync.(*WaitGroup).Wait(") && i+2 < len(lines) &&
				strings.Contains(lines[i+2], "/internal/daemon.run.func") {
				return true
			}
		}
	}
	return false
}

// Removing an old roster stops between sessions' folds when the daemon does, and
// what is left goes at the next start.
func TestRemovingTheOldRosterStopsWithTheDaemon(t *testing.T) {
	dir := filepath.Join(t.TempDir(), oldRosterDir)
	for _, name := range []string{"ses_a", "ses_b"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := removeOldRoster(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Fatalf("a stopped removal took %v, %v", entries, err)
	}
	if err := removeOldRoster(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the roster is still there: %v", err)
	}
}
