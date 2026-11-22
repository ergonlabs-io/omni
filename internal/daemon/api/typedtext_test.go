package api

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// BR-44, BR-47: what a person typed into a page, and the exact addresses a step uses,
// are for the local owner alone. They are in an approval's capture, which only a
// client with the capture grant reads, and a client without it is never sent the typed
// text, in any item: the model's own copy of its response included.
func TestATypedTextGoesToTheLocalOwnerAlone(t *testing.T) {
	c := newCaptured(t)
	sessions := c.srv.cfg.SessionFiles
	exact, _ := event.Marshal([]event.ConsequenceValue{
		{Label: event.ValueTyped, Value: "hunter2"},
		{Label: event.ValueAddress, Value: "https://bank.example/r?token=BR47SECRET"},
	})
	detail, err := (&tools.CaptureStore{Root: sessions, Session: c.id}).Keep(exact)
	if err != nil {
		t.Fatal(err)
	}
	ask := approval("apr-type")
	ask.Subject.Command = `browser_type {"ref":"e1","text":"` + event.Withheld("hunter2") + `"}`
	ask.Subject.Consequence = &event.Consequence{Summary: "Type on a page", Site: "https://bank.example",
		Values: []event.ConsequenceValue{{Label: event.ValueTyped, Value: event.Withheld("hunter2")}}, Detail: &detail}
	call := `{"server":"omni.browser","tool":"browser_type","arguments":{"ref":"e1","text":"hunter2"}}`
	ownCopy := event.ModelOutput{Family: "anthropic", Items: []json.RawMessage{
		json.RawMessage(`{"type":"tool_use","id":"c9","name":"mcp","input":` + call + `}`),
		// A provider that keeps a call's arguments as a string.
		json.RawMessage(`{"type":"function_call","name":"mcp","arguments":` + mustJSON(t, call) + `}`),
	}}
	c.seed(c.id, ownCopy, ask)

	// The owner reads the exact values as it reads any capture, and the log holds none.
	got := rpc[ReadCaptureResult](t, c.owner, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: detail.SHA256})
	if !bytes.Contains(got.Data, []byte("hunter2")) || !bytes.Contains(got.Data, []byte("BR47SECRET")) {
		t.Fatalf("the owner's detail: %+v", got)
	}

	// A paired phone gets neither the text nor the capture, in any item.
	phone := c.phone()
	refused(t, phone, "session.readCapture", ReadCaptureParams{SessionID: c.id, SHA256: detail.SHA256}, CodeNotPermitted)
	read := rpc[ReadResult](t, phone, "session.read", ReadParams{SessionID: c.id})
	theirs, _ := json.Marshal(read)
	var snap SubscribeResult
	if err := phone.Call(t.Context(), "session.subscribe", SubscribeParams{SessionID: c.id, From: new(uint64)}, &snap); err != nil {
		t.Fatal(err)
	}
	more, _ := json.Marshal(snap)
	theirs = append(theirs, more...)
	// The pending question reaches the phone by approval.list and by the roster too,
	// and with the same care: its capture, and the digest that names it, are not for it.
	pending := rpc[ListApprovalsResult](t, phone, "approval.list", ListApprovalsParams{SessionID: c.id})
	if len(pending.Approvals) != 2 { // this one, and the one the fixture left
		t.Fatalf("approval.list: %+v", pending)
	}
	listed, _ := json.Marshal(pending)
	watched, _ := json.Marshal(rpc[WatchResult](t, phone, "daemon.watch", Empty{}))
	if !bytes.Contains(watched, []byte("apr-type")) {
		t.Fatalf("the roster has no pending question: %s", watched)
	}
	theirs = append(append(theirs, listed...), watched...)
	for _, secret := range []string{"hunter2", "BR47SECRET", detail.SHA256} {
		if bytes.Contains(theirs, []byte(secret)) {
			t.Errorf("the phone was sent %s: %s", secret, theirs)
		}
	}
	if !bytes.Contains(theirs, []byte("typed text withheld")) {
		t.Errorf("the phone isn't told a text was withheld: %s", theirs)
	}
}
