// Package tools defines the tools a native session can call.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"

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
	// Unknown says the call may have taken effect and nothing will say whether it
	// did, as with a request sent to a server that never answered.
	Unknown bool
}

// Env is what a tool runs against. Tools report through Sink and never touch
// the log directly.
type Env struct {
	Workspace string
	Sandbox   Sandbox
	Sink      event.Sink
	Gate      Gate
}

// Sandbox confines what a tool can reach. Tools refuse to work without one, so
// a session that nobody set up runs nothing, and a nil Sandbox in Env can't pass
// for a confined session. Unconfined is the explicit way to have none.
type Sandbox interface {
	// Confine rewrites a command before it starts. An error means the command
	// must not run. The wrapper it returns stays the process group's leader,
	// so killing the group covers everything it starts.
	Confine(cmd Command) (Command, error)
	// CheckRead and CheckWrite decide for a tool that does its own file access
	// in the daemon, where no sandbox can reach. A nil error allows it. The
	// path may be a symlink: the answer is about what it leads to.
	CheckRead(path string) error
	CheckWrite(path string) error
	// Explain looks at a failed command's output and says what the sandbox may
	// have refused, or nothing. It is advice for the reader: output is
	// untrusted, so nothing may act on it.
	Explain(output string) string
}

// Unconfined is a Sandbox that allows everything.
type Unconfined struct{}

func (Unconfined) Confine(cmd Command) (Command, error) { return cmd, nil }
func (Unconfined) CheckRead(string) error               { return nil }
func (Unconfined) CheckWrite(string) error              { return nil }
func (Unconfined) Explain(string) string                { return "" }

// Escalation widens what a single command may reach. It never opens the
// sandbox's floor. It is the type an approval states it in, so what a person is
// told and what a sandbox is given can't be two different things.
type Escalation = event.Escalation

const (
	EscalateNone    Escalation = ""
	EscalateNetwork            = event.EscalateNetwork
	EscalateFull               = event.EscalateFull
)

// Command is a process about to start. Env is the whole environment.
type Command struct {
	Argv []string
	Env  []string
	Dir  string
	// Escalation has been approved by the time a Sandbox sees it, and the command
	// it returns must carry the same value.
	Escalation Escalation
	// ExtraFiles are inherited from descriptor 3 up, and closed once it starts.
	ExtraFiles []*os.File
	// Cleanup, if set, runs once when the process has ended or failed to start.
	Cleanup func()
}

var errNoSandbox = errors.New("this session has no sandbox, so nothing can run")

// Gate blocks until an approval is decided. It is declared here so tools needn't
// import a sibling service. A request goes on the log before Wait, and whoever
// decides writes the decision there, so it is on the log by the time Wait returns
// and a tool never writes one.
type Gate interface {
	Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error)
}
