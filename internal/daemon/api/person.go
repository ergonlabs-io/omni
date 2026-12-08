package api

import (
	"context"
	"sync"
	"time"
)

// The browser pane is a person's hand on a session's browser. Taking it over, typing
// into it and steering it skip what an agent's steps go through: the plan, the
// session's rules and the questions they ask. Nothing it does is logged, and what it
// shows, like a capture, is what signed-in pages had on them. The grant alone can't
// keep that to a person, as anything running as this user can open the socket, a
// wrapped agent with network on included.
//
// So these methods, and captures, need a person: a client the daemon can place that
// no session started and no session shares a terminal with. The desktop app and a
// person's CLI are that. A process that leaves a session's tree and its terminal
// still passes, as it does for approval tokens; binding the pane to a client the
// person paired is what ends that.

// personFor is how long a connection's answer stands before it is asked again. A
// pane sends input many times a second, and a process's ancestry only changes when
// its parent goes, which leaves it less inside a session, not more.
const personFor = time.Second

// personCheck is one connection's last answer.
type personCheck struct {
	mu  sync.Mutex
	at  time.Time
	why string
}

// needsPerson marks a method only a person's client may call.
func needsPerson(m method) method {
	m.person = true
	return m
}

// notAPerson says why this connection doesn't count as a person, or "" if it does.
func (c *conn) notAPerson(ctx context.Context) string {
	c.personCheck.mu.Lock()
	defer c.personCheck.mu.Unlock()
	if now := time.Now(); c.personCheck.at.IsZero() || now.Sub(c.personCheck.at) >= personFor {
		c.personCheck.why = c.s.notAPerson(ctx, c.peer)
		c.personCheck.at = now
	}
	return c.personCheck.why
}

func (s *Server) notAPerson(ctx context.Context, who connPeer) string {
	if who.pid <= 0 {
		return "the daemon can't tell which process this client is"
	}
	table, err := s.peers.Snapshot()
	if err != nil {
		return "the daemon can't read the process table: " + err.Error()
	}
	me, ok := table[who.pid]
	if !ok || me.Start != who.start {
		return "the process that opened this connection has gone"
	}
	return s.sessionsReach(ctx, table, me)
}

// person refuses a method from a client that isn't a person's.
func (c *conn) person(ctx context.Context, method string) error {
	if why := c.notAPerson(ctx); why != "" {
		return fail(rpcServerError, CodeNotPermitted, "Only a person's own client can use %s, as the browser pane and what a browser showed are theirs: %s.", method, why)
	}
	return nil
}
