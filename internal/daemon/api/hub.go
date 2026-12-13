package api

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// lockRetries and lockRetryWait cover the moment after a lease moves, when the last
// holder has yet to close its log. A test can lengthen the wait.
var lockRetries = 20

const lockRetryWait = 10 * time.Millisecond

// sessionWriter is what this daemon does to a session it has open, whichever
// process writes it: this one, with the lease, or a launch process, down a socket.
type sessionWriter interface {
	sessionlog.Writer
	once(ctx context.Context, item event.Item, g guard) (uint64, error)
	view() *fold
	// look runs fn on the fold as it stands, under the writer's lock, which is the
	// cheap way to ask a long log one question: fn must not keep what it reads.
	look(fn func(f *fold))
	snapshot(ctx context.Context, from *uint64) (*fold, sessionlog.Subscription, uint64, error)
	epoch() uint64
	close()
}

// live is a session this daemon has open.
type live struct {
	id      event.SessionID
	refs    int                        // guarded by hub.mu
	subs    map[*subscription]struct{} // guarded by hub.mu
	dropped bool                       // guarded by hub.mu; its writer has gone
	opened  chan struct{}              // closed when w and err are set
	closed  chan struct{}              // closed once the lease is released
	w       sessionWriter
	err     error
}

// hub holds the leases of sessions in use. A session is held only while something
// needs it, a subscription or a call in progress, because holding its lease keeps
// out anything else that would write it: a daemon that collected them would slowly
// lock its user out of their own sessions. Holding one writes nothing until
// something needs to write (see idle), so that a session only looked at is left
// exactly as it was. Nothing that only reads a wrapped session comes here for a
// lease at all, since its launch process may want it back at any moment: a
// subscription follows its files instead (see watchSession).
//
// A session a launch process writes is the exception. It costs that process nothing
// to have this daemon on the line, so the hub keeps a use of its own for as long
// as the connection lasts, which is what makes re-adopting one worth doing.
type hub struct {
	store   sessionlog.Store
	sums    *summaries
	writers string // the directory of writer sockets; empty if there are none
	secret  []byte // what proves this is the daemon to a writer (Host.ExpectDaemon)
	logf    func(string, ...any)

	// runs is what opening a session is under. Whoever gets there first does the
	// opening for everyone waiting on it, so it can't be under that caller's context.
	runs context.Context

	probeTimeout time.Duration
	stuckProbes  int

	// changed hears that a session's log has grown, from whichever writer grew it.
	changed func(event.SessionID)

	mu       sync.Mutex
	sessions map[event.SessionID]*live
	misses   map[event.SessionID]int // probes in a row its writer failed
	// unverified is why the writer of a session that answers couldn't be verified as
	// this home's, or this daemon to it, as of the last dial. Under hub.mu.
	unverified map[event.SessionID]string
}

func newHub(store sessionlog.Store, sums *summaries, writers string, logf func(string, ...any)) *hub {
	return &hub{
		store:        store,
		sums:         sums,
		writers:      writers,
		logf:         logf,
		runs:         context.Background(),
		probeTimeout: probeTimeout,
		stuckProbes:  stuckProbes,
		changed:      func(event.SessionID) {},
		sessions:     map[event.SessionID]*live{},
		misses:       map[event.SessionID]int{},
		unverified:   map[event.SessionID]string{},
	}
}

// use returns the session held open, taking the lock on its lease if nobody here
// has it, or getting on the line to whoever does. Every use ends in a done. It fails with
// sessionlog.ErrLeaseHeld if another process has the session and can't be reached.
func (h *hub) use(ctx context.Context, id event.SessionID) (*live, error) {
	// Waiting out a deadline tells a client nothing the sweep doesn't already know.
	if h.stuck(id) {
		return nil, sessionlog.ErrLeaseHeld
	}
	return h.reach(ctx, id)
}

func (h *hub) reach(ctx context.Context, id event.SessionID) (*live, error) {
	for {
		h.mu.Lock()
		l := h.sessions[id]
		switch {
		case l == nil:
			l = newLive(id)
			h.sessions[id] = l
			h.mu.Unlock()
			l.w, l.err = h.open(id)
			if r, ok := l.w.(*remote); ok {
				h.keep(l, r)
			}
			return h.finishOpen(l)
		}
		if got, err := h.join(ctx, l); got != nil || err != nil {
			return got, err
		}
	}
}

// join takes a use of a session someone else has open, once that has finished
// opening. If it is on its way out this waits for that and returns nothing. The caller
// holds hub.mu, which this lets go of.
func (h *hub) join(ctx context.Context, l *live) (*live, error) {
	if l.refs == 0 || l.dropped {
		// The last user is closing it. The lease comes free when it's done.
		h.mu.Unlock()
		select {
		case <-l.closed:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	l.refs++
	h.mu.Unlock()
	select {
	case <-l.opened:
	case <-ctx.Done():
		h.done(l)
		return nil, ctx.Err()
	}
	if l.err != nil {
		err := l.err
		h.done(l)
		return nil, err
	}
	return l, nil
}

func newLive(id event.SessionID) *live {
	return &live{id: id, refs: 1, subs: map[*subscription]struct{}{}, opened: make(chan struct{}), closed: make(chan struct{})}
}

func (h *hub) finishOpen(l *live) (*live, error) {
	close(l.opened)
	if l.err != nil {
		err := l.err
		h.done(l)
		return nil, err
	}
	return l, nil
}

// open takes the lock on the lease, or, if a launch process has it, connects to
// that process.
// The lease decides, not the socket: holding it proves any socket is a dead
// process's, and one that is held can't be taken by accident. A socket left behind
// stays: this can be someone reading, and reading changes nothing. The sweep
// clears it.
func (h *hub) open(id event.SessionID) (sessionWriter, error) {
	hold, err := h.store.Hold(h.runs, id)
	if errors.Is(err, sessionlog.ErrLeaseHeld) && h.registered(id) {
		return h.dial(h.runs, id)
	}
	if err != nil {
		return nil, err
	}
	h.mark(id, true)
	w, err := newIdle(h.runs, h.store, h.sums, id, hold, h.changed)
	if err != nil {
		return nil, errors.Join(err, hold.Release())
	}
	return w, nil
}

// tap connects to the launch process serving a session, if there is one that
// answers, without going near the lease. It returns a use the caller must end, or
// nil. Answering is proof enough of a live writer: a launch process takes its socket
// down before it lets go of the lease. A socket left behind just fails to connect,
// and clearing that is for the sweep, which needs the lease to do it.
func (h *hub) tap(ctx context.Context, id event.SessionID) *live {
	if !h.registered(id) || h.failing(id) {
		return nil
	}
	h.mu.Lock()
	if l := h.sessions[id]; l != nil {
		got, _ := h.join(ctx, l)
		return got
	}
	h.mu.Unlock()
	w, err := h.dial(ctx, id)
	if err != nil {
		return nil
	}
	r := w.(*remote)
	h.mu.Lock()
	if l := h.sessions[id]; l != nil {
		got, _ := h.join(ctx, l)
		r.close()
		return got
	}
	l := newLive(id)
	l.w = r
	h.sessions[id] = l
	h.mu.Unlock()
	h.keep(l, r)
	close(l.opened)
	return l
}

// writerLine returns a use of a session on the line to its launch process, or nil if
// there is no such thing to be had. A session this daemon has open itself doesn't
// count: staying on that would be keeping a lease.
func (h *hub) writerLine(ctx context.Context, id event.SessionID) *live {
	l := h.held(id)
	if l == nil {
		l = h.tap(ctx, id)
	}
	if l == nil {
		return nil
	}
	if _, ok := l.w.(*remote); !ok || h.failing(id) {
		h.done(l)
		return nil
	}
	return l
}

// adopt takes a session that was just created, with its log and lease.
func (h *hub) adopt(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*live, error) {
	l := newLive(id)
	w, err := newWriter(ctx, id, log, lease, emptySummary())
	if err != nil {
		l.err = errors.Join(err, log.Close(), lease.Release())
	} else {
		w.changed = h.changed
		l.w = w
	}
	h.mu.Lock()
	h.sessions[id] = l
	h.mu.Unlock()
	h.changed(id)
	return h.finishOpen(l)
}

// done ends a use. The last one closes the log and gives up the lease, or hangs
// up on the process that has them.
func (h *hub) done(l *live) {
	h.mu.Lock()
	l.refs--
	last := l.refs == 0
	h.mu.Unlock()
	if !last {
		return
	}
	if l.w != nil {
		l.w.close()
	}
	h.mu.Lock()
	// A session made while this was failing to open has taken its place.
	if h.sessions[l.id] == l {
		delete(h.sessions, l.id)
	}
	h.mu.Unlock()
	close(l.closed)
}

// attached reports whether a client is following a session.
func (h *hub) attached(id event.SessionID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.sessions[id]
	return l != nil && len(l.subs) > 0
}

// held returns the session if it is open here, with a use the caller must end.
func (h *hub) held(id event.SessionID) *live {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.sessions[id]
	if l == nil || !l.usable() {
		return nil
	}
	l.refs++
	return l
}

// usable reports whether a use can be added. The caller holds hub.mu.
func (l *live) usable() bool {
	select {
	case <-l.opened:
		return l.refs > 0 && l.err == nil && !l.dropped
	default:
		return false
	}
}

// opened returns the writer of a session that is open here, or nil, with no use of
// it, so it's good for a look and nothing more.
func (h *hub) opened(id event.SessionID) sessionWriter {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.sessions[id]
	if l == nil || !l.usable() {
		return nil
	}
	return l.w
}

// writerOf returns the writer of a session that is open here, or nil. The answer
// holds for as long as the caller has a use of the session.
func (h *hub) writerOf(id event.SessionID) sessionlog.Writer {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.sessions[id]
	if l == nil || !l.usable() {
		return nil
	}
	return l.w
}
