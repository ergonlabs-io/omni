package inbox

import (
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
