package daemon

import (
	"cmp"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/projectlink"
)

// The peer inbox is where messages from paired devices are kept once they have been
// opened and checked, and before anything reads them. It is in the identity
// directory, which sandboxes deny, so no session can read what a peer sent, or plant
// a message that looks like one.
//
// Each message is a file of its own, named by its sender's identity key and message
// id, so storing one twice is storing it once. A message is first staged, before the
// replay state records it, then committed after; see peerproto.Receiver.OpenKeep.
// Nothing is staged for one the replay state already has, so a staged file left after
// the record is always one that was never committed, and the next time its envelope
// comes it is. Only committed messages are read. A message that has been read and
// removed leaves a tombstone while its envelope could still come again. Each device
// keeps only its newest maxPeerGone of them: without one, a replay is still refused
// by the replay state, and stages nothing. A tombstone is never dropped while a
// staged twin of its message is there.
//
// Only what something here takes out again is stored (storedTypes), each paired
// device has a quota of its own, and what is never delivered expires, so one device
// can't fill the inbox against another. An index in memory holds what each message
// file is, so nothing reads them all to find what is due.
const (
	inboxDirName = "inbox"
	stagedPrefix = "s-"
	keptPrefix   = "m-"
	gonePrefix   = "t-"
	heldPrefix   = "h-" // an envelope, as it came, waiting to be opened again

	// stagedFor is how long a staged message that was never committed is kept: while
	// its envelope could still come again and commit it.
	stagedFor = identity.Retention + 2*identity.ClockSkew

	// mailExpiry is how long a message waits to be delivered before it is dropped.
	// Project link statements don't expire: one of them may be a revoke. Its age is by
	// this device's clock, so setting that far ahead expires what is waiting.
	mailExpiry = identity.Retention
)

// storedTypes are the message types the inbox keeps: the ones delivery takes out
// again (see peermail.go). A test adds its own.
var storedTypes = map[string]bool{inbox.RemoteType: true, projectlink.MessageType: true}

// What one paired device may have waiting here, by its identity key. The count is
// over what it may have delivered at once (peerRecvBurst). A test lowers them.
var (
	maxPeerMessages  = 256
	maxPeerBytes     = 32 << 20
	maxPeerHeld      = 128
	maxPeerHeldBytes = 32 << 20
	// peerLinkReserve and peerLinkReserveBytes are room over the quota for project
	// link statements alone, so a device's revoke, which it sends once, still gets
	// in when its messages have filled its quota.
	peerLinkReserve      = 16
	peerLinkReserveBytes = 1 << 20
	// maxPeerGone is how many tombstones are kept for one device.
	maxPeerGone = 1024
)

var errPeerQuota = errors.New("the sending device has too much waiting here")

// maxInboxFile bounds one message on disk: the largest body, base64, and room.
var maxInboxFile = 2*peerproto.MaxEnvelope + 4096

var errInboxFull = errors.New("the peer inbox is full")

// maxInboxMessages bounds what the inbox holds from all devices together. Past it, envelopes are left at the
// relay, unacknowledged, until something has read and removed some. A test lowers it.
var maxInboxMessages = 4096

// maxHeldEnvelopes bounds the envelopes kept to open later. Each is from a paired
// device and signed by it. Past it, they wait at the relay. A test lowers it.
var maxHeldEnvelopes = 512

var errHoldFull = errors.New("too many envelopes are waiting to be opened again")

// PeerMessage is a message a paired device sent, as the inbox keeps it.
type PeerMessage struct {
	// FromDevice is what the sender calls itself: for display only. Policy goes by
	// the local name and key from PeerLink.PolicyPeer, which the sender doesn't choose.
	FromDevice   identity.DeviceID `json:"from_device"`
	FromIdentity []byte            `json:"from_identity"`
	MsgID        string            `json:"msg_id"`
	Channel      string            `json:"channel,omitempty"` // hex, for a channel stream
	Seq          uint64            `json:"seq"`
	SentAt       time.Time         `json:"sent_at"`
	ReceivedAt   time.Time         `json:"received_at"`
	Type         string            `json:"type"`
	Body         []byte            `json:"body"`
	RelayID      string            `json:"relay_id"`
}

// Key names the message in the inbox.
func (m PeerMessage) Key() string { return inboxKey(m.FromIdentity, m.MsgID) }

func inboxKey(from ed25519.PublicKey, msgID string) string {
	fp := identity.IdentityHash(from)
	return hex.EncodeToString(fp[:16]) + "-" + msgID
}

// PeerInbox is the inbox's files.
type PeerInbox struct {
	mu  sync.Mutex
	dir identity.PrivateDir
	now func() time.Time
	// room is closed, and replaced, each time a message is removed.
	room chan struct{}
	// index is every staged or committed message, by key.
	index map[string]*mailEntry
	// gone is each sender's tombstoned keys, oldest first.
	gone map[string][]string
	// recovered is what opening cleared away.
	recovered inboxRecovery
	// reads counts the message files read, for tests.
	reads atomic.Int64
}

// mailEntry is what the index knows of one message's files.
type mailEntry struct {
	typ      string // "" for a file that couldn't be read
	received time.Time
	size     int
	kept     bool // committed
}

// peerOf is the sender's part of a message's key.
func peerOf(key string) string {
	p, _, _ := strings.Cut(key, "-")
	return p
}

// inboxRecovery counts the messages that opening the inbox removed: ones an older
// build stored that nothing would ever take out.
type inboxRecovery struct{ unusable, expired, overQuota int }

func openPeerInbox(home string, now func() time.Time) (*PeerInbox, error) {
	d, err := identity.OpenPrivateDir(home, inboxDirName)
	if err != nil {
		return nil, fmt.Errorf("open the peer inbox: %w", err)
	}
	in := &PeerInbox{dir: d, now: now, room: make(chan struct{}), index: map[string]*mailEntry{}, gone: map[string][]string{}}
	if err := in.load(); err != nil {
		return nil, fmt.Errorf("open the peer inbox: %w", err)
	}
	return in, nil
}

// load builds the index from the files, and removes what can never be delivered:
// types nothing takes out, files that aren't messages, what has expired and what is
// over its sender's quota. It reads only the start of each file. Removals here aren't
// synced and leave no tombstone: after a crash it does them again, and the replay
// state refuses a second copy of anything it removed.
func (in *PeerInbox) load() error {
	names, err := in.dir.List()
	if err != nil {
		return err
	}
	drop := func(name string) error {
		if err := os.Remove(filepath.Join(in.dir.Path(), name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	var tombs []tombstone
	for _, name := range names {
		if key, ok := strings.CutPrefix(name, gonePrefix); ok {
			if info, err := os.Lstat(filepath.Join(in.dir.Path(), name)); err == nil {
				tombs = append(tombs, tombstone{key, info.ModTime()})
			}
			continue
		}
		key, kept := strings.CutPrefix(name, keptPrefix)
		if !kept {
			var staged bool
			if key, staged = strings.CutPrefix(name, stagedPrefix); !staged {
				continue
			}
		}
		info, err := os.Lstat(filepath.Join(in.dir.Path(), name))
		if err != nil {
			continue
		}
		if in.exists(gonePrefix + key) {
			// Removed already, and a crash left the file.
			if err := drop(name); err != nil {
				return err
			}
			continue
		}
		e := &mailEntry{received: info.ModTime(), size: int(info.Size()), kept: kept}
		typ, received, err := in.header(name)
		var bad *notAMessage
		switch {
		case errors.As(err, &bad) || err == nil && (!storedTypes[typ] || e.size > maxInboxFile):
			in.recovered.unusable++
			if err := drop(name); err != nil {
				return err
			}
			continue
		case err == nil:
			e.typ, e.received = typ, received
		}
		if have := in.index[key]; have == nil || kept {
			in.index[key] = e
		}
	}
	for key, e := range in.index {
		if e.kept && in.expired(e, in.now()) {
			in.recovered.expired++
			if err := errors.Join(drop(stagedPrefix+key), drop(keptPrefix+key)); err != nil {
				return err
			}
			delete(in.index, key)
		}
	}
	// After the files above, which a tombstone removes, have gone.
	in.setGone(tombs)
	// Each sender keeps its link statements and then its oldest, up to its quota.
	keys := slices.Collect(maps.Keys(in.index))
	slices.SortFunc(keys, func(a, b string) int {
		x, y := in.index[a], in.index[b]
		if xl, yl := x.typ == projectlink.MessageType, y.typ == projectlink.MessageType; xl != yl {
			if xl {
				return -1
			}
			return 1
		}
		return cmp.Or(x.received.Compare(y.received), strings.Compare(a, b))
	})
	count, size := map[string]int{}, map[string]int{}
	messages, messageBytes := map[string]int{}, map[string]int{} // without link statements
	for _, key := range keys {
		peer, n := peerOf(key), in.index[key].size
		link := in.index[key].typ == projectlink.MessageType
		if count[peer] >= maxPeerMessages+peerLinkReserve || size[peer]+n > maxPeerBytes+peerLinkReserveBytes ||
			!link && (messages[peer] >= maxPeerMessages || messageBytes[peer]+n > maxPeerBytes) {
			in.recovered.overQuota++
			if err := errors.Join(drop(stagedPrefix+key), drop(keptPrefix+key)); err != nil {
				return err
			}
			delete(in.index, key)
			continue
		}
		count[peer]++
		size[peer] += n
		if !link {
			messages[peer]++
			messageBytes[peer] += n
		}
	}
	return nil
}

type tombstone struct {
	key string
	at  time.Time
}

// setGone takes all as the tombstones there are, and drops each sender's oldest
// past maxPeerGone. mu is held, or nothing else has the inbox yet.
func (in *PeerInbox) setGone(all []tombstone) {
	slices.SortFunc(all, func(a, b tombstone) int {
		return cmp.Or(a.at.Compare(b.at), strings.Compare(a.key, b.key))
	})
	clear(in.gone)
	for _, t := range all {
		in.gone[peerOf(t.key)] = append(in.gone[peerOf(t.key)], t.key)
	}
	for peer := range in.gone {
		in.trimGone(peer)
	}
}

// trimGone drops peer's oldest tombstones past maxPeerGone, and first any message
// file a tombstone still has: without it, that would be read. One that can't be
// removed is found again by the next sweep. mu is held.
func (in *PeerInbox) trimGone(peer string) {
	keys := in.gone[peer]
	for len(keys) > maxPeerGone {
		var err error
		for _, prefix := range []string{stagedPrefix, keptPrefix, gonePrefix} {
			if err = os.Remove(filepath.Join(in.dir.Path(), prefix+keys[0])); errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
			if err != nil {
				break // the tombstone stays
			}
		}
		keys = keys[1:]
	}
	in.gone[peer] = keys
}

// notAMessage is a file whose contents aren't a message's.
type notAMessage struct{ err error }

func (e *notAMessage) Error() string { return "not a peer message: " + e.err.Error() }

// header reads a message file as far as its type and when it came, which are before
// its body.
func (in *PeerInbox) header(name string) (typ string, received time.Time, err error) {
	f, err := in.dir.Open(name)
	if err != nil {
		return "", time.Time{}, err
	}
	defer f.Close()
	in.reads.Add(1)
	r := &failingReader{r: io.LimitReader(f, int64(maxInboxFile))}
	dec := json.NewDecoder(r)
	fail := func(err error) (string, time.Time, error) {
		if r.err != nil {
			return "", time.Time{}, r.err // the disk, not the file's contents
		}
		return "", time.Time{}, &notAMessage{err}
	}
	if _, err := dec.Token(); err != nil {
		return fail(err)
	}
	for dec.More() {
		field, err := dec.Token()
		if err != nil {
			return fail(err)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return fail(err)
		}
		switch field {
		case "received_at":
			if err := json.Unmarshal(v, &received); err != nil {
				return fail(err)
			}
		case "type":
			if err := json.Unmarshal(v, &typ); err != nil {
				return fail(err)
			}
			return typ, received, nil
		}
	}
	return fail(errors.New("it has no type"))
}

// failingReader keeps the error its reader failed with.
type failingReader struct {
	r   io.Reader
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		f.err = err
	}
	return n, err
}

// stageResult is what stage found.
type stageResult struct {
	key       string
	created   bool // stage wrote it
	staged    bool // it was staged already, by an attempt that never committed
	committed bool // it was committed already, or committed and removed since
}

// stage keeps d staged, unless it is there already.
func (in *PeerInbox) stage(d *peerproto.Delivered) (stageResult, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	m := PeerMessage{
		FromDevice: d.FromDevice, FromIdentity: d.FromIdentity, MsgID: hex.EncodeToString(d.MsgID[:]),
		Seq: d.Seq, SentAt: d.SentAt, ReceivedAt: in.now().UTC(), Type: d.Type, Body: d.Body, RelayID: d.RelayID.String(),
	}
	if d.Stream.Channel != nil {
		m.Channel = hex.EncodeToString(d.Stream.Channel[:])
	}
	r := stageResult{key: m.Key()}
	if in.exists(keptPrefix+r.key) || in.exists(gonePrefix+r.key) {
		r.committed = true
		return r, nil
	}
	if in.exists(stagedPrefix + r.key) {
		r.staged = true
		return r, nil
	}
	if d.Refused {
		// Staging it would leave, after a crash, what looks like a message recorded
		// and never committed, and the next replay would commit it.
		return r, nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return r, err
	}
	// The sender's quota comes first, so one over it is told apart from a full inbox.
	peer, count, size := peerOf(r.key), 0, 0
	for key, e := range in.index {
		if peerOf(key) == peer {
			count++
			size += e.size
		}
	}
	// The reserve goes by the type the sender gave, which nothing has checked yet. A
	// device can fill it with anything it calls a statement, and gets no more than it.
	limit, limitBytes := maxPeerMessages, maxPeerBytes
	if m.Type == projectlink.MessageType {
		limit, limitBytes = limit+peerLinkReserve, limitBytes+peerLinkReserveBytes
	}
	if count >= limit || size+len(data) > limitBytes {
		return r, errPeerQuota
	}
	if len(in.index) >= maxInboxMessages {
		return r, errInboxFull
	}
	if err := in.dir.CreateFile(stagedPrefix+r.key, data); err != nil {
		return r, err
	}
	in.index[r.key] = &mailEntry{typ: m.Type, received: m.ReceivedAt, size: len(data)}
	r.created = true
	return r, nil
}

func (in *PeerInbox) exists(name string) bool {
	_, err := os.Lstat(filepath.Join(in.dir.Path(), name))
	return err == nil
}

// commit makes a staged message one that is read. Of the two files, a crash between
// the writes leaves both, and the committed one wins.
func (in *PeerInbox) commit(key string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.exists(gonePrefix + key) {
		// Read and removed already: what is staged is a twin, never to be read.
		if err := in.dir.Remove(stagedPrefix + key); err != nil {
			return err
		}
		delete(in.index, key)
		return nil
	}
	data, err := in.dir.ReadFile(stagedPrefix+key, maxInboxFile)
	if errors.Is(err, fs.ErrNotExist) && in.exists(keptPrefix+key) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := in.dir.WriteFile(keptPrefix+key, data); err != nil {
		return err
	}
	if e := in.index[key]; e != nil {
		e.kept = true
	}
	return in.dir.Remove(stagedPrefix + key)
}

// unstage drops a staged message the replay state refused.
func (in *PeerInbox) unstage(key string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if err := in.dir.Remove(stagedPrefix + key); err != nil {
		return err
	}
	if e := in.index[key]; e != nil && !e.kept {
		delete(in.index, key)
	}
	return nil
}

// Messages are the committed messages, oldest received first.
func (in *PeerInbox) Messages() ([]PeerMessage, error) {
	var out []PeerMessage
	for _, w := range in.due() {
		m, err := in.read(w.key)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// waitingMail is a committed message as the index has it.
type waitingMail struct {
	key, typ string
	received time.Time
}

// due is the committed messages, oldest received first, without reading any.
func (in *PeerInbox) due() []waitingMail {
	in.mu.Lock()
	defer in.mu.Unlock()
	var out []waitingMail
	for key, e := range in.index {
		if e.kept {
			out = append(out, waitingMail{key, e.typ, e.received})
		}
	}
	slices.SortFunc(out, func(a, b waitingMail) int {
		return cmp.Or(a.received.Compare(b.received), strings.Compare(a.key, b.key))
	})
	return out
}

// read reads one committed message. One whose file is gone leaves the index.
func (in *PeerInbox) read(key string) (PeerMessage, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	var m PeerMessage
	in.reads.Add(1)
	data, err := in.dir.ReadFile(keptPrefix+key, maxInboxFile)
	if errors.Is(err, fs.ErrNotExist) {
		delete(in.index, key)
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, fmt.Errorf("peer inbox %s: %w", keptPrefix+key, &notAMessage{err})
	}
	return m, nil
}

func (in *PeerInbox) expired(e *mailEntry, now time.Time) bool {
	return e.typ != projectlink.MessageType && now.Sub(e.received) > mailExpiry
}

// expire removes the committed messages that waited too long to be delivered, and
// says how many.
func (in *PeerInbox) expire(now time.Time) (int, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	n := 0
	var errs []error
	for key, e := range in.index {
		if !e.kept || !in.expired(e, now) {
			continue
		}
		if err := in.remove(key); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// Remove drops a message once it has been read, and leaves its tombstone. The
// tombstone goes first, so a crash between the two leaves the message removed or
// still there, never storable again.
func (in *PeerInbox) Remove(key string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.remove(key)
}

// remove is Remove with mu held.
func (in *PeerInbox) remove(key string) error {
	had := in.exists(gonePrefix + key)
	if err := in.dir.WriteFile(gonePrefix+key, []byte(in.now().UTC().Format(time.RFC3339)+"\n")); err != nil {
		return err
	}
	if err := in.dir.Remove(stagedPrefix + key); err != nil {
		return err
	}
	if err := in.dir.Remove(keptPrefix + key); err != nil {
		return err
	}
	delete(in.index, key)
	if peer := peerOf(key); !had {
		in.gone[peer] = append(in.gone[peer], key)
		in.trimGone(peer)
	}
	in.freed()
	return nil
}

// freed tells what waits for room that there may be some. mu is held.
func (in *PeerInbox) freed() {
	close(in.room)
	in.room = make(chan struct{})
}

// Freed is closed the next time a message is removed.
func (in *PeerInbox) Freed() <-chan struct{} {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.room
}

// hold keeps an envelope as it came, to open again later. Keeping one twice is
// keeping it once. from is its sender's identity hash, or nil where that isn't known.
func (in *PeerInbox) hold(relayID string, from []byte, env []byte) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	name, mine := heldPrefix+relayID, ""
	if from != nil {
		mine = heldPrefix + hex.EncodeToString(from[:16]) + "-"
		name = mine + relayID
	}
	if in.exists(name) || in.exists(heldPrefix+relayID) {
		return nil
	}
	names, err := in.dir.List()
	if err != nil {
		return err
	}
	all, count, size := 0, 0, 0
	for _, n := range names {
		if !strings.HasPrefix(n, heldPrefix) {
			continue
		}
		all++
		if mine != "" && strings.HasPrefix(n, mine) {
			count++
			if info, err := in.dir.Stat(n); err == nil {
				size += int(info.Size())
			}
		}
	}
	if mine != "" && (count >= maxPeerHeld || size+len(env) > maxPeerHeldBytes) {
		return errPeerQuota
	}
	if all >= maxHeldEnvelopes {
		return errHoldFull
	}
	return in.dir.CreateFile(name, env)
}

// heldNames are the files of what hold kept.
func (in *PeerInbox) heldNames() ([]string, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	all, err := in.dir.List()
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(n string) bool { return !strings.HasPrefix(n, heldPrefix) }), nil
}

// readHeld is one envelope hold kept.
func (in *PeerInbox) readHeld(name string) ([]byte, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.dir.ReadFile(name, peerproto.MaxEnvelope)
}

func (in *PeerInbox) unhold(name string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.dir.Remove(name)
}

// heldCount is how many envelopes wait to be opened again.
func (in *PeerInbox) heldCount() int {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.countPrefix(heldPrefix)
}

func (in *PeerInbox) countPrefix(prefix string) int {
	names, err := in.dir.List()
	if err != nil {
		return 0
	}
	n := 0
	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			n++
		}
	}
	return n
}

// sweep drops staged messages and tombstones too old for their envelope to come
// again, and a committed or removed message's leftover staged twin. It forgets
// index entries whose files something else removed.
func (in *PeerInbox) sweep(now time.Time) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	names, err := in.dir.List()
	if err != nil {
		return err
	}
	var errs []error
	var tombs []tombstone
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(in.dir.Path(), name))
		if err != nil {
			continue
		}
		old := now.Sub(info.ModTime()) > stagedFor
		if key, ok := strings.CutPrefix(name, stagedPrefix); ok {
			if old || in.exists(keptPrefix+key) || in.exists(gonePrefix+key) {
				errs = append(errs, in.dir.Remove(name))
			}
		} else if (strings.HasPrefix(name, gonePrefix) || strings.HasPrefix(name, heldPrefix)) && old {
			errs = append(errs, in.dir.Remove(name))
		} else if key, ok := strings.CutPrefix(name, gonePrefix); ok {
			tombs = append(tombs, tombstone{key, info.ModTime()})
		}
	}
	in.setGone(tombs)
	for key := range in.index {
		if !in.exists(stagedPrefix+key) && !in.exists(keptPrefix+key) {
			delete(in.index, key)
			in.freed()
		}
	}
	return errors.Join(errs...)
}
