// Package sessionlog defines the append-only, per-session log that is the
// source of truth for a session, and the writer that owns it.
package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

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
	// ErrCorrupt means durable history is visibly damaged. It covers structure
	// and order: a line that doesn't parse, a seq out of place, a segment or
	// bytes missing below the synced watermark, or a request record that fails
	// its CRC. It doesn't cover content. Log lines carry no checksum, so a flipped
	// bit that still parses reads back as different data with no error. It is
	// never repaired: only a torn tail, which was never acknowledged, is cut, and
	// its bytes move to a sidecar.
	ErrCorrupt = errors.New("sessionlog: log corrupt")
	// ErrBeyondHead is returned for a Subscribe past the end of the log. The
	// cursor can't be one this log issued, so waiting for it would hide that.
	ErrBeyondHead = errors.New("sessionlog: cursor beyond head")
	// ErrExists is returned when creating a session that already exists.
	ErrExists = errors.New("sessionlog: session exists")
	// ErrNotFound is returned for a session that doesn't exist.
	ErrNotFound = errors.New("sessionlog: session not found")
	// ErrInvalidID is returned for an ID that can't name a session.
	ErrInvalidID = errors.New("sessionlog: invalid session id")
	// ErrLocked is returned when another Log has the session open. Opening
	// repairs the tail, so a second opener could cut a live writer's last line.
	ErrLocked = errors.New("sessionlog: session open elsewhere")
	// ErrLeaseHeld is returned when another holder has the session's lease.
	ErrLeaseHeld = errors.New("sessionlog: lease held elsewhere")
	// errHoldEnded is a Hold used after it was released or taken up.
	errHoldEnded = errors.New("sessionlog: hold ended")
	// ErrNoHolder is returned when nothing has the session's lease.
	ErrNoHolder = errors.New("sessionlog: lease not held")
	// ErrStaleCursor is returned for a Cursor the log no longer has a place for,
	// because the bytes it pointed past were cut.
	ErrStaleCursor = errors.New("sessionlog: cursor no longer fits the log")
	// ErrStaleEpoch matches every StaleEpochError, for callers that don't need
	// the numbers.
	ErrStaleEpoch = errors.New("sessionlog: stale epoch")
	// ErrNewerFormat matches every NewerFormatError: a session a newer omni wrote.
	ErrNewerFormat = errors.New("sessionlog: session written by a newer omni")
)

// StaleEpochError refuses a write at an epoch that isn't the session's current
// one. The writer has lost its lease and must stop.
type StaleEpochError struct {
	Epoch   uint64 // the epoch offered
	Current uint64 // the session's epoch
}

func (e *StaleEpochError) Error() string {
	return fmt.Sprintf("%v: %d, session is at %d", ErrStaleEpoch, e.Epoch, e.Current)
}

func (e *StaleEpochError) Is(target error) bool { return target == ErrStaleEpoch }

// Log is one session's entries.
type Log interface {
	// Append assigns seq. Durable entries are fsynced before it returns. An epoch
	// other than the session's current one gets a StaleEpochError and writes
	// nothing.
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

// Store creates and finds session logs. A writer acquires the lease, then opens
// the log, and on the way out closes the log, then releases the lease. A new
// holder's Open gets ErrLocked until the previous writer has closed the log.
type Store interface {
	// Create makes a session at epoch 1 and returns it with its lease held.
	Create(ctx context.Context, meta event.SessionMeta) (Log, Lease, error)
	Open(ctx context.Context, id event.SessionID) (Log, error)
	// Get returns one session's meta, or ErrNotFound if there is none.
	Get(ctx context.Context, id event.SessionID) (event.SessionMeta, error)
	// Peek reads a session's entries with seq >= from without opening its log,
	// so it works while another process is writing.
	Peek(ctx context.Context, id event.SessionID, from uint64) ([]event.Entry, error)
	// Tail does the same from a Cursor, so a caller who keeps one pays for what
	// is new and not for the whole log. fn gets each entry. Tail returns how far it
	// got, even with an error, and whether that far is known to be fsynced.
	Tail(ctx context.Context, id event.SessionID, at Cursor, fn func(event.Entry)) (Cursor, bool, error)
	// Watch reads a session's files as they grow, so that it can be followed with
	// no lease, whoever writes it or stops writing it meanwhile.
	Watch(ctx context.Context, id event.SessionID) (Watch, error)
	// Walk streams what Peek would return, for logs too big to hold.
	Walk(ctx context.Context, id event.SessionID, from uint64, fn func(Line) error) error
	// IDs lists the directories in the store that may be sessions, reading none.
	IDs(ctx context.Context) ([]event.SessionID, error)
	// Foreign reports a directory that isn't a session of this log, so that a
	// reader needn't look at it again.
	Foreign(id event.SessionID) bool
	// Scan calls fn on each entry after at, oldest first, without opening the
	// log, and returns how far it got and whether that far is fsynced. It streams,
	// so it suits a log of any size.
	Scan(ctx context.Context, id event.SessionID, at Cursor, fn func(Line) error) (Cursor, bool, error)
	// Changed reports, for a stat or two, whether the session's files may hold
	// more than at covers.
	Changed(id event.SessionID, at Cursor) (bool, error)
	// MetaStamp changes whenever the session's meta does, for the cost of a stat.
	MetaStamp(id event.SessionID) (int64, error)
	// Acquire takes the lease at a new, higher epoch, or returns ErrLeaseHeld
	// at once if someone else has it.
	Acquire(ctx context.Context, id event.SessionID) (Lease, error)
	// Hold keeps out every other holder, like Acquire, without moving the epoch or
	// writing anything. It is for someone who may only ever read.
	Hold(ctx context.Context, id event.SessionID) (Hold, error)
	// Holder returns the process that has the lease now, or ErrNoHolder if nothing
	// does. A zero Holder means the lease is held by something that didn't say,
	// such as an older build, or that has only just taken it.
	Holder(ctx context.Context, id event.SessionID) (event.Holder, error)
	List(ctx context.Context, f event.SessionFilter) ([]event.SessionMeta, error)
	// RemoveLeftovers deletes the directories that a Create or a Delete cut short left
	// with no meta, if nothing in them has changed since before, and returns their IDs.
	RemoveLeftovers(ctx context.Context, before time.Time) ([]event.SessionID, error)
	// Tombstones returns the session's record of the entries a Hold tombstoned, oldest
	// first.
	Tombstones(ctx context.Context, id event.SessionID) ([]Tombstoned, error)
}

// Cursor is a place in a session's files, just past the entry with seq Seq. The zero
// Cursor is the beginning. It only means something to the log that issued it.
type Cursor struct {
	Segment int    `json:"segment"`
	Offset  int64  `json:"offset"`
	Seq     uint64 `json:"seq"`
}

// Hold is a lease not yet taken up: nobody else can have the session, and its
// files are as the last holder left them.
type Hold interface {
	// Lease takes up the hold at a new, higher epoch. Once that works the Hold is
	// spent, and only the Lease ends the lock.
	Lease() (Lease, error)
	// Release lets go, leaving the epoch where it was. It does nothing after a Lease
	// or another Release.
	Release() error
	// Tombstone drops the content of the entries with these seqs, and keeps their seqs,
	// their places and a hash of each. It is for what must not stay, such as a secret
	// that got into a tool's output. The record of what it did is Store.Tombstones.
	Tombstone(seqs []uint64, reason string) (TombstoneResult, error)
	// Delete removes the session for good and lets go. It stops being a session the
	// moment its meta goes, so a crash after that leaves only files nothing lists,
	// which a Create of the same ID would take over.
	Delete() error
}

// Watch is a place in a session's files. It locks nothing and writes nothing, so it
// can't get in the way of anyone who wants the session.
type Watch interface {
	// Read returns the entries that have landed since the last Read, oldest first.
	// Like a subscription it delivers nothing a crash could reassign: while a
	// process has the session, an entry waits for the fsync. Once none does, nothing
	// is coming to cover what's left, and it goes out. It returns ErrGap if the log
	// was cut back past what was read.
	Read(ctx context.Context) ([]event.Entry, error)
	// Head is the last seq found in the files, which an fsync may yet have to reach.
	Head() uint64
}

// Writing reports whether the process that meta names as the session's holder is
// still running. It takes no lock, so unlike Holder it is fit for a listing.
func Writing(meta event.SessionMeta) bool {
	return meta.Holder != nil && IsRunning(*meta.Holder)
}

// Lease is the right to write to a session's log. At most one exists per
// session. The kernel holds it, so it ends when its holder exits or is killed,
// and it has no timer that a slow disk or a sleeping laptop could run out. A
// holder that is stuck but alive keeps it, because a live process can't be
// stopped partway through a write by anything short of killing it. So a lease is
// never broken, only ended, and meta.json names the holder so that it can be.
type Lease interface {
	// Epoch is what the holder passes to Append. Each lease gets a higher one
	// than the last, which fences off every earlier holder.
	Epoch() uint64
	// Renew reports whether the lease is still current, with a StaleEpochError
	// if it isn't. It has no expiry to extend. A writer calls it to check it is
	// still the writer before acting outside the log.
	Renew() error
	// Release gives up the lease and retires its epoch, so Append refuses that
	// epoch from then on. A second Release does nothing.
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
