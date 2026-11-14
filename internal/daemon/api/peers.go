package api

import (
	"context"
	"time"
)

// PeerVouchParams has this device vouch, to the paired device To, that the paired
// device Device is its person's too. Both are this device's names for them. To's
// person still has to accept the vouch before To trusts Device.
type PeerVouchParams struct {
	Device string `json:"device"`
	To     string `json:"to"`
}

// PeerVouchResult is the vouch as sent: its id, which To's person accepts it by,
// and when it lapses if they don't.
type PeerVouchResult struct {
	ID      string `json:"id"`
	Expires string `json:"expires"` // RFC 3339
}

// Peers is the daemon's paired devices, for what has to go through its relay
// connections. Pairing, revoking and renewing don't: the CLI writes the peers
// store, and the daemon reads it again at the next envelope.
type Peers interface {
	Vouch(ctx context.Context, device, to string) (id string, expires time.Time, err error)
}

// vouchWait bounds how long peer.vouch waits for a relay to take the vouch.
const vouchWait = 30 * time.Second

func (c *call) peerVouch(p PeerVouchParams) (PeerVouchResult, error) {
	if p.Device == "" || p.To == "" {
		return PeerVouchResult{}, invalidParams("device and to are both required")
	}
	peers := c.s.cfg.Peers
	if peers == nil {
		return PeerVouchResult{}, fail(rpcServerError, CodeNotFound, "this daemon has no relay connections: list relays in omni.conf's [relay] urls and restart it")
	}
	ctx, cancel := context.WithTimeout(c.ctx, vouchWait)
	defer cancel()
	id, expires, err := peers.Vouch(ctx, p.Device, p.To)
	if err != nil {
		return PeerVouchResult{}, fail(rpcServerError, CodeInvalidParams, "%v", err)
	}
	return PeerVouchResult{ID: id, Expires: expires.UTC().Format(time.RFC3339)}, nil
}
