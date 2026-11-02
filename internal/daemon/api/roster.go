package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// rosterEvery is how often the roster looks at every session while anyone is
	// watching. A write through this daemon is seen at once, so this is for what
	// can't say: a process with no socket, a session appearing or going, a writer
	// going quiet.
	rosterEvery = 2 * time.Second
	// rosterWorkers is how many sessions are read at once. It only matters the first
	// time, when a log has no checkpoint.
	rosterWorkers = 8
	// watchBacklog is how many changes wait for a client. Past it the client is told
	// to start again, which costs it one snapshot, and keeps a client that has
	// stopped reading from costing the daemon more than this.
	watchBacklog = 1024
	// checkpointVersion marks what a checkpoint means. Change it whenever fold.apply
	// starts reading a log differently, because a checkpoint holds the old reading.
	checkpointVersion = 7
)

// roster knows every session on the daemon without holding any of them. It reads
// logs the way a look at a session does, through the files and with no lease, but
// from where it last stopped, so what it costs is what was written since and not
// what was ever written. A checkpoint keeps that place across restarts, so only a
// session's first read is a whole log.
//
// One goroutine owns the entries and the watchers, and everything that touches them
// runs on it.
type roster struct {
	s     *Server
	dir   string // where checkpoints go; empty for none
	every time.Duration

	once  sync.Once
	calls chan func()
	kick  chan struct{}

	watching atomic.Int32
	scans    atomic.Int64 // passes over every session, which is what a test waits on
	mu       sync.Mutex
	dirty    map[event.SessionID]struct{}

	entries  map[event.SessionID]*rosterEntry
	watchers map[*watcher]struct{}
}

// rosterEntry is one session as far as the roster has read it. The fold holds what
// the log says, so running means only that the log is inside a turn.
type rosterEntry struct {
	meta    event.SessionMeta
	fold    *fold
	at      sessionlog.Cursor
	durable bool              // everything up to at is known to be fsynced
	saved   sessionlog.Cursor // what the checkpoint on disk reaches
	failed  bool              // its log can't be read, which has been reported
	row     *rosterRow        // what watchers were last told
}

// rosterRow is what a watcher sees of a session.
type rosterRow struct {
	session   Session
	approvals []PendingApproval
}

func newRoster(s *Server) *roster {
	return &roster{
		s:        s,
		dir:      s.cfg.Roster,
		every:    rosterEvery,
		calls:    make(chan func()),
		kick:     make(chan struct{}, 1),
		dirty:    map[event.SessionID]struct{}{},
		entries:  map[event.SessionID]*rosterEntry{},
		watchers: map[*watcher]struct{}{},
	}
}

// touch says a session may have changed. It is called with a writer's lock held, so
// all it does is make a note.
func (r *roster) touch(id event.SessionID) {
	if r.watching.Load() == 0 {
		return // a watch starts by looking at everything
	}
	r.mu.Lock()
	r.dirty[id] = struct{}{}
	r.mu.Unlock()
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

func (r *roster) start() {
	r.once.Do(func() {
		// Only a connection gets here, and the server waits for those, so it can't
		// be waiting yet.
		r.s.wg.Go(r.run)
	})
}

func (r *roster) run() {
	ctx := r.s.runs
	tick := time.NewTicker(r.every)
	defer tick.Stop()
	for {
		select {
		case fn := <-r.calls:
			fn()
		case <-r.kick:
			r.scanTouched(ctx)
		case <-tick.C:
			if len(r.watchers) > 0 {
				r.scan(ctx)
			}
		case <-ctx.Done():
			r.saveAll()
			return
		}
	}
}

// call runs fn on the roster's goroutine and waits for it. It reports false if the
// roster is shut or ctx ended first, and then fn may yet run.
func (r *roster) call(ctx context.Context, fn func()) bool {
	done := make(chan struct{})
	select {
	case r.calls <- func() { defer close(done); fn() }:
	case <-ctx.Done():
		return false
	case <-r.s.runs.Done():
		return false
	}
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	case <-r.s.runs.Done():
		return false
	}
}

// scan brings every session up to date. It costs a look at each session's files,
// and a read of only what is new in them.
func (r *roster) scan(ctx context.Context) {
	metas, err := r.s.cfg.Sessions.List(ctx, event.SessionFilter{})
	if err != nil {
		r.s.logf("api: roster: %v", err)
		return
	}
	found := make(map[event.SessionID]struct{}, len(metas))
	entries := make([]*rosterEntry, len(metas))
	for i, meta := range metas {
		found[meta.ID] = struct{}{}
		e := r.entries[meta.ID]
		if e == nil {
			e = &rosterEntry{fold: foldOf(nil)}
			r.entries[meta.ID] = e
		}
		e.meta = meta
		entries[i] = e
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, rosterWorkers)
	for _, e := range entries {
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			r.advance(ctx, e)
		})
	}
	wg.Wait()

	for id := range r.entries {
		if _, ok := found[id]; !ok {
			r.remove(id)
		}
	}
	for _, e := range entries {
		r.publish(e)
		r.save(e)
	}
	r.scans.Add(1)
}

func (r *roster) scanTouched(ctx context.Context) {
	r.mu.Lock()
	dirty := r.dirty
	r.dirty = map[event.SessionID]struct{}{}
	r.mu.Unlock()
	for id := range dirty {
		e := r.entries[id]
		if e == nil {
			meta, err := r.s.cfg.Sessions.Get(ctx, id)
			if err != nil {
				continue // it's going, or half made, and the next scan will say
			}
			e = &rosterEntry{meta: meta, fold: foldOf(nil)}
			r.entries[id] = e
		}
		r.advance(ctx, e)
		r.publish(e)
	}
}

// advance reads what is new in a session's log. The first read starts from its
// checkpoint if it has one. A place that no longer fits the log means the log was
// cut, which only a crash does, and the only thing to do then is start again.
func (r *roster) advance(ctx context.Context, e *rosterEntry) {
	if e.at == (sessionlog.Cursor{}) {
		r.load(e)
	}
	// A pass goes over every session every few seconds, and most haven't moved.
	if changed, err := r.s.cfg.Sessions.Changed(e.meta.ID, e.at); err == nil && !changed && e.durable && !e.failed {
		return
	}
	err := r.tail(ctx, e)
	if errors.Is(err, sessionlog.ErrStaleCursor) {
		e.fold, e.at, e.saved = foldOf(nil), sessionlog.Cursor{}, sessionlog.Cursor{}
		err = r.tail(ctx, e)
	}
	switch {
	case err == nil:
		e.failed = false
	case errors.Is(err, sessionlog.ErrNotFound), ctx.Err() != nil:
	case !e.failed:
		// One bad log doesn't take the roster with it. The row shows what could be
		// read, and session.get says what is wrong.
		e.failed = true
		r.s.logf("api: roster: read %s: %v", e.meta.ID, err)
	}
}

func (r *roster) tail(ctx context.Context, e *rosterEntry) error {
	var err error
	e.at, e.durable, err = r.s.cfg.Sessions.Tail(ctx, e.meta.ID, e.at, e.fold.apply)
	return err
}

// rowOf adds up an entry and what the log can't say: whether anything here is
// running the session. That comes from the writer, if there is one, with no use
// taken, because this must never be what keeps a session held.
func (r *roster) rowOf(e *rosterEntry) *rosterRow {
	id := e.meta.ID
	f := e.fold.view()
	w := r.s.hub.opened(id)
	stuck := r.s.hub.stuck(id)
	alive := r.s.aliveGiven(e.meta, w, stuck)
	running := alive && w == nil // nothing here to ask, so the log's word stands
	if w != nil {
		// A writer that has moved on will be heard from, and until then a turn that
		// ended since must not read as a turn nobody is running.
		v := w.view()
		running = v.running || v.lastSeq != f.lastSeq
	}
	if !running {
		f.abandon()
	}
	row := &rosterRow{session: r.s.named(f.session(e.meta, alive)), approvals: []PendingApproval{}}
	if stuck {
		row.session.StuckWriter = &StuckWriter{PID: holderPID(e.meta)}
	}
	for _, req := range f.pending {
		row.approvals = append(row.approvals, PendingApproval{SessionID: id, Request: req})
	}
	return row
}

func (r *roster) publish(e *rosterEntry) {
	row := r.rowOf(e)
	if e.row != nil && reflect.DeepEqual(e.row, row) {
		return
	}
	e.row = row
	for w := range r.watchers {
		w.changed(row)
	}
}

func (r *roster) remove(id event.SessionID) {
	delete(r.entries, id)
	if r.dir != "" {
		_ = os.Remove(r.checkpointPath(id))
	}
	for w := range r.watchers {
		w.removed(id)
	}
}

// join starts a watcher, after looking at everything, so that the snapshot is right
// now and every change from here on reaches the watcher. Being counted first is what
// keeps touch listening while that look goes on. A watcher that fails here still
// has to leave, because it may yet get in.
func (r *roster) join(w *watcher) (WatchResult, error) {
	r.start()
	out := WatchResult{SubscriptionID: w.id, Sessions: []Session{}, Approvals: []PendingApproval{}}
	r.watching.Add(1)
	r.call(w.ctx, func() {
		if w.ctx.Err() != nil {
			return
		}
		r.scan(w.ctx)
		r.watchers[w] = struct{}{}
		for _, e := range r.sorted() {
			out.Sessions = append(out.Sessions, e.row.session)
			if w.approvals {
				out.Approvals = append(out.Approvals, e.row.approvals...)
			}
		}
		close(w.joined)
	})
	select {
	case <-w.joined:
		return out, nil
	default:
		return WatchResult{}, sessionlog.ErrClosed
	}
}

// sorted is the entries oldest first, as a listing has them. Each has a row, since
// a scan has just given it one.
func (r *roster) sorted() []*rosterEntry {
	out := make([]*rosterEntry, 0, len(r.entries))
	for _, e := range r.entries {
		if e.row != nil {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b *rosterEntry) int {
		return cmp.Or(cmp.Compare(a.meta.CreatedAtMs, b.meta.CreatedAtMs), cmp.Compare(a.meta.ID, b.meta.ID))
	})
	return out
}

// leave ends a watcher. The last one out saves where the roster got to, since
// nothing looks at it after that.
func (r *roster) leave(w *watcher) {
	r.watching.Add(-1)
	r.call(context.Background(), func() {
		delete(r.watchers, w)
		if len(r.watchers) == 0 {
			r.saveAll()
		}
	})
}

// checkpoint is a fold and where in the log it reached, so the next read starts
// there. It is a cache: anything wrong with one costs a read of the log. Only a
// place the log can't lose is saved, because a crash can cut what wasn't fsynced
// and the entries that replace it would be folded on top of the ones cut.
type checkpoint struct {
	Version     int               `json:"version"`
	ItemVersion int               `json:"itemVersion"`
	CreatedAtMs int64             `json:"createdAtMs"`
	At          sessionlog.Cursor `json:"at"`
	Fold        foldFile          `json:"fold"`
}

func (r *roster) checkpointPath(id event.SessionID) string {
	return filepath.Join(r.dir, string(id)+".json")
}

func (r *roster) load(e *rosterEntry) {
	if r.dir == "" {
		return
	}
	data, err := os.ReadFile(r.checkpointPath(e.meta.ID))
	if err != nil {
		return
	}
	var c checkpoint
	if json.Unmarshal(data, &c) != nil || c.Version != checkpointVersion || c.ItemVersion != event.Version ||
		c.CreatedAtMs != e.meta.CreatedAtMs || c.At.Seq != c.Fold.LastSeq {
		return
	}
	e.fold, e.at, e.saved = c.Fold.fold(), c.At, c.At
}

func (r *roster) save(e *rosterEntry) {
	if r.dir == "" || !e.durable || e.at == e.saved || e.failed {
		return
	}
	data, err := json.Marshal(checkpoint{
		Version:     checkpointVersion,
		ItemVersion: event.Version,
		CreatedAtMs: e.meta.CreatedAtMs,
		At:          e.at,
		Fold:        e.fold.file(),
	})
	if err == nil {
		err = writeCheckpoint(r.dir, r.checkpointPath(e.meta.ID), data)
	}
	if err != nil {
		r.s.logf("api: roster: save %s: %v", e.meta.ID, err)
		return
	}
	e.saved = e.at
}

func (r *roster) saveAll() {
	for _, e := range r.entries {
		r.save(e)
	}
}

// writeCheckpoint replaces a file in one step. Nothing fsyncs it, because losing
// one costs a read of a log.
func writeCheckpoint(dir, path string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "checkpoint.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// watcher is one call to daemon.watch. Changes queue here and a goroutine of its own
// sends them, so a client that has stopped reading holds up only itself.
type watcher struct {
	id        string
	r         *roster
	c         *conn
	approvals bool // this client may see them
	backlog   int

	ctx    context.Context
	cancel context.CancelFunc
	joined chan struct{} // closed once the roster has it
	armed  chan struct{} // closed once the snapshot has gone out
	wake   chan struct{}
	done   sync.WaitGroup
	once   sync.Once

	mu     sync.Mutex
	queue  []watchNote
	behind bool
}

type watchNote struct {
	method string
	params any
}

func newWatcher(c *conn, approvals bool) *watcher {
	ctx, cancel := context.WithCancel(c.ctx)
	w := &watcher{
		id:        c.newSubID(),
		r:         c.s.roster,
		c:         c,
		approvals: approvals,
		backlog:   c.s.watchBacklog,
		ctx:       ctx,
		cancel:    cancel,
		joined:    make(chan struct{}),
		armed:     make(chan struct{}),
		wake:      make(chan struct{}, 1),
	}
	w.done.Go(w.pump)
	return w
}

func (w *watcher) changed(row *rosterRow) {
	p := WatchSessionParams{SubscriptionID: w.id, Session: row.session, Approvals: []PendingApproval{}}
	if w.approvals {
		p.Approvals = row.approvals
	}
	w.offer(watchNote{NotifyRosterSession, p})
}

func (w *watcher) removed(id event.SessionID) {
	w.offer(watchNote{NotifyRosterRemoved, WatchRemovedParams{SubscriptionID: w.id, SessionID: id}})
}

// offer queues a note. Past the backlog what is queued is dropped, because the
// resync that replaces it says everything the queue did.
func (w *watcher) offer(n watchNote) {
	w.mu.Lock()
	switch {
	case w.behind:
	case len(w.queue) >= w.backlog:
		w.queue, w.behind = nil, true
	default:
		w.queue = append(w.queue, n)
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *watcher) arm() { close(w.armed) }

func (w *watcher) pump() {
	select {
	case <-w.armed:
	case <-w.ctx.Done():
		return
	}
	for {
		select {
		case <-w.wake:
		case <-w.ctx.Done():
			return
		}
		w.mu.Lock()
		queue, behind := w.queue, w.behind
		w.queue = nil
		w.mu.Unlock()
		for _, n := range queue {
			if !w.c.notify(n.method, n.params) {
				return
			}
		}
		if behind {
			w.c.notify(NotifyRosterResync, WatchResyncParams{SubscriptionID: w.id})
			// stop waits for this goroutine, so it can't run on it.
			go func() {
				w.c.takeWatch(w.id)
				w.stop()
			}()
			return
		}
	}
}

// stop ends the watcher. It runs once, and returns when nothing of it is left.
func (w *watcher) stop() {
	w.once.Do(func() {
		w.cancel()
		w.done.Wait()
		w.r.leave(w)
	})
}

func (c *call) daemonWatch(Empty) (WatchResult, error) {
	if err := c.c.roomToFollow(); err != nil {
		return WatchResult{}, err
	}
	w := newWatcher(c.c, c.c.may(grantApproval))
	out, err := c.s.roster.join(w)
	if err != nil {
		w.cancel()
		go w.stop() // the roster can be busy, and nobody needs to wait for this
		return WatchResult{}, err
	}
	c.c.addWatch(w)
	c.after = append(c.after, w.arm)
	return out, nil
}

func (c *call) daemonUnwatch(p UnwatchParams) (Empty, error) {
	w := c.c.takeWatch(p.SubscriptionID)
	if w == nil {
		return Empty{}, fail(rpcServerError, CodeNotFound, "no watch %q", p.SubscriptionID)
	}
	w.stop()
	return Empty{}, nil
}
