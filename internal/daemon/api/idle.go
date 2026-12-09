package api

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

var _ sessionWriter = (*idle)(nil)

// errReplayed ends a replay at the end of its backlog.
var errReplayed = errors.New("api: replayed")

// idle is a session this daemon has the lock on and hasn't written. Taking the
// lease moves the epoch and opening the log repairs its tail, and neither is any
// business of someone reading, so both wait for the first thing that writes. Until
// then the files can't change, because nothing else can have the session, and what
// they hold is served from them directly.
type idle struct {
	id    event.SessionID
	store sessionlog.Store
	sums  *summaries
	hold  sessionlog.Hold
	meta  event.SessionMeta
	fold  *fold

	changed func(event.SessionID)

	mu    sync.Mutex
	lease sessionlog.Lease
	w     *writer       // set by the first write, and then everything goes to it
	woke  chan struct{} // closed when w is set
	// closed is set by close. A first write waiting between tries for the log
	// doesn't hold mu, so it can find this, and then opens nothing.
	closed bool
}

// errIdleClosed is a first write to a session whose use ended while it waited.
var errIdleClosed = errors.New("api: the session was closed")

func newIdle(ctx context.Context, store sessionlog.Store, sums *summaries, id event.SessionID, hold sessionlog.Hold, changed func(event.SessionID)) (*idle, error) {
	meta, err := store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	sum, err := sums.latest(ctx, id)
	if err != nil {
		return nil, err
	}
	f := sum.fold.view()
	f.abandon() // as for a writer not being driven
	return &idle{id: id, store: store, sums: sums, hold: hold, meta: meta, fold: f, changed: changed, woke: make(chan struct{})}, nil
}

// writer takes up the lease and opens the log, once. If the log won't open the
// lease is kept and the next write tries again, so that subscribers stay on.
//
// It waits out the moment after a lease moves, when the last holder has yet to
// close its log, between tries and not holding mu: a read of the files only has to
// stay out of an open itself, which repairs the log's tail. A caller that gives up
// stops waiting.
func (i *idle) writer(ctx context.Context) (*writer, error) {
	for try := 1; ; try++ {
		w, err := i.tryWriter(ctx)
		if !errors.Is(err, sessionlog.ErrLocked) || try == lockRetries {
			return w, err
		}
		wait := time.NewTimer(lockRetryWait)
		select {
		case <-ctx.Done():
			wait.Stop()
			return nil, ctx.Err()
		case <-wait.C:
		}
	}
}

func (i *idle) tryWriter(ctx context.Context) (*writer, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.w != nil {
		return i.w, nil
	}
	if i.closed {
		return nil, errIdleClosed
	}
	if i.lease == nil {
		lease, err := i.hold.Lease()
		if err != nil {
			return nil, err
		}
		i.lease = lease
	}
	log, err := i.store.Open(ctx, i.id)
	if err != nil {
		return nil, err
	}
	w, err := i.sums.writer(ctx, i.id, log, i.lease)
	if err != nil {
		_ = log.Close()
		return nil, err
	}
	w.changed = i.changed
	i.w = w
	close(i.woke)
	return w, nil
}

func (i *idle) once(ctx context.Context, item event.Item, g guard) (uint64, error) {
	w, err := i.writer(ctx)
	if err != nil {
		return 0, err
	}
	return w.once(ctx, item, g)
}

func (i *idle) Submit(ctx context.Context, clientKey string, item event.Item) (uint64, error) {
	w, err := i.writer(ctx)
	if err != nil {
		return 0, err
	}
	return w.Submit(ctx, clientKey, item)
}

func (i *idle) SetTaint(ctx context.Context, t event.Taint) error {
	w, err := i.writer(ctx)
	if err != nil {
		return err
	}
	return w.SetTaint(ctx, t)
}

func (i *idle) Subscribe(ctx context.Context, from uint64) (sessionlog.Subscription, error) {
	_, sub, _, err := i.snapshot(ctx, &from)
	return sub, err
}

// snapshot is writer.snapshot from the files: the entries there now, then whatever
// the first write starts.
func (i *idle) snapshot(ctx context.Context, from *uint64) (*fold, sessionlog.Subscription, uint64, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.w != nil {
		return i.w.snapshot(ctx, from)
	}
	view := i.fold.view()
	next := view.lastSeq + 1
	start := next
	if from != nil {
		start = *from
	}
	if start > next {
		return nil, nil, 0, sessionlog.ErrBeyondHead
	}
	sub := &replay{entries: make(chan event.Entry)}
	go sub.run(ctx, i, start, next)
	return view, sub, start, nil
}

func (i *idle) look(fn func(f *fold)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.w != nil {
		i.w.look(fn)
		return
	}
	fn(i.fold)
}

func (i *idle) view() *fold {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.w != nil {
		return i.w.view()
	}
	return i.fold.view()
}

func (i *idle) epoch() uint64 {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.w != nil {
		return i.w.epoch()
	}
	return i.meta.Epoch
}

func (i *idle) close() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.closed = true
	switch {
	case i.w != nil:
		i.w.close()
	case i.lease != nil:
		_ = i.lease.Release()
	default:
		_ = i.hold.Release()
	}
}

// replay is a subscription to an idle session: the backlog, read from the files as
// the client takes it because it can be any size, then the log once there is a
// writer to follow.
type replay struct {
	entries chan event.Entry
	err     error // set before entries closes
}

func (r *replay) Entries() <-chan event.Entry { return r.entries }
func (r *replay) Err() error                  { return r.err }

func (r *replay) run(ctx context.Context, i *idle, start, next uint64) {
	defer close(r.entries)
	err := i.store.Walk(ctx, i.id, start, func(l sessionlog.Line) error {
		if l.Seq >= next {
			return errReplayed // a writer may be repairing what is past here
		}
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
		}
		select {
		case r.entries <- e:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil && !errors.Is(err, errReplayed) {
		r.err = err
		return
	}
	select {
	case <-i.woke:
	case <-ctx.Done():
		r.err = ctx.Err()
		return
	}
	tail, err := i.w.Subscribe(ctx, next)
	if err != nil {
		r.err = err
		return
	}
	for e := range tail.Entries() {
		select {
		case r.entries <- e:
		case <-ctx.Done():
			r.err = ctx.Err()
			return
		}
	}
	r.err = tail.Err()
}

// localWriter returns the writer of a session only this daemon can write.
func localWriter(ctx context.Context, w sessionWriter) (*writer, error) {
	switch w := w.(type) {
	case *writer:
		return w, nil
	case *idle:
		return w.writer(ctx)
	}
	return nil, sessionlog.ErrLeaseHeld
}
