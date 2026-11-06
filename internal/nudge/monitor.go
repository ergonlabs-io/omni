// Package nudge is idle delivery for wrapped agents (D23). A wrapped agent only
// sees a message when it next polls its inbox, so an idle one never does. This tells
// the owner a message is waiting, and, if the person opted in, types a short prompt
// into the agent's terminal.
//
// Typing into a terminal is the dangerous part. A prompt ending in Enter that lands on
// an open permission dialog approves the tool, and one that lands on a half-typed
// draft is sent merged with it (SP-07). So a nudge goes only when three independent
// signals agree that the agent is idle and the person is away, and every missing or
// stale signal means no nudge. A skipped nudge costs a delay, and the message waits
// in the inbox either way.
package nudge

import (
	"bytes"
	"sync"
	"time"
)

// The timings SP-07 settled on.
const (
	// RequestQuiet is how long no model request may have been in flight.
	RequestQuiet = 2 * time.Second
	// InputQuiet is how long the person must have left the keyboard alone.
	InputQuiet = 3 * time.Second
)

// ModelPath is the one endpoint that counts as a model request. Side requests such as
// token counts and a long poll stay open or run after a turn ends.
const ModelPath = "/v1/messages"

// Turn is what the agent's own hooks say it is doing.
type Turn string

const (
	// Unknown is before any hook has said anything. Nothing is nudged in it, as a
	// session whose hooks don't run looks exactly like this.
	Unknown Turn = "unknown"
	Idle    Turn = "idle"
	Busy    Turn = "busy"
	// Blocked is a permission request that has no answer yet.
	Blocked Turn = "blocked"
)

// Hook events, as both agents name them.
const (
	EventSubmit     = "UserPromptSubmit"
	EventStop       = "Stop"
	EventPermission = "PermissionRequest"
	EventToolDone   = "PostToolUse"
)

// Monitor is one session's idle state: the agent's hooks, the model requests that
// pass the proxy, and the person's keystrokes. It decides nothing about messages.
type Monitor struct {
	now func() time.Time

	mu         sync.Mutex
	turn       Turn
	submits    uint64 // UserPromptSubmit events seen
	input      bool   // input since the last submit, which might be a draft
	lastInput  time.Time
	inflight   int
	lastEnd    time.Time
	sawRequest bool
	hasProxy   bool
	hasInput   bool
}

// NewMonitor returns a monitor that reads the clock from now, or the system's.
func NewMonitor(now func() time.Time) *Monitor {
	if now == nil {
		now = time.Now
	}
	return &Monitor{now: now, turn: Unknown}
}

// WatchRequests says the proxy reports model requests to this monitor. Without it, or
// before the first request, that signal is missing and nothing is nudged.
func (m *Monitor) WatchRequests() { m.mu.Lock(); m.hasProxy = true; m.mu.Unlock() }

// WatchInput says the terminal's input passes this monitor. Without it a draft
// can't be seen, and nothing is nudged.
func (m *Monitor) WatchInput() { m.mu.Lock(); m.hasInput = true; m.mu.Unlock() }

// Hook takes in one event from the agent's hooks. Events it doesn't know change
// nothing.
func (m *Monitor) Hook(event string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch event {
	case EventSubmit:
		m.turn = Busy
		m.submits++
		m.input = false // the submit took whatever was typed
	case EventStop:
		// A Stop doesn't end a permission request: the agent sends none when the
		// person says no, so blocked stays until a tool finishes or a prompt is
		// submitted.
		if m.turn != Blocked {
			m.turn = Idle
		}
	case EventPermission:
		m.turn = Blocked
	case EventToolDone:
		if m.turn == Blocked {
			m.turn = Busy
		}
	}
}

// Input takes in bytes the person typed, before they go to the agent. What the
// terminal sends by itself, with no key pressed, isn't typing: see typed.
func (m *Monitor) Input(b []byte) {
	if !typed(b) {
		return
	}
	m.mu.Lock()
	m.input = true
	m.lastInput = m.now()
	m.mu.Unlock()
}

// RequestStart and RequestEnd bracket a model request at the proxy.
func (m *Monitor) RequestStart() {
	m.mu.Lock()
	m.inflight++
	m.sawRequest = true
	m.mu.Unlock()
}

func (m *Monitor) RequestEnd() {
	m.mu.Lock()
	if m.inflight > 0 {
		m.inflight--
	}
	m.lastEnd = m.now()
	m.mu.Unlock()
}

// Submits counts the prompts submitted so far. A nudge that landed makes it go up.
func (m *Monitor) Submits() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.submits
}

// Verdict is whether a nudge may go now, and if not, why in a few words.
type Verdict struct {
	OK     bool
	Reason string
}

// Check says whether the agent is idle and the person away. Every signal has to agree.
func (m *Monitor) Check() Verdict {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	switch {
	case !m.hasProxy || !m.hasInput:
		return Verdict{Reason: "omni can't see all of what the agent is doing"}
	case m.turn == Unknown:
		return Verdict{Reason: "the agent's hooks haven't reported yet"}
	case m.turn == Blocked:
		return Verdict{Reason: "a permission prompt is open"}
	case m.turn == Busy:
		return Verdict{Reason: "the agent is working"}
	case !m.sawRequest:
		return Verdict{Reason: "no model request has been seen at the proxy"}
	case m.inflight > 0 || now.Sub(m.lastEnd) < RequestQuiet:
		return Verdict{Reason: "a model request is in flight or just ended"}
	case m.input:
		return Verdict{Reason: "you have typed since the last prompt"}
	case !m.lastInput.IsZero() && now.Sub(m.lastInput) < InputQuiet:
		return Verdict{Reason: "you are typing"}
	}
	return Verdict{OK: true}
}

// typed says whether b holds anything but what a terminal sends by itself: focus
// in and out, which an agent that turns on focus reporting gets whenever the person
// switches windows (to answer omni approve, say), and replies to the agent's own
// queries (OSC colours and titles, device attributes, mode and keyboard reports).
// Only sequences no key sends are left out, so anything else, a sequence cut in two
// included, still counts: a missed draft would be typed over, and a nudge held back
// only waits.
func typed(b []byte) bool {
	for len(b) > 0 {
		n := terminalReport(b)
		if n == 0 {
			return true
		}
		b = b[n:]
	}
	return false
}

// terminalReport is the length of the terminal-sent sequence b starts with, or 0.
func terminalReport(b []byte) int {
	switch {
	case bytes.HasPrefix(b, []byte("\x1b[I")), bytes.HasPrefix(b, []byte("\x1b[O")):
		return 3
	case bytes.HasPrefix(b, []byte("\x1b]")):
		// OSC, ended by BEL or ST.
		for i := 2; i < len(b); i++ {
			if b[i] == 0x07 {
				return i + 1
			}
			if b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\' {
				return i + 2
			}
		}
		return 0
	case bytes.HasPrefix(b, []byte("\x1b[?")):
		// A private CSI reply: parameters, an optional $, then c, y or u.
		for i := 3; i < len(b); i++ {
			c := b[i]
			switch {
			case c >= '0' && c <= '9', c == ';', c == '$' && i+1 < len(b) && b[i+1] == 'y':
				continue
			case c == 'c', c == 'y' && b[i-1] == '$', c == 'u':
				return i + 1
			}
			return 0
		}
	}
	return 0
}
