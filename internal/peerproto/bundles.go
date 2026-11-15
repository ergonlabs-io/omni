package peerproto

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// BundleType is the message a device sends its paired peers when its envelope key
// changes, and when it can't open an envelope sealed to a key it doesn't have. Its
// body is a Nack (Receiver.Nack): the device's current bundle, signed by its identity
// key, so it is checked against the pinned key twice, once as the envelope's sender
// and once as the NACK's signer. A NACK names the envelope it answers by relay id; a
// bundle sent on rotation has a zero one.
//
// Bundles are valid for identity.EnvelopeKeyLifetime and a device makes a new
// envelope key every identity.EnvelopeKeyRotation, so a peer that hears of each new
// key keeps one it can seal to without pairing again.
const BundleType = "omni.peers.bundle"

// ErrBadBundle is a bundle message that doesn't check out against the pin.
var ErrBadBundle = errors.New("bad envelope key bundle from a paired device")

// RefreshBundle takes n, a NACK the live pin whose IdentityHash is fp sent of itself,
// verified by ParseNack against that pin's key. It replaces the pin's bundle when n's
// is for the pinned device, valid now and different, and either no older than the
// pin's or a NACK: the device saying the key the pin has didn't open an envelope. It
// reports whether it changed the pin.
func (p *PinnedPeers) RefreshBundle(fp [32]byte, n Nack) (bool, error) {
	changed := false
	err := p.update(func() error {
		now := p.clock()
		peer, ok := p.byFP[fp]
		b := n.Bundle
		switch {
		case !ok || !peer.Live(now):
			return fmt.Errorf("%w: the device isn't paired, or its pin isn't live", ErrBadBundle)
		case !n.Identity.Equal(peer.Identity) || len(n.Successions) > 0:
			return fmt.Errorf("%w: it isn't signed by the pinned key", ErrBadBundle)
		case b.Verify(peer.Identity) != nil:
			return fmt.Errorf("%w: it isn't signed by the pinned key", ErrBadBundle)
		case b.Device != peer.Device:
			return fmt.Errorf("%w: it is for device %q, and the pin is %q", ErrBadBundle, b.Device, peer.Device)
		case !b.ValidAt(now):
			return fmt.Errorf("%w: it isn't valid now", ErrBadBundle)
		}
		data := b.Marshal()
		if bytes.Equal(data, peer.Bundle) {
			return errUnchanged
		}
		if have, err := identity.ParseBundle(peer.Bundle); err == nil && n.RelayID == (RelayID{}) &&
			have.Verify(peer.Identity) == nil && have.ValidAt(now) && have.NotBefore.After(b.NotBefore) {
			return errUnchanged // it came late, after a newer one
		}
		peer.Bundle = data
		p.byFP[fp] = peer
		changed = true
		return nil
	})
	return changed, err
}
