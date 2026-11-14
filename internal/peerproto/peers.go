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
	// Name is this device's own name for the peer (D33), never one the peer chose.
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
	// Bundle is the peer's envelope key bundle as pairing got it (Bundle.Marshal),
	// to seal to it.
	Bundle []byte
	// Events are what happened to this pin that a person should see: key changes
	// refused, rotations accepted.
	Events []PeerEvent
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
	Kind   string // EventRotated or EventKeyRefused
	Detail string
}

// Kinds of PeerEvent.
const (
	// EventRotated is a new key accepted on a valid succession statement.
	EventRotated = "rotated"
	// EventKeyRefused is a different key for this device, offered without a valid
	// succession statement, and refused.
	EventKeyRefused = "key_refused"
)

const maxPeerEvents = 16

// PendingVouch is a vouch a peer sent for another device, waiting for this
// device's person to accept or reject it. Nothing is pinned until they accept.
type PendingVouch struct {
	ID        string
	Statement []byte // Vouch.Marshal
	Received  time.Time
}

// maxPendingVouches caps the vouches kept waiting; the oldest go first.
const maxPendingVouches = 32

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
// is refused as ErrKeyChanged rather than as a stranger.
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
	dir     *identity.PrivateDir
	seen    stamp
	clock   func() time.Time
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
		p.byFP, p.vouches, p.seen = map[[32]byte]Peer{}, nil, stamp{}
		return nil
	}
	if err != nil {
		return err
	}
	byFP, vouches, err := decodePeers(data)
	if err != nil {
		return fmt.Errorf("%s/%s: %w", p.dir.Path(), peersFile, err)
	}
	p.byFP, p.vouches, p.seen = byFP, vouches, s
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
		byFP, vouches := maps.Clone(p.byFP), slices.Clone(p.vouches)
		err := fn()
		if err != nil {
			p.byFP, p.vouches = byFP, vouches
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
		data, err := encodePeers(p.byFP, p.vouches)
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
}

type savedPeer struct {
	Name        string            `json:"name,omitempty"`
	Device      identity.DeviceID `json:"device"`
	Identity    string            `json:"identity"`
	Revoked     bool              `json:"revoked,omitempty"`
	RevokedAt   time.Time         `json:"revoked_at,omitzero"`
	SucceededAt time.Time         `json:"succeeded_at,omitzero"`
	PairedAt    time.Time         `json:"paired_at,omitzero"`
	GrantUntil  time.Time         `json:"grant_until,omitzero"`
	VouchedBy   string            `json:"vouched_by,omitempty"`
	Bundle      []byte            `json:"bundle,omitempty"`
	Events      []PeerEvent       `json:"events,omitempty"`
}

func decodePeers(data []byte) (map[[32]byte]Peer, []PendingVouch, error) {
	var f savedFile
	// The first form was a bare list of peers.
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(data, &f.Peers); err != nil {
			return nil, nil, err
		}
	} else if err := json.Unmarshal(data, &f); err != nil {
		return nil, nil, err
	}
	out := make(map[[32]byte]Peer, len(f.Peers))
	for _, s := range f.Peers {
		pub, err := base64.StdEncoding.DecodeString(s.Identity)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, nil, fmt.Errorf("bad identity key for %q", s.Device)
		}
		out[identity.IdentityHash(pub)] = Peer{
			Name: s.Name, Device: s.Device, Identity: pub, Revoked: s.Revoked, RevokedAt: s.RevokedAt,
			SucceededAt: s.SucceededAt, PairedAt: s.PairedAt, GrantUntil: s.GrantUntil, VouchedBy: s.VouchedBy,
			Bundle: s.Bundle, Events: s.Events,
		}
	}
	return out, f.Vouches, nil
}

func encodePeers(byFP map[[32]byte]Peer, vouches []PendingVouch) ([]byte, error) {
	f := savedFile{Peers: []savedPeer{}, Vouches: vouches}
	for _, peer := range byFP {
		f.Peers = append(f.Peers, savedPeer{
			Name: peer.Name, Device: peer.Device, Identity: base64.StdEncoding.EncodeToString(peer.Identity),
			Revoked: peer.Revoked, RevokedAt: peer.RevokedAt, SucceededAt: peer.SucceededAt, PairedAt: peer.PairedAt,
			GrantUntil: peer.GrantUntil, VouchedBy: peer.VouchedBy, Bundle: peer.Bundle, Events: peer.Events,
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
// envelope.
func (p *PinnedPeers) RevokeName(name string) (Peer, error) {
	var out Peer
	err := p.update(func() error {
		fp, peer, ok := p.current(name)
		if !ok {
			return fmt.Errorf("%w: %q", ErrNoSuchPeer, name)
		}
		if !peer.Revoked {
			peer.Revoked = true
			peer.RevokedAt = p.clock().UTC()
			p.byFP[fp] = peer
		}
		out = peer
		return nil
	})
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

// NoteKeyChange records on device's live pin that a key whose IdentityHash is fp
// was offered for it and refused, once per key.
func (p *PinnedPeers) NoteKeyChange(device identity.DeviceID, fp [32]byte) error {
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

func addEvent(events []PeerEvent, e PeerEvent) []PeerEvent {
	events = append(slices.Clone(events), e)
	if len(events) > maxPeerEvents {
		events = events[len(events)-maxPeerEvents:]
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
	next.Events = addEvent(old.Events, PeerEvent{At: s.TS, Kind: EventRotated,
		Detail: identity.Fingerprint(old.Identity) + " -> " + identity.Fingerprint(s.NewPub)})
	old.SucceededAt = s.TS
	p.byFP[s.OldFP] = old
	p.byFP[newFP] = next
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
}

// PinResult says what PinPaired did.
type PinResult struct {
	Peer Peer
	// Rotated is the fingerprint of the device's key pinned before, if a valid
	// succession led from it to the new one.
	Rotated string
	// Again says the same key was pinned already and was renewed.
	Again bool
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
		if have, ok := p.byFP[newFP]; ok && have.Device != in.Device && !have.Revoked {
			return fmt.Errorf("this key is already pinned as %q (device %q)", have.Name, have.Device)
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
		// The name must be free, or belong to this device.
		for _, peer := range p.byFP {
			if peer.Name == in.Name && peer.Device != in.Device && !peer.Revoked && peer.SucceededAt.IsZero() {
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
		peer.VouchedBy = in.VouchedBy
		peer.Bundle = slices.Clone(in.Bundle)
		p.byFP[newFP] = peer
		res.Peer = clonePeer(peer)
		if dry {
			return errDryRun
		}
		return nil
	})
	if errors.Is(err, errDryRun) {
		err = nil
	}
	if refused != nil {
		// Recorded apart from the refused change, which wrote nothing.
		if nerr := p.NoteKeyChange(in.Device, identity.IdentityHash(in.Identity)); nerr != nil {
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
		p.vouches = append(p.vouches, v)
		if len(p.vouches) > maxPendingVouches {
			p.vouches = slices.Clone(p.vouches[len(p.vouches)-maxPendingVouches:])
		}
		return nil
	})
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
