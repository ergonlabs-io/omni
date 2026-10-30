package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const nativeKind event.SessionKind = "native"

var _ sessionlog.Writer = (*writer)(nil)

// errKeyReused is a clientMsgId coming back with different content. It isn't a
// retry, so answering with the first result would lose what was sent.
var errKeyReused = errors.New("clientMsgId already used for something else")

// writer is the single writer of a session this daemon holds. Everything going
// into the log comes through here, one at a time, which is what lets the fold and
// the head be read together, and what makes the first answer to an approval the
// only one.
//
// Deduplication needs no table of its own. A client's item takes its ID from the
// client's key, so the log remembers every key it has seen, across restarts and
// for as long as the log lasts.
type writer struct {
	id    event.SessionID
	log   sessionlog.Log
	lease sessionlog.Lease

	mu   sync.Mutex
	fold *fold
	seen map[event.ItemID]uint64 // first seq of each item ID
}

func newWriter(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) (*writer, error) {
	entries, err := log.Read(ctx, 0, 0)
	if err != nil {
		return nil, err
	}
	w := &writer{id: id, log: log, lease: lease, fold: foldOf(entries), seen: make(map[event.ItemID]uint64, len(entries))}
	for _, e := range entries {
		w.remember(e)
	}
	return w, nil
}

func (w *writer) remember(e event.Entry) {
	if _, ok := w.seen[e.Item.ID]; !ok {
		w.seen[e.Item.ID] = e.Seq
	}
}

// add appends one item. The caller holds mu.
func (w *writer) add(ctx context.Context, item event.Item) (event.Entry, error) {
	e, err := w.log.Append(ctx, w.lease.Epoch(), item)
	if err != nil {
		return event.Entry{}, err
	}
	w.fold.apply(e)
	w.remember(e)
	return e, nil
}

// once adds item unless the log already has its ID, in which case the first
// result stands. check runs only for an item that is new, so a retry of something
// that worked gets the same answer whatever has happened since.
func (w *writer) once(ctx context.Context, item event.Item, check func(*fold) error) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if seq, ok := w.seen[item.ID]; ok {
		return seq, w.sameItem(ctx, seq, item)
	}
	if check != nil {
		if err := check(w.fold); err != nil {
			return 0, err
		}
	}
	e, err := w.add(ctx, item)
	if err != nil {
		return 0, err
	}
	return e.Seq, nil
}

func (w *writer) sameItem(ctx context.Context, seq uint64, item event.Item) error {
	entries, err := w.log.Read(ctx, seq, 1)
	if err != nil {
		return err
	}
	if len(entries) != 1 {
		return fmt.Errorf("api: %s: no entry at seq %d", w.id, seq)
	}
	first, err := json.Marshal(entries[0].Item.Body)
	if err != nil {
		return err
	}
	again, err := json.Marshal(item.Body)
	if err != nil {
		return err
	}
	if !bytes.Equal(first, again) {
		return errKeyReused
	}
	return nil
}

// Submit is how anything else gets an item into the log. An item with no ID takes
// one from clientKey.
func (w *writer) Submit(ctx context.Context, clientKey string, item event.Item) (uint64, error) {
	if item.ID == "" {
		item.ID = itemIDFor(clientKey)
	}
	return w.once(ctx, item, nil)
}

// Subscribe follows the log.
func (w *writer) Subscribe(ctx context.Context, from uint64) (sessionlog.Subscription, error) {
	return w.log.Subscribe(ctx, from)
}

// SetTaint records that the session has taken in untrusted content.
func (w *writer) SetTaint(ctx context.Context, t event.Taint) error {
	id, err := randomItemID()
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = w.add(ctx, event.Item{ID: id, Body: t})
	return err
}

// snapshot takes the fold and starts a subscription in one step, so nothing can
// land between what the snapshot says and where the tail begins. A nil from
// starts just past the head. It returns the seq the subscription starts at.
func (w *writer) snapshot(ctx context.Context, from *uint64) (*fold, sessionlog.Subscription, uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	view := w.fold.view()
	start := view.lastSeq + 1
	if from != nil {
		start = *from
	}
	sub, err := w.log.Subscribe(ctx, start)
	if err != nil {
		return nil, nil, 0, err
	}
	return view, sub, start, nil
}

func (w *writer) has(id event.ItemID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[id]
	return ok
}

func (w *writer) view() *fold {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fold.view()
}

// clientKey joins a client's identity and a clientMsgId. The length keeps it
// unambiguous, so no two pairs can come out the same.
func clientKey(identity, clientMsgID string) string {
	return strconv.Itoa(len(identity)) + ":" + identity + ":" + clientMsgID
}

func itemIDFor(clientKey string) event.ItemID {
	sum := sha256.Sum256([]byte(clientKey))
	return event.ItemID("itm_c_" + hex.EncodeToString(sum[:16]))
}

// sessionIDFor makes a session's ID from the key that created it, so that a retry
// lands on the session the first attempt made.
func sessionIDFor(clientKey string) event.SessionID {
	sum := sha256.Sum256([]byte("session\x00" + clientKey))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding)
	return event.SessionID("ses_" + enc.EncodeToString(sum[:16]))
}

func randomItemID() (event.ItemID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return event.ItemID("itm_" + hex.EncodeToString(b[:])), nil
}

// copied adds an entry of a fork's history. Its item ID is the source's, which
// can repeat in a log, as an update does, so it skips the check once makes.
func (w *writer) copied(ctx context.Context, item event.Item) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.add(ctx, item)
	return err
}
