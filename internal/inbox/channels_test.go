package inbox

import (
	"errors"
	"strings"
	"testing"
)

// A channel is a body version 5 field: no older body may carry one, and a build
// reading one refuses it below version 5 rather than read it as no channel.
func TestChannelIsV5Only(t *testing.T) {
	r := Remote{From: RemoteSession{Session: "a"}, To: RemoteSession{Session: "b"},
		Envelope: New("m", "orders v2", Metadata{Type: Notify, Topic: "orders", Channel: "web"})}
	for v := 1; v < 5; v++ {
		if _, err := r.MarshalAt(v); err == nil || !strings.Contains(err.Error(), "version 5 required") {
			t.Fatalf("v%d: %v", v, err)
		}
	}
	body, err := r.MarshalAt(5)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseRemote(body); err != nil || got.Envelope.Metadata.Channel != "web" {
		t.Fatalf("v5: %+v %v", got, err)
	}
	old := strings.Replace(string(body), `"v":5`, `"v":4`, 1)
	if _, err := ParseRemote([]byte(old)); !errors.Is(err, ErrRemoteMalformed) || !strings.Contains(err.Error(), "channel") {
		t.Fatalf("v4 with a channel: %v", err)
	}
	// Strictly per version: even an empty channel field is not a v4 body's.
	empty := strings.Replace(old, `"channel":"web"`, `"channel":""`, 1)
	if _, err := ParseRemote([]byte(empty)); !errors.Is(err, ErrRemoteMalformed) {
		t.Fatalf("v4 with an empty channel field: %v", err)
	}
}

func TestChannelOnlyForSubscribeAndNotify(t *testing.T) {
	for _, m := range []Metadata{
		{Type: Subscribe, Topic: "orders", Channel: "web"},
		{Type: Notify, Topic: "orders", Channel: "web"},
	} {
		if err := New("m", "x", m).Validate(); err != nil {
			t.Errorf("%s: %v", m.Type, err)
		}
	}
	for _, m := range []Metadata{
		{Type: Chat, Channel: "web"},
		{Type: Ask, Topic: "orders", Channel: "web"},
		{Type: Notify, Topic: "orders", Channel: "Web"},
		{Type: Notify, Topic: "orders", Channel: "#web"},
	} {
		if err := New("m", "x", m).Validate(); err == nil {
			t.Errorf("%+v taken", m)
		}
	}
	// What a model reads names the channel.
	msg := Message{From: "s", Type: string(Notify), Authority: AuthoritySession, Envelope: New("m", "x", Metadata{Type: Notify, Topic: "orders", Channel: "web"})}
	if !strings.Contains(Render(msg, "fence"), "channel: web") {
		t.Fatal("rendered without its channel")
	}
}

// A refused subscription receipt is version 5 only, says only too_many, and
// grants no paths.
func TestARefusedReceiptIsV5Only(t *testing.T) {
	receipt := func(refused string, paths ...string) Remote {
		if paths == nil {
			paths = []string{}
		}
		return Remote{From: RemoteSession{Session: "a"}, To: RemoteSession{Session: "b"},
			Envelope:     New("r", "", Metadata{Type: Subscribe, Topic: "orders", ReplyTo: "s"}),
			Subscription: &SubscriptionReceipt{Topic: "orders", Paths: paths, Refused: refused}}
	}
	body, err := receipt(ReceiptTooMany).MarshalAt(5)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseRemote(body); err != nil || got.Subscription.Refused != ReceiptTooMany {
		t.Fatalf("v5: %+v %v", got, err)
	}
	if _, err := receipt(ReceiptTooMany).MarshalAt(4); err == nil {
		t.Fatal("a refused receipt went at v4")
	}
	old := strings.Replace(string(body), `"v":5`, `"v":4`, 1)
	if _, err := ParseRemote([]byte(old)); !errors.Is(err, ErrRemoteMalformed) {
		t.Fatalf("v4 with refused: %v", err)
	}
	empty := strings.Replace(old, `"refused":"too_many"`, `"refused":""`, 1)
	if _, err := ParseRemote([]byte(empty)); !errors.Is(err, ErrRemoteMalformed) {
		t.Fatalf("v4 with an empty refused field: %v", err)
	}
	for _, bad := range []Remote{receipt("policy"), receipt(ReceiptTooMany, "orders.json")} {
		if _, err := bad.MarshalAt(5); err == nil {
			t.Errorf("%+v taken", bad.Subscription)
		}
	}
}
