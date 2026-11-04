package api

import (
	"context"
	"errors"

	"github.com/ergonlabs-io/omni/internal/event"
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
	if why := stopRefused(meta, c.s.alive(meta, nil)); meta.Kind != nativeKind && why != "" {
		return StopResult{}, fail(rpcServerError, CodeNotNative, "%s", why)
	}
	interrupted, err := c.s.interruptTree(c.ctx, meta.ID, key)
	if err != nil {
		return StopResult{}, err
	}
	return StopResult{Interrupted: interrupted, Browser: c.s.stopBrowser(c.ctx, meta)}, nil
}

// interruptTree interrupts a session and every live session below it that takes
// interrupts from the log. One that has ended is left, and so are its children.
func (s *Server) interruptTree(ctx context.Context, root event.SessionID, key string) ([]event.SessionID, error) {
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
		children, done, err := s.interruptOne(ctx, id, key, id == root)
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
func (s *Server) interruptOne(ctx context.Context, id event.SessionID, key string, root bool) ([]event.SessionID, bool, error) {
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
	if _, err := l.w.once(ctx, noticeItem(itemIDFor(key), noticeInterrupt, StopText), guardNone); err != nil {
		return nil, false, err
	}
	children := make([]event.SessionID, len(view.children))
	for i, child := range view.children {
		children[i] = child.id
	}
	return children, true, nil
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
