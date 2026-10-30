// Package tools defines the tools a native session can call.
package tools

import (
	"context"
	"encoding/json"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Tool is one capability offered to the model.
type Tool interface {
	Name() string
	// Render returns the schema for a model family, e.g. its edit format.
	Render(family string) ToolSpec
	// Classify drives retries and policy.
	Classify(input json.RawMessage) Effect
	Run(ctx context.Context, call Call, env Env) (Result, error)
}

// Effect is what running a call does to the world.
type Effect int

const (
	ReadOnly Effect = iota
	Mutating
	External
)

// ToolSpec is a tool as a model sees it.
type ToolSpec struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// Call is one request by the model to run a tool.
type Call struct {
	ID    event.ToolCallID
	Name  string
	Input json.RawMessage
}

// Result is what a tool gives back to the model.
type Result struct {
	Output  json.RawMessage
	IsError bool
}

// Env is what a tool runs against. Tools report through Sink and never touch
// the log directly.
type Env struct {
	Workspace string
	Sandbox   Sandbox
	Sink      event.Sink
	Gate      Gate
}

// Sandbox confines the commands a tool runs. A nil Sandbox in Env leaves them
// unconfined.
type Sandbox interface {
	// Confine rewrites a command before it starts. An error means the command
	// must not run. The wrapper it returns stays the process group's leader,
	// so killing the group covers everything it starts.
	Confine(cmd Command) (Command, error)
}

// Command is a process about to start. Env is the whole environment.
type Command struct {
	Argv []string
	Env  []string
	Dir  string
}

// Gate blocks until an approval is decided. The policy package implements it;
// it is declared here so tools needn't import a sibling service.
type Gate interface {
	Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error)
}
