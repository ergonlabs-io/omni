package inbox

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/address"
)

// A Remote body is a paired peer's words. What ParseRemote takes is a message this
// build would send itself: it marshals and parses back the same, every address part
// is one segment (so the sender can't name a device, or step out of its own), and
// its type is one that crosses devices.
func FuzzParseRemote(f *testing.F) {
	for _, env := range []Envelope{
		New("msg_9", "hello", Metadata{Type: Chat}),
		New("msg_8", "q?", Metadata{Type: Ask, Topic: "contract"}),
		New("msg_7", "a", Metadata{Type: Answer, ReplyTo: "msg_1"}),
		New("msg_6", "the spec", Metadata{Type: Share, Refs: []string{"https://example.test/a"}}),
	} {
		body, err := Remote{From: RemoteSession{Project: "shop", Session: "orders"}, To: RemoteSession{Session: "ses_b"}, Envelope: env}.Marshal()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(body)
	}
	f.Add([]byte(`{"v":1}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		r, err := ParseRemote(body)
		if err != nil {
			return
		}
		again, err := r.Marshal()
		if err != nil {
			t.Fatalf("took a body it won't send: %v", err)
		}
		r2, err := ParseRemote(again)
		if err != nil {
			t.Fatalf("its own form doesn't parse: %v", err)
		}
		a, b := mustJSON(t, r), mustJSON(t, r2)
		if a != b {
			t.Fatalf("parsed differently the second time:\n%s\n%s", a, b)
		}
		if !CrossesDevices(r.Envelope.Metadata.Type) || r.Envelope.Role != RoleAgent {
			t.Fatalf("took type %q role %q", r.Envelope.Metadata.Type, r.Envelope.Role)
		}
		for _, s := range []string{r.From.Project, r.From.Session, r.To.Project, r.To.Session} {
			if strings.ContainsAny(s, "/\\") || s == "." || s == ".." {
				t.Fatalf("took %q as one part of an address", s)
			}
		}
		from := r.From.Address("priya-mac")
		if a, err := address.Parse(from); err == nil && a.Device != "priya-mac" {
			t.Fatalf("%q names device %q", from, a.Device)
		}
	})
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
