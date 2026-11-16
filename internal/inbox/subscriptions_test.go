package inbox

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
)

// Paths, cancel and the subscription receipt are version 3. A build that read
// version 2 (C4-01) parses strictly, so none of them may ever reach it.
func TestSubscriptionFieldsAreV3Only(t *testing.T) {
	r := remoteOf(New("s", "", Metadata{Type: Subscribe, Topic: "orders", Paths: []string{"api/orders.json"}, Cancel: true}))
	for _, v := range []int{1, 2} {
		if _, err := r.MarshalAt(v); err == nil {
			t.Fatalf("v%d accepted subscription fields", v)
		}
		data, err := r.ForVersion(v).MarshalAt(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"paths"`) || strings.Contains(string(data), `"cancel"`) {
			t.Fatal(string(data))
		}
		if _, err := ParseRemote(data); err != nil {
			t.Fatal(err)
		}
	}
	data, err := r.MarshalAt(3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRemote(data); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{`"v":1`, `"v":2`} {
		if _, err := ParseRemote([]byte(strings.Replace(string(data), `"v":3`, old, 1))); err == nil {
			t.Fatalf("forged %s fields admitted", old)
		}
	}
	r.Envelope.Metadata.Type = Notify
	r.Envelope.Parts[0].Text = "changed"
	if _, err := r.Marshal(); err == nil {
		t.Fatal("notify carried subscribe options")
	}
}

// A version 2 build's strict parser (C4-01 fields, nothing newer) must still read
// what this build sends it for a subscribe.
func TestV2BodyForSubscribeHasOnlyV2Fields(t *testing.T) {
	r := remoteOf(New("s", "", Metadata{Type: Subscribe, Topic: "orders", Paths: []string{"api/orders.json"}}))
	r.Subscription = &SubscriptionReceipt{Topic: "orders"}
	data, err := r.ForVersion(2).MarshalAt(2)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	if _, ok := top["subscription"]; ok {
		t.Fatal("v2 body carries a subscription receipt")
	}
}

func TestReceiptNeedsV3(t *testing.T) {
	env := New("r", "", Metadata{Type: Subscribe, Topic: "orders", ReplyTo: "s"})
	r := remoteOf(env)
	r.Subscription = &SubscriptionReceipt{Topic: "orders", Paths: []string{}, ExpiresAt: time.Now()}
	if _, err := r.MarshalAt(2); err == nil {
		t.Fatal("v2 receipt accepted")
	}
	data, err := r.MarshalAt(3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRemote([]byte(strings.Replace(string(data), `"v":3`, `"v":2`, 1))); err == nil {
		t.Fatal("v2 receipt parsed")
	}
}

// The subscription store's topic bound is for subscribe and notify only. An ask,
// answer or chat with a long topic from an older build still reads.
func TestLongTopicOnlyBoundForSubscriptions(t *testing.T) {
	long := strings.Repeat("t", artifacts.SubscriptionTopicBytes+1)
	for _, m := range []Metadata{{Type: Ask, Topic: long}, {Type: Chat, Topic: long}, {Type: Answer, Topic: long, ReplyTo: "a"}} {
		if err := New("x", "hi", m).Validate(); err != nil {
			t.Fatalf("%s with long topic: %v", m.Type, err)
		}
		if _, err := ParseRemote(mustMarshal(t, remoteOf(New("x", "hi", m)), 1)); err != nil {
			t.Fatalf("v1 %s with long topic: %v", m.Type, err)
		}
	}
	for _, m := range []Metadata{{Type: Subscribe, Topic: long}, {Type: Notify, Topic: long}} {
		if err := New("x", "hi", m).Validate(); err == nil {
			t.Fatalf("%s with long topic accepted", m.Type)
		}
	}
}

func mustMarshal(t *testing.T, r Remote, v int) []byte {
	t.Helper()
	data, err := r.MarshalAt(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
