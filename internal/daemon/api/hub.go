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

// live is a session this daemon holds open.
type live struct {
	id     event.SessionID
	refs   int                        // guarded by hub.mu
	subs   map[*subscription]struct{} // guarded by hub.mu
	opened chan struct{}              // closed when w and err are set
	closed chan struct{}              // closed once the lease is released
	w      *writer
	err    error
}

// hub holds the leases of sessions in use. A session is held only while something
// needs it, a subscription or a call in progress, because holding its lease keeps
// out anything else that would write it: a daemon that collected them would slowly
// lock its user out of their own sessions.
type hub struct {
	store sessionlog.Store

	mu       sync.Mutex
	sessions map[event.SessionID]*live
}

func newHub(store sessionlog.Store) *hub {
	return &hub{store: store, sessions: map[event.SessionID]*live{}}
}

// use returns the session held open, taking its lease if nobody here has it. Every
// use ends in a done. It fails with sessionlog.ErrLeaseHeld if another process has
// the session.
func (h *hub) use(ctx context.Context, id event.SessionID) (*live, error) {
	for {
		h.mu.Lock()
		l := h.sessions[id]
		switch {
		case l == nil:
			l = newLive(id)
			h.sessions[id] = l
			h.mu.Unlock()
			l.w, l.err = h.open(ctx, id)
			return h.finishOpen(l)
		case l.refs == 0:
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

func (h *hub) open(ctx context.Context, id event.SessionID) (*writer, error) {
	lease, err := h.store.Acquire(ctx, id)
	if err != nil {
		return nil, err
	}
	for range lockRetries {
		var log sessionlog.Log
		log, err = h.store.Open(ctx, id)
		if err == nil {
			w, err := newWriter(ctx, id, log, lease)
			if err != nil {
				return nil, errors.Join(err, log.Close(), lease.Release())
			}
			return w, nil
		}
		if !errors.Is(err, sessionlog.ErrLocked) {
			break
		}
		time.Sleep(lockRetryWait)
	}
	return nil, errors.Join(err, lease.Release())
}

// adopt takes a session that was just created, with its log and lease.
func (h *hub) adopt(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*live, error) {
	l := newLive(id)
	l.w, l.err = newWriter(ctx, id, log, lease)
	if l.err != nil {
		l.err = errors.Join(l.err, log.Close(), lease.Release())
		l.w = nil
	}
	h.mu.Lock()
	h.sessions[id] = l
	h.mu.Unlock()
	return h.finishOpen(l)
}

// done ends a use. The last one closes the log and gives up the lease.
func (h *hub) done(l *live) {
	h.mu.Lock()
	l.refs--
	last := l.refs == 0
	h.mu.Unlock()
	if !last {
		return
	}
	if l.w != nil {
		// A failure here costs nothing durable: everything acknowledged was
		// fsynced, and the next holder repairs the rest.
		_ = l.w.log.Close()
		_ = l.w.lease.Release()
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
		return l.refs > 0 && l.err == nil
	default:
		return false
	}
}

// writerOf returns the writer of a session that is open here, or nil. The answer
// holds for as long as the caller has a use of the session. A nil interface, not
// a nil *writer, is what its callers test for.
func (h *hub) writerOf(id event.SessionID) sessionlog.Writer {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.sessions[id]
	if l == nil || !l.usable() {
		return nil
	}
	return l.w
}
