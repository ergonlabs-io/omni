package loop

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop/project"
)

// view is what a turn's steps ask of the log, folded as entries arrive. Each step
// used to read the whole log to ask it, so a step's cost grew with the session's
// length: now a step reads only what is new since the last one. The slice functions
// these answer for (unseenInput, waitingNotice, todoStale) fold the same way, so
// there is one reading of the log, and a test compares the two at every entry.
type view struct {
	mu   sync.Mutex
	seq  uint64 // the latest entry taken in
	work Work
	steps
}

// steps is the part of view that is a pure fold, with no log to read.
type steps struct {
	mail inbox.Queue
	// waitingAt is the latest notice of waiting mail.
	waitingAt uint64
	todo      todoFold
	turns     turnFold
	said      saidFold
}

func (s *steps) add(e event.Entry) {
	s.mail.Add(e)
	s.todo.add(e)
	s.turns.add(e)
	s.said.add(e)
	if _, ok := e.Item.Body.(event.UserMessage); ok && strings.HasPrefix(string(e.Item.ID), waitingItem) {
		s.waitingAt = e.Seq
	}
}

// waiting is waitingNotice's answer.
func (s *steps) waiting(since uint64) (string, bool) {
	if s.waitingAt > since {
		since = s.waitingAt
	}
	return waitingText(s.mail.Pending(), since)
}

// todoFold is todoStale an entry at a time.
type todoFold struct {
	listed     bool // a list has been written
	unfinished bool // the latest list has work left
	noted      bool // clients have been told it's stale since it was written
	calls      int  // model calls since it was written
}

func (t *todoFold) add(e event.Entry) {
	switch b := e.Item.Body.(type) {
	case event.Usage:
		if b.Scope == ModelCallScope {
			t.calls++
		}
	case event.Notice:
		if b.Code == NoticeTodoStale {
			t.noted = true
		}
	case event.Todo:
		*t = todoFold{listed: true, unfinished: slices.ContainsFunc(b.Steps, func(s event.TodoStep) bool { return s.Status != event.StepCompleted })}
	}
}

func (t *todoFold) stale() bool { return t.listed && !t.noted && t.calls >= staleAfter && t.unfinished }

// turnFold is what a turn asks of the log as it starts and ends, and the todo tool
// of its tasks, an entry at a time: each used to read the whole log.
type turnFold struct {
	// sinceEnd is what interruptWaiting looks at, since the latest turn's end, past
	// which it never looks: interrupts, turn starts and the messages of anyone but
	// omni, with nothing of a message but its source.
	sinceEnd []event.Entry
	// prompt is the latest message of anyone but omni, with nothing but its source,
	// and scheduled the deliveries of scheduled messages, which priority reads.
	prompt    *event.Entry
	scheduled map[event.ItemID]bool
	// stepsOf and slots are the latest turn's model calls, by item ID: stepsTaken
	// of that turn. Turns don't overlap, so an earlier one has no more.
	stepsOf event.TurnID
	slots   map[event.ItemID]bool
	// requests are the approvals still waiting, and tasks every task on the log.
	requests unanswered
	tasks    map[event.TaskID]bool
	// heard is what the latest turn to ask anything has heard: see stop.go.
	heard heardFold
}

func (t *turnFold) add(e event.Entry) {
	t.requests.add(e)
	t.heard.add(e)
	switch b := e.Item.Body.(type) {
	case event.Notice:
		switch b.Code {
		case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
			t.sinceEnd = append(t.sinceEnd[:0], cutDown(e))
		case NoticeInterrupt, NoticeTurnStarted:
			t.sinceEnd = append(t.sinceEnd, cutDown(e))
		}
	case event.UserMessage:
		if b.Source != event.SourceSystem {
			c := cutDown(e)
			t.sinceEnd = append(t.sinceEnd, c)
			t.prompt = &c
		}
	case event.PeerMessage:
		if b.Schedule != nil {
			if t.scheduled == nil {
				t.scheduled = map[event.ItemID]bool{}
			}
			t.scheduled[inbox.DeliveryID(e.Item.ID)] = true
		}
	case event.ModelOutput:
		if e.TurnID == "" {
			break
		}
		if e.TurnID != t.stepsOf || t.slots == nil {
			t.stepsOf, t.slots = e.TurnID, map[event.ItemID]bool{}
		}
		t.slots[e.Item.ID] = true
	case event.Task:
		if t.tasks == nil {
			t.tasks = map[event.TaskID]bool{}
		}
		t.tasks[b.TaskID] = true
	}
}

// heardFold is Session.heard of the log, for a turn resumed after the daemon stopped:
// what it heard lived only in memory. It counts what heard counts, the first answer
// to each of the turn's own questions that is a client's no, and a stop with it; a
// person's message sent now after them lifts both, as cutInNow does. Nothing else
// lifts them: no message of a program's undoes the person's stop.
type heardFold struct {
	turn  event.TurnID
	asked map[event.ApprovalID]bool // the turn's questions not yet answered
	// refused and stopped are as on activeTurn, noted that the stop note is on the
	// log, and at the latest no they count.
	refused, stopped, noted bool
	at                      uint64
}

func (h *heardFold) add(e event.Entry) {
	switch b := e.Item.Body.(type) {
	case event.ApprovalRequest:
		if e.TurnID == "" {
			return
		}
		if e.TurnID != h.turn {
			*h = heardFold{turn: e.TurnID}
		}
		if h.asked == nil {
			h.asked = map[event.ApprovalID]bool{}
		}
		h.asked[b.ApprovalID] = true
	case event.ApprovalDecision:
		if !h.asked[b.ApprovalID] {
			return
		}
		delete(h.asked, b.ApprovalID)
		if b.IsAutomatic || (b.Decision != event.RejectOnce && b.Decision != event.RejectAlways) {
			return
		}
		h.refused, h.at = true, e.Seq
		if b.Stop {
			h.stopped = true
		}
	case event.UserMessage:
		switch {
		case b.Now():
			h.refused, h.stopped, h.noted = false, false, false
		case h.turn != "" && strings.HasPrefix(string(e.Item.ID), stopItem+string(h.turn)+":"):
			h.noted = true
		}
	}
}

// of is what turn has heard, and at which entry: nothing for any other turn.
func (h *heardFold) of(turn event.TurnID) heardFold {
	if turn == "" || turn != h.turn {
		return heardFold{}
	}
	return heardFold{refused: h.refused, stopped: h.stopped, noted: h.noted, at: h.at}
}

// cutDown is an entry as turnFold keeps it: a message's text can be long, and
// nothing here reads it.
func cutDown(e event.Entry) event.Entry {
	if m, ok := e.Item.Body.(event.UserMessage); ok {
		e.Item.Body = event.UserMessage{Source: m.Source}
	}
	return e
}

// interrupted is interruptWaiting of the log.
func (t *turnFold) interrupted(turn event.TurnID) bool { return interruptWaiting(t.sinceEnd, turn) }

// stepsTaken is stepsTaken of the log.
func (t *turnFold) stepsTaken(turn event.TurnID) int {
	if turn != t.stepsOf {
		return 0
	}
	return len(t.slots)
}

// priority says how soon a turn's requests go, for a session nothing else started.
// A person is waiting on a turn their own message started.
func (t *turnFold) priority() capacity.Priority {
	switch {
	case t.prompt == nil:
		return capacity.Background
	case t.prompt.Item.Body.(event.UserMessage).Source == event.SourceHuman:
		return capacity.Active
	case t.scheduled[t.prompt.Item.ID]:
		return capacity.Scheduled
	}
	return capacity.Background
}

// unanswered is Unanswered of the log.
func (t *turnFold) unanswered() []event.ApprovalRequest { return slices.Clone(t.requests.open) }

// catchUp takes in what the log has past what the view has seen, a page at a time,
// so the first look at a long log holds a page of it and not all of it. The caller
// holds mu.
func (v *view) catchUp(ctx context.Context, log project.Log) error {
	_, err := Stream(ctx, log, v.seq+1, func(e event.Entry) error {
		v.work.Add(e)
		v.steps.add(e)
		v.seq = e.Seq
		return nil
	})
	return err
}

// look catches the view up and answers from it.
func (s *Session) look(ask func(v *view)) error {
	s.view.mu.Lock()
	defer s.view.mu.Unlock()
	if err := s.view.catchUp(s.logCtx, s.cfg.Log); err != nil {
		return err
	}
	ask(&s.view)
	return nil
}

// saidFold keeps the latest messages the person typed in this session, which are
// the only words omni's browser may type into a page without asking each time. A
// peer's, a parent's or omni's own messages are not the person's.
type saidFold struct {
	texts []string
}

// The person's messages the browser may type from, and how much of each.
const (
	saidKept  = 3
	saidBytes = 8 << 10
)

func (f *saidFold) add(e event.Entry) {
	m, ok := e.Item.Body.(event.UserMessage)
	if !ok || m.Source != event.SourceHuman {
		return
	}
	var b strings.Builder
	for _, p := range m.Content {
		if p.Type == event.PartText {
			b.WriteString(p.Text)
			b.WriteString("\n")
		}
	}
	text := strings.TrimSpace(b.String())
	if text == "" {
		return
	}
	if len(text) > saidBytes {
		text = text[:saidBytes]
	}
	f.texts = append(f.texts, text)
	f.texts = f.texts[max(0, len(f.texts)-saidKept):]
}

// said is the person's latest messages, oldest first.
func (s *Session) said() []string {
	var out []string
	if err := s.look(func(v *view) { out = slices.Clone(v.said.texts) }); err != nil {
		return nil
	}
	return out
}
