package loop

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A notify to #name is scoped to that channel and put to no single rule: the
// daemon checks it per subscriber. Nothing else goes to a channel.
func TestPrepareMessageToAChannel(t *testing.T) {
	ctx := context.Background()
	mail := &fakeMail{}
	prepare := func(in MessageInput) (inbox.Envelope, Peer, error) {
		raw, _ := json.Marshal(in)
		return PrepareMessage(ctx, mail, "ses_me", tools.Call{ID: "call", Input: raw}, in, tools.Env{})
	}
	env, peer, err := prepare(MessageInput{To: "#web", Type: inbox.Notify, Topic: "orders", Text: "v2"})
	if err != nil || env.Metadata.Channel != "web" || peer.ID != "#web" {
		t.Fatalf("notify: %+v %+v %v", env.Metadata, peer, err)
	}
	for name, in := range map[string]MessageInput{
		"chat":       {To: "#web", Type: inbox.Chat, Text: "hi"},
		"subscribe":  {To: "#web", Type: inbox.Subscribe, Topic: "orders"},
		"urgent":     {To: "#web", Type: inbox.Notify, Topic: "orders", Text: "v2", Urgent: true},
		"mismatch":   {To: "#web", Type: inbox.Notify, Topic: "orders", Text: "v2", Channel: "mobile"},
		"bad name":   {To: "#Web", Type: inbox.Notify, Topic: "orders", Text: "v2"},
		"no channel": {To: "#", Type: inbox.Notify, Topic: "orders", Text: "v2"},
	} {
		if _, _, err := prepare(in); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}
