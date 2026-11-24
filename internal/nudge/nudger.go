package nudge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The log items this writes, as notices.
const (
	// CodeWaiting tells the owner's clients that a message is waiting for an agent that
	// hasn't read it. It is sent whether or not nudging is on.
	CodeWaiting = "message_waiting"
	// CodeSent records a nudge typed into the agent's terminal.
	CodeSent = "nudge_sent"
	// CodeSkipped says why a nudge hasn't been sent, once per waiting message.
	CodeSkipped = "nudge_skipped"
	// CodeUnanswered says a nudge was typed and no prompt followed it, so it landed
	// somewhere else. It is not tried again.
	CodeUnanswered = "nudge_unanswered"
)

// Text is what a nudge types. Enter follows in the same write.
const Text = "omni: check your inbox now (call read_inbox)."

// MaxNudges is how many times one message is nudged for. An agent that is reminded and
// still doesn't read its inbox would otherwise be prompted after every turn, for ever.
const MaxNudges = 3

// AnswerWithin is how long a nudge has to be answered by a submitted prompt.
const AnswerWithin = 5 * time.Second

// Writer types into the agent's terminal. It must not pass through the input tap, or
// omni would take its own nudge for the person typing.
type Writer func(b []byte) error

// Logger puts a notice on the session's log, once per ID.
type Logger func(ctx context.Context, id event.ItemID, n event.Notice) error

// Config is one session's idle delivery.
type Config struct {
	// Monitor is the idle state. Required.
	Monitor *Monitor
	// Log is where notices go. Required.
	Log Logger
	// Write types into the terminal. Nil means nudging isn't possible here, and the
	// owner is only notified.
	Write Writer
	// Enabled is whether a person opted in to nudges. Off by default.
	Enabled bool
	// Unavailable is why a nudge can't be used in this launch even though it was asked
	// for, or "". It is said to the owner once.
	Unavailable string
	// Now reads the clock, and Wait waits for d or ctx. Both are for tests.
	Now  func() time.Time
	Wait func(ctx context.Context, d time.Duration) bool
	// Polled is called as each Poll ends, for tests that wait on a poll in place of a
	// pause. Nil is none.
	Polled func()
	// Confirmed is called as each check that a prompt followed a nudge ends, whatever it
	// found, for tests that wait on one in place of a pause. Nil is none.
	Confirmed func()
}

// Nudger tells the owner about waiting messages and, if asked to, nudges the agent.
type Nudger struct {
	cfg Config

	mu          sync.Mutex
	notified    map[event.ItemID]bool
	skipped     map[event.ItemID]string // message -> the reason last logged
	attempts    map[event.ItemID]int
	unavailable bool
	outstanding bool   // a nudge was typed that no prompt has answered
	submits     uint64 // the submits at the time of the last nudge
	count       int
}

// New returns a nudger.
func New(cfg Config) *Nudger {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Wait == nil {
		cfg.Wait = func(ctx context.Context, d time.Duration) bool {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return true
			case <-ctx.Done():
				return false
			}
		}
	}
	return &Nudger{cfg: cfg, notified: map[event.ItemID]bool{}, skipped: map[event.ItemID]string{}, attempts: map[event.ItemID]int{}}
}

// Poll is called with the messages waiting in the agent's inbox, whenever that may
// have changed and often enough that an agent turning idle is noticed. Messages not
// seen before are announced to the owner. If a person opted in and the agent is idle
// with the person away, one nudge goes for all of them. An error is a log that
// failed, and costs nothing else.
func (n *Nudger) Poll(ctx context.Context, waiting []event.ItemID) error {
	if n.cfg.Polled != nil {
		defer n.cfg.Polled()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(waiting) == 0 {
		n.skipped = map[event.ItemID]string{}
		return nil
	}
	var errs []error
	for _, id := range waiting {
		if n.notified[id] {
			continue
		}
		n.notified[id] = true
		text := "a message is waiting for this session. The agent reads it when it next checks its inbox"
		if n.cfg.Enabled && n.cfg.Write != nil && n.cfg.Unavailable == "" {
			text += ", and omni will remind it when it is idle and you aren't typing"
		}
		errs = append(errs, n.cfg.Log(ctx, "waiting:"+id, event.Notice{Level: "info", Code: CodeWaiting, Text: text}))
	}
	errs = append(errs, n.nudge(ctx, waiting))
	return errors.Join(errs...)
}

// nudge sends the nudge if one may go. n.mu is held.
func (n *Nudger) nudge(ctx context.Context, waiting []event.ItemID) error {
	if !n.cfg.Enabled {
		return nil
	}
	if n.cfg.Write == nil || n.cfg.Unavailable != "" {
		if n.unavailable {
			return nil
		}
		n.unavailable = true
		why := n.cfg.Unavailable
		if why == "" {
			why = "this session has no terminal omni can type into"
		}
		return n.cfg.Log(ctx, "nudge-unavailable", event.Notice{Level: "warn", Code: CodeSkipped, Text: "nudges are on, and none will be sent: " + why})
	}
	var due []event.ItemID
	for _, id := range waiting {
		if n.attempts[id] < MaxNudges {
			due = append(due, id)
		}
	}
	if len(due) == 0 {
		return n.skip(ctx, waiting, fmt.Sprintf("it has been nudged %d times already", MaxNudges))
	}
	waiting = due
	mon := n.cfg.Monitor
	if n.outstanding {
		if mon.Submits() == n.submits {
			return n.skip(ctx, waiting, "the last nudge hasn't been answered")
		}
		n.outstanding = false // a prompt followed, so the agent is back at work
	}
	if v := mon.Check(); !v.OK {
		return n.skip(ctx, waiting, v.Reason)
	}
	n.submits = mon.Submits()
	// The text and Enter go as one write, so nothing the person types lands between.
	if err := n.cfg.Write([]byte(Text + "\r")); err != nil {
		return n.skip(ctx, waiting, "the terminal couldn't be written to: "+err.Error())
	}
	n.outstanding = true
	n.count++
	for _, id := range waiting {
		n.attempts[id]++
	}
	id, err := randomID()
	if err != nil {
		return err
	}
	logErr := n.cfg.Log(ctx, id, event.Notice{Level: "info", Code: CodeSent, Text: fmt.Sprintf("typed a reminder to check its inbox into the agent's terminal (%d waiting)", len(waiting))})
	go n.confirm(ctx, n.submits)
	return logErr
}

// skip says once per message why no nudge has gone.
func (n *Nudger) skip(ctx context.Context, waiting []event.ItemID, reason string) error {
	var errs []error
	for _, id := range waiting {
		if n.skipped[id] != "" {
			continue
		}
		n.skipped[id] = reason
		errs = append(errs, n.cfg.Log(ctx, "skipped:"+id, event.Notice{Level: "info", Code: CodeSkipped, Text: "no reminder was typed into the agent's terminal yet: " + reason + ". It will be tried again while the message waits"}))
	}
	return errors.Join(errs...)
}

// confirm checks that a prompt followed the nudge. None means it landed somewhere
// else, so the owner is told and no second one is typed.
func (n *Nudger) confirm(ctx context.Context, submits uint64) {
	if n.cfg.Confirmed != nil {
		defer n.cfg.Confirmed()
	}
	if !n.cfg.Wait(ctx, AnswerWithin) {
		return
	}
	if n.cfg.Monitor.Submits() != submits {
		return
	}
	id, err := randomID()
	if err != nil {
		return
	}
	_ = n.cfg.Log(ctx, id, event.Notice{Level: "warn", Code: CodeUnanswered, Text: "the reminder typed into the agent's terminal wasn't followed by a prompt, so it may have gone somewhere else. omni won't type another until the agent has had a prompt; the message still waits in its inbox"})
}

// Sent is how many nudges have been typed.
func (n *Nudger) Sent() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.count
}

func randomID() (event.ItemID, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return event.ItemID("nudge:" + hex.EncodeToString(b[:])), nil
}
