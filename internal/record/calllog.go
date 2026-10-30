package record

import (
	"context"
	"errors"
	"fmt"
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

// modelPeek is how much of a request is read for its model while the request is
// in flight. Agents send the key first, and a body without it isn't worth walking
// now: the item gets the model that answered when the response ends.
const modelPeek = 4 << 10

// createSession makes the session's directory through the session log, so the
// recording and the log are one session. name is suffixed on a collision.
//
// Losing the log must not lose the recording: if the log can't be created the
// directory is made without one, and calls is nil.
func createSession(baseDir, name, agent string) (dir string, calls *callLog, err error) {
	ctx := context.Background()
	store := sessionlog.NewStore(baseDir)
	meta := event.SessionMeta{Kind: event.SessionKind("wrapped:" + agent)}
	for i := 1; i < 1000; i++ {
		meta.ID = event.SessionID(name)
		if i > 1 {
			meta.ID = event.SessionID(fmt.Sprintf("%s-%d", name, i))
		}
		log, lease, err := store.Create(ctx, meta)
		if errors.Is(err, sessionlog.ErrExists) {
			continue
		}
		if err != nil {
			warnf("record: failed creating session log, model calls will not be logged: %v", err)
			break
		}
		return filepath.Join(baseDir, string(meta.ID)), newCallLog(log, lease), nil
	}
	dir, err = makeSessionDir(baseDir, name)
	return dir, nil, err
}

// callLog appends model_call items to the session log on its own goroutine, so
// that nothing on the proxy's path ever waits for the log.
type callLog struct {
	ch   chan loggedCall
	done chan struct{}
	warn sync.Once
}

// loggedCall is one item on its way to the log. request is set for an item whose
// model still has to be read out of the body, which is left to the goroutine.
type loggedCall struct {
	n       int
	call    event.ModelCall
	request []byte
}

func newCallLog(log sessionlog.Log, lease sessionlog.Lease) *callLog {
	c := &callLog{ch: make(chan loggedCall, callQueue), done: make(chan struct{})}
	go c.run(log, lease)
	return c
}

func (c *callLog) run(log sessionlog.Log, lease sessionlog.Lease) {
	defer close(c.done)
	ctx := context.Background()
	failed := false
	for lc := range c.ch {
		if failed {
			continue // keep draining, so a sender is never the one who notices
		}
		if lc.request != nil {
			lc.call.Model = ledger.RequestedModel(lc.request[:min(len(lc.request), modelPeek)])
		}
		item := event.Item{ID: event.ItemID(fmt.Sprintf("call-%d", lc.n)), Body: lc.call}
		if _, err := log.Append(ctx, lease.Epoch(), item); err != nil {
			warnf("record: session log failed, later model calls will not be logged: %v", err)
			failed = true
		}
	}
	if err := log.Close(); err != nil {
		warnf("record: closing session log: %v", err)
	}
	if err := lease.Release(); err != nil {
		warnf("record: releasing session log: %v", err)
	}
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
	close(c.ch)
	select {
	case <-c.done:
	case <-time.After(callTimeout):
		warnf("record: session log did not close in time")
	}
}

// logCall hands an item to the log. Like appendEvent it is fail-open, and a
// no-op once the session is closed. body is nil if call.Model is already known.
func (r *Recorder) logCall(n int, call event.ModelCall, body []byte) {
	r.logMu.Lock()
	defer r.logMu.Unlock()
	if r.calls != nil {
		r.calls.send(loggedCall{n, call, body})
	}
}
