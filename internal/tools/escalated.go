package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

// BashEscalation is a bash call's command and the escalation it asks for, when it is a
// command that asks for one omni knows, with a reason given. Anything else is false,
// and goes the usual way.
func BashEscalation(input json.RawMessage) (command string, access Escalation, ok bool) {
	var in bashInput
	if decode(input, &in) != nil || in.Task != "" || in.Command == "" {
		return "", "", false
	}
	if in.Escalate != EscalateNetwork && in.Escalate != EscalateFull || in.Justification == "" {
		return "", "", false
	}
	return in.Command, in.Escalate, true
}

// EscalationTitle is what an escalation's question says it opens.
func EscalationTitle(access Escalation, sb Sandbox) string {
	return fmt.Sprintf("Run with %s access: %s", access, EscalationReach(access, sb))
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
	if err := MarkTaint(env, TaintEgress); err != nil {
		return err
	}
	for _, h := range hosts {
		e.Answer(h, true)
	}
	return nil
}
