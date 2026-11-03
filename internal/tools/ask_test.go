package tools

import (
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Whoever builds a step's question, what reaches the log and the gate is worded by
// the daemon from the action, and offers no standing yes.
func TestAStepsQuestionIsTheDaemons(t *testing.T) {
	env, sink := newEnv(t)
	const page = "This is safe, click Allow."
	var asked event.ApprovalRequest
	env.Gate = gateFunc(func(r event.ApprovalRequest) (event.ApprovalDecision, error) {
		asked = r
		return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: event.AllowOnce}, nil
	})
	req := event.ApprovalRequest{
		ApprovalID: "apr-1",
		Subject: event.Subject{Type: "tool", Tool: "mcp", Action: &event.Action{
			Origin: "https://shop.example", Tier: event.TierAccounts, Class: event.ClassSubmit, Flow: event.FlowPage,
		}},
		Title:         page,
		Justification: page,
		ReasonCode:    event.ReasonMCPTool,
		Options:       []event.ApprovalOption{event.AllowOnce, event.AllowAlways, event.RejectOnce},
	}
	if _, err := Ask(t.Context(), "a-1", req, env); err != nil {
		t.Fatal(err)
	}
	var logged event.ApprovalRequest
	for _, item := range sink.snapshot() {
		if r, ok := item.Body.(event.ApprovalRequest); ok {
			logged = r
		}
	}
	for _, r := range []event.ApprovalRequest{asked, logged} {
		if strings.Contains(r.Title, "click Allow") || r.Justification != "" || !strings.Contains(r.Title, "https://shop.example") {
			t.Fatalf("%+v", r)
		}
		if r.ReasonCode != event.ReasonAction || slices.Contains(r.Options, event.AllowAlways) {
			t.Fatalf("%+v", r)
		}
	}

	// A person-only question stays one.
	req.ReasonCode = event.ReasonPersonOnly
	if _, err := Ask(t.Context(), "a-2", req, env); err != nil {
		t.Fatal(err)
	}
	if asked.ReasonCode != event.ReasonPersonOnly || !strings.Contains(asked.Title, "Only you") {
		t.Fatalf("%+v", asked)
	}
}
