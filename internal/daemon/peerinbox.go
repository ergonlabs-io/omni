package daemon

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// The peer inbox is where messages from paired devices are kept once they have been
// opened and checked, and before anything reads them. It is in the identity
// directory, which sandboxes deny, so no session can read what a peer sent, or plant
// a message that looks like one.
//
// Each message is a file of its own, named by its sender's identity key and message
// id, so storing one twice is storing it once. A message is first staged, before the
// replay state records it, then committed after; see peerproto.Receiver.OpenKeep.
// Only committed messages are read. A message that has been read and removed leaves
// a tombstone while its envelope could still come again, so a replay of it, or a
// staged twin a crash left, is never stored a second time.
const (
	inboxDirName = "inbox"
	stagedPrefix = "s-"
	keptPrefix   = "m-"
	gonePrefix   = "t-"
	heldPrefix   = "h-" // an envelope, as it came, waiting to be opened again

	// stagedFor is how long a staged message that was never committed is kept: while
	// its envelope could still come again and commit it.
	stagedFor = identity.Retention + 2*identity.ClockSkew
)

// maxInboxFile bounds one message on disk: the largest body, base64, and room.
var maxInboxFile = 2*peerproto.MaxEnvelope + 4096

var errInboxFull = errors.New("the peer inbox is full")

// maxInboxMessages bounds what the inbox holds. Past it, envelopes are left at the
// relay, unacknowledged, until something has read and removed some. A test lowers it.
var maxInboxMessages = 4096

// maxHeldEnvelopes bounds the envelopes kept to open later. Each is from a paired
// device and signed by it. Past it, they wait at the relay. A test lowers it.
var maxHeldEnvelopes = 2 * relayWindow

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
	// room is closed, and replaced, each time Remove makes room.
	room chan struct{}
}

func openPeerInbox(home string, now func() time.Time) (*PeerInbox, error) {
	d, err := identity.OpenPrivateDir(home, inboxDirName)
	if err != nil {
		return nil, fmt.Errorf("open the peer inbox: %w", err)
	}
	return &PeerInbox{dir: d, now: now, room: make(chan struct{})}, nil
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
	names, err := in.dir.List()
	if err != nil {
		return r, err
	}
	held := 0
	for _, n := range names {
		if strings.HasPrefix(n, stagedPrefix) || strings.HasPrefix(n, keptPrefix) {
			held++
		}
	}
	if held >= maxInboxMessages {
		return r, errInboxFull
	}
	data, err := json.Marshal(m)
	if err != nil {
		return r, err
	}
	if err := in.dir.CreateFile(stagedPrefix+r.key, data); err != nil {
		return r, err
	}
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
		return in.dir.Remove(stagedPrefix + key)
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
	return in.dir.Remove(stagedPrefix + key)
}

// unstage drops a staged message the replay state refused.
func (in *PeerInbox) unstage(key string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.dir.Remove(stagedPrefix + key)
}

// Messages are the committed messages, oldest received first.
func (in *PeerInbox) Messages() ([]PeerMessage, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	names, err := in.dir.List()
	if err != nil {
		return nil, err
	}
	var out []PeerMessage
	for _, name := range names {
		if !strings.HasPrefix(name, keptPrefix) {
			continue
		}
		data, err := in.dir.ReadFile(name, maxInboxFile)
		if err != nil {
			return nil, err
		}
		var m PeerMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("peer inbox %s: %w", name, err)
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b PeerMessage) int {
		if c := a.ReceivedAt.Compare(b.ReceivedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Key(), b.Key())
	})
	return out, nil
}

// Remove drops a message once it has been read, and leaves its tombstone. The
// tombstone goes first, so a crash between the two leaves the message removed or
// still there, never storable again.
func (in *PeerInbox) Remove(key string) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if err := in.dir.WriteFile(gonePrefix+key, []byte(in.now().UTC().Format(time.RFC3339)+"\n")); err != nil {
		return err
	}
	if err := in.dir.Remove(stagedPrefix + key); err != nil {
		return err
	}
	if err := in.dir.Remove(keptPrefix + key); err != nil {
		return err
	}
	close(in.room)
	in.room = make(chan struct{})
	return nil
}

// Freed is closed the next time Remove makes room.
func (in *PeerInbox) Freed() <-chan struct{} {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.room
}

// hold keeps an envelope as it came, to open again later. Keeping one twice is
// keeping it once.
func (in *PeerInbox) hold(relayID string, env []byte) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	name := heldPrefix + relayID
	if in.exists(name) {
		return nil
	}
	if in.countPrefix(heldPrefix) >= maxHeldEnvelopes {
		return errHoldFull
	}
	return in.dir.CreateFile(name, env)
}

// heldEnvelopes are what hold kept, by name.
func (in *PeerInbox) heldEnvelopes() (names []string, envs [][]byte, err error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	all, err := in.dir.List()
	if err != nil {
		return nil, nil, err
	}
	for _, name := range all {
		if !strings.HasPrefix(name, heldPrefix) {
			continue
		}
		env, err := in.dir.ReadFile(name, peerproto.MaxEnvelope)
		if err != nil {
			return nil, nil, err
		}
		names, envs = append(names, name), append(envs, env)
	}
	return names, envs, nil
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
// again, and a committed or removed message's leftover staged twin.
func (in *PeerInbox) sweep(now time.Time) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	names, err := in.dir.List()
	if err != nil {
		return err
	}
	var errs []error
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
		}
	}
	return errors.Join(errs...)
}
