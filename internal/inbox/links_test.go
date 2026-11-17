package inbox

import (
	"encoding/json"
	"strings"
	"testing"
)

const testLinkID = "0123456789abcdef0123456789abcdef"

func linked() Remote {
	return Remote{From: RemoteSession{Session: "frontend"}, To: RemoteSession{Session: "backend"}, Link: testLinkID, Envelope: New("msg_1", "hi", Metadata{Type: Ask, Topic: "orders"})}
}

// A link is version 6 only: no body for an older reader can carry one, and no body
// that says it is older may have one, so a link can't be dropped on the way to a
// device that would read the message as addressed to a project by name.
func TestALinkNeedsBodyVersionSix(t *testing.T) {
	r := linked()
	for v := 1; v < LinkVersion; v++ {
		if _, err := r.ForVersion(v).MarshalAt(v); err == nil {
			t.Fatalf("a link went at version %d", v)
		}
		old := r
		old.V = v
		raw, _ := json.Marshal(old)
		if _, err := ParseRemote(raw); err == nil {
			t.Fatalf("a version %d body with a link was read", v)
		}
	}
	raw, err := r.MarshalAt(LinkVersion)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseRemote(raw)
	if err != nil || got.Link != testLinkID {
		t.Fatalf("%+v %v", got, err)
	}
	if RemoteVersionFor([]uint8{1, 2, 3, 4, 5}) != 5 || RemoteVersionFor(RemoteVersions) != LinkVersion {
		t.Fatal("version negotiation")
	}
}

// Through a link, neither side's project name travels: each side has its own name
// for the other's project.
func TestALinkedBodyNamesNoProject(t *testing.T) {
	for name, edit := range map[string]func(*Remote){
		"from a project": func(r *Remote) { r.From.Project = "shop" },
		"to a project":   func(r *Remote) { r.To.Project = "orders-api" },
		"a bad link":     func(r *Remote) { r.Link = "../../etc" },
		"an upper link":  func(r *Remote) { r.Link = strings.ToUpper(testLinkID) },
		"an escalation":  func(r *Remote) { r.To.Session = "person"; r.Envelope = New("msg_2", "help", Metadata{Type: Escalate}) },
	} {
		r := linked()
		edit(&r)
		if _, err := r.Marshal(); err == nil {
			t.Errorf("%s: marshalled", name)
		}
		r.V = remoteVersion
		raw, _ := json.Marshal(r)
		if _, err := ParseRemote(raw); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestAReplyGoesBackThroughTheLink(t *testing.T) {
	in := linked()
	in.From.Project = "my-name-for-their-project" // as the receiver rewrites it for itself
	out := in.Reply()
	if out.Link != testLinkID || out.From.Project != "" || out.To.Project != "" || out.To.Session != "frontend" || out.From.Session != "backend" {
		t.Fatalf("%+v", out)
	}
	plain := Remote{From: RemoteSession{Project: "a", Session: "x"}, To: RemoteSession{Project: "b", Session: "y"}}.Reply()
	if plain.From.Project != "b" || plain.To.Project != "a" || plain.Link != "" {
		t.Fatalf("%+v", plain)
	}
}
