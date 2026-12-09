package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A wrapped session's tree.
//
// A wrapped session is the top of a tree of native sessions, and never anything but
// the top: nothing spawns a wrapped session. What Claude Code or Codex start for
// themselves is theirs, observed and linked from the wire, and isn't part of it.
// Its children are linked on its own log, as a native parent's are, so everything that
// adds up a tree, cancels one or carries a message between parent and child reads it
// the same way. That holds it to the same limits: depth counts from it, the tree's
// tokens, time and tasks are shared with everything below it, and its own model calls,
// as the proxy logs them, count from its first child as a native top's do. Nothing
// stops the wrapped agent's own calls, which only the proxy sees and never fails, but
// the tree's limits do stop it starting another child.
//
// Stricter than a native parent, where there was a choice:
//   - A child always runs in the background with its result for the inbox: a call
//     that waited would hold every other bridge call up behind it.
//   - It starts fresh in its parent's folders, as they stand with the grants on the
//     parent's log, and with nothing else: no fork, as a wrapped log isn't a
//     conversation a native model can carry on, no worktree and no browser child.
//   - A session woken to answer a question starts nothing.
//   - Its launch process going ends the children it started, where a native parent's
//     would carry on: nobody is left to answer them or read how they end.
//   - Anything policy would put to a person, or doesn't allow outright, goes to a
//     person through the session's log, as a bridge send does (personSends).

// wrappedSpawnTool is the native tool whose rules a wrapped session's spawn answers to.
const wrappedSpawnTool = "spawn"

// Spawn implements bridge.Session. It takes the steps the spawn tool does, policy and
// then Nest.Spawn, with a person to say yes where a rule asks or allows within a
// budget, as for a send.
func (b *bridgeSession) Spawn(ctx context.Context, id event.ToolCallID, args json.RawMessage, in bridge.SpawnInput) (bridge.Child, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if b.request != nil {
		defer context.AfterFunc(b.request, cancel)()
	}
	meta, err := b.s.cfg.Sessions.Get(ctx, b.id)
	if err != nil {
		return bridge.Child{}, err
	}
	if meta.Role == event.RoleWake {
		return bridge.Child{}, errors.New("a session woken to answer a question can't start a child session")
	}
	if b.s.cfg.Native == nil {
		return bridge.Child{}, errors.New("this daemon runs no native sessions, so it can't start a child session")
	}
	check, err := b.policy(ctx)
	if err != nil {
		return bridge.Child{}, err
	}
	call := tools.Call{ID: id, Name: wrappedSpawnTool, Input: args}
	env := tools.Env{Policy: personSends(check), Sink: lineSink{line: b.line}, Gate: lineGate{line: b.line}}
	if err := loop.AuthorizeCall(ctx, call, env); err != nil {
		return bridge.Child{}, err
	}
	n := &nest{s: b.s, id: b.id}
	res, err := n.Spawn(ctx, loop.Spawn{Call: id, Task: in.Task, Model: loop.ChosenModel(in.Model), Wake: event.WakeOnResult})
	if err != nil {
		return bridge.Child{}, err
	}
	b.s.endWithLaunch(b.line)
	return bridge.Child{Session: res.SessionID, Status: string(res.Status)}, nil
}

// Child implements bridge.Session. Only a child of this session's is anyone's to ask
// about here, and its result is the one delivered to this session's log.
func (b *bridgeSession) Child(ctx context.Context, session string, wait time.Duration) (bridge.Child, error) {
	if b.request != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(b.request, cancel)()
	}
	id := event.SessionID(session)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		moved := b.line.changes()
		children := b.line.view().children
		i := slices.IndexFunc(children, func(c childRef) bool { return c.id == id })
		if i < 0 {
			return bridge.Child{}, fmt.Errorf("%s is no child session of this one", session)
		}
		state := children[i].state
		if !childLive(state) {
			return b.result(ctx, id, string(state))
		}
		if wait <= 0 {
			return bridge.Child{Session: id, Status: string(state)}, nil
		}
		select {
		case <-moved:
		case <-timer.C:
			return bridge.Child{Session: id, Status: string(state)}, nil
		case <-b.line.lost:
			return bridge.Child{Session: id, Status: string(state)}, nil
		case <-ctx.Done():
			return bridge.Child{}, ctx.Err()
		}
	}
}

// result is how a child ended, as its parent's log has it.
func (b *bridgeSession) result(ctx context.Context, id event.SessionID, state string) (bridge.Child, error) {
	entries, err := b.line.entries(ctx)
	if err != nil {
		return bridge.Child{}, err
	}
	out := bridge.Child{Session: id, Status: state}
	for _, e := range entries {
		if res, ok := e.Item.Body.(event.Result); ok && e.Item.ID == event.ItemID("result:"+string(id)) {
			out.Summary, out.Artifacts = loop.Summary(res), res.Artifacts
		}
	}
	return out, nil
}

// endWithLaunch cancels the children a wrapped session started, and all below them,
// once its launch process has gone. It watches each launch once. A daemon that is
// stopping leaves them be, for the next one to settle.
func (s *Server) endWithLaunch(line *remote) {
	if _, watched := s.launchTrees.LoadOrStore(line, struct{}{}); watched {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer s.launchTrees.Delete(line)
		select {
		case <-line.lost:
		case <-s.runs.Done():
		}
		if s.runs.Err() != nil {
			return
		}
		for _, c := range line.view().children {
			s.mu.Lock()
			running := s.children[c.id] != nil
			s.mu.Unlock()
			if !childLive(c.state) || !running {
				continue
			}
			if _, err := s.cancelTree(s.runs, c.id, "launch-gone\x00"+string(c.id)); err != nil {
				s.logf("session %s: cancel child %s, as its launch has gone: %v", line.id, c.id, err)
			}
		}
	}()
}
