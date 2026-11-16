package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// What a stop did to a project's browser.
const (
	StopBrowserStopped    = "stopped"
	StopBrowserNotRunning = "not_running"
	StopBrowserNone       = "none"
)

// NoticeInterrupt is the code of an interrupt on the log. A stop's is one too, which a
// turn takes as any other, and only its text, StopText, says a person stopped it.
const (
	NoticeInterrupt = noticeInterrupt
	StopText        = "stopped by a person"
)

// sessionStop is a person's stop (BR-14), which needs nothing from the model: no model
// call is made, and nothing a model or a page says can hold it up or answer it. It
// interrupts the session's turn and the turn of every session below it, as an
// interrupt does, which ends a step in flight and answers no to a question waiting.
// Then it stops the project's browser: every step judged before the stop is forgotten,
// so none of them can be taken after it, and every page stops loading. The session
// stays as it was otherwise, for a person to talk to again. A stop is a no, so like
// a no it needs no terminal token.
func (c *call) sessionStop(p StopParams) (StopResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return StopResult{}, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return StopResult{}, err
	}
	if why := stopRefused(meta, c.s.alive(meta, nil)); meta.Kind != nativeKind && meta.Kind != "skillrun" && why != "" {
		return StopResult{}, fail(rpcServerError, CodeNotNative, "%s", why)
	}
	if meta.Kind == "skillrun" {
		c.s.mu.Lock()
		stop := c.s.stops[meta.ID]
		c.s.mu.Unlock()
		if stop != nil {
			stop.cancel()
		}
	}
	interrupted, err := c.s.interruptTree(c.ctx, meta.ID, key, StopText)
	if err != nil {
		return StopResult{}, err
	}
	return StopResult{Interrupted: interrupted, Browser: c.s.stopBrowser(c.ctx, meta)}, nil
}

// interruptTree interrupts a session and every live session below it that takes
// interrupts from the log. One that has ended is left, and so are its children. text
// says who stopped them, on each log.
func (s *Server) interruptTree(ctx context.Context, root event.SessionID, key, text string) ([]event.SessionID, error) {
	out := []event.SessionID{}
	seen := map[event.SessionID]bool{}
	queue := []event.SessionID{root}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		children, done, err := s.interruptOne(ctx, id, key, text, id == root)
		if err != nil {
			return nil, err
		}
		if done {
			out = append(out, id)
		}
		queue = append(queue, children...)
	}
	return out, nil
}

// interruptOne puts a stop's interrupt on one session's log, and says who its children
// are. A child run by a terminal can't be told this way, and is passed over.
func (s *Server) interruptOne(ctx context.Context, id event.SessionID, key, text string, root bool) ([]event.SessionID, bool, error) {
	if !root {
		meta, err := s.cfg.Sessions.Get(ctx, id)
		if err != nil {
			return nil, false, err
		}
		if meta.Kind != nativeKind && !meta.Headless {
			return nil, false, nil
		}
	}
	l, err := s.hub.use(ctx, id)
	if err != nil {
		return nil, false, err
	}
	defer s.hub.done(l)
	view := l.w.view()
	if view.ended {
		return nil, false, nil
	}
	if _, err := l.w.once(ctx, noticeItem(itemIDFor(key), noticeInterrupt, text), guardNone); err != nil {
		return nil, false, err
	}
	children := make([]event.SessionID, len(view.children))
	for i, child := range view.children {
		children[i] = child.id
	}
	return children, true, nil
}

// ParentStopText is the interrupt a parent's stop (inbox.Stop) puts on its child's
// log, and on the log of every session below it, in place of StopText.
const ParentStopText = "stopped by its parent session"

// stopChild is a parent's stop of its child: a message of type inbox.Stop. It ends the
// child's turn and every turn below it in exactly the way a person's stop does
// (sessionStop), so a call the child is running is ended, mutating or not, as a
// person's stop ends it and unlike a "now" message, which lets those finish. Each
// session stays, idle, and a turn is started again only by its parent's urgent message
// or a person: see loop's deliverable. The project's browser is left alone, as other
// sessions may be using it, and a person's stop is the one that stops it.
//
// Only a session's own children can be stopped, whatever policy allows: the daemon
// knows who is whose, and policy has had its say (the message scope "stop") before
// this. Stopping a child stops what is below it, so that is every descendant. Nothing
// goes in anyone's inbox: the stop is on the sender's log as its message call.
func (s *Server) stopChild(ctx context.Context, from event.SessionID, r reached, env inbox.Envelope) (loop.Posted, error) {
	if r.authority != inbox.AuthorityParent {
		return loop.Posted{}, fmt.Errorf("a session can only stop its own children, and %s is not one of them", r.id)
	}
	target, err := s.cfg.Sessions.Get(ctx, r.id)
	if err != nil {
		return loop.Posted{}, err
	}
	if target.Kind != nativeKind && !target.Headless {
		return loop.Posted{}, fmt.Errorf("%s is run by a terminal, which a stop can't reach", r.id)
	}
	stopped, err := s.interruptTree(ctx, r.id, "stop\x00"+string(from)+"\x00"+env.MessageID, ParentStopText+" "+string(from))
	if err != nil {
		return loop.Posted{}, err
	}
	if len(stopped) == 0 {
		return loop.Posted{}, fmt.Errorf("session %s has ended: there is nothing of it to stop", r.id)
	}
	return loop.Posted{To: r.id, Stopped: stopped}, nil
}

// stopBrowser stops a session's project's browser, if it has one running. A browser
// that can't be reached is reported as none: the interrupts have been sent whatever
// it says, and those are what end a step.
func (s *Server) stopBrowser(ctx context.Context, meta event.SessionMeta) string {
	if s.cfg.Browsers == nil || meta.ProjectID == "" {
		return StopBrowserNone
	}
	v, err := s.cfg.Browsers.View(ctx, meta)
	if err != nil {
		return StopBrowserNone
	}
	defer v.Close()
	if v.Refused() != nil {
		return StopBrowserNone
	}
	if _, err := v.Do(ctx, map[string]any{"op": "stop"}); err != nil {
		if errors.Is(err, firstparty.ErrNotRunning) {
			return StopBrowserNotRunning
		}
		return StopBrowserNone
	}
	s.panes().poke(meta.ProjectID)
	return StopBrowserStopped
}
