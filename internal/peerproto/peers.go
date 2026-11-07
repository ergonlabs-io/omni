package peerproto

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// Peer is a device this one has pinned: its id and identity key.
type Peer struct {
	Device   identity.DeviceID
	Identity ed25519.PublicKey
	Revoked  bool
	// SucceededAt is set on a key the peer has replaced: what it signed before then
	// is still accepted while it may be in flight.
	SucceededAt time.Time
}

// Peers is who this device will take envelopes from. PinnedPeers is the minimal one;
// pairing (C3-05) replaces it with the store pairing writes, which has to give the
// same answers: Lookup by identity hash, and Succeed for a rotation.
type Peers interface {
	// Lookup returns the peer pinned with the identity key whose IdentityHash is fp.
	Lookup(fp [32]byte) (Peer, bool, error)
	// Succeed re-pins a peer from its old key to its new one, on a statement both
	// signed. The old key must be pinned, not revoked and not already succeeded.
	Succeed(s identity.Succession) error
}

// PinnedPeers keeps pinned peers in memory, and in a private file if it was opened
// with one. It is enough for tests and for the protocol to be used before pairing
// exists; it doesn't do pairing.
type PinnedPeers struct {
	mu    sync.Mutex
	byFP  map[[32]byte]Peer
	dir   *identity.PrivateDir
	clock func() time.Time
}

const peersFile = "pinned.json"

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
	data, err := d.ReadFile(peersFile, 16<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	var saved []savedPeer
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("%s/%s: %w", d.Path(), peersFile, err)
	}
	for _, s := range saved {
		pub, err := base64.StdEncoding.DecodeString(s.Identity)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%s/%s: bad identity key for %q", d.Path(), peersFile, s.Device)
		}
		p.byFP[identity.IdentityHash(pub)] = Peer{Device: s.Device, Identity: pub, Revoked: s.Revoked, SucceededAt: s.SucceededAt}
	}
	return p, nil
}

type savedPeer struct {
	Device      identity.DeviceID `json:"device"`
	Identity    string            `json:"identity"`
	Revoked     bool              `json:"revoked,omitempty"`
	SucceededAt time.Time         `json:"succeeded_at,omitzero"`
}

func (p *PinnedPeers) save() error {
	if p.dir == nil {
		return nil
	}
	var out []savedPeer
	for _, peer := range p.byFP {
		out = append(out, savedPeer{peer.Device, base64.StdEncoding.EncodeToString(peer.Identity), peer.Revoked, peer.SucceededAt})
	}
	slices.SortFunc(out, func(a, b savedPeer) int {
		if a.Device != b.Device {
			return compare(a.Device, b.Device)
		}
		return compare(a.Identity, b.Identity)
	})
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return p.dir.WriteFile(peersFile, data)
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

// Pin trusts pub as device's identity key.
func (p *PinnedPeers) Pin(device identity.DeviceID, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize || device == "" {
		return errors.New("pin: want a device id and a 32-byte identity key")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byFP[identity.IdentityHash(pub)] = Peer{Device: device, Identity: slices.Clone(pub)}
	return p.save()
}

// Revoke stops trusting the key whose IdentityHash is fp.
func (p *PinnedPeers) Revoke(fp [32]byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	peer, ok := p.byFP[fp]
	if !ok {
		return ErrUnknownSender
	}
	peer.Revoked = true
	p.byFP[fp] = peer
	return p.save()
}

// Lookup implements Peers.
func (p *PinnedPeers) Lookup(fp [32]byte) (Peer, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	peer, ok := p.byFP[fp]
	return peer, ok, nil
}

// Succeed implements Peers. The old key stays, marked succeeded, so what it signed
// before the statement is still accepted; it is dropped once nothing it signed can
// still be accepted.
func (p *PinnedPeers) Succeed(s identity.Succession) error {
	p.mu.Lock()
	defer p.mu.Unlock()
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
	old.SucceededAt = s.TS
	p.byFP[s.OldFP] = old
	p.byFP[newFP] = Peer{Device: old.Device, Identity: slices.Clone(s.NewPub)}
	now := p.clock()
	for fp, peer := range p.byFP {
		if !peer.SucceededAt.IsZero() && now.After(peer.SucceededAt.Add(retention+2*skew)) {
			delete(p.byFP, fp)
		}
	}
	return p.save()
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
