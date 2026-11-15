package daemon

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/peerproto"
)

// What pairing adds to the daemon's side of the relays. Pairing itself runs in the
// CLI and writes the peers store, which the daemon reads again at the next
// envelope; the daemon takes vouches in, sends them, and records key changes.

// pairStore is what the daemon needs of the peers store beyond peerproto.Peers.
// *peerproto.PinnedPeers is one.
type pairStore interface {
	ByName(name string) (peerproto.Peer, bool, error)
	AddVouch(peerproto.PendingVouch) error
	CountKeyRefusals(device identity.DeviceID, n int64) error
	List() ([]peerproto.Peer, error)
	RefreshBundle(fp [32]byte, n peerproto.Nack) (bool, error)
}

// pauseStore is a peers store with the kill switch (omni peers pause).
// *peerproto.PinnedPeers is one; a store that isn't is never paused.
type pauseStore interface {
	Paused() (since time.Time, paused bool, err error)
}

// errPaused is why an envelope is left at the relay while the switch is on.
var errPaused = errors.New("inbound peer traffic is paused")

// pausedProblem is what status says while the switch is on.
const pausedProblem = "inbound peer traffic is paused (omni peers pause): nothing from a paired device is opened until omni peers resume"

// checkPause reads the switch from the store itself, so a pause or resume by the CLI
// holds from the next envelope on, with no wait for the watcher. What it sees is
// noted, so the log and status say it once whichever of them saw it first.
func (p *PeerLink) checkPause() (bool, error) {
	s, ok := p.opts.Peers.(pauseStore)
	if !ok {
		return false, nil
	}
	since, paused, err := s.Paused()
	if err != nil {
		return false, err
	}
	p.notePause(since, paused)
	return paused, nil
}

// notePause records what the switch was seen to be, and logs a change once. A pause
// ending wakes what waits for it.
func (p *PeerLink) notePause(since time.Time, paused bool) {
	p.pauseMu.Lock()
	defer p.pauseMu.Unlock()
	switch {
	case paused && !p.paused:
		p.paused, p.pausedSince = true, since
		p.opts.Log.Warn("inbound peer traffic paused", "since", since.UTC().Format(time.RFC3339))
		// A pause cuts off remote control at once, both ways.
		go p.remote.cutAll(remoteWhyPaused)
	case !paused && p.paused:
		was := p.opts.now().Sub(p.pausedSince).Round(time.Second)
		p.paused, p.pausedSince = false, time.Time{}
		p.opts.Log.Info("inbound peer traffic resumed", "paused_for", was.String())
		close(p.resumed)
		p.resumed = make(chan struct{})
	}
}

func (p *PeerLink) isPaused() bool {
	p.pauseMu.Lock()
	defer p.pauseMu.Unlock()
	return p.paused
}

// pauseState is the switch as last seen, for status.
func (p *PeerLink) pauseState() (paused bool, since string) {
	p.pauseMu.Lock()
	defer p.pauseMu.Unlock()
	if p.paused {
		return true, p.pausedSince.UTC().Format(time.RFC3339)
	}
	return false, ""
}

// resumes is closed when a pause is next seen to end.
func (p *PeerLink) resumes() <-chan struct{} {
	p.pauseMu.Lock()
	defer p.pauseMu.Unlock()
	return p.resumed
}

// watchPause reads the switch every pauseCheck, so a pause or resume is logged and
// shows in status when no envelope is coming. Enforcement doesn't wait on it.
func (p *PeerLink) watchPause(ctx context.Context) {
	t := time.NewTicker(p.opts.pauseCheck)
	defer t.Stop()
	for {
		if _, err := p.checkPause(); err != nil {
			p.logs.log(p.opts.Log, "the peer pause switch can't be read", heldNotStored, "?", 0, cleanReason(err.Error()))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PolicyPeer says who a message from the identity key from is, for policy: the local
// name this device's person chose and the pinned key's fingerprint, both from the pin.
// What the device calls itself (FromDevice) never comes into it. ok is false when the
// key isn't pinned, or its pin isn't live.
func (p *PeerLink) PolicyPeer(from ed25519.PublicKey) (name, key string, ok bool, err error) {
	// Read at each call, so a rename or revoke by the CLI applies at once.
	peer, found, err := p.opts.Peers.Lookup(identity.IdentityHash(from))
	if err != nil || !found || !peer.Live(p.opts.now()) || peer.Name == "" {
		return "", "", false, err
	}
	return peer.Name, identity.Fingerprint(peer.Identity), true, nil
}

// keyRefusalEvery is how often refused key changes are written to the pins. Each
// is an envelope anyone holding this device's bundle can send, so they are counted
// in memory and written at most this often per device, and at Close.
const keyRefusalEvery = time.Minute

// noteKeyChange counts a refused key change, on the pin for omni peers to show.
// Nothing in such an envelope can be checked (protocol v1 names the sender's key only
// by its hash), so it raises no warning and adds nothing to the pin's history.
func (p *PeerLink) noteKeyChange(err error) {
	var kc *peerproto.KeyChangedError
	if !errors.As(err, &kc) {
		return
	}
	p.refusalMu.Lock()
	defer p.refusalMu.Unlock()
	if p.refusals == nil {
		p.refusals, p.refusalWritten = map[identity.DeviceID]int64{}, map[identity.DeviceID]time.Time{}
	}
	p.refusals[kc.Device]++
	if now := time.Now(); now.Sub(p.refusalWritten[kc.Device]) >= p.opts.keyRefusalEvery {
		p.refusalWritten[kc.Device] = now
		p.writeRefusals(kc.Device)
	}
}

// flushKeyRefusals writes every count not yet written.
func (p *PeerLink) flushKeyRefusals() {
	p.refusalMu.Lock()
	defer p.refusalMu.Unlock()
	for device := range p.refusals {
		p.writeRefusals(device)
	}
}

// writeRefusals writes device's count. Called with refusalMu held.
func (p *PeerLink) writeRefusals(device identity.DeviceID) {
	n := p.refusals[device]
	if n == 0 {
		return
	}
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return
	}
	if err := s.CountKeyRefusals(device, n); err != nil {
		p.opts.Log.Warn("counting refused key changes", "err", cleanReason(err.Error()))
		return
	}
	delete(p.refusals, device)
}

// takeVouch keeps a vouch a peer sent, waiting for this device's person to accept
// it with omni peers accept. Nothing is pinned here. One that doesn't check out is
// dropped; it is in the inbox all the same, as any message is.
func (p *PeerLink) takeVouch(d *peerproto.Delivered) {
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return
	}
	v, err := peerproto.ParseVouch(d.Body)
	if err == nil {
		err = v.Verify(d.FromIdentity, p.opts.Key.Public(), p.opts.now())
	}
	if err == nil {
		err = s.AddVouch(peerproto.PendingVouch{ID: v.ID(), Statement: d.Body, Received: p.opts.now().UTC()})
	}
	if err != nil {
		p.opts.Log.Warn("vouch not kept", "reason", cleanReason(err.Error()))
		return
	}
	p.opts.Log.Info("vouch waiting to be accepted", "id", v.ID())
}

// VouchSent is a vouch handed to a relay.
type VouchSent struct {
	ID      string
	Expires time.Time
}

// Vouch tells the paired device to that the paired device subject is this
// device's person's too. to's person still has to accept it.
func (p *PeerLink) Vouch(ctx context.Context, subject, to string) (VouchSent, error) {
	s, ok := p.opts.Peers.(pairStore)
	if !ok {
		return VouchSent{}, errors.New("this daemon's peers store can't vouch")
	}
	if subject == to {
		return VouchSent{}, errors.New("a device can't be vouched for to itself")
	}
	now := p.opts.now()
	get := func(name string) (peerproto.Peer, error) {
		peer, ok, err := s.ByName(name)
		switch {
		case err != nil:
			return peer, err
		case !ok:
			return peer, fmt.Errorf("%w: %q", peerproto.ErrNoSuchPeer, name)
		case !peer.Live(now):
			return peer, fmt.Errorf("%q is revoked or its grant has run out", name)
		}
		return peer, nil
	}
	sub, err := get(subject)
	if err != nil {
		return VouchSent{}, err
	}
	dest, err := get(to)
	if err != nil {
		return VouchSent{}, err
	}
	bundle, err := identity.ParseBundle(dest.Bundle)
	if err != nil || bundle.Verify(dest.Identity) != nil || !bundle.ValidAt(now) {
		return VouchSent{}, fmt.Errorf("no current envelope key for %q: pair it again", to)
	}
	v, err := peerproto.NewVouch(p.opts.Key, dest.Identity, sub.Identity, sub.Device, sub.Bundle, now)
	if err != nil {
		return VouchSent{}, err
	}
	_, err = p.Send(ctx, peerproto.Recipient{Identity: dest.Identity, Bundle: bundle},
		peerproto.Message{Type: peerproto.VouchType, Body: v.Marshal(), TTL: peerproto.VouchLifetime})
	if err != nil {
		return VouchSent{}, err
	}
	return VouchSent{ID: v.ID(), Expires: v.Expires}, nil
}

// peerVouching answers the API's peer.vouch through the running PeerLink.
type peerVouching struct{ link *PeerLink }

func (v peerVouching) Vouch(ctx context.Context, device, to string) (string, time.Time, error) {
	sent, err := v.link.Vouch(ctx, device, to)
	return sent.ID, sent.Expires, err
}

// vouching is what the API vouches through: nil with no running PeerLink, so the
// method says there are no relays.
func vouching(link *PeerLink) api.Peers {
	if link == nil {
		return nil
	}
	return peerVouching{link}
}
