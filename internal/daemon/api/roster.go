package api

import (
	"context"
	"reflect"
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
	// watchBacklog is how many changes wait for a client. Past it the client is told
	// to start again, which costs it one snapshot, and keeps a client that has
	// stopped reading from costing the daemon more than this.
	watchBacklog = 1024
)

// roster pushes every session on the daemon to whoever is watching, without holding
// any of them. What it knows of a session is the session's summary, the same one a
// query answers from, so the two can't disagree and no log is folded twice. All
// the roster adds is what each watcher was last told, so it can send only changes.
//
// One goroutine owns the rows and the watchers, and everything that touches them
// runs on it.
type roster struct {
	s     *Server
	every time.Duration

	once  sync.Once
	calls chan func()
	kick  chan struct{}

	watching atomic.Int32
	scans    atomic.Int64 // passes over every session, which is what a test waits on
	mu       sync.Mutex
	dirty    map[event.SessionID]struct{}

	escalations escalationStore // owned by this goroutine, like the rows

	rows     map[event.SessionID]*rosterRow // what watchers were last told
	watchers map[*watcher]struct{}
}

// rosterRow is what a watcher sees of a session.
type rosterRow struct {
	session   Session
	approvals []PendingApproval
}

func newRoster(s *Server) *roster {
	return &roster{
		s:        s,
		every:    rosterEvery,
		calls:    make(chan func()),
		kick:     make(chan struct{}, 1),
		dirty:    map[event.SessionID]struct{}{},
		rows:     map[event.SessionID]*rosterRow{},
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
		// Watches, notification APIs and inbound escalations share this loop.
		// The server owns it until its run context ends.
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
			r.expireEscalations()
			if len(r.watchers) > 0 {
				r.scan(ctx)
			}
		case <-ctx.Done():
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

// scan brings every session up to date and tells watchers what changed. It costs
// what bringing the summaries up to date does: a look at each session's files, and a
// read of only what is new in them. It returns the sessions oldest first, or nil if
// they couldn't be had, and then nothing is removed.
func (r *roster) scan(ctx context.Context) []*summary {
	sums, err := r.s.sums.all(ctx)
	if err != nil {
		if ctx.Err() == nil {
			r.s.logf("api: roster: %v", err)
		}
		return nil
	}
	found := make(map[event.SessionID]struct{}, len(sums))
	for _, sum := range sums {
		found[sum.meta.ID] = struct{}{}
		r.publish(sum)
	}
	for id := range r.rows {
		if _, ok := found[id]; !ok {
			r.remove(id)
		}
	}
	r.scans.Add(1)
	return sums
}

func (r *roster) scanTouched(ctx context.Context) {
	r.mu.Lock()
	dirty := r.dirty
	r.dirty = map[event.SessionID]struct{}{}
	r.mu.Unlock()
	for id := range dirty {
		// A session that can't be read now is left as it was: it's going, or half
		// made, or damaged, and the next scan will say.
		if sum, err := r.s.sums.latest(ctx, id); err == nil {
			r.publish(sum)
		}
	}
}

// rowOf adds up a summary and what the log can't say: whether anything here is
// running the session. That comes from the writer, if there is one, with no use
// taken, because this must never be what keeps a session held.
func (r *roster) rowOf(sum *summary) *rosterRow {
	id := sum.meta.ID
	f := sum.fold // shared, so it is copied before anything changes it
	w := r.s.hub.opened(id)
	stuck := r.s.hub.stuck(id)
	alive := r.s.aliveGiven(sum.meta, w, stuck)
	running := alive && w == nil // nothing here to ask, so the log's word stands
	if w != nil {
		// A writer that has moved on will be heard from, and until then a turn that
		// ended since must not read as a turn nobody is running.
		v := w.view()
		running = v.running || v.lastSeq != f.lastSeq
	}
	if !running && f.running {
		f = f.view()
		f.abandon()
	}
	row := &rosterRow{session: r.s.named(f.session(sum.meta, alive)), approvals: []PendingApproval{}}
	if stuck {
		row.session.StuckWriter = &StuckWriter{PID: holderPID(sum.meta)}
	} else if why := r.s.hub.unverifiedWhy(id); why != "" {
		row.session.UnverifiedWriter = &UnverifiedWriter{Reason: why}
	}
	for _, req := range f.pending {
		row.approvals = append(row.approvals, PendingApproval{SessionID: id, Request: req})
	}
	return row
}

func (r *roster) publish(sum *summary) {
	row := r.rowOf(sum)
	if was := r.rows[sum.meta.ID]; was != nil && reflect.DeepEqual(was, row) {
		return
	}
	r.rows[sum.meta.ID] = row
	for w := range r.watchers {
		w.changed(row)
	}
}

func (r *roster) remove(id event.SessionID) {
	delete(r.rows, id)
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
		sums := r.scan(w.ctx)
		if sums == nil && w.ctx.Err() != nil {
			return
		}
		r.expireEscalations()
		if !w.c.scoped() {
			out.Escalations = r.escalations.list()
		}
		r.watchers[w] = struct{}{}
		for _, sum := range sums {
			row := r.rows[sum.meta.ID]
			if !w.c.sessionMay(sum.meta.ID, grantObserve) {
				continue
			}
			w.visible[sum.meta.ID] = true
			shown := WatchSessionParams{SubscriptionID: w.id, Session: w.c.shownSession(row.session), Approvals: []PendingApproval{}}
			if w.approvals && w.c.sessionMay(sum.meta.ID, grantApproval) {
				shown.Approvals = w.c.shownPending(row.approvals)
			}
			out.Sessions = append(out.Sessions, shown.Session)
			out.Approvals = append(out.Approvals, shown.Approvals...)
			if w.c.scoped() {
				w.shown[sum.meta.ID] = shown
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

// leave ends a watcher. Once the last one is out, the rows go too: nothing looks at
// them, and the next watch starts from a snapshot anyway.
func (r *roster) leave(w *watcher) {
	r.watching.Add(-1)
	r.call(context.Background(), func() {
		delete(r.watchers, w)
		if len(r.watchers) == 0 {
			clear(r.rows)
		}
	})
}

// watcher is one call to daemon.watch. Changes queue here and a goroutine of its own
// sends them, so a client that has stopped reading holds up only itself.
type watcher struct {
	id        string
	r         *roster
	c         *conn
	approvals bool                     // this client may see them
	visible   map[event.SessionID]bool // roster goroutine only
	// shown is what a scoped watcher was last sent of each session, roster goroutine
	// only. A row changed only in what it isn't shown (who else is watching) is not
	// sent again: that it changed would tell it something.
	shown   map[event.SessionID]WatchSessionParams
	backlog int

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
		visible:   map[event.SessionID]bool{},
		shown:     map[event.SessionID]WatchSessionParams{},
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
	if !w.c.sessionMay(row.session.ID, grantObserve) {
		if w.visible[row.session.ID] {
			w.removed(row.session.ID)
		}
		return
	}
	w.visible[row.session.ID] = true
	p := WatchSessionParams{SubscriptionID: w.id, Session: w.c.shownSession(row.session), Approvals: []PendingApproval{}}
	if w.approvals && w.c.sessionMay(row.session.ID, grantApproval) {
		p.Approvals = w.c.shownPending(row.approvals)
	}
	if w.c.scoped() {
		if was, ok := w.shown[row.session.ID]; ok && reflect.DeepEqual(was, p) {
			return
		}
		w.shown[row.session.ID] = p
	}
	w.offer(watchNote{NotifyRosterSession, p})
}

func (w *watcher) removed(id event.SessionID) {
	if w.c.scoped() && !w.visible[id] {
		return
	}
	delete(w.visible, id)
	delete(w.shown, id)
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
