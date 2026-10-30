// Package sessionlog defines the append-only, per-session log that is the
// source of truth for a session, and the writer that owns it.
package sessionlog

import (
	"context"
	"errors"
	"io"

	"github.com/ergonlabs-io/omni/internal/event"
)

// ErrGap is what Subscription.Err reports after a reader falls further behind
// than its buffer allows. The reader resumes by subscribing again from its
// last seq.
var ErrGap = errors.New("sessionlog: subscriber fell behind")

var (
	// ErrClosed is returned once a Log is closed, and is what Subscription.Err
	// reports when the log closing ended it.
	ErrClosed = errors.New("sessionlog: log closed")
	// ErrCorrupt means durable history is damaged. It is never repaired
	// silently: only a torn tail, which was never acknowledged, is truncated.
	ErrCorrupt = errors.New("sessionlog: log corrupt")
	// ErrBeyondHead is returned for a Subscribe past the end of the log. The
	// cursor can't be one this log issued, so waiting for it would hide that.
	ErrBeyondHead = errors.New("sessionlog: cursor beyond head")
	// ErrExists is returned when creating a session that already exists.
	ErrExists = errors.New("sessionlog: session exists")
	// ErrNotFound is returned for a session that doesn't exist.
	ErrNotFound = errors.New("sessionlog: session not found")
	// ErrLocked is returned when another Log has the session open. Opening
	// repairs the tail, so a second opener could cut a live writer's last line.
	ErrLocked = errors.New("sessionlog: session open elsewhere")
)

// Log is one session's entries.
type Log interface {
	// Append assigns seq. Durable entries are fsynced before it returns.
	Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error)
	// Read returns entries with seq >= from, oldest first. A limit of zero or
	// less means no limit.
	Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error)
	// Subscribe replays from `from`, then tails. It delivers an entry only once
	// it is fsynced, so a reader never sees a seq a crash could reassign. from
	// is inclusive, like Read's, so resuming from the last seq seen repeats it.
	Subscribe(ctx context.Context, from uint64) (Subscription, error)
	Head() uint64
	Close() error
}

// Subscription is a stream of entries. A bare channel can't say why it
// closed, and a reader has to tell a gap, which it recovers from, from the
// log closing or ctx ending.
type Subscription interface {
	Entries() <-chan event.Entry
	// Err reports why Entries closed. It is meaningful only after that.
	Err() error
}

// Store creates and finds session logs.
type Store interface {
	Create(ctx context.Context, meta event.SessionMeta) (Log, Lease, error)
	Open(ctx context.Context, id event.SessionID) (Log, error)
	Acquire(ctx context.Context, id event.SessionID) (Lease, error)
	List(ctx context.Context, f event.SessionFilter) ([]event.SessionMeta, error)
}

// Lease is the right to write to a session's log. Epoch fences off any
// earlier holder.
type Lease interface {
	Epoch() uint64
	Release() error
}

// BlobStore holds request and response bodies, which log items refer to.
type BlobStore interface {
	PutRequest(thread event.ThreadID, body []byte) (event.BlobRef, error)
	PutBlob(r io.Reader) (event.BlobRef, error)
	Get(ref event.BlobRef) (io.ReadCloser, error)
}

// Writer is the single writer of a session. The launch process serves it over
// a socket for a wrapped session; a native session has it in process.
type Writer interface {
	Submit(ctx context.Context, clientKey string, item event.Item) (seq uint64, err error)
	Subscribe(ctx context.Context, from uint64) (Subscription, error)
	SetTaint(ctx context.Context, t event.Taint) error
}
