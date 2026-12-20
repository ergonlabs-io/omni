package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Proposal is what a person has to agree to before a call of an own server can run.
// Everything in it is the daemon's to word: the tool's arguments are a model's, and
// Command is the part of them it wants shown as they are.
type Proposal struct {
	Title   string
	Command string
	// Schedule is a schedule's terms in omni's words, for its ask's plain line.
	Schedule *event.ScheduleTerms
}

// Own is a server of the daemon's own, in the daemon, for one session. It has no
// process, socket or secret, and a model reaches it as it does any other server, so it
// takes no ninth tool. A rule or a person's omni.conf can narrow one. Only the daemon
// makes one, so no file can name it, and an approval here doesn't come through approve:
// what a call asks for can be worth more than a name can say, so a person sees that
// call, each time, and "always" isn't on offer.
type Own struct {
	// Open is a new connection to it.
	Open func() sdk.Transport
	// Vet looks at a call before anyone is asked. An error goes back to the model, and
	// a nil Proposal says it needs nobody.
	Vet func(ctx context.Context, tool string, args json.RawMessage) (*Proposal, error)
	// Approved says a call may go ahead, and who said so, which is empty if Vet needed
	// nobody. It comes down no wire and through nothing a model can write: the call
	// that follows carries the same call ID as its progress token.
	Approved func(call event.ToolCallID, tool string, args json.RawMessage, by string)
	// Quotes reports whether anything it has answered with held words that aren't omni's
	// own, such as a prompt a session wrote. Its definitions and everything else it says
	// are omni's fixed text and values it checked, which are no outside content, so
	// until this says yes they don't taint the session. It is asked after each answer,
	// and comes down no wire. Nil means everything taints.
	Quotes func() bool
	// Memory says what a call does to a project's notes, as policy's memory fact reads
	// (write:project), or nothing for a server that isn't the memory server. It is the
	// daemon's own word from what it knows of the call, and comes down no wire. A
	// call of the memory server it has no word for is refused by policy.
	Memory func(ctx context.Context, tool string, args json.RawMessage) string
	// Holds says a call answers the taint floor's ask by holding what it would do until
	// a person has seen it, as a note from a session that holds outside content is held
	// as pending: nobody is asked now, and nothing takes effect until somebody accepts.
	// It is only asked when the ask is the floor's own. A rule that asks is a person's.
	Holds func(tool string) bool
	// Doing is what a call of a tool is, in plain words, as its row says: "Setting up a
	// schedule", not "mcp omni.schedule schedule_create". "" for a tool it has no words
	// for, whose row then keeps the call's own name.
	Doing func(tool string) string
}

// OwnServer is a server of the daemon's own, as a session has it.
func OwnServer(name string, own *Own) Server {
	return Server{Name: name, own: own, dial: own.Open}
}

// approveOwn is the only gate on a call of an own server. A rule can stop one or ask
// about one. It can't answer for a person, whatever it says: a call that needs one
// gets one, even with a rule that allows it.
func (m *Servers) approveOwn(ctx context.Context, call tools.Call, s *server, def toolDef, in input, env tools.Env) error {
	key := in.Server + "/" + def.Name
	query := policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: "mcp:" + key}, Server: s.policyOrigin()}
	if s.own.Memory != nil {
		query.Memory = s.own.Memory(ctx, def.Name, in.Arguments)
	}
	verdict, err := env.Check(ctx, query)
	if err != nil {
		return err
	}
	if verdict.Decision == policy.Ask && verdict.TaintGate() && s.own.Holds != nil && s.own.Holds(def.Name) {
		verdict.Decision = policy.Allow
	}
	if verdict.Decision != policy.Allow && !verdict.Decision.Asks() {
		return refused("local policy does not allow the call to %s (%s)", def.Name, verdict.Source)
	}
	proposal, err := s.own.Vet(ctx, def.Name, in.Arguments)
	if err != nil {
		return refused("%s", err.Error())
	}
	if proposal == nil && verdict.Decision.Asks() && verdict.Rule != "" {
		proposal = &Proposal{Title: fmt.Sprintf("Local policy asks before this session uses %s (%s).", def.Name, verdict.Source), Command: string(in.Arguments)}
	}
	by := ""
	if proposal != nil {
		req := event.ApprovalRequest{
			ApprovalID:    event.ApprovalID("apr-" + call.ID),
			ToolCallID:    call.ID,
			Subject:       event.Subject{Type: "tool", Tool: "mcp", Command: proposal.Command, Schedule: proposal.Schedule},
			Title:         proposal.Title,
			ReasonCode:    event.ReasonSchedule,
			Justification: in.Justification,
			Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		}
		if verdict.Decision == policy.Person {
			req.ReasonCode = event.ReasonPersonOnly
		}
		decision, err := ask(ctx, event.ItemID(call.ID+"-approval"), req, env)
		if err != nil {
			return err
		}
		if decision.Decision != event.AllowOnce {
			return refused("%s was not approved, so it did not happen.%s", def.Name, decision.Said())
		}
		by = decision.By
	}
	s.own.Approved(call.ID, def.Name, in.Arguments, by)
	return nil
}
