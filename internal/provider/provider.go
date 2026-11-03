// Package provider defines how a native session talks to a model API.
package provider

import (
	"context"
	"encoding/json"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Provider is one model API.
type Provider interface {
	Family() string
	// Stream sends exactly req.Body, unchanged, and yields parsed events.
	Stream(ctx context.Context, req Request) (Stream, error)
}

// OnGateway is a Provider that sends to a gateway, for a session to record which. Its
// Stream fails with KindGatewayGone, having sent nothing, once that gateway has been
// removed or a person has stopped using it.
type OnGateway interface {
	Provider
	Gateway() string
}

// Request is a model call. Body is byte-exact: an adapter never re-serialises
// it, so a hash of the prefix covers what is actually sent.
type Request struct {
	Model  string
	Body   []byte
	Thread event.ThreadID
}

// Stream is a model's response as it arrives. Every error it returns, other
// than io.EOF, is an *Error. A caller must Close it, even after io.EOF.
type Stream interface {
	Next() (StreamEvent, error) // io.EOF at the end
	Close() error
}

// StreamEvent is one parsed event of a response. See EventStart and the
// constants around it for the types and their payloads.
type StreamEvent struct {
	Type string
	Data json.RawMessage
}
