package daemon

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// A session keeps one scratch folder across its runs: tmp stays, the rest is made
// afresh for each run, and the folder goes with the session.

func scratchNative(t *testing.T) *Native {
	t.Helper()
	return &Native{Root: filepath.Join(t.TempDir(), "sessions"), ScratchRoot: t.TempDir()}
}

func TestASessionsScratchKeepsTmpAcrossRuns(t *testing.T) {
	n := scratchNative(t)
	first, err := n.sessionScratch("ses_a", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"tmp", "home", "renders"} {
		if err := os.MkdirAll(filepath.Join(first, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(first, "tmp", "notes.txt"), []byte("turn 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(first, "home", ".gitconfig"), []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(first, "output")); err != nil {
		t.Fatal(err)
	}
	// Another sandbox of the same run (a check, a settle) changes nothing.
	if again, err := n.sessionScratch("ses_a", false); err != nil || again != first {
		t.Fatalf("%s %v", again, err)
	}
	if _, err := os.Stat(filepath.Join(first, "home", ".gitconfig")); err != nil {
		t.Errorf("a sandbox mid-run cleared the run's home: %v", err)
	}
	// The next run: the same folder, tmp as it was, the rest gone.
	next, err := n.sessionScratch("ses_a", true)
	if err != nil || next != first {
		t.Fatalf("%s %v", next, err)
	}
	if b, err := os.ReadFile(filepath.Join(next, "tmp", "notes.txt")); err != nil || string(b) != "turn 1" {
		t.Errorf("tmp lost: %q %v", b, err)
	}
	for _, sub := range []string{"home", "renders", "output"} {
		if _, err := os.Lstat(filepath.Join(next, sub)); !os.IsNotExist(err) {
			t.Errorf("%s outlived the run: %v", sub, err)
		}
	}
	other, err := n.sessionScratch("ses_b", true)
	if err != nil || other == first {
		t.Fatalf("two sessions share %s: %v", other, err)
	}
	if err := n.RemoveScratch("ses_a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(first); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
}

// A tmp swapped for a link is taken away, not followed.
func TestASessionsScratchDropsATmpLink(t *testing.T) {
	n := scratchNative(t)
	dir, err := n.sessionScratch("ses_a", true)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "theirs.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "tmp")); err != nil {
		t.Fatal(err)
	}
	if _, err := n.sessionScratch("ses_a", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "tmp")); !os.IsNotExist(err) {
		t.Errorf("the link stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "theirs.txt")); err != nil {
		t.Errorf("followed the link: %v", err)
	}
}

// A folder that isn't plainly the daemon's own isn't used.
func TestASessionsScratchRefusesAFolderOthersCanReach(t *testing.T) {
	n := scratchNative(t)
	parent, err := n.scratchParent()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := n.sessionScratch("ses_a", true); err == nil {
		t.Error("used a folder others can read")
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(parent, "ses_l")); err != nil {
		t.Fatal(err)
	}
	if _, err := n.sessionScratch("ses_l", true); err == nil {
		t.Error("used a link")
	}
	for _, id := range []event.SessionID{"", "..", "a/b"} {
		if _, err := n.sessionScratch(id, true); err == nil {
			t.Errorf("%q made a folder", id)
		}
	}
}

// The sweep takes only old folders of sessions that are gone.
func TestTheScratchSweepTakesOnlyGoneSessions(t *testing.T) {
	n := scratchNative(t)
	old := time.Now().Add(-time.Hour)
	for _, id := range []event.SessionID{"ses_gone", "ses_here", "ses_new"} {
		dir, err := n.sessionScratch(id, true)
		if err != nil {
			t.Fatal(err)
		}
		if id != "ses_new" {
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	removed, err := n.SweepScratch(context.Background(), func(id event.SessionID) bool { return id != "ses_here" })
	if err != nil || removed != 1 {
		t.Fatalf("%d %v", removed, err)
	}
	parent, _ := n.scratchParent()
	for id, want := range map[string]bool{"ses_gone": false, "ses_here": true, "ses_new": true} {
		if _, err := os.Lstat(filepath.Join(parent, id)); (err == nil) != want {
			t.Errorf("%s: %v", id, err)
		}
	}
}

// Two daemons on different sessions directories keep their folders apart.
func TestScratchFoldersAreKeptPerSessionsDirectory(t *testing.T) {
	root := t.TempDir()
	a := &Native{Root: filepath.Join(t.TempDir(), "sessions"), ScratchRoot: root}
	b := &Native{Root: filepath.Join(t.TempDir(), "sessions"), ScratchRoot: root}
	pa, _ := a.scratchParent()
	pb, _ := b.scratchParent()
	if pa == pb {
		t.Error("one folder for two daemons")
	}
}

// A sandbox of omni's runs in the session's scratch folder, and its Close leaves it.
func TestASessionsSandboxUsesItsScratchFolder(t *testing.T) {
	ctx := context.Background()
	home := folder(t)
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_scratch", Kind: "native", CreatedAtMs: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	defer lease.Release()
	n := &Native{Root: filepath.Join(home, "sessions"), OmniHome: home, ScratchRoot: t.TempDir()}
	s := api.NativeSession{Meta: event.SessionMeta{ID: "ses_scratch"}, Log: log, Lease: lease}
	sb, err := n.confineWith(n.fields(), s, true)
	if err != nil {
		t.Skipf("no sandbox here: %v", err)
	}
	want, _ := n.sessionScratch("ses_scratch", false)
	want, _ = filepath.EvalSymlinks(want)
	if got := sb.Scratch(); got != want {
		t.Errorf("scratch %s, want %s", got, want)
	}
	if err := sb.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(want, "tmp")); err != nil {
		t.Errorf("Close took the session's folder: %v", err)
	}
}

// At a run's end what isn't kept goes, so the sandboxes made between runs find only
// tmp; a scratch the run didn't get from the session, or one gone since, is left.
func TestARunsEndClearsWhatIsntKept(t *testing.T) {
	n := scratchNative(t)
	dir, err := n.sessionScratch("ses_a", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"tmp", "home", "cache", "renders"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "kept"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "output")); err != nil {
		t.Fatal(err)
	}
	// Another scratch than the session's: nothing of the session's goes.
	if err := n.clearScratch("ses_a", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "home")); err != nil {
		t.Fatalf("cleared for another scratch: %v", err)
	}
	if err := n.clearScratch("ses_a", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp")); err != nil {
		t.Errorf("tmp went: %v", err)
	}
	for _, sub := range []string{"home", "cache", "renders", "output"} {
		if _, err := os.Lstat(filepath.Join(dir, sub)); !os.IsNotExist(err) {
			t.Errorf("%s outlived the run: %v", sub, err)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "kept")); err != nil {
		t.Errorf("a link's target went: %v", err)
	}
	// A session removed meanwhile: its folder isn't made again.
	if err := n.RemoveScratch("ses_a"); err != nil {
		t.Fatal(err)
	}
	if err := n.clearScratch("ses_a", dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the scratch came back: %v", err)
	}
}

// tasksFake is a run's task table with n tasks running.
type tasksFake struct{ n atomic.Int32 }

func (f *tasksFake) Running() int { return int(f.n.Load()) }

// Neither a run's start nor its end clears what a check or a background task of
// the session is using; once they are done, the next run's start does.
func TestARunLeavesTheScratchOfALiveCheckOrTask(t *testing.T) {
	n := scratchNative(t)
	dir, err := n.sessionScratch("ses_a", true)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	mk := func() {
		t.Helper()
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	there := func(want bool, why string) {
		t.Helper()
		if _, err := os.Stat(home); (err == nil) != want {
			t.Errorf("%s: home there is %v, want %v", why, err == nil, want)
		}
	}

	// A check holds it: a run's start and end leave it.
	mk()
	release := n.holdScratch("ses_a")
	if _, err := n.sessionScratch("ses_a", true); err != nil {
		t.Fatal(err)
	}
	there(true, "run start during a check")
	if err := n.endRunScratch("ses_a", dir, nil); err != nil {
		t.Fatal(err)
	}
	there(true, "run end during a check")
	release()
	if err := n.endRunScratch("ses_a", dir, nil); err != nil {
		t.Fatal(err)
	}
	there(false, "run end after the check")

	// A run ends with a task running: its end and the next run's start leave it.
	mk()
	tasks := &tasksFake{}
	tasks.n.Store(1)
	if err := n.endRunScratch("ses_a", dir, tasks); err != nil {
		t.Fatal(err)
	}
	there(true, "run end with a task running")
	if _, err := n.sessionScratch("ses_a", true); err != nil {
		t.Fatal(err)
	}
	there(true, "run start with an earlier run's task running")
	// A later run ends with a task of its own: the first run's still counts once
	// the later one's has ended.
	later := &tasksFake{}
	later.n.Store(1)
	if err := n.endRunScratch("ses_a", dir, later); err != nil {
		t.Fatal(err)
	}
	later.n.Store(0)
	if _, err := n.sessionScratch("ses_a", true); err != nil {
		t.Fatal(err)
	}
	there(true, "run start with the first run's task still running")
	tasks.n.Store(0)
	if _, err := n.sessionScratch("ses_a", true); err != nil {
		t.Fatal(err)
	}
	there(false, "run start once the task ended")
	// Another session's check holds nothing of this one's.
	mk()
	defer n.holdScratch("ses_b")()
	if _, err := n.sessionScratch("ses_a", true); err != nil {
		t.Fatal(err)
	}
	there(false, "run start during another session's check")
}

// The sweep at a daemon's start takes the folders of gone sessions however new,
// as long as they were last changed before it started.
func TestTheScratchSweepAtStartTakesWhatAnEarlierDaemonLeft(t *testing.T) {
	n := scratchNative(t)
	for _, id := range []event.SessionID{"ses_gone", "ses_here"} {
		if _, err := n.sessionScratch(id, true); err != nil {
			t.Fatal(err)
		}
	}
	gone := func(id event.SessionID) bool { return id != "ses_here" }
	// Made since this daemon started: too new to take.
	n.Started = time.Now().Add(-time.Hour)
	if removed, err := n.SweepScratch(context.Background(), gone); err != nil || removed != 0 {
		t.Fatalf("%d %v", removed, err)
	}
	// Left by an earlier daemon: taken at once.
	n.Started = time.Now().Add(time.Minute)
	if removed, err := n.SweepScratch(context.Background(), gone); err != nil || removed != 1 {
		t.Fatalf("%d %v", removed, err)
	}
	parent, _ := n.scratchParent()
	if _, err := os.Lstat(filepath.Join(parent, "ses_here")); err != nil {
		t.Errorf("a session still here lost its folder: %v", err)
	}
}
