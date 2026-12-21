package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// A session that has taken in something it can't vouch for can have a process try to
// answer its own approvals. Anything running as this user can open the socket, so
// the socket can't tell them from a person, and a yes to a tainted session's approval
// needs a token. Only a client at a terminal gets one. This narrows self-approval and
// doesn't end it: see the limits in the permissions docs.
//
// isatty would prove nothing, because a wrapped agent runs on a terminal the launch
// made for it, and everything it starts inherits that. So the daemon asks the kernel
// about the process that connected, whatever the client says of itself. The token is
// an HMAC of the terminal under a key that lives in this process, so it's kept nowhere
// and a restart ends it, and it only works from the terminal it was given to. The
// client holds it in memory: it's never in a file, on a command line or in an
// environment, so no session starts with it.

// approvalTokenLife is how long a token lasts. A client asks for one when it needs
// one, so this only bounds a token that got out.
const approvalTokenLife = 10 * time.Minute

// processTable is what the daemon asks about the processes around it.
type processTable interface {
	Get(pid int) (peer.Process, error)
	Snapshot() (map[int]peer.Process, error)
	Session(pid int) (int, error)
}

type kernelProcs struct{}

func (kernelProcs) Get(pid int) (peer.Process, error)       { return peer.Get(pid) }
func (kernelProcs) Snapshot() (map[int]peer.Process, error) { return peer.Snapshot() }
func (kernelProcs) Session(pid int) (int, error)            { return peer.Session(pid) }

// connPeer is the process that opened a connection, as it was then.
type connPeer struct {
	pid   int
	start string
	// nc is the socket, for asking the kernel who is at its other end later
	// (onepress.go): an audit token can't be read at accept alone, as exec keeps a
	// PID but changes the token.
	nc net.Conn
}

// procID is a process as sessionReach knows it: its PID and when it started, so a
// reused PID isn't taken for it.
type procID struct {
	pid   int
	start string
}

type connPeerKey struct{}

// connContext notes who connected as the connection arrives, which is the only time
// that can be read: macOS changes its answer as a socket gets used.
func (s *Server) connContext(ctx context.Context, nc net.Conn) context.Context {
	who := connPeer{nc: nc}
	if pid := s.peerOf(nc); pid > 0 {
		if p, err := s.procs.Get(pid); err == nil {
			who.pid, who.start = pid, p.Start
		}
	}
	return context.WithValue(ctx, connPeerKey{}, who)
}

// terminal is what a token is bound to.
type terminal struct {
	device  uint64
	session int
}

func notAtATerminal(format string, a ...any) (terminal, error) {
	return terminal{}, fail(rpcServerError, CodeNotPermitted, format, a...)
}

// terminal says which terminal this client is at, or why it doesn't count as being
// at one. It has to be the same process that connected, in the foreground of a
// terminal, and it can't have come from a session, or be on a terminal one is using.
func (c *call) terminal() (terminal, error) {
	s, who := c.s, c.c.peer
	if who.pid <= 0 {
		return notAtATerminal("the daemon can't tell which process this client is")
	}
	table, err := s.procs.Snapshot()
	if err != nil {
		return notAtATerminal("the daemon can't read the process table: %v", err)
	}
	me, ok := table[who.pid]
	switch {
	case !ok || me.Start != who.start:
		return notAtATerminal("the process that opened this connection has gone")
	case me.TTY == 0:
		return notAtATerminal("this client has no terminal")
	case !me.Foreground():
		return notAtATerminal("this client isn't in the foreground of its terminal")
	}
	if why := s.sessionsReach(c.ctx, table, me); why != "" {
		return notAtATerminal("%s", why)
	}
	sid, err := s.procs.Session(me.PID)
	if err != nil {
		return notAtATerminal("the daemon can't read this client's session: %v", err)
	}
	return terminal{me.TTY, sid}, nil
}

// sessionsReach says how a session reaches process me, or "" if none does: a session,
// or this daemon, started it, or a session runs on its terminal. A process can leave
// the launch's tree and stay on its terminal, so the terminals count as well as the
// tree. A process with no terminal is judged by the tree alone.
func (s *Server) sessionsReach(ctx context.Context, table map[int]peer.Process, me peer.Process) string {
	why, err := s.reachOf(ctx, table, me)
	if err != nil {
		return err.Error()
	}
	return why
}

// reachOf is sessionsReach, with the daemon not being able to tell kept apart, as an
// error, from a session reaching me.
// What reachOf says. A client a session started is inside its process tree. One
// on a terminal a session runs on may be the person's own, as with a shell they
// went back to after suspending a wrapped agent, so it can't be told apart and
// is refused, but nothing is held against the session for it.
const (
	reachStarted  = "this client was started by a session"
	reachTerminal = "a session is running on this client's terminal"
)

func (s *Server) reachOf(ctx context.Context, table map[int]peer.Process, me peer.Process) (string, error) {
	holders, err := s.launches(ctx)
	if err != nil {
		return "", fmt.Errorf("the daemon can't read which sessions are running: %v", err)
	}
	inside := make(map[int]bool, len(holders)+1)
	inside[s.self] = true
	for pid := range holders {
		inside[pid] = true
	}
	if descends(table, me.PID, inside) {
		return reachStarted, nil
	}
	if me.TTY == 0 {
		return "", nil
	}
	for _, p := range table {
		if p.TTY == me.TTY && descends(table, p.PID, holders) {
			return reachTerminal, nil
		}
	}
	return "", nil
}

// descends reports whether anything above pid is in roots.
func descends(table map[int]peer.Process, pid int, roots map[int]bool) bool {
	_, ok := ancestorIn(table, pid, roots)
	return ok
}

// ancestorIn is the nearest process above pid that is in roots.
func ancestorIn[V any](table map[int]peer.Process, pid int, roots map[int]V) (int, bool) {
	for range len(table) {
		p, ok := table[pid]
		if !ok {
			return 0, false
		}
		if _, ok := roots[p.PPID]; ok {
			return p.PPID, true
		}
		pid = p.PPID
	}
	return 0, false
}

// launches returns the launch processes holding sessions, not counting this daemon.
func (s *Server) launches(ctx context.Context) (map[int]bool, error) {
	held, err := s.holders(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(held))
	for pid := range held {
		out[pid] = true
	}
	return out, nil
}

// holders returns each launch process holding a session, not counting this daemon,
// with the session it holds. Holder takes a session's lease for a moment, so it is
// asked only about sessions that haven't ended: a session that ended has let go of
// its lease, and a client can't be started by what is no longer running.
func (s *Server) holders(ctx context.Context) (map[int]event.SessionID, error) {
	sums, err := s.sums.all(ctx)
	if err != nil {
		return nil, err
	}
	holders := map[int]event.SessionID{}
	for _, sum := range sums {
		if sum.fold.ended {
			continue
		}
		holder, err := s.cfg.Sessions.Holder(ctx, sum.meta.ID)
		switch {
		case errors.Is(err, sessionlog.ErrNoHolder), errors.Is(err, sessionlog.ErrNotFound), errors.Is(err, sessionlog.ErrNewerFormat):
		case err != nil:
			return nil, err
		case holder.PID > 0 && holder.PID != s.self:
			holders[holder.PID] = sum.meta.ID
		}
	}
	return holders, nil
}

func (s *Server) tokenMAC(t terminal, expires int64) []byte {
	mac := hmac.New(sha256.New, s.tokenKey)
	fmt.Fprintf(mac, "%d\x00%d\x00%d", expires, t.device, t.session)
	return mac.Sum(nil)
}

func (s *Server) tokenFor(t terminal, expires int64) string {
	return strconv.FormatInt(expires, 10) + "." + base64.RawURLEncoding.EncodeToString(s.tokenMAC(t, expires))
}

// approvalAuthenticate gives a client at a terminal its token.
func (c *call) approvalAuthenticate(Empty) (AuthenticateResult, error) {
	if c.c.scoped() {
		return AuthenticateResult{}, c.c.noToken()
	}
	t, err := c.terminal()
	if err != nil {
		return AuthenticateResult{}, err
	}
	return AuthenticateResult{Token: c.s.tokenFor(t, c.s.now().Add(approvalTokenLife).Unix())}, nil
}

// holdsToken reports whether token is good for this client, now, on the terminal
// it's at. Each use looks at the terminal again, so a token that got out is no use
// from anywhere else, and neither is one whose client has stopped qualifying.
func (c *call) holdsToken(token string) bool {
	when, sum, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	expires, err := strconv.ParseInt(when, 10, 64)
	if err != nil || c.s.now().Unix() >= expires {
		return false
	}
	mac, err := base64.RawURLEncoding.DecodeString(sum)
	if err != nil {
		return false
	}
	t, err := c.terminal()
	return err == nil && hmac.Equal(mac, c.s.tokenMAC(t, expires))
}

func newTokenKey() []byte {
	key := make([]byte, sha256.Size)
	rand.Read(key)
	return key
}

// noToken is the refusal of an approval token to a scoped client: a named client
// or a paired device has no terminal here.
func (c *conn) noToken() error {
	c.remoteRefused("approval.authenticate", "remote_token")
	return fail(rpcServerError, CodeNotPermitted,
		"a client on another device can't get an approval token: a yes to a tainted session's approval needs a person at a terminal on this device")
}
