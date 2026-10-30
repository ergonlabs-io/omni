// Package peerproto defines what omni instances exchange with each other.
package peerproto

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/identity"
)

// Envelope is a message between devices. Everything but the sender is
// encrypted, so a relay can route it without reading it.
type Envelope struct {
	From       identity.DeviceID
	Ciphertext []byte
}

// PeerTransport moves envelopes between devices. It lives here, below both
// the relay client that implements it and the inbox that uses it.
type PeerTransport interface {
	Send(ctx context.Context, to identity.DeviceID, env Envelope) error
	Recv() <-chan Envelope
}
