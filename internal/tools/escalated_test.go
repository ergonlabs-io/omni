package tools

import (
	"context"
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
