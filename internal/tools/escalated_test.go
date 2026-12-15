package tools

import (
	"context"
	"encoding/json"
	"testing"
)

// A grant is for one call, its exact input and its escalation, and nothing else.
func TestAGrantIsForOneCallAlone(t *testing.T) {
	call := Call{ID: "c1", Input: []byte(`{"command":"ls","escalate":"network","justification":"x"}`)}
	ctx := WithEscalation(context.Background(), GrantEscalation(call, EscalateNetwork))
	if !granted(ctx, call, EscalateNetwork) {
		t.Fatal("the grant didn't reach its own call")
	}
	other := call
	other.Input = []byte(`{"command":"rm -rf x","escalate":"network","justification":"x"}`)
	renamed := call
	renamed.ID = "c2"
	for _, c := range []struct {
		call   Call
		access Escalation
	}{{other, EscalateNetwork}, {renamed, EscalateNetwork}, {call, EscalateFull}, {call, EscalateNone}} {
		if granted(ctx, c.call, c.access) {
			t.Errorf("a grant reached %s %s %s", c.call.ID, c.call.Input, c.access)
		}
	}
	if granted(context.Background(), call, EscalateNetwork) {
		t.Fatal("granted with no grant")
	}
}

// Go's decoder takes "Escalate" for escalate and the last of two "command"s; a call
// that reads two ways is not asked about as one that leaves the sandbox.
func TestAnEscalationIsSpelledExactly(t *testing.T) {
	if e, ok := BashEscalation(json.RawMessage(`{"command":"ls","escalate":"network","justification":"x","timeout_ms":5}`)); !ok || e != (Escalated{Command: "ls", Access: EscalateNetwork, Justification: "x"}) {
		t.Fatalf("a plain escalation was refused: %+v", e)
	}
	for _, in := range []string{
		`{"command":"ls","Escalate":"network","justification":"x"}`,
		`{"command":"ls","eſcalate":"network","justification":"x"}`,
		`{"command":"ls","command":"rm -rf x","escalate":"network","justification":"x"}`,
		`{"command":"ls","escalate":"network","justification":"x","justification":"y"}`,
		`{"command":"ls","escalate":"network","justification":"x","extra":1}`,
		`{"command":"ls","escalate":"network","justification":"x"} {}`,
		`{"command":"ls","escalate":"network","justification":" \n"}`,
	} {
		if _, ok := BashEscalation(json.RawMessage(in)); ok {
			t.Errorf("taken as an escalation: %s", in)
		}
	}
}
