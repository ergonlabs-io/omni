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

// Config is the same. Where prompts go, which keys and sign-ins are handed over, which
// clients may connect and what a project's sessions may reach are the person's setup,
// and each is a standing say over every session to come. A session that could change
// them would widen its own reach, or send every later prompt somewhere else, with
// nobody asked. So the methods that change them need a person too, by the same test.
// That test keeps a native session's commands out. A wrapped agent with access to the
// socket can get around it, as above.

// needsPerson marks a method only a person's client may call, for why: what it
// touches, in words that end "...are theirs".
func needsPerson(why string, m method) method {
	m.person, m.personWhy = true, why
	return m
}

// The reasons a method is a person's, as the refusal says them.
const (
	personsBrowser   = "the browser pane and what a browser showed are theirs"
	personsSetup     = "this machine's setup is theirs"
	personsProject   = "what a project's sessions may reach is theirs to say"
	personsSignIns   = "their keys and sign-ins are theirs"
	personsSharing   = "who may connect, and what they see, is theirs to say"
	personsHistory   = "the record of past sessions is theirs"
	personsDocuments = "their documents' passwords are theirs"
)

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
	table, err := s.procs.Snapshot()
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
func (c *conn) person(ctx context.Context, m method) error {
	return c.personFor(ctx, m.name, m.personWhy)
}

// personFor refuses what a call asks for, named as what, from a client that isn't a
// person's, for why. A method that needs a person only for some of what it can be
// asked calls it itself.
func (c *conn) personFor(ctx context.Context, what, why string) error {
	if not := c.notAPerson(ctx); not != "" {
		return fail(rpcServerError, CodeNotPermitted, "Only a person's own client can use %s, as %s: %s.", what, why, not)
	}
	return nil
}
