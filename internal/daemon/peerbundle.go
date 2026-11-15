package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// Envelope key bundles after pairing. Pairing gives each device the other's bundle,
// which is valid for identity.EnvelopeKeyLifetime (14 days). After that, nothing
// could be sealed to the peer without pairing again. So the daemon keeps its peers
// supplied:
//
//   - every bundleRefreshEvery it asks its key store for the current envelope key,
//     which makes a new one each identity.EnvelopeKeyRotation (7 days), and sends
//     its bundle (peerproto.BundleType) to each live peer not yet sent that key;
//   - when it can't open an envelope because it was sealed to a key it doesn't have,
//     it sends each live peer a NACK naming that envelope, at most once every
//     bundleNackEvery. The relay doesn't say who sent an envelope and the device can't
//     read it, so the NACK goes to every live peer; the one that sent it takes the
//     bundle in it, and the envelope itself is lost.
//
// A bundle message is a sealed, signed envelope from a live pin, carrying a NACK
// signed by the same key (peerproto.ParseNack). Nothing but the pinned key can
// change a pin's bundle.

const (
	// bundleRefreshEvery is how often the envelope key is checked for rotation, and a
	// new one sent to the peers.
	bundleRefreshEvery = time.Hour
	// bundleNackEvery bounds the NACKs sent: an envelope sealed to a key this device
	// doesn't have costs a sender nothing, and each NACK goes to every live peer.
	bundleNackEvery = 10 * time.Minute
	// bundleSendWithin is how long one peer's bundle may take to reach a relay.
	bundleSendWithin = time.Minute
)

// bundlePush is what the daemon has sent its peers of its bundle.
type bundlePush struct {
	mu       sync.Mutex
	sent     map[[32]byte]identity.KeyID // the key last sent to each peer
	nackFor  *peerproto.RelayID          // a NACK waiting to go, for that envelope
	lastNack time.Time
	wake     chan struct{} // has a value when there is something to send
}

func newBundlePush() *bundlePush {
	return &bundlePush{sent: map[[32]byte]identity.KeyID{}, wake: make(chan struct{}, 1)}
}

func (b *bundlePush) poke() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// noteUnknownKey asks for a NACK of the envelope rid.
func (p *PeerLink) noteUnknownKey(rid peerproto.RelayID) {
	b := p.bundles
	b.mu.Lock()
	if b.nackFor == nil {
		b.nackFor = &rid
	}
	b.mu.Unlock()
	b.poke()
}

// refreshBundles sends the peers this device's bundle, now, on every
// bundleRefreshEvery and whenever a NACK is asked for, until ctx ends.
func (p *PeerLink) refreshBundles(ctx context.Context) {
	// At the NACK interval too, so a NACK held back for it goes when it may.
	t := time.NewTicker(min(p.opts.bundleEvery, p.opts.nackEvery))
	defer t.Stop()
	for {
		p.pushBundles(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.bundles.wake:
		}
	}
}

// pushBundles sends the current bundle to each live peer that wasn't sent it yet,
// or to every one with a NACK when one is due.
func (p *PeerLink) pushBundles(ctx context.Context) {
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return
	}
	key, err := p.keys.Current(p.opts.now()) // makes a new one when a rotation is due
	if err != nil {
		p.logs.log(p.opts.Log, "the envelope key can't be read", "bundle", "?", 0, cleanReason(err.Error()))
		return
	}
	b := p.bundles
	var nack peerproto.RelayID
	b.mu.Lock()
	if b.nackFor != nil && time.Since(b.lastNack) >= p.opts.nackEvery {
		nack, b.nackFor, b.lastNack = *b.nackFor, nil, time.Now()
		clear(b.sent)
	}
	b.mu.Unlock()
	peers, err := s.List()
	if err != nil {
		p.logs.log(p.opts.Log, "the paired devices can't be read", "bundle", "?", 0, cleanReason(err.Error()))
		return
	}
	body, err := p.recv.Nack(nack)
	if err != nil {
		p.logs.log(p.opts.Log, "this device's bundle can't be made", "bundle", "?", 0, cleanReason(err.Error()))
		return
	}
	now := p.opts.now()
	for _, peer := range peers {
		fp := identity.IdentityHash(peer.Identity)
		b.mu.Lock()
		done := b.sent[fp] == key.ID()
		b.mu.Unlock()
		if done || !peer.Live(now) {
			continue
		}
		to, err := p.liveRecipient(peer.Name)
		if err != nil {
			// Its bundle ran out too: it sends this device its own when it can, and
			// this one is sent to it then.
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, bundleSendWithin)
		_, err = p.Send(sctx, to, peerproto.Message{Type: peerproto.BundleType, Body: body})
		cancel()
		if ctx.Err() != nil || errors.Is(err, errLinkClosed) {
			return
		}
		if err != nil {
			p.logs.log(p.opts.Log, "envelope key bundle not sent", "bundle", "?", 0, cleanReason(err.Error()))
			continue // tried again at the next refresh
		}
		b.mu.Lock()
		b.sent[fp] = key.ID()
		b.mu.Unlock()
		p.opts.Log.Info("envelope key bundle sent", "peer", peer.Name, "key_id", key.ID().String(), "nack", nack != peerproto.RelayID{})
	}
}

// takeBundle takes a peer's bundle into its pin. It is never stored in the inbox:
// it is for the daemon, not for any session.
func (p *PeerLink) takeBundle(d *peerproto.Delivered) {
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return
	}
	n, err := peerproto.ParseNack(d.Body, d.FromIdentity)
	changed := false
	if err == nil {
		changed, err = s.RefreshBundle(identity.IdentityHash(d.FromIdentity), n)
	}
	if err != nil {
		p.opts.Log.Warn("envelope key bundle not taken", "relay_id", d.RelayID.String(), "reason", cleanReason(err.Error()))
		return
	}
	if changed {
		p.opts.Log.Info("envelope key bundle taken", "relay_id", d.RelayID.String(), "key_id", n.Bundle.KeyID.String(),
			"nack", n.RelayID != peerproto.RelayID{})
	}
}
