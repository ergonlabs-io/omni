package loop

import (
	"context"
	"slices"
	"strings"
	"sync"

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
}

func (s *steps) add(e event.Entry) {
	s.mail.Add(e)
	s.todo.add(e)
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

// catchUp takes in what the log has past what the view has seen. The caller holds mu.
func (v *view) catchUp(ctx context.Context, log project.Log) error {
	entries, err := log.Read(ctx, v.seq+1, 0)
	if err != nil {
		return err
	}
	for _, e := range entries {
		v.work.Add(e)
		v.steps.add(e)
		v.seq = e.Seq
	}
	return nil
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
