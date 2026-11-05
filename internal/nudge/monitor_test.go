package nudge

import (
	"strings"
	"testing"
	"time"
)

// clock is a settable time.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{t: time.Unix(1_000_000, 0)} }
func newWatched(c *clock) *Monitor {
	m := NewMonitor(c.now)
	m.WatchInput()
	m.WatchRequests()
	return m
}
func wantSkip(t *testing.T, m *Monitor, why string) {
	t.Helper()
	v := m.Check()
	if v.OK || !strings.Contains(v.Reason, why) {
		t.Fatalf("Check() = %+v, want a skip for %q", v, why)
	}
}

// idleMonitor is a monitor whose agent finished a turn long enough ago.
func idleMonitor(c *clock) *Monitor {
	m := newWatched(c)
	m.Hook(EventSubmit)
	m.RequestStart()
	m.RequestEnd()
	m.Hook(EventStop)
	c.add(10 * time.Second)
	return m
}

func TestIdleWhenEverySignalAgrees(t *testing.T) {
	c := newClock()
	if v := idleMonitor(c).Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
}

func TestMissingSignalsSkip(t *testing.T) {
	c := newClock()
	m := NewMonitor(c.now)
	m.Hook(EventSubmit)
	m.Hook(EventStop)
	wantSkip(t, m, "can't see")
	m.WatchInput()
	m.WatchRequests()
	wantSkip(t, m, "no model request") // hooks say idle, the proxy has seen nothing

	fresh := newWatched(c)
	wantSkip(t, fresh, "hooks haven't reported")
}

func TestPermissionPromptBlocksUntilItIsAnswered(t *testing.T) {
	c := newClock()
	m := idleMonitor(c)
	m.Hook(EventSubmit)
	m.Hook(EventPermission)
	c.add(time.Minute)
	wantSkip(t, m, "permission prompt")
	// A Stop doesn't end a permission request, and the agent sends none when the
	// person says no.
	m.Hook(EventStop)
	wantSkip(t, m, "permission prompt")
	// The tool ran, so the dialog is over, and the turn goes on.
	m.Hook(EventToolDone)
	wantSkip(t, m, "working")
	m.Hook(EventStop)
	c.add(10 * time.Second)
	if v := m.Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
}

func TestPermissionPromptIsNotCoveredByTheProxy(t *testing.T) {
	// The model request ended long ago while the dialog stays up, which the proxy
	// alone reads as idle (SP-07).
	c := newClock()
	m := idleMonitor(c)
	m.Hook(EventPermission)
	c.add(time.Hour)
	wantSkip(t, m, "permission prompt")
}

func TestInterruptStaysBusy(t *testing.T) {
	c := newClock()
	m := idleMonitor(c)
	m.Hook(EventSubmit) // Esc mid-turn sends no Stop
	c.add(time.Hour)
	wantSkip(t, m, "working")
}

func TestAnyInputIsADraftUntilTheNextSubmit(t *testing.T) {
	c := newClock()
	m := idleMonitor(c)
	m.Input([]byte("please also remember to"))
	c.add(time.Hour)
	wantSkip(t, m, "typed")
	// Backspace, Ctrl-U and history recall change a draft with nothing printable.
	m.Hook(EventSubmit)
	m.Hook(EventStop)
	m.Input([]byte{0x15})
	c.add(time.Hour)
	wantSkip(t, m, "typed")
	m.Hook(EventSubmit)
	m.Hook(EventStop)
	c.add(time.Hour)
	if v := m.Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
}

func TestSubmitIsNotADraftButTheQuietPeriodApplies(t *testing.T) {
	c := newClock()
	m := newWatched(c)
	m.RequestStart()
	m.RequestEnd()
	m.Input([]byte("hello\r"))
	m.Hook(EventSubmit)
	m.Hook(EventStop)
	c.add(RequestQuiet + time.Millisecond)
	wantSkip(t, m, "typing")
	c.add(InputQuiet)
	if v := m.Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
}

func TestModelRequestInFlightOrJustEnded(t *testing.T) {
	c := newClock()
	m := idleMonitor(c)
	m.RequestStart()
	wantSkip(t, m, "model request")
	m.RequestEnd()
	c.add(RequestQuiet - time.Millisecond)
	wantSkip(t, m, "model request")
	c.add(2 * time.Millisecond)
	if v := m.Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
}

func TestUnknownHookEventsChangeNothing(t *testing.T) {
	c := newClock()
	m := idleMonitor(c)
	m.Hook("Notification")
	m.Hook("")
	if v := m.Check(); !v.OK {
		t.Fatalf("%+v", v)
	}
}
