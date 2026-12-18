package firstparty_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/enablement"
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
	// It names no session: an ID means nothing to a person, who may read it.
	if !errors.Is(err, firstparty.ErrBrowserBusy) || !strings.Contains(err.Error(), "Another session in this folder") || strings.Contains(err.Error(), "ses_") {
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
	// Between its turns a session lets go, and takes it back with the token it had, so
	// what it read stays its own; nobody else had the browser meanwhile.
	back := r.must(t, "prj_A", "ses_1")
	if back.Headers()[firstparty.LeaseHeader] != first.Headers()[firstparty.LeaseHeader] {
		t.Error("the same session, back between turns, got a new token")
	}
	back.Close()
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
	// The first session coming back after another had it starts afresh.
	next.Close()
	later := r.must(t, "prj_A", "ses_1")
	if tok := later.Headers()[firstparty.LeaseHeader]; tok == first.Headers()[firstparty.LeaseHeader] || tok == next.Headers()[firstparty.LeaseHeader] {
		t.Error("a session that came back after another kept an old token")
	}
	later.Close()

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
	// sleep: the idle time under test is 200 ms; a held browser must outlive it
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

func TestAPaneNeitherTakesTheSessionsTurnNorIsBlockedByIt(t *testing.T) {
	r := newBrowserRig(t, 200*time.Millisecond)
	agent := r.must(t, "prj_A", "ses_1")
	v, err := r.l.ForSession("prj_A", "ses_2").View(name)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// A pane in another session watches the same browser, and the agent keeps its turn.
	if st := v.Status(); !st.Running || st.Holder != "ses_1" {
		t.Fatalf("status: %+v", st)
	}
	if err := v.Start(context.Background()); err != nil {
		t.Fatalf("a pane was refused while a session held the browser: %v", err)
	}
	if _, err := r.open(t, "prj_A", "ses_3"); !errors.Is(err, firstparty.ErrBrowserBusy) {
		t.Fatalf("the pane freed the session's turn: %v", err)
	}
	// A step the agent takes reaches the pane.
	agent.Step(firstparty.Step{Action: event.Action{Origin: "http://127.0.0.1:1", Class: event.ClassRead}, Phase: firstparty.StepRunning})
	select {
	case <-v.Changed():
	case <-time.After(5 * time.Second):
		t.Fatal("the pane didn't hear of the step")
	}
	if st := v.Status(); st.Step == nil || st.Step.Phase != firstparty.StepRunning || st.Step.Action.Class != event.ClassRead {
		t.Fatalf("step: %+v", st.Step)
	}

	// With the agent gone, an open pane keeps the browser up past its idle time.
	pid := readPid(t, filepath.Join(r.home, "pid"))
	agent.Close()
	// sleep: the idle time under test is 200 ms; a watched browser must outlive it
	time.Sleep(500 * time.Millisecond)
	if !firstpartytest.Alive(pid) {
		t.Fatal("the browser stopped while a pane watched it")
	}
	// The next session gets its turn while the pane watches.
	r.must(t, "prj_A", "ses_3").Close()
	v.Close()
	eventually(t, "the browser stops once nobody watches", func() bool { return !firstpartytest.Alive(pid) })
	if st := v.Status(); st.Running {
		t.Errorf("still running: %+v", st)
	}
}

func TestAPaneStartsTheBrowserAndHearsItStop(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	v, err := r.l.ForSession("prj_A", "ses_1").View(name)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if st := v.Status(); st.Running || st.Starting {
		t.Fatalf("running before anyone started it: %+v", st)
	}
	if err := v.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := v.Status(); !st.Running || st.Holder != "" {
		t.Fatalf("started: %+v", st)
	}
	// The agent can take its turn with a browser the pane started.
	c := r.must(t, "prj_A", "ses_1")
	if running, holder := r.l.Browsing("prj_A"); !running || holder != "ses_1" {
		t.Fatalf("browsing: %v %q", running, holder)
	}
	c.Close()
	for len(v.Changed()) > 0 {
		<-v.Changed()
	}
	killPid(t, readPid(t, filepath.Join(r.home, "pid")))
	select {
	case <-v.Changed():
	case <-time.After(5 * time.Second):
		t.Fatal("the pane didn't hear the browser stop")
	}
	eventually(t, "it says it stopped", func() bool { st := v.Status(); return !st.Running && st.Failure != nil })
}

// A pane is its session's view: what the session is refused, the pane is. A hosted
// model is allowed now, so this refuses it here to see the pane carry the refusal.
func TestAPaneIsRefusedWhatItsSessionIs(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	firstparty.RefuseForTest(t, enablement.RealModel)
	v, err := r.l.ForSession("prj_A", "ses_1").OnRealModel().View(name)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Refused(); err == nil || !strings.Contains(err.Error(), "hosted AI model") {
		t.Fatalf("a pane on a hosted model's session: %v", err)
	}
	if err := v.Start(context.Background()); err == nil {
		t.Fatal("started a browser enablement refuses")
	}
	if _, err := r.l.ForSession("prj_A", "ses_1").View("omni.nothing"); err == nil {
		t.Error("viewed a server that isn't a browser")
	}
}

// A view with no browser is refused one every way a session reaches it, even
// while the project's browser is running for another session, and the other view is
// unharmed.
func TestAViewWithNoBrowserIsRefusedEveryWay(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	held := r.must(t, "prj_a", "ses_owner")
	held.Close()
	off := r.l.ForSession("prj_a", "ses_off").NoBrowser("bridge is on")
	if got := off.Enabled(); len(got) != 0 {
		t.Errorf("enabled: %v", got)
	}
	if _, err := off.Open(context.Background(), name); !errors.Is(err, firstparty.ErrBrowserOff) || !strings.Contains(err.Error(), "bridge is on") {
		t.Errorf("open: %v", err)
	}
	if _, err := off.Launch(context.Background(), name); !errors.Is(err, firstparty.ErrBrowserOff) {
		t.Errorf("launch: %v", err)
	}
	v, err := off.View(name)
	if err == nil {
		defer v.Close()
		if err := v.Refused(); !errors.Is(err, firstparty.ErrBrowserOff) {
			t.Errorf("a pane's refusal: %v", err)
		}
		if err := v.Start(context.Background()); !errors.Is(err, firstparty.ErrBrowserOff) {
			t.Errorf("a pane: %v", err)
		}
	}
	// Narrowing again, or taking the model's side, doesn't bring it back.
	if _, err := off.OnRealModel().Open(context.Background(), name); !errors.Is(err, firstparty.ErrBrowserOff) {
		t.Errorf("on a real model: %v", err)
	}
	if got := r.l.ForSession("prj_a", "ses_owner").Enabled(); len(got) != 1 {
		t.Errorf("the other session lost it: %v", got)
	}
	r.must(t, "prj_a", "ses_owner")
}

// A browser a local model's session left running in the project is no way past the
// real-model level: while that level is refused, a session on a hosted model is refused
// it on lease as it is on launch, and the browser stays the other session's. The level
// is allowed now, so this refuses it here.
func TestAHostedModelCantLeaseARunningBrowser(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	firstparty.RefuseForTest(t, enablement.RealModel)
	held := r.must(t, "prj_a", "ses_local")
	held.Close()
	hosted := r.l.ForSession("prj_a", "ses_hosted").OnRealModel()
	if c, err := hosted.Open(context.Background(), name); err == nil || !strings.Contains(err.Error(), "hosted AI model") {
		if c != nil {
			c.Close()
		}
		t.Fatalf("a hosted model leased the running browser: %v", err)
	}
	if got := hosted.Enabled(); len(got) != 0 {
		t.Errorf("offered to a hosted model: %v", got)
	}
	r.must(t, "prj_a", "ses_local")
}

// With the browser review recorded, a hosted model's session is offered the browser,
// gets a pane that starts it, and takes its turn with what the pane started.
func TestAHostedModelsSessionIsOfferedTheBrowserAndGetsAPane(t *testing.T) {
	r := newBrowserRig(t, time.Hour)
	hosted := r.l.ForSession("prj_A", "ses_1").OnRealModel()
	if got := hosted.Enabled(); !slices.Equal(got, []string{name}) {
		t.Fatalf("offered to a hosted model: %v", got)
	}
	v, err := hosted.View(name)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if err := v.Refused(); err != nil {
		t.Fatalf("a pane on a hosted model's session: %v", err)
	}
	if err := v.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := v.Status(); !st.Running {
		t.Fatalf("started: %+v", st)
	}
	c, err := hosted.Open(context.Background(), name)
	if err != nil {
		t.Fatalf("a hosted model's session leasing its own browser: %v", err)
	}
	if running, holder := r.l.Browsing("prj_A"); !running || holder != "ses_1" {
		t.Fatalf("browsing: %v %q", running, holder)
	}
	c.Close()
}
