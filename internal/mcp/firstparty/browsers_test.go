package firstparty_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
)

// browserRig is a fake server that the launcher treats as a browser, with a record of
// who each launch was for.
type browserRig struct {
	*rig
	l      *firstparty.Launcher
	mu     sync.Mutex
	scopes []firstparty.Scope
}

func newBrowserRig(t *testing.T, idle time.Duration) *browserRig {
	t.Helper()
	r := &browserRig{rig: newRig(t)}
	def := firstpartytest.Install(t, r.root, name, "started="+filepath.Join(r.home, "pid"))
	def.Tier = event.TierBrowse
	r.l = firstparty.New(firstparty.Options{
		Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def},
		Enabled:     func() []string { return *r.on.Load() },
		BrowserIdle: idle,
		Prepare: func(_ firstparty.Definition, s firstparty.Scope) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.scopes = append(r.scopes, s)
			return nil, nil
		},
	})
	t.Cleanup(r.l.Close)
	return r
}

func (r *browserRig) open(t *testing.T, project event.ProjectID, session event.SessionID) (*firstparty.Lease, error) {
	t.Helper()
	c, err := r.l.ForSession(project, session).Open(context.Background(), name)
	if err == nil {
		t.Cleanup(c.Close)
	}
	return c, err
}

func (r *browserRig) must(t *testing.T, project event.ProjectID, session event.SessionID) *firstparty.Lease {
	t.Helper()
	c, err := r.open(t, project, session)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAProjectHasOneBrowserAndOneSessionAtATime(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	first := r.must(t, "prj_A", "ses_1")
	firstpartytest.Whoami(t, firstparty.ProcessOf(first))

	// Another session in the project is told, in a sentence, and nothing starts.
	_, err := r.open(t, "prj_A", "ses_2")
	if !errors.Is(err, firstparty.ErrBrowserBusy) || !strings.Contains(err.Error(), "in use by session ses_1") {
		t.Fatalf("a second session: %v", err)
	}
	// The same session can hold it twice, and another project has a browser of its own.
	again := r.must(t, "prj_A", "ses_1")
	other := r.must(t, "prj_B", "ses_3")
	if firstparty.ProcessOf(again) != firstparty.ProcessOf(first) {
		t.Error("the same session got a second browser")
	}
	if firstparty.ProcessOf(other) == firstparty.ProcessOf(first) {
		t.Error("two projects share a browser")
	}
	if first.Headers()[firstparty.LeaseHeader] != again.Headers()[firstparty.LeaseHeader] {
		t.Error("one session has two tokens, so each would undo the other's reads")
	}

	// It outlives the session: once it has let go, the next session gets the same
	// browser, with a token of its own.
	first.Close()
	if _, err := r.open(t, "prj_A", "ses_2"); !errors.Is(err, firstparty.ErrBrowserBusy) {
		t.Fatalf("free while a lease is still open: %v", err)
	}
	again.Close()
	next := r.must(t, "prj_A", "ses_2")
	if firstparty.ProcessOf(next) != firstparty.ProcessOf(first) {
		t.Error("the browser didn't outlive the session")
	}
	firstpartytest.Whoami(t, firstparty.ProcessOf(next))
	if next.Headers()[firstparty.LeaseHeader] == first.Headers()[firstparty.LeaseHeader] {
		t.Error("the next session has the last one's token")
	}
	if running, holder := r.l.Browsing("prj_A"); !running || holder != "ses_2" {
		t.Errorf("browsing: %v %q", running, holder)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.scopes) != 2 || r.scopes[0] != (firstparty.Scope{Project: "prj_A", Session: "ses_1"}) || r.scopes[1].Project != "prj_B" {
		t.Errorf("launched for %v", r.scopes)
	}
}

func TestABrowserNobodyHoldsStopsInTime(t *testing.T) {
	r := newBrowserRig(t, 200*time.Millisecond)
	c := r.must(t, "prj_A", "ses_1")
	pid := readPid(t, filepath.Join(r.home, "pid"))
	time.Sleep(400 * time.Millisecond)
	if !firstpartytest.Alive(pid) {
		t.Fatal("stopped while held")
	}
	c.Close()
	eventually(t, "the idle browser stops", func() bool { return !firstpartytest.Alive(pid) })
	eventually(t, "it is forgotten", func() bool { running, _ := r.l.Browsing("prj_A"); return !running })
	eventually(t, "its launch is cleaned up", func() bool { left, err := os.ReadDir(r.dir); return err == nil && len(left) == 0 })
	// The next session starts it again.
	r.must(t, "prj_A", "ses_2")
}

func TestABrowserThatDiedStartsAgain(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	c := r.must(t, "prj_A", "ses_1")
	dead := firstparty.ProcessOf(c)
	pid := readPid(t, filepath.Join(r.home, "pid"))
	if err := os.Remove(filepath.Join(r.home, "pid")); err != nil {
		t.Fatal(err)
	}
	c.Close()
	killPid(t, pid)
	eventually(t, "it has exited", func() bool { return dead.Failure() != nil })
	next := r.must(t, "prj_A", "ses_2")
	if firstparty.ProcessOf(next) == dead {
		t.Fatal("handed out a dead browser")
	}
	firstpartytest.Whoami(t, firstparty.ProcessOf(next))
}

func TestRetiringABrowserWaitsForItsSession(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	c := r.must(t, "prj_A", "ses_1")
	ran := false
	err := r.l.Retire("prj_A", func() error { ran = true; return nil })
	if !errors.Is(err, firstparty.ErrBrowserBusy) || ran {
		t.Fatalf("retired while held: %v %v", err, ran)
	}
	pid := readPid(t, filepath.Join(r.home, "pid"))
	c.Close()

	// While it's being cleared, nobody can open it.
	err = r.l.Retire("prj_A", func() error {
		ran = true
		if firstpartytest.Alive(pid) {
			t.Error("cleared while the browser runs")
		}
		_, err := r.open(t, "prj_A", "ses_2")
		if !errors.Is(err, firstparty.ErrBrowserBusy) {
			t.Errorf("opened while being cleared: %v", err)
		}
		return nil
	})
	if err != nil || !ran {
		t.Fatalf("%v %v", err, ran)
	}
	r.empty(t)
	r.must(t, "prj_A", "ses_2")
}

func TestOnlyABrowserIsShared(t *testing.T) {
	r := newRig(t)
	l := r.launcher(t, firstpartytest.Install(t, r.root, name))
	c, err := l.ForSession("prj_A", "ses_1").Open(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Headers()[firstparty.LeaseHeader]; ok {
		t.Error("a server of its own has a lease token")
	}
	second, err := l.ForSession("prj_A", "ses_2").Open(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if firstparty.ProcessOf(second) == firstparty.ProcessOf(c) {
		t.Error("two sessions share a server that isn't a browser")
	}
	c.Close()
	second.Close()
	r.empty(t)
}

func killPid(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}
