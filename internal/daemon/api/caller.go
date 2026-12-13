package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
)

// Making a schedule, giving one longer and turning one back on say it may run with
// nobody there, which is a person's to say. Anything running as this user can open the
// socket, so the socket's grants say nothing of who is asking: a session's commands can
// run `omni schedule`, and a wrapped agent can call the socket itself.
//
// So the daemon places the client. A person's own client says what it likes. Anything
// else is taken to be the session whose process it is. That session may undo only its
// own pause of a schedule it wrote, keeping what a person approved. It can't make or
// extend one from the socket, which has no way to ask: its schedule tools ask. A client
// that can't be placed in a session, and isn't a person's, is refused.
//
// A wrapped session's launch holds its lease, so its holder's pid names it. A native
// session's commands are started by this daemon, and each call's process group is in
// its log once the command starts (event.ToolCall.Process), so a process whose
// ancestry reaches a live group leader of one is that session's.
//
// What this tells apart is a person's own client from a native session's commands
// under omni's sandbox, which can't leave it ([sandbox] external commands can). It is
// not a wall against a wrapped agent: one with access to the socket can start a
// process that leaves its tree and its terminal (setsid, script), and that process
// passes as a person's, as it does for approval tokens and the browser pane.

// caller is who a call is from, for what needs a person or a session for itself.
type caller struct {
	person  bool            // a person's own client, or a device they marked as their own
	session event.SessionID // else the session whose process this is
	tainted bool            // that session holds outside content
	firing  bool            // a schedule's run is going on in that session's tree now
}

// callerOf places this call's client, or refuses it, saying what it was asking to do.
func (c *call) callerOf(doing string) (caller, error) {
	if r := c.c.remote; r != nil {
		// A paired device is a person's hand from elsewhere, when they marked it as their
		// own. It has no process here to place, and no session's process can be one.
		if r.Own {
			return caller{person: true}, nil
		}
		return caller{}, fail(rpcServerError, CodeNotPermitted, "Only a person's own device can %s: this one wasn't marked as theirs.", doing)
	}
	why := c.c.notAPerson(c.ctx)
	if why == "" {
		return caller{person: true}, nil
	}
	id, unplaced := c.s.sessionOf(c.ctx, c.c.peer)
	if id == "" {
		return caller{}, fail(rpcServerError, CodeNotPermitted, "Only a person's own client, or a session for itself, can %s: %s, and %s.", doing, why, unplaced)
	}
	who := caller{session: id}
	var err error
	if who.firing, err = c.s.sched.firingTree(c.ctx, id); err != nil {
		return caller{}, err
	}
	if who.tainted, err = c.s.sched.tainted(c.ctx, id); err != nil {
		return caller{}, err
	}
	return who, nil
}

// sessionOf is the session whose process opened a connection, or "" and why none is.
func (s *Server) sessionOf(ctx context.Context, who connPeer) (event.SessionID, string) {
	if who.pid <= 0 {
		return "", "the daemon can't tell which process it is"
	}
	table, err := s.procs.Snapshot()
	if err != nil {
		return "", "the daemon can't read the process table: " + err.Error()
	}
	me, ok := table[who.pid]
	if !ok || me.Start != who.start {
		return "", "the process that opened this connection has gone"
	}
	holders, err := s.holders(ctx)
	if err != nil {
		return "", fmt.Sprintf("the daemon can't read which sessions are running: %v", err)
	}
	if pid, ok := ancestorIn(table, me.PID, holders); ok {
		return holders[pid], ""
	}
	if me.TTY != 0 {
		var on []event.SessionID
		for _, p := range table {
			if p.TTY != me.TTY {
				continue
			}
			if pid, ok := ancestorIn(table, p.PID, holders); ok && !slices.Contains(on, holders[pid]) {
				on = append(on, holders[pid])
			}
		}
		switch len(on) {
		case 1:
			return on[0], ""
		case 0:
		default:
			return "", "more than one session runs on its terminal"
		}
	}
	if !descends(table, me.PID, map[int]bool{s.self: true}) {
		return "", "no session started it"
	}
	id, err := s.commandOf(ctx, table, me)
	switch {
	case err != nil:
		return "", fmt.Sprintf("the daemon can't read which session's command it is: %v", err)
	case id == "":
		return "", "it isn't any session's command"
	}
	return id, ""
}

// commandOf is the native session one of whose commands me is part of: a process from
// me up to this daemon is the live leader of a group a call in that session's log
// started. Each command is a child of this daemon that leads its own group, and the
// daemon reaps no one else's orphans, so a process whose ancestry reaches the daemon
// passes through its command's leader. A group whose leader has gone can't be told
// from a pid used again, so it places nothing.
func (s *Server) commandOf(ctx context.Context, table map[int]peer.Process, me peer.Process) (event.SessionID, error) {
	var chain []peer.Process
	for p, ok := me, true; ok && p.PID != s.self && len(chain) < len(table); p, ok = table[p.PPID] {
		chain = append(chain, p)
	}
	ours := func(ref *event.ProcessRef) bool {
		if ref == nil {
			return false
		}
		leader, ok := table[ref.PGID]
		if !ok || leader.Start != ref.Start {
			return false
		}
		return slices.ContainsFunc(chain, func(p peer.Process) bool { return p.PID == ref.PGID })
	}
	sums, err := s.sums.all(ctx)
	if err != nil {
		return "", err
	}
	var found event.SessionID
	for _, sum := range sums {
		if sum.fold.ended || sum.meta.Kind != nativeKind {
			continue
		}
		entries, err := s.cfg.Sessions.Peek(ctx, sum.meta.ID, 0)
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			var ref *event.ProcessRef
			switch b := e.Item.Body.(type) {
			case event.ToolCall:
				ref = b.Process
			case event.MCPServer:
				ref = b.Process
			}
			if !ours(ref) {
				continue
			}
			if found != "" && found != sum.meta.ID {
				return "", fmt.Errorf("it is in commands of two sessions, %s and %s", found, sum.meta.ID)
			}
			found = sum.meta.ID
		}
	}
	return found, nil
}
