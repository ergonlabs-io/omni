// Package policy decides what a session may do. It is deterministic code, so
// a model can't talk its way past it.
package policy

import (
	"context"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Decision is an engine's verdict on a Query.
type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	Deny  Decision = "deny"
)

// Query is something a session wants to do.
type Query struct {
	Session event.SessionID
	Subject event.Subject
}

// Engine evaluates queries against policy.
type Engine interface {
	Check(ctx context.Context, q Query) (Decision, error)
}

// Gate resolves an Ask.
type Gate interface {
	// Wait blocks until an ask is decided by any client, or ctx ends.
	Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error)
}
