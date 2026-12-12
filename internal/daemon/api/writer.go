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
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	nativeKind event.SessionKind = "native"
	// catchUpBatch is how many entries a new writer reads at a time.
	catchUpBatch = 1024
)

// NativeKind is the kind of a session the daemon runs itself.
const NativeKind = nativeKind

var _ sessionWriter = (*writer)(nil)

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
	seen map[event.ItemID]uint64 // first seq of each item that can be retried

	// copying is held for the whole of a fork's copy. It is apart from mu so that
	// looking at a session doesn't wait for a long copy to finish.
	copying sync.Mutex

	changed func(event.SessionID) // told after each entry; nil for nobody

	// beforeTaint is told before a taint goes into the log, under mu; nil for nobody.
	beforeTaint func()

	// driven says something here is running the session. A log that stops inside
	// a turn is only running if so: otherwise whatever ran it has died.
	driven atomic.Bool
}

// newWriter starts from what the log added up to as of sum, which has no history
// held in memory for any length of log, and catches up on whatever is past it.
func newWriter(ctx context.Context, id event.SessionID, log sessionlog.Log, lease sessionlog.Lease, sum *summary) (*writer, error) {
	w := &writer{id: id, log: log, lease: lease, fold: sum.fold.view(), seen: maps.Clone(sum.seen)}
	for {
		entries, err := log.Read(ctx, w.fold.lastSeq+1, catchUpBatch)
		if err != nil {
			return nil, err
		}
		if len(entries) == 0 {
			return w, nil
		}
		for _, e := range entries {
			w.fold.apply(e)
			w.remember(e.Item.ID, e.Seq)
		}
	}
}

// remember keeps an item a client could send again. Items with no client behind
// them can't be retried, and leaving them out is what keeps this table small on a
// long session.
func (w *writer) remember(id event.ItemID, seq uint64) {
	if !sessionlog.ClientItem(id) {
		return
	}
	if _, ok := w.seen[id]; !ok {
		w.seen[id] = seq
	}
}

// add appends one item. The caller holds mu.
func (w *writer) add(ctx context.Context, item event.Item) (event.Entry, error) {
	if _, ok := item.Body.(event.Taint); ok && w.beforeTaint != nil {
		w.beforeTaint()
	}
	e, err := w.log.Append(ctx, w.lease.Epoch(), item)
	if err != nil {
		return event.Entry{}, err
	}
	w.fold.apply(e)
	w.remember(e.Item.ID, e.Seq)
	if w.changed != nil {
		w.changed(w.id)
	}
	return e, nil
}

// guard is what must be true of a session for an item to go in. It is checked in
// one step with the append, by whoever writes the log, so it has to be something
// that can be named on a socket and not a function.
type guard string

const (
	guardNone     guard = ""
	guardOpen     guard = "open"     // the session hasn't ended
	guardDecision guard = "decision" // the item answers an approval still waiting
	// guardCleanDecision is that from a client with no approval token, so on a tainted
	// session it can only say no.
	guardCleanDecision guard = "clean-decision"
	guardUpdate        guard = "update" // the item repeats its ID, as a tool call moving along
	// guardCleanGrant is a sandbox grant from a client with no approval token, so on a
	// tainted session it can only take access away.
	guardCleanGrant guard = "clean-grant"
	// guardCleanFolderGrant, with the seq of the last folder grant it was planned
	// against, is a folder grant from a client with no token that takes nothing new.
	// On a tainted session it goes in only if no folder grant has come since, as one
	// that narrowed could make it give something after all.
	guardCleanFolderGrant guard = "clean-folder-grant:"
	// guardDecisionOf and guardCleanDecisionOf, with a request's digest, are
	// guardDecision and guardCleanDecision for that exact request: a request that has
	// since taken the same approval ID, with anything else in it, is refused.
	guardDecisionOf      guard = "decision-of:"
	guardCleanDecisionOf guard = "clean-decision-of:"
	// guardSwitchFrom, with the model a person last chose as the caller read it (""
	// for none), is a model switch: it goes in only on a session that hasn't ended and
	// whose model no other switch has changed since, so its From is the model it
	// replaces.
	guardSwitchFrom guard = "switch-from:"
)

func switchGuard(switched string) guard { return guardSwitchFrom + guard(switched) }

func folderGrantGuard(after uint64) guard {
	return guardCleanFolderGrant + guard(strconv.FormatUint(after, 10))
}

// decisionGuard is the guard a decision goes in with: whether its client showed it
// holds a person's word, and the digest of the request it answers, if it named one.
func decisionGuard(person bool, digest string) guard {
	switch {
	case digest == "" && person:
		return guardDecision
	case digest == "":
		return guardCleanDecision
	case person:
		return guardDecisionOf + guard(digest)
	}
	return guardCleanDecisionOf + guard(digest)
}

// answers reports a guard a decision goes in with.
func (g guard) answers() bool {
	return g == guardDecision || g == guardCleanDecision ||
		strings.HasPrefix(string(g), string(guardDecisionOf)) || strings.HasPrefix(string(g), string(guardCleanDecisionOf))
}

func (g guard) check(f *fold, item event.Item) error {
	if digest, ok := strings.CutPrefix(string(g), string(guardCleanDecisionOf)); ok {
		return checkDecision(f, item, true, digest)
	}
	if digest, ok := strings.CutPrefix(string(g), string(guardDecisionOf)); ok {
		return checkDecision(f, item, false, digest)
	}
	if was, ok := strings.CutPrefix(string(g), string(guardSwitchFrom)); ok {
		if f.ended {
			return fail(rpcServerError, CodeSessionBusy, "the session has ended; session.resume reopens it")
		}
		if f.switched != was {
			return fail(rpcServerError, CodeSessionBusy, "the session's model changed while this switch was asked: look again and choose")
		}
		return nil
	}
	if after, ok := strings.CutPrefix(string(g), string(guardCleanFolderGrant)); ok {
		seq, err := strconv.ParseUint(after, 10, 64)
		if err != nil {
			return invalidParams("unknown guard %q", string(g))
		}
		if f.tainted && lastFolderGrant(f) != seq {
			return fail(rpcServerError, CodeNotPermitted, "%s", grantRefusedReason)
		}
		return nil
	}
	switch g {
	case guardNone, guardUpdate:
		return nil
	case guardOpen:
		if f.ended {
			return fail(rpcServerError, CodeSessionBusy, "the session has ended; session.resume reopens it")
		}
		return nil
	case guardDecision, guardCleanDecision:
		return checkDecision(f, item, g == guardCleanDecision, "")
	case guardCleanGrant:
		if f.tainted && opensAccess(item.Body) {
			return fail(rpcServerError, CodeNotPermitted, "%s", grantRefusedReason)
		}
		return nil
	}
	// A daemon newer than this writer. Letting it through would drop the check.
	return invalidParams("unknown guard %q", string(g))
}

// checkDecision is the check for an item that answers an approval. clean is a client
// that showed no person's word; digest, if not "", is the request it was shown.
func checkDecision(f *fold, item event.Item, clean bool, digest string) error {
	d, ok := item.Body.(event.ApprovalDecision)
	if !ok {
		return invalidParams("only a decision can answer an approval")
	}
	if winner, done := f.decided[d.ApprovalID]; done {
		err := fail(rpcServerError, CodeAlreadyDecided, "already answered: %s by %s", winner.Decision, winner.By)
		if winner.IsAutomatic && winner.ReasonCode == event.ReasonPlanExpired {
			// A late yes: the step it would allow can't be taken now, whatever is said.
			err = fail(rpcServerError, CodeAlreadyDecided, "this question expired before it was answered, as a browser step's approval lasts no longer than its plan, so nothing was done; the agent was told to try the step again, which asks again")
		}
		err.Data.Decision = &winner
		return err
	}
	i := slices.IndexFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == d.ApprovalID })
	if i < 0 {
		return fail(rpcServerError, CodeNotFound, "no approval %q", d.ApprovalID)
	}
	if digest != "" && requestDigest(f.pending[i]) != digest {
		return fail(rpcServerError, CodeNotPermitted, "this approval's request changed after it was shown: look at it again")
	}
	if !slices.Contains(f.pending[i].Options, d.Decision) {
		return invalidParams("%q is not one of this request's options", d.Decision)
	}
	if len(d.Response) > 0 && f.pending[i].Subject.Type != "ask" {
		return invalidParams("only a question takes a response")
	}
	if clean && f.tainted && !plainNo(d) {
		return fail(rpcServerError, CodeNotPermitted, "%s", approvalRefusedReason)
	}
	// A person-only question is the same in a clean session: a rule chose it for
	// what it would do, so nothing a session could run may say yes to it.
	if clean && f.pending[i].ReasonCode == event.ReasonPersonOnly && !plainNo(d) {
		return fail(rpcServerError, CodeNotPermitted, "%s", personOnlyReason)
	}
	return nil
}

// lastFolderGrant is the seq of a session's last folder grant, 0 for none.
func lastFolderGrant(f *fold) uint64 {
	if len(f.grants) == 0 {
		return 0
	}
	return f.grants[len(f.grants)-1].Seq
}

// opensAccess reports a grant that gives a session more than it had. Taking access
// away needs no token, for the reason plainNo gives.
func opensAccess(b event.Body) bool {
	switch g := b.(type) {
	case event.NetworkGrant:
		return g.Allow
	case event.GitWriteGrant:
		return g.Allow
	}
	return true
}

// plainNo reports a decision that needs no token. The token stops a session saying yes
// to itself, and a no gives it nothing: what was asked for doesn't happen, nothing
// remembers the answer, and anything that could send one can already stop the run. A
// response speaks for a person and reject_always outlasts the moment, so those don't
// count. Fold.approvalRefused has to say the same.
func plainNo(d event.ApprovalDecision) bool {
	return d.Decision == event.RejectOnce && len(d.Response) == 0
}

// once adds item unless the log already has its ID, in which case the first
// result stands. The guard runs only for an item that is new, so a retry of
// something that worked gets the same answer whatever has happened since.
func (w *writer) once(ctx context.Context, item event.Item, g guard) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if g == guardUpdate {
		e, err := w.add(ctx, item)
		return e.Seq, err
	}
	if seq, ok := w.seen[item.ID]; ok {
		return seq, w.sameItem(ctx, seq, item)
	}
	// A decision has to hear what a client would: a request whose run has died can't
	// be answered, even if nothing has written that down yet.
	f := w.fold
	if g.answers() {
		f = w.viewLocked()
	}
	if err := g.check(f, item); err != nil {
		return 0, err
	}
	e, err := w.add(ctx, item)
	if err != nil {
		return 0, err
	}
	// Whatever came in here can come in again, for as long as this writer lasts.
	if _, ok := w.seen[item.ID]; !ok {
		w.seen[item.ID] = e.Seq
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
	return w.once(ctx, item, guardNone)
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
	view := w.viewLocked()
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

func (w *writer) epoch() uint64 { return w.lease.Epoch() }

// close gives up the session. A failure here costs nothing durable: everything
// acknowledged was fsynced, and the next holder repairs the rest.
func (w *writer) close() {
	_ = w.log.Close()
	_ = w.lease.Release()
}

// ping returns once the writer can take an item, which a stuck disk stops it doing.
func (w *writer) ping() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fold.lastSeq
}

func (w *writer) has(id event.ItemID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[id]
	return ok
}

// seqOf is where a client's item landed on the log, if it did.
func (w *writer) seqOf(id event.ItemID) (uint64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	seq, ok := w.seen[id]
	return seq, ok
}

func (w *writer) look(fn func(f *fold)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	fn(w.fold)
}

// wouldTurn is loop.WouldTurn of the log as it stands.
func (w *writer) wouldTurn() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fold.work.WouldTurn()
}

func (w *writer) view() *fold {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.viewLocked()
}

// takeOver is a run starting. Whatever the last run asked has nothing left to act on
// an answer, and that has to be so before the session reads as driven: nothing
// says otherwise until the new run writes it down, and a client could answer then.
func (w *writer) takeOver() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.fold.endTurn(event.ReasonSessionStopped)
	w.driven.Store(true)
}

func (w *writer) viewLocked() *fold {
	v := w.fold.view()
	if !w.driven.Load() {
		v.abandon()
	}
	return v
}

// Append is how the session's own loop writes, which can repeat an ID: that is
// how a tool call moves along. The epoch is the lease's, as it is for add. The
// loop ends requests of its own, and a client may have got there first: the first
// decision stands, so a later one writes nothing.
func (w *writer) Append(ctx context.Context, _ uint64, item event.Item) (event.Entry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d, ok := item.Body.(event.ApprovalDecision); ok {
		if _, done := w.fold.decided[d.ApprovalID]; done {
			return event.Entry{}, nil
		}
	}
	return w.add(ctx, item)
}

// Read reads the log.
func (w *writer) Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error) {
	return w.log.Read(ctx, from, limit)
}

type runChecks struct {
	hasWork, compact, recovery bool
}

func (w *writer) runChecks(ctx context.Context) (runChecks, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return runChecks{}, err
	}
	return runChecks{w.fold.work.HasWork(), w.fold.work.CompactionWanted(), w.fold.work.Needed()}, nil
}

func (w *writer) compactionWanted() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fold.work.CompactionWanted()
}

// clientKey joins two strings, which are a client's name and ID to make its
// identity, or that identity and a clientMsgId to make a key. The length keeps it
// unambiguous, so no two pairs can come out the same.
func clientKey(identity, clientMsgID string) string {
	return strconv.Itoa(len(identity)) + ":" + identity + ":" + clientMsgID
}

// methodKey is the key one client's clientMsgId makes on one method. A method's name
// has no colon in it, so this stays unambiguous too.
func methodKey(identity, method, clientMsgID string) string {
	return clientKey(identity, method+":"+clientMsgID)
}

func itemIDFor(clientKey string) event.ItemID {
	sum := sha256.Sum256([]byte(clientKey))
	return event.ItemID(sessionlog.ClientItemPrefix + hex.EncodeToString(sum[:16]))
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

// copyIn writes a fork's history, and then done, the notice that says it is all
// there. A retry carries on from wherever the log got to, and one overlapping
// the first attempt waits for it, since both would otherwise copy the same entries.
func (w *writer) copyIn(ctx context.Context, entries []event.Entry, then []event.Item, done event.Item) error {
	return w.copyFrom(ctx, uint64(len(entries)), func(from uint64, fn func(event.Entry) error) error {
		for _, e := range entries[from-1:] {
			if err := fn(e); err != nil {
				return err
			}
		}
		return nil
	}, then, done)
}

// errCopied stops reading a history that goes on past what is being copied.
var errCopied = errors.New("api: copied")

// copyFrom is copyIn for a history too long to hold: it is the first through entries
// of a log, and read calls fn on them from seq from, oldest first.
func (w *writer) copyFrom(ctx context.Context, through uint64, read func(from uint64, fn func(event.Entry) error) error, then []event.Item, done event.Item) error {
	w.copying.Lock()
	defer w.copying.Unlock()
	if w.has(done.ID) {
		return nil
	}
	// A retry can have read the source before the attempt it follows did.
	if have := min(w.view().lastSeq, through); have < through {
		err := read(have+1, func(e event.Entry) error {
			if e.Seq > through {
				return errCopied
			}
			return w.copied(ctx, e)
		})
		if err != nil && !errors.Is(err, errCopied) {
			return err
		}
		if got := w.view().lastSeq; got < through {
			return fmt.Errorf("api: %s: the history to copy ended at seq %d, short of %d", w.id, got, through)
		}
	}
	for _, item := range then {
		if _, err := w.once(ctx, item, guardNone); err != nil {
			return err
		}
	}
	_, err := w.once(ctx, done, guardNone)
	return err
}

// copied adds an entry of a fork's history. Its item ID is the source's, which
// can repeat in a log, as an update does, so it skips the check once makes. Its seq
// has to come out the same, because everything in the history that names a seq means
// that one.
func (w *writer) copied(ctx context.Context, e event.Entry) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e.Seq != w.fold.lastSeq+1 {
		return fmt.Errorf("api: %s: copying seq %d onto a log at seq %d", w.id, e.Seq, w.fold.lastSeq)
	}
	item := e.Item
	item.TurnID = e.TurnID
	_, err := w.add(ctx, item)
	return err
}
