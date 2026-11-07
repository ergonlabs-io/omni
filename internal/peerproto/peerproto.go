// Package peerproto defines what omni instances exchange with each other: envelopes
// sealed end to end between devices, so that a relay carrying them can route them by
// their outer header and read nothing else.
//
// Seal one with a Sender, open one with a Receiver. Each envelope is its own HPKE
// (RFC 9180) message to the recipient's current envelope key, with the sender's
// Ed25519 identity signature inside, a per-pair sequence number against replay, and
// a message id against duplicates. wire.go has the layout.
package peerproto

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// PeerTransport moves envelopes between devices. It lives here, below both
// the relay client that implements it and the inbox that uses it.
type PeerTransport interface {
	Send(ctx context.Context, to identity.DeviceID, env Envelope) error
	Recv() <-chan Envelope
}
