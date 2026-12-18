package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"reflect"
	"strings"

	"github.com/ergonlabs-io/omni/internal/describe"
)

// A bash call that asks to leave the sandbox is asked about once, where every call is
// authorized (loop's authorizeCall), with what the floor asks of the call itself and
// what it asks of the escalation in the one question. What that yes gives the call is
// an EscalationGrant, carried on the context the call runs with, which nothing but the
// loop puts there. It names the call, its exact input and the escalation, so it lets
// that one call skip a second ask and nothing else; a call without one is asked, as
// before (approveEscalation).

// EscalationGrant is a person's yes to one call's escalation.
type EscalationGrant struct {
	call   string
	input  [32]byte
	access Escalation
}

type grantKey struct{}

// GrantEscalation is what a person's yes to call, escalated as access, gives it.
func GrantEscalation(call Call, access Escalation) EscalationGrant {
	return EscalationGrant{call: string(call.ID), input: sha256.Sum256(call.Input), access: access}
}

// WithEscalation carries g to the call's run.
func WithEscalation(ctx context.Context, g EscalationGrant) context.Context {
	return context.WithValue(ctx, grantKey{}, g)
}

// granted says ctx carries a yes to exactly this call, input and escalation.
func granted(ctx context.Context, call Call, access Escalation) bool {
	g, ok := ctx.Value(grantKey{}).(EscalationGrant)
	return ok && access != EscalateNone && g.call == string(call.ID) && g.access == access && g.input == sha256.Sum256(call.Input)
}

// Escalated is what a bash call that asks to leave the sandbox asks for.
type Escalated struct {
	Command string
	Access  Escalation
	// Justification is the agent's reason, a model's words, which a question shows
	// apart from omni's own (event.ApprovalRequest's Justification).
	Justification string
}

// BashEscalation is a bash call's command, the escalation it asks for and why, when it
// is a command that asks for one omni knows, with a reason given. Anything else is
// false, and goes the usual way.
func BashEscalation(input json.RawMessage) (Escalated, bool) {
	var in bashInput
	if !exactKeys(input, reflect.TypeFor[bashInput]()) || decode(input, &in) != nil || in.Task != "" || in.Command == "" {
		return Escalated{}, false
	}
	// A reason of only spaces is no reason, as approveEscalation holds.
	if in.Escalate != EscalateNetwork && in.Escalate != EscalateFull || strings.TrimSpace(in.Justification) == "" {
		return Escalated{}, false
	}
	return Escalated{Command: in.Command, Access: in.Escalate, Justification: in.Justification}, true
}

// UnaskedBash says a bash call is one new command, in the foreground, that asks for
// nothing more than the sandbox gives and didn't ask for the person: the only kind
// that can run unasked. Input with a key bash doesn't know is not one.
func UnaskedBash(input json.RawMessage) bool {
	var in bashInput
	if !exactKeys(input, reflect.TypeFor[bashInput]()) || decode(input, &in) != nil {
		return false
	}
	return strings.TrimSpace(in.Command) != "" && in.Task == "" && !in.Background && in.Watch == "" && !in.TTY &&
		in.Escalate == EscalateNone && in.Justification == "" && in.Stdin == "" && in.Signal == "" && in.Offset == nil && !in.AskPerson
}

// EscalationTitle is what an escalation's question says it opens.
func EscalationTitle(access Escalation, sb Sandbox) string {
	return describe.EscalationTitle(string(access), EscalationReach(access, sb))
}

// OpenHosts opens hosts a person said yes to, marking the session first, as askEgress
// does: what comes back from them is outside content.
func OpenHosts(env Env, hosts []string) error {
	if len(hosts) == 0 {
		return nil
	}
	e, ok := env.Sandbox.(Egress)
	if !ok {
		return nil
	}
	if err := MarkTaint(env, TaintEgress(hosts...)); err != nil {
		return err
	}
	for _, h := range hosts {
		e.Answer(h, true)
	}
	return nil
}

// exactKeys says input is one JSON object whose keys are each a field of t, spelled
// exactly as its tag spells it, none twice. Go's decoder also takes "Escalate" or a
// second "command", the last winning; what a person is shown about a call reads its
// keys exactly, so a call that one could read two ways is not asked about as one.
func exactKeys(input json.RawMessage, t reflect.Type) bool {
	known := map[string]bool{}
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			known[name] = true
		}
	}
	dec := json.NewDecoder(bytes.NewReader(input))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		k, isKey := tok.(string)
		if err != nil || !isKey || !known[k] || seen[k] {
			return false
		}
		seen[k] = true
		var v json.RawMessage
		if dec.Decode(&v) != nil {
			return false
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
