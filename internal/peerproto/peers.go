package peerproto

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// Peer is a device this one has pinned: its id and identity key, the name this
// device knows it by, and how long it is trusted.
type Peer struct {
	// Name is this device's own name for the peer, never one the peer chose.
	// Pins made without one (tests, the protocol before pairing) have none.
	Name     string
	Device   identity.DeviceID // what the peer calls itself, as its envelopes say
	Identity ed25519.PublicKey
	Revoked  bool
	// RevokedAt is when it was revoked.
	RevokedAt time.Time
	// SucceededAt is set on a key the peer has replaced: what it signed before then
	// is still accepted while it may be in flight.
	SucceededAt time.Time
	PairedAt    time.Time
	// GrantUntil is when the grant pairing gave runs out; after it the peer's
	// envelopes are refused until it is renewed. Zero never runs out (pins made
	// before grants existed, and tests).
	GrantUntil time.Time
	// VouchedBy is the name of the peer that vouched for this one, if it was pinned
	// on a vouch.
	VouchedBy string
	// VouchedByKey is the fingerprint of the voucher's identity key when the vouch
	// was accepted. The name can be reused or changed; the key is who vouched.
	VouchedByKey string
	// Bundle is the peer's envelope key bundle as pairing got it (Bundle.Marshal),
	// to seal to it.
	Bundle []byte
	// Events are what happened to this pin that a person should see: pairings,
	// rotations, revokes, key changes refused at pairing.
	Events []PeerEvent
	// KeyRefusals counts envelopes refused since pairing because they named this
	// device and came from a key that isn't pinned, and LastKeyRefusal is when the
	// last came. Their signatures can't be checked (an envelope names its sender's key
	// only by its hash), so anyone holding this device's envelope key bundle can send
	// them: they are counted, never kept as events, and say nothing for certain.
	KeyRefusals    int64
	LastKeyRefusal time.Time
	// Remote is what this device's person lets the peer do as a client of this
	// device's sessions, over the relay: client API grants, such as session.observe.
	// None is nothing. Pairing again starts it empty; a key rotation keeps it.
	Remote []string
	// Own says this device's person marked the peer as one of their own devices
	// (omni peers mine): it is what my-devices means, and what lets a peer: sharing
	// entry name it. Only that command sets it, never pairing or a grant, and pairing
	// again clears it; a key rotation keeps it.
	Own bool
	// PriorKeys are the fingerprints of keys this pin succeeded, oldest first, each
	// by a verified succession statement: the same device under an earlier key.
	// Pairing again starts it empty.
	PriorKeys []string
}

// Expired says the peer's grant has run out at now.
func (p Peer) Expired(now time.Time) bool { return !p.GrantUntil.IsZero() && now.After(p.GrantUntil) }

// Live says envelopes from the peer are taken at now: not revoked, not replaced,
// grant not run out.
func (p Peer) Live(now time.Time) bool {
	return !p.Revoked && p.SucceededAt.IsZero() && !p.Expired(now)
}

// PeerEvent is something that happened to a pin.
type PeerEvent struct {
	At     time.Time
	Kind   string // one of the Event kinds
	Detail string
}

// Kinds of PeerEvent.
const (
	// EventRotated is a new key accepted on a valid succession statement.
	EventRotated = "rotated"
	// EventKeyRefused is a different key for this device, offered at pairing without a
	// valid succession statement, and refused. Envelopes with a different key are
	// only counted (Peer.KeyRefusals).
	EventKeyRefused = "key_refused"
	// EventPaired is a pairing (or an accepted vouch) that pinned the key.
	EventPaired = "paired"
	// EventRevoked is a revoke, by name.
	EventRevoked = "revoked"
	// EventRenamed is a change of the local name.
	EventRenamed = "renamed"
	// EventPaused and EventResumed are in the store's pause log, not on a pin.
	EventPaused  = "paused"
	EventResumed = "resumed"
)

const maxPeerEvents = 16

// maxPriorKeys bounds how many earlier keys a pin remembers.
const maxPriorKeys = 16

// PendingVouch is a vouch a peer sent for another device, waiting for this
// device's person to accept or reject it. Nothing is pinned until they accept.
type PendingVouch struct {
	ID        string
	Statement []byte // Vouch.Marshal
	Received  time.Time
}

// maxPendingVouches caps the vouches kept waiting, and maxVouchesPerVoucher those
// from any one voucher. A voucher over its share loses its own oldest, and when the
// whole is over, the voucher with the most waiting does, so one paired device sending
// vouch after vouch never pushes out another's.
const (
	maxPendingVouches    = 32
	maxVouchesPerVoucher = 8
)

// Peers is who this device will take envelopes from. PinnedPeers is the one the
// daemon and pairing share.
type Peers interface {
	// Lookup returns the peer pinned with the identity key whose IdentityHash is fp.
	Lookup(fp [32]byte) (Peer, bool, error)
	// Succeed re-pins a peer from its old key to its new one, on a statement both
	// signed. The old key must be pinned, not revoked and not already succeeded.
	Succeed(s identity.Succession) error
}

// KeyChanges is a Peers that can tell an envelope from a key it doesn't pin, for a
// device it does pin with another key: a key change outside any succession, which
// is refused as ErrKeyChanged rather than as a stranger. Nothing in such an envelope
// can be checked, so it is only counted (PinnedPeers.CountKeyRefusals).
type KeyChanges interface {
	// KeyChanged returns the live pin for device if its key isn't the one whose
	// IdentityHash is fp.
	KeyChanged(device identity.DeviceID, fp [32]byte) (Peer, bool, error)
}

// PinnedPeers keeps pinned peers in memory, and in a private file if it was opened
// with one.
//
// Several processes share the file: the daemon reads it for every envelope, and
// the CLI pairs, revokes and renews. Every change takes a lock on the file,
// reads it again, changes it and writes it whole, so no process writes from a
// stale copy. Every read checks whether the file changed since it was last read
// (it is always replaced by a rename, so its inode changes) and reads it again if
// so, so a running daemon sees a pairing or a revoke at the next envelope.
type PinnedPeers struct {
	mu      sync.Mutex
	byFP    map[[32]byte]Peer
	vouches []PendingVouch
	// pausedAt and pauseLog are the kill switch. They live in the same file as the
	// pins so they share its lock and its reload; the daemon enforces them.
	pausedAt time.Time
	pauseLog []PeerEvent
	dir      *identity.PrivateDir
	seen     stamp
	clock    func() time.Time
}

// fileState is what the file holds.
type fileState struct {
	byFP     map[[32]byte]Peer
	vouches  []PendingVouch
	pausedAt time.Time
	pauseLog []PeerEvent
}

// state is the current copy, shallow. Called with mu held.
func (p *PinnedPeers) state() fileState {
	return fileState{byFP: p.byFP, vouches: p.vouches, pausedAt: p.pausedAt, pauseLog: p.pauseLog}
}

// setState takes st as the current copy. Called with mu held.
func (p *PinnedPeers) setState(st fileState) {
	p.byFP, p.vouches, p.pausedAt, p.pauseLog = st.byFP, st.vouches, st.pausedAt, st.pauseLog
}

const (
	peersFile = "pinned.json"
	peersLock = "pinned.lock"
	// maxPeersFile bounds what is read of the file.
	maxPeersFile = 16 << 20
)

// stamp tells one version of the file from another.
type stamp struct {
	exists bool
	ino    uint64
	size   int64
	mtime  int64 // nanoseconds
}

// NewPinnedPeers is an empty set kept in memory only.
func NewPinnedPeers() *PinnedPeers {
	return &PinnedPeers{byFP: map[[32]byte]Peer{}, clock: time.Now}
}

// OpenPinnedPeers keeps the set in the identity directory's peers directory under
// home, and loads what is there.
func OpenPinnedPeers(home string) (*PinnedPeers, error) {
	d, err := identity.OpenPrivateDir(home, peersDirName)
	if err != nil {
		return nil, err
	}
	p := NewPinnedPeers()
	p.dir = &d
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.load(); err != nil {
		return nil, err
	}
	return p, nil
}

// SetClock sets what the store takes as now. For tests.
func (p *PinnedPeers) SetClock(now func() time.Time) {
	p.mu.Lock()
	p.clock = now
	p.mu.Unlock()
}

func (p *PinnedPeers) stat() (stamp, error) {
	info, err := p.dir.Stat(peersFile)
	if errors.Is(err, fs.ErrNotExist) {
		return stamp{}, nil
	}
	if err != nil {
		return stamp{}, err
	}
	s := stamp{exists: true, size: info.Size(), mtime: info.ModTime().UnixNano()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		s.ino = uint64(st.Ino)
	}
	return s, nil
}

// refresh reads the file again if it changed since it was last read. Called with
// mu held.
func (p *PinnedPeers) refresh() error {
	if p.dir == nil {
		return nil
	}
	s, err := p.stat()
	if err != nil {
		return err
	}
	if s == p.seen {
		return nil
	}
	return p.load()
}

// load reads the file whole. Called with mu held.
func (p *PinnedPeers) load() error {
	s, err := p.stat()
	if err != nil {
		return err
	}
	data, err := p.dir.ReadFile(peersFile, maxPeersFile)
	if errors.Is(err, fs.ErrNotExist) {
		p.setState(fileState{byFP: map[[32]byte]Peer{}})
		p.seen = stamp{}
		return nil
	}
	if err != nil {
		return err
	}
	st, err := decodePeers(data)
	if err != nil {
		return fmt.Errorf("%s/%s: %w", p.dir.Path(), peersFile, err)
	}
	p.setState(st)
	p.seen = s
	return nil
}

// errUnchanged ends an update that changed nothing, without writing.
var errUnchanged = errors.New("unchanged")

// update runs fn on the latest copy, under the file's lock, and writes the result
// if fn succeeds. In memory it runs fn on a copy and keeps it if fn succeeds. fn
// returns errUnchanged when it changed nothing.
func (p *PinnedPeers) update(fn func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dir == nil {
		saved := p.state()
		saved.byFP, saved.vouches = maps.Clone(p.byFP), slices.Clone(p.vouches)
		err := fn()
		if err != nil {
			p.setState(saved)
		}
		if errors.Is(err, errUnchanged) {
			err = nil
		}
		return err
	}
	return p.dir.LockFile(peersLock, func() error {
		if err := p.load(); err != nil {
			return err
		}
		if err := fn(); errors.Is(err, errUnchanged) {
			return nil
		} else if err != nil {
			// Drop what fn changed in memory: the file is the truth.
			if lerr := p.load(); lerr != nil {
				return errors.Join(err, lerr)
			}
			return err
		}
		data, err := encodePeers(p.state())
		if err != nil {
			return err
		}
		if err := p.dir.WriteFile(peersFile, data); err != nil {
			return err
		}
		p.seen, err = p.stat()
		return err
	})
}

// read runs fn on the latest copy.
func (p *PinnedPeers) read(fn func()) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.refresh(); err != nil {
		return err
	}
	fn()
	return nil
}

type savedFile struct {
	Peers   []savedPeer    `json:"peers"`
	Vouches []PendingVouch `json:"vouches,omitempty"`
	// PausedAt is when the kill switch was thrown; zero is not paused.
	PausedAt time.Time   `json:"paused_at,omitzero"`
	PauseLog []PeerEvent `json:"pause_log,omitempty"`
}

type savedPeer struct {
	Name         string            `json:"name,omitempty"`
	Device       identity.DeviceID `json:"device"`
	Identity     string            `json:"identity"`
	Revoked      bool              `json:"revoked,omitempty"`
	RevokedAt    time.Time         `json:"revoked_at,omitzero"`
	SucceededAt  time.Time         `json:"succeeded_at,omitzero"`
	PairedAt     time.Time         `json:"paired_at,omitzero"`
	GrantUntil   time.Time         `json:"grant_until,omitzero"`
	VouchedBy    string            `json:"vouched_by,omitempty"`
	VouchedByKey string            `json:"vouched_by_key,omitempty"`
	Bundle       []byte            `json:"bundle,omitempty"`
	Events       []PeerEvent       `json:"events,omitempty"`
	Remote       []string          `json:"remote,omitempty"`
	Own          bool              `json:"own,omitempty"`
	PriorKeys    []string          `json:"prior_keys,omitempty"`
	KeyRefusals  int64             `json:"key_refusals,omitempty"`
	LastRefusal  time.Time         `json:"last_key_refusal,omitzero"`
}

func decodePeers(data []byte) (fileState, error) {
	var f savedFile
	// The first form was a bare list of peers.
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(data, &f.Peers); err != nil {
			return fileState{}, err
		}
	} else if err := json.Unmarshal(data, &f); err != nil {
		return fileState{}, err
	}
	out := make(map[[32]byte]Peer, len(f.Peers))
	for _, s := range f.Peers {
		pub, err := base64.StdEncoding.DecodeString(s.Identity)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return fileState{}, fmt.Errorf("bad identity key for %q", s.Device)
		}
		out[identity.IdentityHash(pub)] = Peer{
			Name: s.Name, Device: s.Device, Identity: pub, Revoked: s.Revoked, RevokedAt: s.RevokedAt,
			SucceededAt: s.SucceededAt, PairedAt: s.PairedAt, GrantUntil: s.GrantUntil, VouchedBy: s.VouchedBy,
			VouchedByKey: s.VouchedByKey, Bundle: s.Bundle, Events: s.Events, Remote: s.Remote,
			Own: s.Own, PriorKeys: s.PriorKeys,
			KeyRefusals: s.KeyRefusals, LastKeyRefusal: s.LastRefusal,
		}
	}
	return fileState{byFP: out, vouches: f.Vouches, pausedAt: f.PausedAt, pauseLog: f.PauseLog}, nil
}

func encodePeers(st fileState) ([]byte, error) {
	f := savedFile{Peers: []savedPeer{}, Vouches: st.vouches, PausedAt: st.pausedAt, PauseLog: st.pauseLog}
	for _, peer := range st.byFP {
		f.Peers = append(f.Peers, savedPeer{
			Name: peer.Name, Device: peer.Device, Identity: base64.StdEncoding.EncodeToString(peer.Identity),
			Revoked: peer.Revoked, RevokedAt: peer.RevokedAt, SucceededAt: peer.SucceededAt, PairedAt: peer.PairedAt,
			GrantUntil: peer.GrantUntil, VouchedBy: peer.VouchedBy, VouchedByKey: peer.VouchedByKey, Bundle: peer.Bundle, Events: peer.Events,
			Remote: peer.Remote, Own: peer.Own, PriorKeys: peer.PriorKeys, KeyRefusals: peer.KeyRefusals, LastRefusal: peer.LastKeyRefusal,
		})
	}
	slices.SortFunc(f.Peers, func(a, b savedPeer) int {
		if a.Device != b.Device {
			return compare(a.Device, b.Device)
		}
		return compare(a.Identity, b.Identity)
	})
	return json.MarshalIndent(f, "", "  ")
}

func compare[T ~string](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Pin trusts pub as device's identity key, with no name and no expiry. Pairing
// uses PinPaired.
func (p *PinnedPeers) Pin(device identity.DeviceID, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize || device == "" {
		return errors.New("pin: want a device id and a 32-byte identity key")
	}
	return p.update(func() error {
		p.byFP[identity.IdentityHash(pub)] = Peer{Device: device, Identity: slices.Clone(pub)}
		return nil
	})
}

// Revoke stops trusting the key whose IdentityHash is fp.
func (p *PinnedPeers) Revoke(fp [32]byte) error {
	return p.update(func() error {
		peer, ok := p.byFP[fp]
		if !ok {
			return ErrUnknownSender
		}
		peer.Revoked = true
		peer.RevokedAt = p.clock().UTC()
		p.byFP[fp] = peer
		return nil
	})
}

// LiveBesides reports whether any pin but the one whose IdentityHash is fp is live,
// named or not.
func (p *PinnedPeers) LiveBesides(fp [32]byte, now time.Time) (bool, error) {
	var found bool
	err := p.read(func() {
		for other, peer := range p.byFP {
			if other != fp && peer.Live(now) {
				found = true
				return
			}
		}
	})
	return found, err
}

// ErrNoSuchPeer is a name no pin has.
var ErrNoSuchPeer = errors.New("no paired device has that name")

// current is the pin that answers to name: of those not succeeded, the one not
// revoked, or else the one revoked last. Called with mu held.
func (p *PinnedPeers) current(name string) ([32]byte, Peer, bool) {
	var bestFP [32]byte
	var best Peer
	found := false
	for fp, peer := range p.byFP {
		if peer.Name != name || !peer.SucceededAt.IsZero() {
			continue
		}
		if !found || better(peer, best) {
			bestFP, best, found = fp, peer, true
		}
	}
	return bestFP, best, found
}

func better(a, b Peer) bool {
	if a.Revoked != b.Revoked {
		return !a.Revoked
	}
	return a.RevokedAt.After(b.RevokedAt) || a.PairedAt.After(b.PairedAt)
}

// RevokeName revokes the peer called name, at once: the daemon refuses its next
// envelope. vouched is every live pin that key vouched for, directly or through
// another it vouched for. They are revoked with it if withVouched, and only
// returned if not, so a person can see who stood on it and decide. Revoking a name
// already revoked still returns who it vouched for.
func (p *PinnedPeers) RevokeName(name string, withVouched bool) (revoked Peer, vouched []Peer, err error) {
	err = p.update(func() error {
		fp, peer, ok := p.current(name)
		if !ok {
			return fmt.Errorf("%w: %q", ErrNoSuchPeer, name)
		}
		now := p.clock().UTC()
		changed := false
		if !peer.Revoked {
			peer.Revoked = true
			peer.RevokedAt = now
			peer.Events = addEvent(peer.Events, PeerEvent{At: now, Kind: EventRevoked, Detail: identity.Fingerprint(peer.Identity)})
			p.byFP[fp] = peer
			changed = true
		}
		revoked = clonePeer(peer)
		vouched = nil
		for _, vfp := range p.vouchedBy(fp) {
			v := p.byFP[vfp]
			if withVouched {
				v.Revoked = true
				v.RevokedAt = now
				v.Events = addEvent(v.Events, PeerEvent{At: now, Kind: EventRevoked,
					Detail: fmt.Sprintf("its voucher %s was revoked", peer.Name)})
				p.byFP[vfp] = v
				changed = true
			}
			vouched = append(vouched, clonePeer(v))
		}
		slices.SortFunc(vouched, func(a, b Peer) int { return compare(a.Name, b.Name) })
		if !changed {
			return errUnchanged
		}
		return nil
	})
	if err != nil {
		return Peer{}, nil, err
	}
	return revoked, vouched, nil
}

// vouchedBy is the live pins the key at fp vouched for, and those they vouched
// for in turn. Called with mu held.
func (p *PinnedPeers) vouchedBy(fp [32]byte) [][32]byte {
	var out [][32]byte
	seen := map[[32]byte]bool{fp: true}
	queue := [][32]byte{fp}
	for len(queue) > 0 {
		key := identity.Fingerprint(p.byFP[queue[0]].Identity)
		queue = queue[1:]
		for vfp, peer := range p.byFP {
			if seen[vfp] || peer.VouchedByKey != key || peer.Revoked || !peer.SucceededAt.IsZero() {
				continue
			}
			seen[vfp] = true
			out = append(out, vfp)
			queue = append(queue, vfp)
		}
	}
	return out
}

// Voucher is the pin whose key vouched for peer, in any state, revoked included.
func (p *PinnedPeers) Voucher(peer Peer) (Peer, bool, error) {
	var out Peer
	var ok bool
	err := p.read(func() {
		if peer.VouchedByKey == "" {
			return
		}
		for _, have := range p.byFP {
			if identity.Fingerprint(have.Identity) == peer.VouchedByKey {
				out, ok = clonePeer(have), true
				return
			}
		}
	})
	return out, ok, err
}

// Rename gives the peer called old the name new. Its older keys follow, so its
// history stays together, and so does the name shown on pins it vouched for.
func (p *PinnedPeers) Rename(old, new string) (Peer, error) {
	if err := CheckPeerName(new); err != nil {
		return Peer{}, err
	}
	var out Peer
	err := p.update(func() error {
		curFP, cur, ok := p.current(old)
		if !ok {
			return fmt.Errorf("%w: %q", ErrNoSuchPeer, old)
		}
		if old == new {
			out = clonePeer(cur)
			return errUnchanged
		}
		for _, peer := range p.byFP {
			if peer.Name == new && !peer.Revoked && peer.SucceededAt.IsZero() {
				return fmt.Errorf("the name %q is taken by device %q; pick another", new, peer.Device)
			}
		}
		now := p.clock().UTC()
		curKey := identity.Fingerprint(cur.Identity)
		for fp, peer := range p.byFP {
			switch {
			case peer.Name == old:
				peer.Name = new
				if fp == curFP {
					peer.Events = addEvent(peer.Events, PeerEvent{At: now, Kind: EventRenamed, Detail: old + " -> " + new})
				}
			case peer.VouchedByKey == curKey:
				peer.VouchedBy = new
			default:
				continue
			}
			p.byFP[fp] = peer
		}
		out = clonePeer(p.byFP[curFP])
		return nil
	})
	return out, err
}

// Pause stops the daemon taking envelopes from any peer, until Resume. already says
// it was paused before, and since is when that began.
func (p *PinnedPeers) Pause() (since time.Time, already bool, err error) {
	err = p.update(func() error {
		if !p.pausedAt.IsZero() {
			since, already = p.pausedAt, true
			return errUnchanged
		}
		since = p.clock().UTC()
		p.pausedAt = since
		p.pauseLog = addEvent(p.pauseLog, PeerEvent{At: since, Kind: EventPaused})
		return nil
	})
	return since, already, err
}

// Resume ends a pause. was says there was one, and since is when it began.
func (p *PinnedPeers) Resume() (since time.Time, was bool, err error) {
	err = p.update(func() error {
		if p.pausedAt.IsZero() {
			return errUnchanged
		}
		since, was = p.pausedAt, true
		p.pausedAt = time.Time{}
		p.pauseLog = addEvent(p.pauseLog, PeerEvent{At: p.clock().UTC(), Kind: EventResumed,
			Detail: "paused since " + since.Format(time.RFC3339)})
		return nil
	})
	return since, was, err
}

// Paused says whether the kill switch is on, and since when. It reads the file
// again if another process changed it.
func (p *PinnedPeers) Paused() (since time.Time, paused bool, err error) {
	err = p.read(func() { since, paused = p.pausedAt, !p.pausedAt.IsZero() })
	return since, paused, err
}

// PauseLog is the pauses and resumes, oldest first.
func (p *PinnedPeers) PauseLog() ([]PeerEvent, error) {
	var out []PeerEvent
	err := p.read(func() { out = slices.Clone(p.pauseLog) })
	return out, err
}

// Renew sets the grant of the peer called name to run until until.
func (p *PinnedPeers) Renew(name string, until time.Time) (Peer, error) {
	var out Peer
	err := p.update(func() error {
		fp, peer, ok := p.current(name)
		switch {
		case !ok:
			return fmt.Errorf("%w: %q", ErrNoSuchPeer, name)
		case peer.Revoked:
			return fmt.Errorf("%q was revoked; pair it again instead", name)
		}
		peer.GrantUntil = until.UTC()
		p.byFP[fp] = peer
		out = peer
		return nil
	})
	return out, err
}

// SetRemote sets what the peer called name may do as a remote client of this
// device's sessions: grants replaces what it had, and none takes it all away. The
// caller checks the grants are ones a remote client can hold.
func (p *PinnedPeers) SetRemote(name string, grants []string) (Peer, error) {
	var out Peer
	err := p.update(func() error {
		fp, peer, ok := p.current(name)
		switch {
		case !ok:
			return fmt.Errorf("%w: %q", ErrNoSuchPeer, name)
		case peer.Revoked && len(grants) > 0:
			return fmt.Errorf("%q was revoked; pair it again instead", name)
		}
		peer.Remote = nil
		if len(grants) > 0 {
			peer.Remote = slices.Clone(grants)
			slices.Sort(peer.Remote)
			peer.Remote = slices.Compact(peer.Remote)
		}
		p.byFP[fp] = peer
		out = clonePeer(peer)
		return nil
	})
	return out, err
}

// SetOwn marks the peer called name as one of this device's person's own devices,
// or unmarks it.
func (p *PinnedPeers) SetOwn(name string, own bool) (Peer, error) {
	var out Peer
	err := p.update(func() error {
		fp, peer, ok := p.current(name)
		switch {
		case !ok:
			return fmt.Errorf("%w: %q", ErrNoSuchPeer, name)
		case peer.Revoked && own:
			return fmt.Errorf("%q was revoked; pair it again instead", name)
		}
		peer.Own = own
		p.byFP[fp] = peer
		out = clonePeer(peer)
		return nil
	})
	return out, err
}

// List is the current pin of every name, by name.
func (p *PinnedPeers) List() ([]Peer, error) {
	var out []Peer
	err := p.read(func() {
		seen := map[string]bool{}
		for _, peer := range p.byFP {
			if peer.Name == "" || seen[peer.Name] {
				continue
			}
			seen[peer.Name] = true
			if _, cur, ok := p.current(peer.Name); ok {
				out = append(out, clonePeer(cur))
			}
		}
	})
	slices.SortFunc(out, func(a, b Peer) int { return compare(a.Name, b.Name) })
	return out, err
}

// LiveIdentities are the identity keys of every pin live at now, named or not: the
// keys whose new envelopes this device takes. The daemon publishes them to its
// relays as its allow-list.
func (p *PinnedPeers) LiveIdentities(now time.Time) ([]ed25519.PublicKey, error) {
	var out []ed25519.PublicKey
	err := p.read(func() {
		for _, peer := range p.byFP {
			if peer.Live(now) {
				out = append(out, slices.Clone(peer.Identity))
			}
		}
	})
	return out, err
}

// ByName returns the current pin called name.
func (p *PinnedPeers) ByName(name string) (Peer, bool, error) {
	var out Peer
	var ok bool
	err := p.read(func() {
		_, out, ok = p.current(name)
		out = clonePeer(out)
	})
	return out, ok, err
}

func clonePeer(peer Peer) Peer {
	peer.Identity = slices.Clone(peer.Identity)
	peer.Bundle = slices.Clone(peer.Bundle)
	peer.Events = slices.Clone(peer.Events)
	peer.Remote = slices.Clone(peer.Remote)
	peer.PriorKeys = slices.Clone(peer.PriorKeys)
	return peer
}

// Lookup implements Peers. It reads the file again first if another process
// changed it.
func (p *PinnedPeers) Lookup(fp [32]byte) (Peer, bool, error) {
	var peer Peer
	var ok bool
	err := p.read(func() { peer, ok = p.byFP[fp] })
	if err != nil {
		return Peer{}, false, err
	}
	return peer, ok, nil
}

// KeyChanged implements KeyChanges.
func (p *PinnedPeers) KeyChanged(device identity.DeviceID, fp [32]byte) (Peer, bool, error) {
	var out Peer
	var found bool
	err := p.read(func() {
		if _, ok := p.byFP[fp]; ok {
			return
		}
		for _, peer := range p.byFP {
			if peer.Device == device && !peer.Revoked && peer.SucceededAt.IsZero() {
				out, found = clonePeer(peer), true
				return
			}
		}
	})
	return out, found, err
}

// CountKeyRefusals adds n to the refused key changes counted on device's live pin:
// envelopes that named it and came from a key that isn't pinned. Nothing is kept of
// them but the count and when, since nothing about them can be checked.
func (p *PinnedPeers) CountKeyRefusals(device identity.DeviceID, n int64) error {
	if n <= 0 {
		return nil
	}
	return p.update(func() error {
		changed := false
		for fp, peer := range p.byFP {
			if peer.Device != device || peer.Revoked || !peer.SucceededAt.IsZero() {
				continue
			}
			peer.KeyRefusals += n
			peer.LastKeyRefusal = p.clock().UTC()
			p.byFP[fp] = peer
			changed = true
		}
		if !changed {
			return errUnchanged
		}
		return nil
	})
}

// noteKeyChange records on device's live pin that a key whose IdentityHash is fp
// was offered for it at pairing and refused, once per key. Pairing is the person's
// act, with the code, so this is history; an envelope's is only counted.
func (p *PinnedPeers) noteKeyChange(device identity.DeviceID, fp [32]byte) error {
	detail := fingerprintOfHash(fp)
	return p.update(func() error {
		changed := false
		for pfp, peer := range p.byFP {
			if peer.Device != device || peer.Revoked || !peer.SucceededAt.IsZero() {
				continue
			}
			if slices.ContainsFunc(peer.Events, func(e PeerEvent) bool { return e.Kind == EventKeyRefused && e.Detail == detail }) {
				continue
			}
			peer.Events = addEvent(peer.Events, PeerEvent{At: p.clock().UTC(), Kind: EventKeyRefused, Detail: detail})
			p.byFP[pfp] = peer
			changed = true
		}
		if !changed {
			return errUnchanged
		}
		return nil
	})
}

// addEvent appends e, and keeps at most maxPeerEvents: refused key changes go first,
// oldest first, so that what was decided (pairings, rotations, revokes) outlasts them.
func addEvent(events []PeerEvent, e PeerEvent) []PeerEvent {
	events = append(slices.Clone(events), e)
	for len(events) > maxPeerEvents {
		i := slices.IndexFunc(events[:len(events)-1], func(e PeerEvent) bool { return e.Kind == EventKeyRefused })
		if i < 0 {
			i = 0
		}
		events = slices.Delete(events, i, i+1)
	}
	return events
}

func fingerprintOfHash(fp [32]byte) string {
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(fp[:])
}

// Succeed implements Peers. The old key stays, marked succeeded, so what it signed
// before the statement is still accepted; it is dropped once nothing it signed can
// still be accepted.
func (p *PinnedPeers) Succeed(s identity.Succession) error {
	return p.update(func() error { return p.succeed(s) })
}

// succeed applies s. Called inside update.
func (p *PinnedPeers) succeed(s identity.Succession) error {
	old, ok := p.byFP[s.OldFP]
	switch {
	case !ok:
		return fmt.Errorf("%w: the key it succeeds isn't pinned", identity.ErrBadSuccession)
	case old.Revoked:
		return fmt.Errorf("%w: the key it succeeds was revoked", identity.ErrBadSuccession)
	case !old.SucceededAt.IsZero():
		return fmt.Errorf("%w: the key it succeeds was already succeeded", identity.ErrBadSuccession)
	case s.TS.After(p.clock().Add(skew)):
		return fmt.Errorf("%w: it is dated in the future", identity.ErrBadSuccession)
	}
	if err := s.Verify(old.Identity); err != nil {
		return err
	}
	newFP := identity.IdentityHash(s.NewPub)
	if have, ok := p.byFP[newFP]; ok && have.Device != old.Device {
		return fmt.Errorf("%w: the new key is pinned for %q", identity.ErrBadSuccession, have.Device)
	}
	next := old
	next.Identity = slices.Clone(s.NewPub)
	next.SucceededAt = time.Time{}
	next.Bundle = nil // sealed to the old identity; a new one comes with the next pairing or NACK
	next.PriorKeys = append(slices.Clone(old.PriorKeys), identity.Fingerprint(old.Identity))
	if len(next.PriorKeys) > maxPriorKeys {
		next.PriorKeys = next.PriorKeys[len(next.PriorKeys)-maxPriorKeys:]
	}
	next.Events = addEvent(old.Events, PeerEvent{At: s.TS, Kind: EventRotated,
		Detail: identity.Fingerprint(old.Identity) + " -> " + identity.Fingerprint(s.NewPub)})
	old.SucceededAt = s.TS
	p.byFP[s.OldFP] = old
	p.byFP[newFP] = next
	// What the old key vouched for stays tied to the same device on its new key.
	oldKey, newKey := identity.Fingerprint(old.Identity), identity.Fingerprint(s.NewPub)
	for fp, peer := range p.byFP {
		if peer.VouchedByKey == oldKey {
			peer.VouchedByKey = newKey
			p.byFP[fp] = peer
		}
	}
	now := p.clock()
	for fp, peer := range p.byFP {
		if !peer.SucceededAt.IsZero() && now.After(peer.SucceededAt.Add(retention+2*skew)) {
			delete(p.byFP, fp)
		}
	}
	return nil
}

// Repin applies a peer's succession statement, unless the key it succeeds is
// quarantined as cloned: whoever holds a cloned key can sign a statement as well as
// its owner can, so only pairing again settles which device is which.
func (r *Receiver) Repin(s identity.Succession) error {
	if cloned, err := r.State.Quarantined(s.OldFP); err != nil {
		return err
	} else if cloned {
		return fmt.Errorf("%w: a statement from a cloned key isn't taken; pair the device again", ErrClonedIdentity)
	}
	return r.Peers.Succeed(s)
}

// peerName is what a local name for a peer may be: lower case letters, digits and
// dashes, starting with a letter or digit.
var peerName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// CheckPeerName refuses a name a peer can't be given.
func CheckPeerName(name string) error {
	// Policy uses these for a session's own tree and for its person, so no peer
	// may answer to them. A pin named "person" before that keeps its name, but
	// escalations to or from it are refused until it is renamed.
	if name == "parent" || name == "child" || name == "person" {
		return fmt.Errorf("peer name %q is reserved: policy uses it for a session's own tree or its person; pick another", name)
	}
	if !peerName.MatchString(name) {
		return fmt.Errorf("peer name %q: want lower case letters, digits and dashes, up to 63", name)
	}
	return nil
}

// NewPin is a device pairing (or an accepted vouch) found, to pin.
type NewPin struct {
	Name     string
	Device   identity.DeviceID
	Identity ed25519.PublicKey
	// Successions are the device's own rotation chain, oldest first: if an older
	// key of the device is pinned, they must lead from it to Identity.
	Successions []identity.Succession
	Bundle      []byte
	GrantUntil  time.Time
	VouchedBy   string
	// VouchedByKey is the fingerprint of the voucher's key, as identity.Fingerprint
	// spells it. VouchedBy is only its name here, for display.
	VouchedByKey string
}

// PinResult says what PinPaired did.
type PinResult struct {
	Peer Peer
	// Rotated is the fingerprint of the device's key pinned before, if a valid
	// succession led from it to the new one.
	Rotated string
	// Again says the same key was pinned already and was renewed.
	Again bool
	// Unquarantined says the key had been caught cloned, and pairing it again lifted
	// that: see ErrClonedIdentity.
	Unquarantined bool
}

// KeyChangeError is a device presenting a key other than the one pinned for it,
// with no valid succession from the pinned key to the new one. It is refused.
type KeyChangeError struct {
	Name, Device string
	Pinned, New  string // fingerprints
	Why          string
}

func (e *KeyChangeError) Error() string {
	return fmt.Sprintf("WARNING: %q (device %q) is pinned with key %s, and offered a different key %s "+
		"without a valid succession statement (%s). It is refused: someone may be posing as it. "+
		"If you know the device was reinstalled, revoke it with: omni peers revoke %s, then pair again",
		e.Name, e.Device, e.Pinned, e.New, e.Why, e.Name)
}

// PinPaired pins what a pairing found. A device already pinned (and not revoked)
// with another key is re-pinned only on a valid succession chain from that key;
// otherwise the change is refused with a *KeyChangeError and recorded on the pin.
func (p *PinnedPeers) PinPaired(in NewPin) (PinResult, error) { return p.pinPaired(in, false) }

// CheckPin says whether PinPaired would pin in, and changes nothing but the record
// of a refused key change.
func (p *PinnedPeers) CheckPin(in NewPin) error {
	_, err := p.pinPaired(in, true)
	return err
}

// ErrAlreadyPaired is a vouch for a key pinned already, and live.
var ErrAlreadyPaired = errors.New("that device is already paired")

// errDryRun ends a CheckPin's update without writing.
var errDryRun = errors.New("dry run")

func (p *PinnedPeers) pinPaired(in NewPin, dry bool) (PinResult, error) {
	if err := CheckPeerName(in.Name); err != nil {
		return PinResult{}, err
	}
	if len(in.Identity) != ed25519.PublicKeySize || in.Device == "" {
		return PinResult{}, errors.New("pin: want a device id and a 32-byte identity key")
	}
	var res PinResult
	var refused *KeyChangeError
	err := p.update(func() error {
		now := p.clock().UTC()
		newFP := identity.IdentityHash(in.Identity)
		if have, ok := p.byFP[newFP]; ok && in.VouchedByKey != "" && have.Live(now) {
			// A vouch adds nothing to a pin that is live, and what it says of the device
			// (its id, its bundle) is only the voucher's word for what the pin has first hand.
			return fmt.Errorf("%w, as %q: the vouch adds nothing; reject it", ErrAlreadyPaired, have.Name)
		}
		// The device's live pin with another key, if any.
		var oldFP [32]byte
		var old Peer
		hasOld := false
		for fp, peer := range p.byFP {
			if peer.Device == in.Device && fp != newFP && !peer.Revoked && peer.SucceededAt.IsZero() {
				oldFP, old, hasOld = fp, peer, true
			}
		}
		// The name must be free, or belong to this key (or the one it replaces). The
		// device id is what the peer calls itself and can change, so it doesn't
		// decide who owns a name.
		for fp, peer := range p.byFP {
			if peer.Name == in.Name && !peer.Revoked && peer.SucceededAt.IsZero() && fp != newFP && !(hasOld && fp == oldFP) {
				return fmt.Errorf("the name %q is taken by device %q; pick another with --name", in.Name, peer.Device)
			}
		}
		if hasOld {
			if err := p.followChain(oldFP, in.Successions, in.Identity); err != nil {
				refused = &KeyChangeError{Name: old.Name, Device: string(in.Device),
					Pinned: identity.Fingerprint(old.Identity), New: identity.Fingerprint(in.Identity), Why: err.Error()}
				return refused
			}
			res.Rotated = identity.Fingerprint(old.Identity)
		}
		peer := p.byFP[newFP]
		res.Again = !hasOld && peer.Identity != nil && !peer.Revoked && peer.SucceededAt.IsZero()
		peer.Name = in.Name
		peer.Device = in.Device
		peer.Identity = slices.Clone(in.Identity)
		peer.Revoked, peer.RevokedAt, peer.SucceededAt = false, time.Time{}, time.Time{}
		peer.PairedAt = now
		peer.GrantUntil = in.GrantUntil.UTC()
		// A key this device's person paired with directly, and still trusts, stands
		// on that: a vouch for it later doesn't make it answer for the voucher.
		if direct := res.Again && peer.VouchedByKey == ""; !direct || in.VouchedByKey == "" {
			peer.VouchedBy = in.VouchedBy
			peer.VouchedByKey = in.VouchedByKey
		}
		peer.Bundle = slices.Clone(in.Bundle)
		// Pairing is a new decision to trust the device, so what it may do as a
		// remote client is given again, by omni peers allow, and not carried over.
		peer.Remote = nil
		peer.Own, peer.PriorKeys = false, nil
		peer.KeyRefusals, peer.LastKeyRefusal = 0, time.Time{}
		if dry {
			res.Peer = clonePeer(peer)
			return errDryRun
		}
		detail := identity.Fingerprint(in.Identity)
		if peer.VouchedBy != "" {
			detail += " on " + peer.VouchedBy + "'s vouch"
		}
		peer.Events = addEvent(peer.Events, PeerEvent{At: now, Kind: EventPaired, Detail: detail})
		p.byFP[newFP] = peer
		res.Peer = clonePeer(peer)
		return nil
	})
	if errors.Is(err, errDryRun) {
		err = nil
	} else if err == nil && in.VouchedByKey == "" && p.dir != nil {
		// Pairing directly is this device's person settling which device holds the
		// key, so it lifts a clone quarantine. A vouch is only the voucher's word.
		res.Unquarantined, err = clearQuarantine(*p.dir, identity.IdentityHash(in.Identity), p.clock())
	}
	if refused != nil {
		// Recorded apart from the refused change, which wrote nothing.
		if nerr := p.noteKeyChange(in.Device, identity.IdentityHash(in.Identity)); nerr != nil {
			return PinResult{}, errors.Join(refused, nerr)
		}
	}
	return res, err
}

// followChain applies successions from the pinned key at fp to want, each
// verified against the key before it. Called inside update; on an error the
// update's changes are dropped.
func (p *PinnedPeers) followChain(fp [32]byte, chain []identity.Succession, want ed25519.PublicKey) error {
	start := -1
	for i, s := range chain {
		if s.OldFP == fp {
			start = i
			break
		}
	}
	if start < 0 {
		return errors.New("no statement succeeds the pinned key")
	}
	for _, s := range chain[start:] {
		if err := p.succeed(s); err != nil {
			return err
		}
		if s.NewPub.Equal(want) {
			return nil
		}
	}
	return errors.New("the statements don't lead to the key offered")
}

// AddVouch keeps a vouch waiting for this device's person. The same statement
// twice is kept once.
func (p *PinnedPeers) AddVouch(v PendingVouch) error {
	return p.update(func() error {
		for _, have := range p.vouches {
			if have.ID == v.ID {
				return nil
			}
		}
		p.vouches = trimVouches(append(slices.Clone(p.vouches), v))
		return nil
	})
}

// trimVouches drops vouches, oldest first, from whichever voucher has more than its
// share waiting, and then from whichever has the most, until the caps hold.
func trimVouches(vs []PendingVouch) []PendingVouch {
	voucherOf := func(w PendingVouch) [32]byte {
		v, err := ParseVouch(w.Statement)
		if err != nil {
			return [32]byte{} // never kept so; counted together if it were
		}
		return v.Voucher
	}
	for {
		count := map[[32]byte]int{}
		var most [32]byte
		for _, w := range vs {
			who := voucherOf(w)
			count[who]++
			if count[who] > count[most] {
				most = who
			}
		}
		if count[most] <= maxVouchesPerVoucher && len(vs) <= maxPendingVouches {
			return vs
		}
		// vs is oldest first, so the first of most's is its oldest.
		i := slices.IndexFunc(vs, func(w PendingVouch) bool { return voucherOf(w) == most })
		vs = slices.Delete(vs, i, i+1)
	}
}

// Vouches are the vouches waiting, oldest first.
func (p *PinnedPeers) Vouches() ([]PendingVouch, error) {
	var out []PendingVouch
	err := p.read(func() { out = slices.Clone(p.vouches) })
	return out, err
}

// RemoveVouch drops the vouch id, and says whether there was one.
func (p *PinnedPeers) RemoveVouch(id string) (bool, error) {
	found := false
	err := p.update(func() error {
		p.vouches = slices.DeleteFunc(p.vouches, func(v PendingVouch) bool {
			if v.ID == id {
				found = true
				return true
			}
			return false
		})
		return nil
	})
	return found, err
}
