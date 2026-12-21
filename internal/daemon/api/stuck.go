package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	socketSuffix = ".sock"

	// sweepEvery is how often the daemon looks at the writer sockets, which is how
	// it finds running sessions after a restart and notices one has stopped.
	sweepEvery = 5 * time.Second
	// probeTimeout is how long a writer has to answer. It does an fsync's worth of
	// work at most, so this isn't tight.
	probeTimeout = 2 * time.Second
	// stuckProbes is how many probes in a row a writer can miss before it counts as
	// stuck. They are counted, not timed, because a laptop that sleeps stops the
	// sweep too, and that shouldn't look like a writer failing to answer.
	stuckProbes = 6

	// killGrace is the time a writer gets to end its agent and restore the terminal
	// after SIGTERM, the same five seconds a cancelled session gets.
	killGrace = 5 * time.Second
	// killWait is how long the lease gets to come free after SIGKILL.
	killWait = 5 * time.Second
	// killPoll is how often the lease is checked meanwhile.
	killPoll = 50 * time.Millisecond
)

// A writer that is alive and not answering keeps its lease, and that is on purpose.
// The lease has no timer, because a process that can't be fenced mid-write can only
// be replaced once it is dead. So:
//
//   - The sweep detects it: a socket whose writer holds the lease and misses
//     stuckProbes probes in a row. A writer that has exited has lost its lease,
//     which is a different thing, and needs no decision from anyone.
//   - Clients see it, as StuckWriter on the session, and the state goes to unknown.
//     Items get session_busy, and retrying them with the same clientMsgId is safe.
//   - The daemon never kills one of its own accord. A stopped writer can be someone
//     in a debugger or a suspended job, and killing it kills the agent in their
//     terminal, which is worse than a session the daemon can't reach.
//   - Only the owner can: a client with session.manage, naming the PID it was shown,
//     through session.killWriter. Nothing that arrives from a peer can.
//   - The kill checks first, and refuses if any check fails: the writer is stuck
//     now, a last probe goes unanswered, the lease is held, and the holder is that
//     PID and that same process, not a later one given its number.
//
// Nothing here is a security boundary. Whoever can reach this API runs as the
// owner and could call kill(2), so editing meta.json gains nothing.

// WriterSocket returns where a session's writer listens. The session's name is in
// the path because that lets a socket be cleared with the session's own lease as the
// proof, once nothing can answer to say who it was.
func WriterSocket(dir string, id event.SessionID) string {
	return filepath.Join(dir, string(id)+socketSuffix)
}

func (h *hub) socket(id event.SessionID) string { return WriterSocket(h.writers, id) }

// registered reports whether a launch process has said it serves this session.
func (h *hub) registered(id event.SessionID) bool {
	if h.writers == "" {
		return false
	}
	_, err := os.Lstat(h.socket(id))
	return err == nil
}

func (h *hub) dial(ctx context.Context, id event.SessionID) (sessionWriter, error) {
	// The summary is read from the files, which costs a stat when it's up to date. It
	// is only a place to start, so one that can't be had means starting from the top.
	var sum *summary
	if h.sums != nil {
		sum, _ = h.sums.latest(ctx, id)
	}
	r, err := dialWriter(ctx, id, h.socket(id), h.probeTimeout, h.changed, sum, h.secret)
	var unverified *unverifiedError
	h.mu.Lock()
	if errors.As(err, &unverified) {
		h.unverified[id] = unverified.reason
	} else {
		delete(h.unverified, id)
	}
	h.mu.Unlock()
	if err != nil {
		if !h.failing(id) {
			h.logf("api: writer of %s: %v", id, err)
		}
		return nil, sessionlog.ErrLeaseHeld
	}
	return r, nil
}

// keep gives a session the hub's own use, for as long as its writer lasts.
func (h *hub) keep(l *live, r *remote) {
	h.mu.Lock()
	l.refs++
	h.mu.Unlock()
	go func() {
		<-r.lost
		h.mu.Lock()
		l.dropped = true
		h.mu.Unlock()
		r.hangUp()
		h.done(l)
	}()
}

// forget clears what is known of a session's writer. The caller holds the lease, or
// knows it's free, so a socket left behind can only be a dead process's.
func (h *hub) forget(id event.SessionID) {
	h.mu.Lock()
	delete(h.misses, id)
	delete(h.unverified, id)
	h.mu.Unlock()
	if h.writers != "" {
		_ = os.Remove(h.socket(id))
	}
}

// holderAnswers says the process that meta.json names as holding a session's lease
// serves its socket, as the kernel names the server, and answers a ping, which takes
// no proof. The holder's PID is the store's word, not the kernel's: this is for telling
// a stuck writer, which is no security boundary (see above), and session.killWriter
// checks the holder again before it kills anything.
func (h *hub) holderAnswers(ctx context.Context, id event.SessionID) bool {
	holder, err := h.store.Holder(ctx, id)
	if err != nil || holder.PID <= 0 {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, h.probeTimeout)
	defer cancel()
	c, err := connect(ctx, h.socket(id))
	if err != nil {
		return false
	}
	defer c.Close()
	return c.server == holder.PID && c.Call(ctx, methodWriterPing, struct{}{}, nil) == nil
}

// unverifiedWhy is why a session's writer answers and couldn't be verified, or "".
// Whether it is alive is apart from that: the lease holder answering on the socket
// (holderAnswers), which a writer that stops answering fails as any other would.
func (h *hub) unverifiedWhy(id event.SessionID) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unverified[id]
}

// failing reports whether a session's writer missed its last probe, which is when
// a client shouldn't wait to find out for itself.
func (h *hub) failing(id event.SessionID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.misses[id] > 0
}

func (h *hub) stuck(id event.SessionID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.misses[id] >= h.stuckProbes
}

func (h *hub) mark(id event.SessionID, answered bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if answered {
		delete(h.misses, id)
	} else {
		h.misses[id]++
	}
}

// probe asks a session's writer to show it is alive, connecting to it if need be.
// A session nobody holds comes open, which is the lease that lets its socket be
// cleared, and is closed again.
func (h *hub) probe(ctx context.Context, id event.SessionID) bool {
	ctx, cancel := context.WithTimeout(ctx, adoptTimeout)
	defer cancel()
	l, err := h.reach(ctx, id)
	if errors.Is(err, sessionlog.ErrNotFound) {
		h.forget(id)
		return true
	}
	if err != nil {
		// A writer that couldn't be verified is alive only if the process holding the
		// lease answers on the socket: that it is unverified says nothing either way,
		// and anything could answer there in its place.
		return h.unverifiedWhy(id) != "" && h.holderAnswers(ctx, id)
	}
	defer h.done(l)
	r, ok := l.w.(*remote)
	if !ok {
		if err := h.end(ctx, l); err != nil {
			// The socket stays, so the next sweep tries again.
			h.logf("api: marking %s ended: %v", id, err)
			return true
		}
		h.forget(id)
		return true
	}
	return r.ping(ctx, h.probeTimeout) == nil
}

// end marks a wrapped session ended when its launch process has gone and left its
// socket behind, which only one that was killed or crashed does: a launch process
// takes the socket down before it lets go of the lease. The caller holds the lease,
// which is the proof the process has gone. Opening the log to write this repairs a
// tail the kill tore. Should this daemon be killed before the socket goes, the next
// one finds the session ended already and writes nothing.
func (h *hub) end(ctx context.Context, l *live) error {
	if l.w.view().ended {
		return nil
	}
	meta, err := h.store.Get(ctx, l.id)
	if err != nil {
		return err
	}
	if meta.Kind == nativeKind {
		return nil
	}
	id, err := randomItemID()
	if err != nil {
		return err
	}
	item := event.Item{ID: id, Body: event.Notice{Level: "warning", Code: NoticeEnded, Text: "its launch process stopped without closing the session"}}
	_, err = l.w.once(ctx, item, guardOpen)
	var e *Error
	if errors.As(err, &e) && e.Data.Code == CodeSessionBusy {
		return nil // something ended it meanwhile
	}
	return err
}

// sweep looks at every writer socket once. A stuck writer takes a probe's timeout
// to answer, so they all go at once.
func (h *hub) sweep(ctx context.Context) {
	dirents, err := os.ReadDir(h.writers)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, d := range dirents {
		name, ok := strings.CutSuffix(d.Name(), socketSuffix)
		if !ok {
			continue
		}
		id := event.SessionID(name)
		wg.Go(func() { h.mark(id, h.probe(ctx, id)) })
	}
	wg.Wait()
}

// hangUp lets go of every launch process, which carries on without this daemon.
func (h *hub) hangUp() {
	h.mu.Lock()
	var lost []*live
	for _, l := range h.sessions {
		if !l.usable() {
			continue
		}
		if r, ok := l.w.(*remote); ok {
			r.drop()
			lost = append(lost, l)
		}
	}
	h.mu.Unlock()
	for _, l := range lost {
		<-l.closed
	}
}

// startSweep starts the sweep, once. The first pass is what re-adopts whatever was
// running before this daemon started.
func (s *Server) startSweep() {
	if s.cfg.Writers == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.stopSweep != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stopSweep = cancel
	s.swept.Go(func() {
		tick := time.NewTicker(s.sweepEvery)
		defer tick.Stop()
		for {
			s.hub.sweep(ctx)
			select {
			case <-tick.C:
			case <-ctx.Done():
				return
			}
		}
	})
}

func holderPID(meta event.SessionMeta) int {
	if meta.Holder == nil {
		return 0
	}
	return meta.Holder.PID
}

// sessionKillWriter ends a stuck writer. See the policy above.
func (c *call) sessionKillWriter(p KillWriterParams) (KillWriterResult, error) {
	id := p.SessionID
	if p.PID <= 1 {
		return KillWriterResult{}, invalidParams("pid %d can't be a writer", p.PID)
	}
	if _, err := c.s.cfg.Sessions.Get(c.ctx, id); err != nil {
		return KillWriterResult{}, err
	}
	notStuck := func(format string, args ...any) (KillWriterResult, error) {
		return KillWriterResult{}, fail(rpcServerError, CodeWriterNotStuck, format, args...)
	}
	holder, err := c.s.cfg.Sessions.Holder(c.ctx, id)
	if errors.Is(err, sessionlog.ErrNoHolder) {
		return notStuck("nothing is writing this session now")
	}
	if err != nil {
		return KillWriterResult{}, err
	}
	switch {
	case holder.PID != p.PID:
		return notStuck("this session's writer is pid %d, not %d", holder.PID, p.PID)
	case holder.PID == os.Getpid():
		return notStuck("this daemon is the writer")
	case !c.s.hub.stuck(id):
		return notStuck("the writer is not stuck")
	case !sessionlog.IsRunning(holder):
		return notStuck("pid %d is no longer the process that took this session", holder.PID)
	case c.s.hub.probe(c.ctx, id):
		c.s.hub.mark(id, true)
		return notStuck("the writer has started answering")
	}

	c.s.logf("api: killing stuck writer of %s, pid %d", id, holder.PID)
	if err := syscall.Kill(holder.PID, syscall.SIGTERM); err != nil {
		return KillWriterResult{}, err
	}
	if c.gone(holder, id, c.s.killGrace) {
		return KillWriterResult{Signal: "SIGTERM"}, nil
	}
	if err := syscall.Kill(holder.PID, syscall.SIGKILL); err != nil {
		return KillWriterResult{}, err
	}
	if c.gone(holder, id, c.s.killWait) {
		return KillWriterResult{Signal: "SIGKILL"}, nil
	}
	return KillWriterResult{}, fail(rpcServerError, CodeSessionBusy, "pid %d survived SIGKILL, so the kernel has it in an uninterruptible wait; the session stays held until that ends", holder.PID)
}

// gone waits for a holder to exit, and clears up after it. The lease coming free is
// the kernel saying so. The process being gone counts too, because the sweep can
// have taken the lease the moment it came free, which would otherwise read as the
// writer surviving.
//
// Clearing up is the sweep's own probe: it takes the lease and marks the session
// ended, as a killed writer couldn't, before the socket goes. Taking the socket away
// first would leave the sweep nothing to find, and the session idle for good.
//
// The process can be gone a moment before the kernel lets go of its lease, and a
// probe then finds the lease still held and nobody answering. So a probe that fails
// once the process is gone is tried again until the wait is up, rather than leaving
// the session stuck until the next sweep.
func (c *call) gone(holder event.Holder, id event.SessionID, wait time.Duration) bool {
	ctx, cancel := context.WithTimeout(c.ctx, wait)
	defer cancel()
	exited := false
	for {
		_, err := c.s.cfg.Sessions.Holder(ctx, id)
		if errors.Is(err, sessionlog.ErrNoHolder) || !sessionlog.IsRunning(holder) {
			exited = true
			if c.s.hub.probe(c.ctx, id) {
				c.s.hub.mark(id, true)
				return true
			}
		}
		select {
		case <-time.After(killPoll):
		case <-ctx.Done():
			if exited {
				c.s.hub.mark(id, false)
			}
			return exited
		}
	}
}
