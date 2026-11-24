package nudge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

type logged struct {
	id event.ItemID
	n  event.Notice
}

// rig is a nudger with a fake terminal and a fake log.
type rig struct {
	t     *testing.T
	clock *clock
	mon   *Monitor
	n     *Nudger

	mu     sync.Mutex
	writes [][]byte
	notes  []logged
	seen   map[event.ItemID]bool
	// wait is what the nudger's answer timer does: nil returns at once.
	wait func(ctx context.Context, d time.Duration) bool
}

func newRig(t *testing.T, mutate func(*Config)) *rig {
	r := &rig{t: t, clock: newClock(), seen: map[event.ItemID]bool{}}
	r.mon = idleMonitor(r.clock)
	cfg := Config{
		Monitor: r.mon,
		Enabled: true,
		Now:     r.clock.now,
		Log: func(_ context.Context, id event.ItemID, n event.Notice) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.seen[id] {
				return nil // once per ID, as the log does
			}
			r.seen[id] = true
			r.notes = append(r.notes, logged{id, n})
			return nil
		},
		Write: func(b []byte) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.writes = append(r.writes, slices.Clone(b))
			return nil
		},
		Wait: func(ctx context.Context, d time.Duration) bool {
			if r.wait != nil {
				return r.wait(ctx, d)
			}
			return false // the timer never fires unless a test says so
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	r.n = New(cfg)
	return r
}

func (r *rig) poll(ids ...event.ItemID) {
	r.t.Helper()
	if err := r.n.Poll(context.Background(), ids); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) codes(code string) []logged {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []logged
	for _, l := range r.notes {
		if l.n.Code == code {
			out = append(out, l)
		}
	}
	return out
}

func (r *rig) written() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.writes)
}

func TestOwnerIsNotifiedByDefaultAndNothingIsTyped(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Enabled = false })
	r.poll("m1")
	r.poll("m1", "m2")
	r.poll("m1", "m2")
	if got := r.codes(CodeWaiting); len(got) != 2 {
		t.Fatalf("notices = %+v, want one for each message", r.notes)
	}
	if strings.Contains(r.codes(CodeWaiting)[0].n.Text, "remind") {
		t.Fatalf("promised a reminder that nudging being off won't send: %q", r.codes(CodeWaiting)[0].n.Text)
	}
	if r.written() != 0 || len(r.codes(CodeSent)) != 0 {
		t.Fatalf("typed %d times with nudging off", r.written())
	}
}

func TestNudgeIsOffUnlessOptedIn(t *testing.T) {
	var cfg Config
	if cfg.Enabled {
		t.Fatal("the zero config nudges")
	}
	r := newRig(t, func(c *Config) { c.Enabled = false })
	r.poll("m1") // the agent is idle and the person away
	if r.written() != 0 {
		t.Fatal("typed into the terminal without being asked")
	}
}

func TestNudgeIsOneWriteAndALogItem(t *testing.T) {
	r := newRig(t, nil)
	r.poll("m1", "m2")
	if r.written() != 1 {
		t.Fatalf("writes = %d, want 1 for two messages", r.written())
	}
	if got := string(r.writes[0]); got != Text+"\r" {
		t.Fatalf("typed %q", got)
	}
	sent := r.codes(CodeSent)
	if len(sent) != 1 || sent[0].n.Level != "info" || !strings.Contains(sent[0].n.Text, "2 waiting") {
		t.Fatalf("log items = %+v", r.notes)
	}
	if len(r.codes(CodeWaiting)) != 2 {
		t.Fatalf("log items = %+v", r.notes)
	}
}

func TestEveryNudgeIsALogItem(t *testing.T) {
	r := newRig(t, nil)
	for i := range MaxNudges {
		r.poll(event.ItemID("m" + string(rune('a'+i)))) // a new message each time
		r.mon.Hook(EventSubmit)                         // the nudge was answered
		r.mon.Hook(EventStop)
		r.clock.add(time.Minute)
	}
	if r.written() != MaxNudges || len(r.codes(CodeSent)) != MaxNudges {
		t.Fatalf("typed %d times, logged %d", r.written(), len(r.codes(CodeSent)))
	}
	ids := map[event.ItemID]bool{}
	for _, l := range r.codes(CodeSent) {
		ids[l.id] = true
	}
	if len(ids) != MaxNudges {
		t.Fatal("two nudges shared a log item")
	}
}

func TestNeverNudgesWhileTyping(t *testing.T) {
	r := newRig(t, nil)
	r.mon.Input([]byte("half a sent"))
	r.poll("m1")
	r.clock.add(time.Hour)
	r.poll("m1")
	if r.written() != 0 {
		t.Fatal("typed over a draft")
	}
	skips := r.codes(CodeSkipped)
	if len(skips) != 1 || !strings.Contains(skips[0].n.Text, "typed") {
		t.Fatalf("log items = %+v", r.notes)
	}
}

func TestNeverNudgesWhilePermissionPromptIsOpen(t *testing.T) {
	r := newRig(t, nil)
	r.mon.Hook(EventSubmit)
	r.mon.Hook(EventPermission)
	r.clock.add(time.Hour) // the dialog stays up as long as it likes
	r.poll("m1")
	r.poll("m1")
	if r.written() != 0 {
		t.Fatal("typed into an open permission prompt")
	}
	if skips := r.codes(CodeSkipped); len(skips) != 1 || !strings.Contains(skips[0].n.Text, "permission prompt") {
		t.Fatalf("log items = %+v", r.notes)
	}
}

func TestNudgeWaitsForTheAgentToTurnIdle(t *testing.T) {
	r := newRig(t, nil)
	r.mon.Hook(EventSubmit)
	r.poll("m1")
	if r.written() != 0 {
		t.Fatal("nudged a working agent")
	}
	r.mon.Hook(EventStop)
	r.clock.add(10 * time.Second)
	r.poll("m1")
	if r.written() != 1 {
		t.Fatalf("writes = %d once the agent was idle", r.written())
	}
}

func TestUnansweredNudgeTellsTheOwnerAndIsNotRepeated(t *testing.T) {
	r := newRig(t, nil)
	done := make(chan struct{})
	r.wait = func(context.Context, time.Duration) bool { defer close(done); return true }
	r.poll("m1")
	<-done
	waitFor(t, func() bool { return len(r.codes(CodeUnanswered)) == 1 })
	r.poll("m1") // still idle and still waiting
	if r.written() != 1 {
		t.Fatalf("typed again after a nudge nobody answered: %d", r.written())
	}
}

func TestAnsweredNudgeIsNotReported(t *testing.T) {
	r := newRig(t, nil)
	done := make(chan struct{})
	r.wait = func(context.Context, time.Duration) bool {
		defer close(done)
		r.mon.Hook(EventSubmit) // the nudge became a prompt
		return true
	}
	r.poll("m1")
	<-done
	time.Sleep(20 * time.Millisecond) // sleep: unconverted (C0-42 phase 2): nothing-happened check after the nudge turned into a prompt
	if len(r.codes(CodeUnanswered)) != 0 {
		t.Fatalf("log items = %+v", r.notes)
	}
}

func TestOneMessageIsNudgedForAFewTimesOnly(t *testing.T) {
	r := newRig(t, nil)
	for range MaxNudges + 3 {
		r.poll("stuck")
		r.mon.Hook(EventSubmit)
		r.mon.Hook(EventStop)
		r.clock.add(time.Minute)
	}
	if r.written() != MaxNudges {
		t.Fatalf("writes = %d, want %d", r.written(), MaxNudges)
	}
}

func TestNudgeAskedForButUnavailableOnlyNotifies(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Unavailable = "codex has no hooks" })
	r.poll("m1")
	r.poll("m1", "m2")
	if r.written() != 0 {
		t.Fatal("typed although nudging isn't available")
	}
	skips := r.codes(CodeSkipped)
	if len(skips) != 1 || skips[0].n.Level != "warn" || !strings.Contains(skips[0].n.Text, "codex has no hooks") {
		t.Fatalf("log items = %+v", r.notes)
	}
	if len(r.codes(CodeWaiting)) != 2 {
		t.Fatal("the owner wasn't notified")
	}
}

func TestFailedWriteIsNotANudge(t *testing.T) {
	r := newRig(t, func(c *Config) { c.Write = func([]byte) error { return errors.New("closed") } })
	r.poll("m1")
	if len(r.codes(CodeSent)) != 0 {
		t.Fatalf("log items = %+v", r.notes)
	}
}

func TestNothingWaitingNothingHappens(t *testing.T) {
	r := newRig(t, nil)
	r.poll()
	if len(r.notes) != 0 || r.written() != 0 {
		t.Fatalf("log items = %+v", r.notes)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	t.Fatal("timed out")
}
