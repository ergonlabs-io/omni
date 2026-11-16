package inbox

import (
	"strings"
	"testing"
)

func TestSubscriptionFieldsAreV2Only(t *testing.T) {
	r := remoteOf(New("s", "", Metadata{Type: Subscribe, Topic: "orders", Paths: []string{"api/orders.json"}, Cancel: true}))
	if _, err := r.MarshalAt(1); err == nil {
		t.Fatal("v1 accepted subscription fields")
	}
	data, err := r.ForVersion(1).MarshalAt(1)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"paths"`) || strings.Contains(string(data), `"cancel"`) {
		t.Fatal(string(data))
	}
	if _, err := ParseRemote(data); err != nil {
		t.Fatal(err)
	}
	data, err = r.MarshalAt(2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRemote(data); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRemote([]byte(strings.Replace(string(data), `"v":2`, `"v":1`, 1))); err == nil {
		t.Fatal("forged v1 fields admitted")
	}
	r.Envelope.Metadata.Type = Notify
	r.Envelope.Parts[0].Text = "changed"
	if _, err := r.Marshal(); err == nil {
		t.Fatal("notify carried subscribe options")
	}
}
