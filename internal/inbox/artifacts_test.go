package inbox

import (
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
)

func TestSanitizeSharedArtifactKeepsReferenceAndHashConsistent(t *testing.T) {
	v := artifacts.Version{Key: "contract\u200b", Version: 1, Content: "visible\u200b text", SourceRef: "origin\u200b", Provenance: artifacts.Provenance{Session: "producer\u200b", Message: "message\u200b", Tainted: true}}
	v.Hash = artifacts.Hash(v.Content)
	env := New("share", "shared", Metadata{Type: Share, Refs: []string{v.Ref()}, Artifacts: []artifacts.Version{v}})
	cleaned := Sanitize(env)
	if err := cleaned.Validate(); err != nil {
		t.Fatal(err)
	}
	got := cleaned.Metadata.Artifacts[0]
	if got.Content != "visible text" || got.SourceRef != "origin" || got.Provenance.Session != "producer" || got.Provenance.Message != "message" || !got.Provenance.Tainted {
		t.Fatalf("%+v", got)
	}
	if cleaned.Metadata.Refs[0] != got.Ref() || got.Hash != artifacts.Hash(got.Content) {
		t.Fatal("cleaning broke the version reference or hash")
	}
	if env.Metadata.Refs[0] != v.Ref() || env.Metadata.Artifacts[0].Content != v.Content {
		t.Fatal("sanitizing mutated the caller's envelope")
	}
	if rendered := Render(Message{Envelope: cleaned, Type: string(Share)}, "fence"); !strings.Contains(rendered, "visible text") || !strings.Contains(rendered, "producer tainted: true") {
		t.Fatal(rendered)
	}
}

func TestRemoteArtifactShareNeedsMatchingVersionContent(t *testing.T) {
	v := artifacts.Version{Key: "contract", Version: 1, Content: "contract", Hash: artifacts.Hash("contract")}
	env := New("share", "shared", Metadata{Type: Share, Refs: []string{v.Ref()}})
	r := Remote{From: RemoteSession{Session: "producer"}, To: RemoteSession{Session: "reader"}, Envelope: env}
	if _, err := r.Marshal(); err == nil {
		t.Fatal("accepted a dangling artifact reference")
	}
	r.Envelope.Metadata.Artifacts = []artifacts.Version{v}
	data, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRemote(data); err != nil {
		t.Fatal(err)
	}
	r.Envelope.Metadata.Artifacts[0].Content = "different"
	if _, err := r.Marshal(); err == nil {
		t.Fatal("accepted a content hash mismatch")
	}
}

// Finding 1: a body for a device before C4-01 is version 1 and has none of the
// fields that device refuses; a version 1 share's artifact:// refs are only strings,
// as they were; and a version 1 body can't carry the new fields.
func TestRemoteVersionOneIsWhatOlderPeersRead(t *testing.T) {
	v := artifacts.Version{Key: "contract", Version: 1, Content: "contract", Hash: artifacts.Hash("contract")}
	share := Remote{From: RemoteSession{Session: "producer"}, To: RemoteSession{Session: "reader"},
		Envelope: New("share", "shared", Metadata{Type: Share, Refs: []string{v.Ref()}, Artifacts: []artifacts.Version{v}})}
	ask := Remote{From: RemoteSession{Session: "asker"}, To: RemoteSession{Session: "producer"},
		Envelope: New("ask", "what?", Metadata{Type: Ask, Topic: "contract", ForceFresh: true})}
	for _, r := range []Remote{share, ask} {
		if _, err := r.MarshalAt(1); err == nil {
			t.Fatal("a version 1 body carried C4 fields")
		}
		data, err := r.ForVersion(1).MarshalAt(1)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{`"force_fresh"`, `"artifact"`, `"artifacts"`, `"v":2`} {
			if strings.Contains(string(data), field) {
				t.Fatalf("an older peer would refuse %s: %s", field, data)
			}
		}
		got, err := ParseRemote(data)
		if err != nil || got.V != 1 {
			t.Fatalf("version 1 body: %+v %v", got, err)
		}
	}
	// A share from an older peer naming an artifact:// ref, with no content.
	old := `{"v":1,"from":{"session":"p"},"to":{"session":"r"},"envelope":{"messageId":"m","role":"ROLE_AGENT","parts":[{"text":"x"}],"metadata":{"type":"share","refs":["` + v.Ref() + `"]}}}`
	if _, err := ParseRemote([]byte(old)); err != nil {
		t.Fatalf("an older peer's share is refused: %v", err)
	}
	if _, err := ParseRemote([]byte(strings.Replace(old, `"type":"share"`, `"type":"ask","topic":"t","force_fresh":true`, 1))); err == nil {
		t.Fatal("a version 1 body carried force_fresh")
	}
	if RemoteVersionFor([]uint8{1}) != 1 || RemoteVersionFor([]uint8{1, 2}) != 2 || RemoteVersionFor([]uint8{1, 2, 9}) != 2 || RemoteVersionFor(nil) != 1 {
		t.Fatal("negotiation")
	}
}

// Finding 9: from another device, what an artifact says of its taint is that
// device's claim, and is never shown as fact.
func TestRemoteArtifactTaintIsNotShownAsGiven(t *testing.T) {
	answer := New("a", "the contract", Metadata{Type: Answer, ReplyTo: "q", Topic: "contract",
		Artifact: &artifacts.Receipt{Ref: "artifact://x/1", Version: 1, Provenance: artifacts.Provenance{Session: "p", Tainted: false}}})
	rendered := Render(Message{Envelope: answer, Type: string(Answer), From: "laptop/p", Authority: AuthorityPeer}, "fence")
	if strings.Contains(rendered, "tainted: false") || !strings.Contains(rendered, "it is tainted") {
		t.Fatal(rendered)
	}
	local := Render(Message{Envelope: answer, Type: string(Answer), From: "p", Authority: AuthoritySession}, "fence")
	if !strings.Contains(local, "producer tainted: false") {
		t.Fatal(local)
	}
}

// Second review, finding 2: a body version is range-checked before it is read as
// a byte, so 256, 257 and 258 aren't taken for 0, 1 and 2.
func TestRemoteVersionDoesNotWrap(t *testing.T) {
	share := `{"messageId":"m","role":"ROLE_AGENT","parts":[{"text":"x"}],"metadata":{"type":"ask","topic":"t","force_fresh":true}}`
	for _, v := range []string{"256", "257", "258", "-255", "-254"} {
		if _, err := ParseRemote([]byte(remoteJSON(v, `{"session":"p"}`, `{"session":"r"}`, goodEnvelope))); !errors.Is(err, ErrRemoteMalformed) {
			t.Errorf("version %s read: %v", v, err)
		}
		if _, err := ParseRemote([]byte(remoteJSON(v, `{"session":"p"}`, `{"session":"r"}`, share))); !errors.Is(err, ErrRemoteMalformed) {
			t.Errorf("version %s carried v2 fields: %v", v, err)
		}
	}
	r := Remote{From: RemoteSession{Session: "p"}, To: RemoteSession{Session: "r"}, Envelope: New("m", "x", Metadata{Type: Chat})}
	for _, v := range []int{0, 256, 257, 258} {
		if _, err := r.MarshalAt(v); err == nil {
			t.Errorf("marshalled at version %d", v)
		}
	}
}
