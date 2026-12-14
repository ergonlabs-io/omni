package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// summaryFormat is the saved file's version. A file of any other version is
	// ignored, which costs one rebuild.
	summaryFormat = 1
	// summarySaveEvery is how often changed summaries are saved. Losing some costs
	// a re-read of what they covered, so this only has to be cheap.
	summarySaveEvery = 30 * time.Second
	// maxSummaryWorkers bounds how many sessions are checked at once. The walk is all
	// stat calls, which queue on the filesystem, so more than this gain nothing.
	maxSummaryWorkers = 4
)

// summary is what one session's log adds up to, as of pos. It is derived: any of
// them can be thrown away and rebuilt from the log, and none is a source of truth.
// One in use never changes. An update makes a new one, so a reader needs no lock.
type summary struct {
	meta event.SessionMeta
	fold *fold
	pos  sessionlog.Cursor
	// seen is the first seq of each client's item, which a writer starts from to
	// answer a retry. It is as big as the session's client items, and is shared
	// with the summary this one came from until a client item is added: most updates
	// add none, and a copy each time would cost the whole table.
	seen    map[event.ItemID]uint64
	seenOwn bool // seen is this summary's own, to add to

	durable bool  // everything up to pos is known to be fsynced
	stamp   int64 // what the store says of meta as read
}

func emptySummary() *summary {
	return &summary{fold: foldOf(nil), seen: map[event.ItemID]uint64{}, seenOwn: true}
}

// clone is s to update. Its seen is s's until it adds to it.
func (s *summary) clone() *summary {
	return &summary{meta: s.meta, fold: s.fold.view(), pos: s.pos, seen: s.seen, durable: s.durable, stamp: s.stamp}
}

// see keeps the first seq of a client's item.
func (s *summary) see(id event.ItemID, seq uint64) {
	if _, ok := s.seen[id]; ok {
		return
	}
	if !s.seenOwn {
		s.seen, s.seenOwn = maps.Clone(s.seen), true
	}
	s.seen[id] = seq
}

// summaries knows every session in a store without reading their logs to answer a
// question. A session's log is read only past the position its summary got to, and
// only if a stat says there is something there. So a query costs a few stats per
// session, whatever the logs' size, and sees a session another process is writing
// as of the moment it runs. They are the daemon's only fold of a session it hasn't
// open: queries answer from them, and the roster pushes them to watchers.
type summaries struct {
	store  sessionlog.Store
	path   string
	logger *log.Logger

	loaded  sync.Once
	walking sync.Mutex // one walk at a time

	mu       sync.Mutex
	byID     map[event.SessionID]*summary
	kept     map[event.SessionID]*summary // the latest of each a crash can't undo
	foreign  map[event.SessionID]bool     // directories that aren't sessions of this log
	failed   map[event.SessionID]bool     // logs that couldn't be read, which has been said
	failures atomic.Int64                 // len(failed), to be read without the lock
	sorted   []*summary                   // oldest first, and never changed in place
	stale    bool                         // sorted is out of date
	dirty    bool                         // there is something to save
	// prices is the price table's Stamp when the summaries were loaded, which is what
	// is saved with them. One that changes later leaves what was counted before it, so
	// the next start reads the logs again.
	prices string

	cancel  context.CancelFunc // set by start
	done    chan struct{}
	stopped bool
}

func newSummaries(store sessionlog.Store, path string, logger *log.Logger) *summaries {
	return &summaries{
		store:   store,
		path:    path,
		logger:  logger,
		byID:    map[event.SessionID]*summary{},
		kept:    map[event.SessionID]*summary{},
		foreign: map[event.SessionID]bool{},
		failed:  map[event.SessionID]bool{},
	}
}

func (t *summaries) logf(format string, args ...any) {
	if t.logger != nil {
		t.logger.Printf(format, args...)
	}
}

// start catches up in the background, so a daemon starts at the same speed
// whatever is on disk, and saves from then on.
func (t *summaries) start() {
	ctx, cancel := context.WithCancel(context.Background())
	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		cancel()
		return
	}
	t.cancel, t.done = cancel, make(chan struct{})
	done := t.done
	t.mu.Unlock()
	go func() {
		defer close(done)
		if _, err := t.all(ctx); err != nil && ctx.Err() == nil {
			t.logf("api: summaries: %v", err)
		}
		tick := time.NewTicker(summarySaveEvery)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				t.save()
			case <-ctx.Done():
				return
			}
		}
	}()
}

func (t *summaries) stop() {
	t.mu.Lock()
	t.stopped = true
	cancel, done := t.cancel, t.done
	t.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	t.save()
}

// all brings every summary up to date and returns them, oldest first. The slice is
// shared and must not be changed. A log that can't be read is logged and leaves
// its session as last known: one damaged log must not hide every other session.
func (t *summaries) all(ctx context.Context) ([]*summary, error) {
	t.loaded.Do(t.load)
	t.walking.Lock()
	defer t.walking.Unlock()

	ids, err := t.store.IDs(ctx)
	if err != nil {
		return nil, err
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.NumCPU(), maxSummaryWorkers) {
		wg.Go(func() {
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(ids) {
					return
				}
				_, err := t.latest(ctx, ids[i])
				failed := err != nil && !skippable(err) && ctx.Err() == nil
				if t.failing(ids[i], failed) {
					t.logf("api: summary of %s: %v", ids[i], err)
				}
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	t.forgetGone(ids)
	return t.inOrder(), nil
}

func skippable(err error) bool { return errors.Is(err, sessionlog.ErrNotFound) }

// failing notes whether a session's log could be read, and reports a failure that
// is new. The roster walks every session every few seconds, and a damaged log
// should say so once and not each time.
func (t *summaries) failing(id event.SessionID, failed bool) bool {
	if !failed && t.failures.Load() == 0 {
		return false // the usual case, which a walk shouldn't queue on the lock for
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	defer func() { t.failures.Store(int64(len(t.failed))) }()
	if !failed {
		delete(t.failed, id)
		return false
	}
	if t.failed[id] {
		return false
	}
	t.failed[id] = true
	return true
}

// forgetGone drops the summaries of sessions no longer on disk.
func (t *summaries) forgetGone(ids []event.SessionID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.byID) == 0 && len(t.failed) == 0 {
		return
	}
	present := make(map[event.SessionID]bool, len(ids))
	for _, id := range ids {
		present[id] = true
	}
	for id := range t.failed {
		if !present[id] {
			delete(t.failed, id)
		}
	}
	t.failures.Store(int64(len(t.failed)))
	for id := range t.byID {
		if !present[id] {
			delete(t.byID, id)
			delete(t.kept, id)
			t.stale, t.dirty = true, true
		}
	}
}

func (t *summaries) inOrder() []*summary {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.stale {
		return t.sorted
	}
	sorted := make([]*summary, 0, len(t.byID))
	for _, s := range t.byID {
		sorted = append(sorted, s)
	}
	slices.SortFunc(sorted, func(a, b *summary) int {
		if a.meta.CreatedAtMs != b.meta.CreatedAtMs {
			if a.meta.CreatedAtMs < b.meta.CreatedAtMs {
				return -1
			}
			return 1
		}
		return strings.Compare(string(a.meta.ID), string(b.meta.ID))
	})
	t.sorted, t.stale = sorted, false
	return sorted
}

// latest returns one session's summary as of now. It reads ErrNotFound for what
// isn't a session.
func (t *summaries) latest(ctx context.Context, id event.SessionID) (*summary, error) {
	t.loaded.Do(t.load)
	t.mu.Lock()
	cur, foreign := t.byID[id], t.foreign[id]
	t.mu.Unlock()
	if foreign {
		return nil, fmt.Errorf("%w: %s", sessionlog.ErrNotFound, id)
	}
	if cur != nil {
		stamp, err := t.store.MetaStamp(id)
		changed := err != nil || stamp != cur.stamp
		if !changed {
			if changed, err = t.store.Changed(id, cur.pos); err != nil {
				return nil, err
			}
		}
		if !changed {
			return cur, nil
		}
	}
	return t.read(ctx, id, cur)
}

// writer starts a session's writer from its summary, as of now that this process
// has the log and nothing else can be adding to it. A summary past the log's end
// means entries it counted were lost to a crash, so it is rebuilt.
func (t *summaries) writer(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*writer, error) {
	sum, err := t.latest(ctx, id)
	if err == nil && sum.fold.lastSeq > log.Head() {
		sum, err = t.rebuild(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	return newWriter(ctx, id, log, lease, sum)
}

// rebuild reads a session's whole log again.
func (t *summaries) rebuild(ctx context.Context, id event.SessionID) (*summary, error) {
	t.mu.Lock()
	delete(t.byID, id)
	delete(t.kept, id)
	t.mu.Unlock()
	return t.read(ctx, id, nil)
}

// read brings cur up to the end of the log, or makes a summary from the top if
// cur is nil or no longer fits.
func (t *summaries) read(ctx context.Context, id event.SessionID, cur *summary) (*summary, error) {
	// Before the meta, so a change while this reads shows as one next time.
	stamp, _ := t.store.MetaStamp(id)
	meta, err := t.store.Get(ctx, id)
	if err != nil {
		t.mu.Lock()
		if errors.Is(err, sessionlog.ErrNotFound) {
			if _, deleted := t.byID[id]; deleted {
				delete(t.byID, id)
				delete(t.kept, id)
				t.stale, t.dirty = true, true
			}
			if t.store.Foreign(id) {
				t.foreign[id] = true
			}
		}
		t.mu.Unlock()
		return nil, err
	}
	next := emptySummary()
	if cur != nil {
		next = cur.clone()
	}
	next.meta, next.stamp = meta, stamp
	err = t.scan(ctx, next)
	restarted := errors.Is(err, sessionlog.ErrStaleCursor)
	if restarted {
		next = emptySummary()
		next.meta, next.stamp = meta, stamp
		err = t.scan(ctx, next)
	}
	if err != nil {
		return nil, err
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if have := t.byID[id]; have != nil && have.pos.Seq > next.pos.Seq && !restarted && cur != nil {
		return have, nil // someone else got further while this one read
	}
	t.byID[id] = next
	if restarted {
		delete(t.kept, id)
	}
	if next.durable {
		t.kept[id] = next
	}
	t.stale, t.dirty = true, true
	return next, nil
}

func (t *summaries) scan(ctx context.Context, s *summary) error {
	pos, durable, err := t.store.Scan(ctx, s.meta.ID, s.pos, func(l sessionlog.Line) error {
		s.fold.lastSeq = l.Seq
		s.fold.activityMs = max(s.fold.activityMs, l.EmittedAtMs)
		if sessionlog.ClientItem(l.ID) {
			s.see(l.ID, l.Seq)
		}
		if !s.fold.wants(l.Kind) {
			s.fold.work.Add(event.Entry{Seq: l.Seq, Item: event.Item{ID: l.ID}})
			return nil
		}
		// A call's input and output are most of a long log, and all the fold takes from
		// a call is whether it is still open.
		if l.Kind == event.KindToolCall {
			if id, status, ok := event.ToolCallHead(l.Item()); ok {
				s.fold.apply(event.Entry{Seq: l.Seq, EmittedAtMs: l.EmittedAtMs,
					Item: event.Item{ID: l.ID, Body: event.ToolCall{ToolCallID: id, Status: status}}})
				return nil
			}
		}
		e, err := l.Entry()
		if err != nil {
			return fmt.Errorf("%w: seq %d: %v", sessionlog.ErrCorrupt, l.Seq, err)
		}
		s.fold.apply(e)
		return nil
	})
	s.pos, s.durable = pos, durable
	return err
}

// savedSummaries is the file. Everything in it can be rebuilt. Folds is the version
// of what a fold means, Items of the entries it was made from, and Prices of the table
// it priced them with, as a new table can price what an old one couldn't.
type savedSummaries struct {
	Format   int            `json:"format"`
	Folds    int            `json:"folds"`
	Items    int            `json:"items"`
	Prices   string         `json:"prices"`
	Sessions []savedSummary `json:"sessions"`
}

type savedSummary struct {
	Meta  event.SessionMeta       `json:"meta"`
	Stamp int64                   `json:"stamp"`
	Pos   sessionlog.Cursor       `json:"pos"`
	Seen  map[event.ItemID]uint64 `json:"seen,omitempty"`
	Fold  foldFile                `json:"fold"`
}

func (s *summary) saved() savedSummary {
	return savedSummary{Meta: s.meta, Stamp: s.stamp, Pos: s.pos, Seen: s.seen, Fold: s.fold.file()}
}

func (s savedSummary) summary() *summary {
	seen := s.Seen
	if seen == nil {
		seen = map[event.ItemID]uint64{}
	}
	return &summary{meta: s.Meta, fold: s.Fold.fold(), pos: s.Pos, seen: seen, seenOwn: true, durable: true, stamp: s.Stamp}
}

// load reads the saved summaries, if there are any that can be read. A file that
// is missing, cut short or from another version only means a rebuild.
func (t *summaries) load() {
	t.prices = ledger.DefaultPrices().Stamp()
	if t.path == "" {
		return
	}
	data, err := os.ReadFile(t.path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			t.logf("api: summaries: %v", err)
		}
		return
	}
	var saved savedSummaries
	if err := json.Unmarshal(data, &saved); err != nil || saved.Format != summaryFormat ||
		saved.Folds != checkpointVersion || saved.Items != event.Version || saved.Prices != t.prices {
		t.logf("api: rebuilding session summaries: %s is unusable", filepath.Base(t.path))
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range saved.Sessions {
		t.byID[s.Meta.ID] = s.summary()
		t.kept[s.Meta.ID] = t.byID[s.Meta.ID]
	}
	t.stale = true
}

// save writes the summaries if they changed. A new file replaces the old in one
// step, and nothing fsyncs it: a crash can only cost a rebuild. Only a place the log
// can't lose is saved, because a crash can cut what wasn't fsynced, and what replaces
// it would otherwise be added to a summary of what was cut.
func (t *summaries) save() {
	if t.path == "" {
		return
	}
	t.mu.Lock()
	dirty := t.dirty
	t.dirty = false
	all := make([]*summary, 0, len(t.byID))
	for id := range t.byID {
		if s := t.kept[id]; s != nil {
			all = append(all, s)
		}
	}
	t.mu.Unlock()
	if !dirty {
		return
	}
	saved := savedSummaries{Format: summaryFormat, Folds: checkpointVersion, Items: event.Version, Prices: t.prices, Sessions: make([]savedSummary, len(all))}
	for i, s := range all {
		saved.Sessions[i] = s.saved()
	}
	data, err := json.Marshal(saved)
	if err == nil {
		tmp := t.path + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err == nil {
			err = os.Rename(tmp, t.path)
		}
	}
	if err != nil {
		t.logf("api: saving summaries: %v", err)
	}
}

// savedSummaryOf finds one session's summary in a file of them, or nil. The file is
// read a session at a time, so finding one costs a pass over it and not holding it.
func savedSummaryOf(path string, id event.SessionID) *summary {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	dec := json.NewDecoder(bufio.NewReader(f))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var head savedSummaries
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil
		}
		switch key {
		case "format":
			err = dec.Decode(&head.Format)
		case "folds":
			err = dec.Decode(&head.Folds)
		case "items":
			err = dec.Decode(&head.Items)
		case "prices":
			err = dec.Decode(&head.Prices)
		case "sessions":
			// What the sessions mean depends on all of the above, which come first.
			if head.Format != summaryFormat || head.Folds != checkpointVersion || head.Items != event.Version ||
				head.Prices != ledger.DefaultPrices().Stamp() {
				return nil
			}
			return findSaved(dec, id)
		default:
			var skip json.RawMessage
			err = dec.Decode(&skip)
		}
		if err != nil {
			return nil
		}
	}
	return nil
}

func findSaved(dec *json.Decoder, id event.SessionID) *summary {
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil
	}
	quoted, err := json.Marshal(id)
	if err != nil {
		return nil
	}
	for dec.More() {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil
		}
		if !bytes.Contains(raw, quoted) {
			continue
		}
		var s savedSummary
		if json.Unmarshal(raw, &s) == nil && s.Meta.ID == id {
			return s.summary()
		}
	}
	return nil
}
