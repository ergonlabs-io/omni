package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// All session data, project state and spending are in a fake home. The held
// backend is scripted by these tests and never contacts a model.
func artifactFamily(t *testing.T) (*harness, *heldNative, NativeSession, NativeSession) {
	t.Helper()
	n := newHeldNative()
	t.Setenv("TMPDIR", "/tmp") // keep Unix socket paths below the platform limit
	home := t.TempDir()
	t.Setenv("HOME", home)
	h := &harness{t: t, home: home, socket: filepath.Join(home, "s.sock"), native: n, store: sessionlog.NewStore(filepath.Join(home, "sessions"))}
	h.tune = func(s *Server) {
		s.cfg.ProjectArtifacts = artifacts.NewProjectStore(home)
		s.cfg.Policy = func(context.Context, event.SessionMeta, []event.Entry) (policy.Engine, error) {
			return policy.New(policy.Layers{}), nil
		}
		s.cfg.Spend = breaker.OpenDay(filepath.Join(home, "spend"))
	}
	h.start()
	c := h.client("artifact-test")
	meta := h.session(c, "s")
	say(t, c, meta.ID, "go", "go")
	parent := started(t, &n.fakeNative)
	child, _ := spawned(t, n, parent, "c1")
	t.Cleanup(func() { n.release(child.Meta.ID); n.release(parent.Meta.ID) })
	return h, n, parent, child
}

func contractAsk(id string) inbox.Envelope {
	return inbox.New(id, "What is the contract?", inbox.Metadata{Type: inbox.Ask, Topic: "contract"})
}

func seedContract(t *testing.T, parent, child NativeSession) {
	t.Helper()
	ctx := context.Background()
	if _, err := child.Mail.Post(ctx, "parent", contractAsk("q1")); err != nil {
		t.Fatal(err)
	}
	// An omitted answer topic is derived from the matched ask.
	if _, err := parent.Mail.Post(ctx, string(child.Meta.ID), inbox.New("a1", "The contract is v1.", inbox.Metadata{Type: inbox.Answer, ReplyTo: "q1"})); err != nil {
		t.Fatal(err)
	}
}

func TestContractAnswerServedWithoutTurnOrLedger(t *testing.T) {
	h, _, parent, child := artifactFamily(t)
	seedContract(t, parent, child)
	before := len(logged(t, h, parent.Meta.ID))
	h.srv.now = func() time.Time { return time.Now().Add(time.Hour) }
	posted, err := child.Mail.Post(context.Background(), "parent", contractAsk("q2"))
	if err != nil {
		t.Fatal(err)
	}
	if posted.Artifact == nil || posted.Artifact.Version != 1 || posted.Artifact.AgeMS < time.Hour.Milliseconds() {
		t.Fatalf("receipt: %+v", posted)
	}
	if after := len(logged(t, h, parent.Meta.ID)); after != before {
		t.Fatalf("producer was reached: entries %d -> %d", before, after)
	}
	got := peerMessages(t, child)
	var answer inbox.Envelope
	if err := json.Unmarshal(got[len(got)-1].Body, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Metadata.ReplyTo != "q2" || answer.Text() != "The contract is v1." || answer.Metadata.Artifact == nil {
		t.Fatalf("%+v", answer)
	}
	if rendered := inbox.Render(inbox.Message{Envelope: answer, Type: "answer"}, "fence"); !strings.Contains(rendered, "served from artifact") || !strings.Contains(rendered, "version 1") || !strings.Contains(rendered, "age 1h") {
		t.Fatal(rendered)
	}
	for _, id := range []event.SessionID{parent.Meta.ID, child.Meta.ID} {
		for _, e := range logged(t, h, id) {
			if _, ok := e.Item.Body.(event.Usage); ok {
				t.Fatal("cache generated usage")
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(h.home, "spend")); !errors.Is(err, os.ErrNotExist) && (err != nil || len(entries) != 0) {
		t.Fatalf("ledger entries: %v %v", entries, err)
	}
	// A second delivery of the same ask is idempotent.
	if _, err := child.Mail.Post(context.Background(), "parent", contractAsk("q2")); err != nil {
		t.Fatal(err)
	}
	if after := len(peerMessages(t, child)); after != len(got) {
		t.Fatalf("duplicate cached answer: %d -> %d", len(got), after)
	}
}

func TestContractForceFreshAndNotifyReachSession(t *testing.T) {
	h, _, parent, child := artifactFamily(t)
	seedContract(t, parent, child)
	fresh := contractAsk("fresh")
	fresh.Metadata.ForceFresh = true
	posted, err := child.Mail.Post(context.Background(), "parent", fresh)
	if err != nil || posted.Artifact != nil {
		t.Fatalf("force fresh: %+v %v", posted, err)
	}
	if got := peerMessages(t, parent); len(got) != 2 {
		t.Fatalf("fresh didn't reach session: %+v", got)
	}
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), inbox.New("changed", "contract changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	posted, err = child.Mail.Post(context.Background(), "parent", contractAsk("after-notify"))
	if err != nil || posted.Artifact != nil {
		t.Fatalf("stale served: %+v %v", posted, err)
	}
	if got := peerMessages(t, parent); len(got) != 3 {
		t.Fatalf("invalidated ask didn't reach session: %+v", got)
	}
	a, err := h.srv.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), answerKey(parent.Meta.ID, "contract", artifacts.ForLocal))
	if err != nil || !a.Stale || len(a.Versions) != 1 {
		t.Fatalf("invalidation lost history: %+v %v", a, err)
	}
}

func TestContractArtifactKeepsTaint(t *testing.T) {
	h, _, parent, child := artifactFamily(t)
	taint(t, h, parent.Meta.ID)
	seedContract(t, parent, child)
	posted, err := child.Mail.Post(context.Background(), "parent", contractAsk("q2"))
	if err != nil || posted.Artifact == nil || !posted.Artifact.Provenance.Tainted {
		t.Fatalf("taint lost: %+v %v", posted, err)
	}
	got := peerMessages(t, child)
	if !got[len(got)-1].SenderTainted || !isTainted(t, h, child.Meta.ID) {
		t.Fatal("artifact laundered taint")
	}
}

type artifactRemote struct {
	mu   sync.Mutex
	sent []inbox.Remote
}

func (*artifactRemote) Peer(name string) (string, bool, error) { return "key-" + name, true, nil }
func (r *artifactRemote) Send(_ context.Context, _ string, _ [16]byte, body []byte) error {
	m, err := inbox.ParseRemote(body)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}
func (r *artifactRemote) messages() []inbox.Remote {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]inbox.Remote(nil), r.sent...)
}

func remoteAsk(t *testing.T, s *Server, target event.SessionID, peer, id, topic string, fresh bool) error {
	t.Helper()
	env := contractAsk(id)
	env.Metadata.Topic, env.Metadata.ForceFresh = topic, fresh
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "questioner"}, To: inbox.RemoteSession{Session: string(target)}, Envelope: env}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.TakeRemote(context.Background(), RemoteInbound{Peer: peer, PeerKey: "key-" + peer, Body: body})
	return err
}

func TestRemoteContractChecksCurrentAskerGrantBeforeLookup(t *testing.T) {
	h, _, parent, _ := artifactFamily(t)
	s := h.srv
	s.cfg.Names = someNames{addresses: map[string]event.SessionID{"laptop/" + string(parent.Meta.ID): parent.Meta.ID}}
	r := &artifactRemote{}
	s.cfg.Remote = r
	rules := &ruleList{}
	rules.set("peer broad ask:contract allow", "peer broad answer:contract allow", "peer narrow ask:public allow")
	s.cfg.Policy = rules.engine
	if err := remoteAsk(t, s, parent.Meta.ID, "broad", "remote-q1", "contract", false); err != nil {
		t.Fatal(err)
	}
	if _, err := parent.Mail.Post(context.Background(), "broad/questioner", inbox.New("remote-a1", "Remote contract.", inbox.Metadata{Type: inbox.Answer, ReplyTo: "remote-q1"})); err != nil {
		t.Fatal(err)
	}
	before := len(logged(t, h, parent.Meta.ID))
	if err := remoteAsk(t, s, parent.Meta.ID, "broad", "remote-q2", "contract", false); err != nil {
		t.Fatal(err)
	}
	if len(logged(t, h, parent.Meta.ID)) != before {
		t.Fatal("cache reached producer")
	}
	if got := r.messages(); len(got) != 2 || got[1].Envelope.Metadata.Artifact == nil || !got[1].Envelope.Metadata.Artifact.Provenance.Tainted || !got[1].SenderTainted {
		t.Fatalf("remote cache: %+v", got)
	}
	// Narrower's refusal is identical with a hit, a miss, and force_fresh.
	var refusal string
	for i, c := range []struct {
		topic string
		fresh bool
	}{{"contract", false}, {"absent", false}, {"contract", true}} {
		err := remoteAsk(t, s, parent.Meta.ID, "narrow", string(rune('a'+i)), c.topic, c.fresh)
		var denied *RemoteRefusal
		if !errors.As(err, &denied) || denied.Reason != RemotePolicy {
			t.Fatalf("narrow grant: %v", err)
		}
		if i == 0 {
			refusal = denied.Detail
		} else if denied.Detail != refusal {
			t.Fatalf("existence leak: %q vs %q", refusal, denied.Detail)
		}
	}
	// Revoking the original asker's scope also stops subsequent cache reads.
	rules.set("peer broad ask:public allow", "peer broad answer:contract allow")
	if err := remoteAsk(t, s, parent.Meta.ID, "broad", "revoked", "contract", false); err == nil {
		t.Fatal("used original asker's obsolete grant")
	}
	if len(r.messages()) != 2 {
		t.Fatal("refused ask sent an answer")
	}
	rules.set("peer broad ask:contract allow", "peer broad answer:contract allow")
	if err := remoteAsk(t, s, parent.Meta.ID, "broad", "fresh-remote", "contract", true); err != nil {
		t.Fatal(err)
	}
	if len(logged(t, h, parent.Meta.ID)) == before {
		t.Fatal("remote force_fresh didn't reach session")
	}
}

func TestShareTransfersImmutableContentIntoRecipientProject(t *testing.T) {
	h, _, parent, child := artifactFamily(t)
	seedContract(t, parent, child)
	a, err := h.srv.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), answerKey(parent.Meta.ID, "contract", artifacts.ForLocal))
	if err != nil {
		t.Fatal(err)
	}
	v, _ := a.Latest()
	ref := v.Ref()
	share := inbox.New("share1", "The contract artifact.", inbox.Metadata{Type: inbox.Share, Refs: []string{ref}})
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), share); err != nil {
		t.Fatal(err)
	}
	got := peerMessages(t, child)
	var env inbox.Envelope
	if err := json.Unmarshal(got[len(got)-1].Body, &env); err != nil {
		t.Fatal(err)
	}
	if len(env.Metadata.Artifacts) != 1 || env.Metadata.Artifacts[0].Content != v.Content {
		t.Fatalf("share lacks content: %+v", env)
	}
	imported, err := h.srv.cfg.ProjectArtifacts.Read(string(child.Meta.ProjectID), importedKey(string(parent.Meta.ID), ref))
	if err != nil {
		t.Fatal(err)
	}
	copy, ok := imported.Latest()
	if !ok || copy.Provenance.Peer != string(parent.Meta.ID) || copy.Provenance.Message != "a1" || copy.Hash != v.Hash {
		t.Fatalf("import: %+v", imported)
	}
}

func TestRemoteArtifactSharesKeepVersionsAndNotifyInvalidates(t *testing.T) {
	h, _, parent, _ := artifactFamily(t)
	s := h.srv
	s.cfg.Names = someNames{addresses: map[string]event.SessionID{"laptop/" + string(parent.Meta.ID): parent.Meta.ID}}
	rules := &ruleList{}
	rules.set("peer broad share allow", "peer broad notify:contract allow")
	s.cfg.Policy = rules.engine
	var ref string
	for i, content := range []string{"original", "updated"} {
		v := artifacts.Version{Key: "remote-contract", Topic: "contract", Version: uint64(i + 1), Content: content, Hash: artifacts.Hash(content), CreatedAt: time.Now(), Provenance: artifacts.Provenance{Session: "remote-producer", Message: "same-origin-message"}}
		ref = v.Ref()
		env := inbox.New(content, "shared contract", inbox.Metadata{Type: inbox.Share, Refs: []string{ref}, Artifacts: []artifacts.Version{v}})
		body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "producer"}, To: inbox.RemoteSession{Session: string(parent.Meta.ID)}, Envelope: env}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.TakeRemote(context.Background(), RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	key := importedKey("broad/producer", ref)
	a, err := s.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), key)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Versions) != 2 || a.Versions[1].SourceRef != ref || a.Versions[1].Content != "updated" || a.Versions[1].Provenance.Peer != "broad/producer" || !a.Versions[1].Provenance.Tainted {
		t.Fatalf("import history: %+v", a)
	}
	if !isTainted(t, h, parent.Meta.ID) {
		t.Fatal("import didn't taint recipient")
	}
	received := peerMessages(t, parent)
	var delivered inbox.Envelope
	if err := json.Unmarshal(received[len(received)-1].Body, &delivered); err != nil {
		t.Fatal(err)
	}
	own, err := s.cfg.ProjectArtifacts.Resolve(string(parent.Meta.ProjectID), delivered.Metadata.Refs[0])
	if err != nil || own.Content != "updated" || !own.Provenance.Tainted {
		t.Fatalf("received reference is not usable locally: %+v %v", own, err)
	}

	env := inbox.New("invalidate", "the contract changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "producer"}, To: inbox.RemoteSession{Session: string(parent.Meta.ID)}, Envelope: env}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TakeRemote(context.Background(), RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body}); err != nil {
		t.Fatal(err)
	}
	a, err = s.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), key)
	if err != nil || !a.Stale {
		t.Fatalf("remote notify: %+v %v", a, err)
	}
	if _, err := s.cfg.ProjectArtifacts.Resolve(string(parent.Meta.ProjectID), a.Versions[0].Ref()); err != nil {
		t.Fatal(err)
	}
}

func TestContractFreshAnswerCreatesNextVersion(t *testing.T) {
	h, _, parent, child := artifactFamily(t)
	seedContract(t, parent, child)
	fresh := contractAsk("fresh")
	fresh.Metadata.ForceFresh = true
	if _, err := child.Mail.Post(context.Background(), "parent", fresh); err != nil {
		t.Fatal(err)
	}
	bad := inbox.New("bad", "wrong contract", inbox.Metadata{Type: inbox.Answer, ReplyTo: "fresh", Topic: "other"})
	if _, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), bad); err == nil {
		t.Fatal("answer changed the question's topic")
	}
	posted, err := parent.Mail.Post(context.Background(), string(child.Meta.ID), inbox.New("a2", "new contract", inbox.Metadata{Type: inbox.Answer, ReplyTo: "fresh"}))
	if err != nil || posted.StoredArtifact == nil || posted.StoredArtifact.Version != 2 {
		t.Fatalf("new version: %+v %v", posted, err)
	}
	posted, err = child.Mail.Post(context.Background(), "parent", contractAsk("q3"))
	if err != nil || posted.Artifact == nil || posted.Artifact.Version != 2 {
		t.Fatalf("served version: %+v %v", posted, err)
	}
	a, err := h.srv.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), answerKey(parent.Meta.ID, "contract", artifacts.ForLocal))
	if err != nil || len(a.Versions) != 2 {
		t.Fatalf("history: %+v %v", a, err)
	}
	// A reused message ID cannot switch the cached response to another contract.
	changed := contractAsk("q3")
	changed.Parts[0].Text = "different text under the same ID"
	if _, err := child.Mail.Post(context.Background(), "parent", changed); err == nil {
		t.Fatal("changed retry reused a receipt")
	}
}

func TestContractCacheUsesDeliveryBudgets(t *testing.T) {
	for _, cap := range []string{"messages", "hops"} {
		t.Run(cap, func(t *testing.T) {
			h, _, parent, child := artifactFamily(t)
			seedContract(t, parent, child)
			h.srv.cfg.Budget = func(event.ProjectID) (Budget, error) {
				if cap == "hops" {
					return Budget{MessageMaxHops: 1}, nil
				}
				return Budget{ChannelDayMessages: 3}, nil
			}
			_, err := child.Mail.Post(context.Background(), "parent", contractAsk("over-budget"))
			if err == nil || !strings.Contains(err.Error(), "budget") {
				t.Fatalf("cache bypassed %s budget: %v", cap, err)
			}
			if got := peerMessages(t, child); len(got) != 1 {
				t.Fatalf("over-budget cached answer was delivered: %+v", got)
			}
		})
	}
}

func TestRemoteShareArtifactContentNotice(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("version%d", version), func(t *testing.T) {
			h, parent, child, remote := remoteFamily(t)
			remote.version = version
			seedContract(t, parent, child)
			a, err := h.srv.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), answerKey(parent.Meta.ID, "contract", artifacts.ForLocal))
			if err != nil {
				t.Fatal(err)
			}
			v, _ := a.Latest()
			share := inbox.New("share-notice", "The contract artifact.", inbox.Metadata{Type: inbox.Share, Refs: []string{v.Ref()}})
			posted, err := parent.Mail.Post(context.Background(), "broad/questioner", share)
			if err != nil {
				t.Fatal(err)
			}
			if version == 1 {
				want := "Only the artifact reference was sent to broad because its older omni cannot receive artifact content; update omni on broad to receive the content."
				if posted.ArtifactContentNotice != want {
					t.Fatalf("notice: %q", posted.ArtifactContentNotice)
				}
			} else if posted.ArtifactContentNotice != "" {
				t.Fatalf("unexpected notice: %q", posted.ArtifactContentNotice)
			}
			got := remote.messages()
			if len(got) != 1 || got[0].V != version || len(got[0].Envelope.Metadata.Refs) != 1 || got[0].Envelope.Metadata.Refs[0] != v.Ref() {
				t.Fatalf("reference not sent: %+v", got)
			}
			payload := got[0].Envelope.Metadata.Artifacts
			if version == 1 && len(payload) != 0 {
				t.Fatalf("v1 received content: %+v", payload)
			}
			if version == 2 && (len(payload) != 1 || payload[0].Content != v.Content) {
				t.Fatalf("v2 lost content: %+v", payload)
			}
			// References without artifact content need no notice even on v1.
			plain := inbox.New("plain-share", "A link.", inbox.Metadata{Type: inbox.Share, Refs: []string{"https://example.test/spec"}})
			posted, err = parent.Mail.Post(context.Background(), "broad/questioner", plain)
			if err != nil || posted.ArtifactContentNotice != "" {
				t.Fatalf("plain reference: %+v, %v", posted, err)
			}
			posted, err = parent.Mail.Post(context.Background(), string(child.Meta.ID), share)
			if err != nil || posted.ArtifactContentNotice != "" {
				t.Fatalf("local share: %+v, %v", posted, err)
			}
		})
	}
}
