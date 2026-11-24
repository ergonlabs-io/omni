package audit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// stateFlushEvery is the least time between writes of the tap's place in the logs.
const stateFlushEvery = 2 * time.Second

// Tap follows the session logs and hands the events in them to an Exporter. Touched
// is all a session's writer ever calls, and it only makes a note, so a slow or dead
// collector can't hold a session up. The tap remembers how far it got in each log, in
// a file, so a daemon that was stopped for a while catches up when it comes back and
// a restart exports nothing twice.
type Tap struct {
	store   sessionlog.Store
	x       *Exporter
	content bool
	path    string
	logf    func(string, ...any)
	now     func() time.Time

	mu    sync.Mutex
	dirty map[event.SessionID]struct{}
	kick  chan struct{}

	// The rest belongs to Run.
	state   tapState
	places  map[event.SessionID]sessionlog.Cursor
	where   map[event.SessionID]Where
	changed bool
	flushed time.Time
	done    chan struct{}

	// drained is a test hook: called after each read that a touch asked for, with
	// the state saved. Nil outside tests.
	drained func()

	// SweepEvery is how often every session in the store is looked at, for the ones
	// whose writer never told the daemon: a wrapped agent a person runs in a terminal.
	// Zero means a minute.
	SweepEvery time.Duration
}

// tapState is what survives a restart.
type tapState struct {
	// SinceMs is when the trail began. A session older than that has its earlier
	// entries left out: turning the export on isn't a request for history.
	SinceMs int64                      `json:"sinceMs"`
	Seqs    map[event.SessionID]uint64 `json:"seqs"`
}

// NewTap builds a tap. stateFile is where it keeps its place.
func NewTap(store sessionlog.Store, x *Exporter, content bool, stateFile string, logf func(string, ...any), now func() time.Time) *Tap {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if now == nil {
		now = time.Now
	}
	t := &Tap{store: store, x: x, content: content, path: stateFile, logf: logf, now: now,
		dirty: map[event.SessionID]struct{}{}, kick: make(chan struct{}, 1),
		places: map[event.SessionID]sessionlog.Cursor{}, where: map[event.SessionID]Where{}, done: make(chan struct{})}
	t.state = tapState{SinceMs: now().UnixMilli(), Seqs: map[event.SessionID]uint64{}}
	if data, err := os.ReadFile(stateFile); err == nil {
		var s tapState
		if json.Unmarshal(data, &s) == nil && s.Seqs != nil {
			t.state = s
		}
	}
	// Whatever was written while the daemon was down is read too.
	for id := range t.state.Seqs {
		t.dirty[id] = struct{}{}
	}
	return t
}

// Touched says a session's log has grown. It never blocks.
func (t *Tap) Touched(id event.SessionID) {
	t.mu.Lock()
	t.dirty[id] = struct{}{}
	t.mu.Unlock()
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// Run reads the logs that grew until ctx ends, then reads once more so that what
// was written just before the stop is in the buffer. It returns when that is done.
func (t *Tap) Run(ctx context.Context) {
	defer close(t.done)
	every := t.SweepEvery
	if every <= 0 {
		every = time.Minute
	}
	sweep := time.NewTicker(every)
	defer sweep.Stop()
	for {
		select {
		case <-sweep.C:
			ids, err := t.store.IDs(ctx)
			if err != nil {
				t.logf("audit: listing sessions: %v", err)
				continue
			}
			for _, id := range ids {
				if !t.store.Foreign(id) {
					t.Touched(id)
				}
			}
		case <-ctx.Done():
			t.drain(context.WithoutCancel(ctx))
			t.save(true)
			return
		case <-t.kick:
			if ctx.Err() != nil {
				// The stop came with the touch: the read below the Done case takes
				// it, with a context that isn't cancelled. Reading here would lose it.
				continue
			}
			t.drain(ctx)
			t.save(false)
			if t.drained != nil {
				t.drained()
			}
		}
	}
}

// Wait returns once Run has.
func (t *Tap) Wait() { <-t.done }

func (t *Tap) drain(ctx context.Context) {
	t.mu.Lock()
	ids := make([]event.SessionID, 0, len(t.dirty))
	for id := range t.dirty {
		ids = append(ids, id)
	}
	clear(t.dirty)
	t.mu.Unlock()
	for i, id := range ids {
		t.read(ctx, id)
		if ctx.Err() != nil {
			// The stop landed in the middle: this read and the rest failed or didn't
			// run, and they're out of the dirty set. Put them back for the final read,
			// which isn't cancelled. What a read already took stays taken (its place
			// and seqs are kept), so nothing is exported twice.
			t.mu.Lock()
			for _, left := range ids[i:] {
				t.dirty[left] = struct{}{}
			}
			t.mu.Unlock()
			return
		}
	}
}

func (t *Tap) read(ctx context.Context, id event.SessionID) {
	seen, known := t.state.Seqs[id]
	w, ok := t.where[id]
	if !ok {
		meta, err := t.store.Get(ctx, id)
		if err != nil {
			if !errors.Is(err, sessionlog.ErrNotFound) {
				t.logf("audit: reading session %s: %v", id, err)
			}
			return
		}
		w = Where{Session: id, Project: meta.ProjectID}
		t.where[id] = w
		if !known && meta.CreatedAtMs < t.state.SinceMs {
			// Not part of the trail: only what comes after is.
			t.skipTo(ctx, id)
			return
		}
	}
	at := t.places[id]
	last := seen
	cur, _, err := t.store.Tail(ctx, id, at, func(e event.Entry) {
		if e.Seq > last {
			last = e.Seq
		}
		if e.Seq <= seen {
			return
		}
		for _, ev := range Convert(w, e, t.content) {
			t.x.Emit(ev)
		}
	})
	if errors.Is(err, sessionlog.ErrStaleCursor) {
		delete(t.places, id)
		t.Touched(id)
		return
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		t.logf("audit: reading session %s: %v", id, err)
	}
	t.places[id] = cur
	if last > seen || !known {
		t.state.Seqs[id] = last
		t.changed = true
	}
}

// skipTo puts a session's place at the end of its log without exporting anything.
func (t *Tap) skipTo(ctx context.Context, id event.SessionID) {
	var last uint64
	cur, _, err := t.store.Tail(ctx, id, sessionlog.Cursor{}, func(e event.Entry) { last = max(last, e.Seq) })
	if err != nil {
		t.logf("audit: reading session %s: %v", id, err)
		return
	}
	t.places[id] = cur
	t.state.Seqs[id] = last
	t.changed = true
}

func (t *Tap) save(force bool) {
	if !t.changed || (!force && t.now().Sub(t.flushed) < stateFlushEvery) {
		return
	}
	data, err := json.Marshal(t.state)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(t.path), 0o700)
	}
	if err == nil {
		tmp := t.path + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, t.path)
		}
	}
	if err != nil {
		t.logf("audit: saving how far the trail has got: %v", err)
		return
	}
	t.changed, t.flushed = false, t.now()
}
