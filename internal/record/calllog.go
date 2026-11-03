package record

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// callQueue is how many items can wait for the session log. It only fills if the
// log's disk stalls for a long time, and what's lost then is the item, not the
// recording it refers to.
const callQueue = 256

// callTimeout is how long closing waits for the queue to drain and the log to
// close. Closing runs on the way out of the agent, so a hung disk can't hold it.
const callTimeout = 5 * time.Second

// syncEvery is the least time between fsyncs of request bodies. An fsync makes
// writes to its file wait, and those writes are on the proxy's path, so calls that
// arrive close together share one. It is the session log's own batching interval.
const syncEvery = 100 * time.Millisecond

// modelPeek is how much of a request is read for its model while the request is
// in flight. Agents send the key first, and a body without it isn't worth walking
// now: the item gets the model that answered when the response ends.
const modelPeek = 4 << 10

// openSession makes a session through the session log, with the host in front of
// it if there is one. name is suffixed on a collision.
func openSession(baseDir, name, agent string, fill func(*event.SessionMeta), host LogHost) (event.SessionID, sessionlog.Log, sessionlog.Lease, error) {
	ctx := context.Background()
	store := sessionlog.NewStore(baseDir)
	meta := event.SessionMeta{Kind: event.SessionKind("wrapped:" + agent)}
	for i := 1; i < 1000; i++ {
		meta.ID = event.SessionID(name)
		if i > 1 {
			meta.ID = event.SessionID(fmt.Sprintf("%s-%d", name, i))
		}
		if fill != nil {
			fill(&meta)
		}
		log, lease, err := store.Create(ctx, meta)
		if errors.Is(err, sessionlog.ErrExists) {
			continue
		}
		if err != nil {
			return "", nil, nil, err
		}
		if host != nil {
			if hosted := host(meta.ID, log, lease); hosted != nil {
				log = hosted
			}
		}
		return meta.ID, log, lease, nil
	}
	return "", nil, nil, fmt.Errorf("no free session ID for %s", name)
}

// createSession makes the session's directory through the session log, so the
// recording and the log are one session.
//
// Losing the log must not lose the recording: if the log can't be created the
// directory is made without one, and calls is nil.
func createSession(baseDir, name, agent string, fill func(*event.SessionMeta), host LogHost) (dir string, requests *sessionlog.Requests, calls *callLog, err error) {
	id, log, lease, err := openSession(baseDir, name, agent, fill, host)
	if err != nil {
		warnf("record: failed creating session log, model calls will not be logged: %v", err)
		dir, err = makeSessionDir(baseDir, name)
		return dir, sessionlog.OpenRequests(dir), nil, err
	}
	dir = filepath.Join(baseDir, string(id))
	requests = sessionlog.OpenRequests(dir)
	return dir, requests, newCallLog(log, lease, requests.Sync, newResponseFiles(dir).Sync), nil
}

// responseFiles makes a session's response files durable. Each is closed before
// its item is sent, so nothing is still writing to one that is synced.
type responseFiles struct {
	dir  string
	sync func(*os.File) error

	// dirErr sticks, because retrying an fsync can report success without the
	// data having landed, and every later file's entry is in that directory.
	dirErr error
}

func newResponseFiles(dir string) *responseFiles {
	return &responseFiles{dir: dir, sync: (*os.File).Sync}
}

// Sync fsyncs each file refs names, then the directory once for all of them, as
// each file is new. errs[i] is set if refs[i] may not survive a power loss. It is
// only called from the call log's goroutine.
func (f *responseFiles) Sync(refs []event.BlobRef) []error {
	errs := make([]error, len(refs))
	for i, ref := range refs {
		errs[i] = f.syncFile(filepath.Join(f.dir, string(ref)))
	}
	if f.dirErr == nil {
		if err := f.syncFile(f.dir); err != nil {
			f.dirErr = fmt.Errorf("record: %s: %w", f.dir, err)
		}
	}
	if f.dirErr != nil {
		for i := range errs {
			errs[i] = errors.Join(errs[i], f.dirErr)
		}
	}
	return errs
}

// syncFile fsyncs a file or directory through a handle of its own.
func (f *responseFiles) syncFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.sync(file), file.Close())
}

// callLog appends model_call items to the session log on its own goroutine, so
// that nothing on the proxy's path ever waits for the log. That goroutine is also
// where request and response bodies are made durable, because an item must never
// be durable before a body it names: the syncs return first, and only then is the
// item written.
type callLog struct {
	ch      chan loggedCall
	closing chan struct{}
	done    chan struct{}
	warn    sync.Once

	sync          func(event.BlobRef) error
	syncResponses func([]event.BlobRef) []error
	warnSync      sync.Once
	warnResponses sync.Once
}

// loggedCall is one item on its way to the log. request is set for an item whose
// model still has to be read out of the body, which is left to the goroutine.
type loggedCall struct {
	n       int
	call    event.ModelCall
	request []byte
	// follow are items about what the response said, which go in after the call's
	// own. A failed append of one is no reason to lose the next.
	follow []event.Item
}

func newCallLog(log sessionlog.Log, lease sessionlog.Lease, sync func(event.BlobRef) error, syncResponses func([]event.BlobRef) []error) *callLog {
	c := &callLog{
		ch:            make(chan loggedCall, callQueue),
		closing:       make(chan struct{}),
		done:          make(chan struct{}),
		sync:          sync,
		syncResponses: syncResponses,
	}
	go c.run(log, lease)
	return c
}

func (c *callLog) run(log sessionlog.Log, lease sessionlog.Lease) {
	defer close(c.done)
	ctx := context.Background()
	failed := false
	var synced time.Time
	var batch []loggedCall
	for lc := range c.ch {
		if failed {
			continue // keep draining, so a sender is never the one who notices
		}
		batch = c.collect(append(batch[:0], lc), synced)
		c.syncBodies(batch)
		synced = time.Now()
		for _, lc := range batch {
			if lc.request != nil {
				lc.call.Model = ledger.RequestedModel(lc.request[:min(len(lc.request), modelPeek)])
			}
			item := event.Item{ID: event.ItemID(fmt.Sprintf("call-%d", lc.n)), Body: lc.call}
			if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
				warnf("record: session log failed, later model calls will not be logged: %v", err)
				failed = true
				break
			}
			for _, extra := range lc.follow {
				if _, err := log.Append(ctx, lease.Epoch(), extra); err != nil {
					warnf("record: session log refused an item for call %d: %v", lc.n, err)
					break
				}
			}
		}
		clear(batch) // it holds request bodies
	}
	if err := log.Close(); err != nil {
		warnf("record: closing session log: %v", err)
	}
	if err := lease.Release(); err != nil {
		warnf("record: releasing session log: %v", err)
	}
}

// collect waits until syncEvery has passed since the last fsync, then adds
// whatever has queued up. A lone call goes straight through.
func (c *callLog) collect(batch []loggedCall, synced time.Time) []loggedCall {
	select {
	case <-time.After(time.Until(synced.Add(syncEvery))):
	case <-c.closing:
	}
	for {
		select {
		case lc, ok := <-c.ch:
			if !ok {
				return batch
			}
			batch = append(batch, lc)
		default:
			return batch
		}
	}
}

// syncBodies makes every body the batch names durable, newest first: an fsync
// covers all of a thread's earlier records, so the rest cost nothing. A body that
// can't be flags its call, on every entry, because the latest entry wins.
// Response files are synced together, so they share one fsync of their directory.
func (c *callLog) syncBodies(batch []loggedCall) {
	var responses []event.BlobRef
	var answered []*event.ModelCall
	for i := len(batch) - 1; i >= 0; i-- {
		call := &batch[i].call
		if call.ResponseRef != "" {
			responses = append(responses, call.ResponseRef)
			answered = append(answered, call)
		}
		if call.BodyRef == "" {
			continue
		}
		if err := c.sync(call.BodyRef); err != nil {
			c.warnSync.Do(func() {
				warnf("record: request bodies may not survive a power loss: %v", err)
			})
			flag(call, ledger.FlagBodyNotDurable)
		}
	}
	if len(responses) == 0 {
		return
	}
	for i, err := range c.syncResponses(responses) {
		if err != nil {
			c.warnResponses.Do(func() {
				warnf("record: responses may not survive a power loss: %v", err)
			})
			flag(answered[i], ledger.FlagResponseNotDurable)
		}
	}
}

// flag adds to a call's flags without writing into an array another entry shares.
func flag(call *event.ModelCall, f string) {
	call.Flags = append(call.Flags[:len(call.Flags):len(call.Flags)], f)
}

// send never blocks. A full queue costs one item.
func (c *callLog) send(lc loggedCall) {
	select {
	case c.ch <- lc:
	default:
		c.warn.Do(func() {
			warnf("record: session log falling behind, dropping model call items")
		})
	}
}

// close waits for the queue to drain, within reason. No send may follow it.
func (c *callLog) close() {
	if c == nil {
		return
	}
	close(c.closing)
	close(c.ch)
	select {
	case <-c.done:
	case <-time.After(callTimeout):
		warnf("record: session log did not close in time")
	}
}

// logCall hands an item to the log. Like appendEvent it is fail-open, and a
// no-op once the session is closed. body is nil if call.Model is already known.
func (r *Recorder) logCall(n int, call event.ModelCall, body []byte, follow ...event.Item) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	if r.calls != nil {
		r.calls.send(loggedCall{n: n, call: call, request: body, follow: follow})
	}
}
