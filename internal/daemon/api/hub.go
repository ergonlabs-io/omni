package api

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// lockRetries and lockRetryWait cover the moment after a lease moves, when
	// the last holder has yet to close its log.
	lockRetries   = 20
	lockRetryWait = 10 * time.Millisecond
)

// sessionWriter is what this daemon does to a session it has open, whichever
// process writes it: this one, with the lease, or a launch process, down a socket.
type sessionWriter interface {
	sessionlog.Writer
	once(ctx context.Context, item event.Item, g guard) (uint64, error)
	view() *fold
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
// exactly as it was.
//
// A session a launch process writes is the exception. It costs that process nothing
// to have this daemon on the line, so the hub keeps a use of its own for as long
// as the connection lasts, which is what makes re-adopting one worth doing.
type hub struct {
	store   sessionlog.Store
	writers string // the directory of writer sockets; empty if there are none
	logf    func(string, ...any)

	probeTimeout time.Duration
	stuckProbes  int

	// changed hears that a session's log has grown, from whichever writer grew it.
	changed func(event.SessionID)

	mu       sync.Mutex
	sessions map[event.SessionID]*live
	misses   map[event.SessionID]int // probes in a row its writer failed
}

func newHub(store sessionlog.Store, writers string, logf func(string, ...any)) *hub {
	return &hub{
		store:        store,
		writers:      writers,
		logf:         logf,
		probeTimeout: probeTimeout,
		stuckProbes:  stuckProbes,
		changed:      func(event.SessionID) {},
		sessions:     map[event.SessionID]*live{},
		misses:       map[event.SessionID]int{},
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
			l.w, l.err = h.open(ctx, id)
			if r, ok := l.w.(*remote); ok {
				h.keep(l, r)
			}
			return h.finishOpen(l)
		case l.refs == 0 || l.dropped:
			// The last user is closing it. The lease comes free when it's done.
			h.mu.Unlock()
			select {
			case <-l.closed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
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
	}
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
// process's, and one that is held can't be taken by accident.
func (h *hub) open(ctx context.Context, id event.SessionID) (sessionWriter, error) {
	hold, err := h.store.Hold(ctx, id)
	if errors.Is(err, sessionlog.ErrLeaseHeld) && h.registered(id) {
		return h.dial(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	h.forget(id)
	w, err := newIdle(ctx, h.store, id, hold, h.changed)
	if err != nil {
		return nil, errors.Join(err, hold.Release())
	}
	return w, nil
}

// adopt takes a session that was just created, with its log and lease.
func (h *hub) adopt(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*live, error) {
	l := newLive(id)
	w, err := newWriter(ctx, id, log, lease)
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
	delete(h.sessions, l.id)
	h.mu.Unlock()
	close(l.closed)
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
