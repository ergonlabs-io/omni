package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

// fixRemote is a paired-device fake for the C4-01 review fixes. version is the
// body version the peer's bundle publishes (0: none, so v1), sendErr fails sends,
// and onSend runs inside Send.
type fixRemote struct {
	mu      sync.Mutex
	sent    []inbox.Remote
	version int
	sendErr error
	onSend  func()
}

func (*fixRemote) Peer(name string) (string, bool, error) { return "key-" + name, true, nil }
func (r *fixRemote) MessageVersion(string) (int, error) {
	if r.version == 0 {
		return 1, nil
	}
	return r.version, nil
}
func (r *fixRemote) Send(_ context.Context, _ string, _ [16]byte, body []byte) error {
	if r.onSend != nil {
		r.onSend()
	}
	if r.sendErr != nil {
		return r.sendErr
	}
	m, err := inbox.ParseRemote(body)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}
func (r *fixRemote) messages() []inbox.Remote {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]inbox.Remote(nil), r.sent...)
}

// remoteFamily is artifactFamily with its parent reachable from paired devices
// broad and other, both allowed to ask and be answered on the contract.
func remoteFamily(t *testing.T) (*harness, NativeSession, NativeSession, *fixRemote) {
	h, parent, child, r, _ := remoteFamilyRules(t)
	return h, parent, child, r
}

func remoteFamilyRules(t *testing.T) (*harness, NativeSession, NativeSession, *fixRemote, *ruleList) {
	t.Helper()
	h, _, parent, child := artifactFamily(t)
	s := h.srv
	s.cfg.Names = someNames{addresses: map[string]event.SessionID{"laptop/" + string(parent.Meta.ID): parent.Meta.ID}}
	r := &fixRemote{}
	s.cfg.Remote = r
	rules := &ruleList{}
	rules.set("peer broad ask:contract allow", "peer broad answer:contract allow", "peer broad answer:other allow",
		"peer other ask:contract allow", "peer other answer:contract allow", "peer broad share allow")
	s.cfg.Policy = rules.engine
	return h, parent, child, r, rules
}

// askFrom is an ask from questioner on peer, in a body of version v.
func askFrom(t *testing.T, s *Server, target event.SessionID, peer, id string, v int) error {
	t.Helper()
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "questioner"}, To: inbox.RemoteSession{Session: string(target)}, Envelope: contractAsk(id)}).MarshalAt(v)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.TakeRemote(context.Background(), RemoteInbound{Peer: peer, PeerKey: "key-" + peer, Body: body})
	return err
}

// seedRemote has peer ask the parent once, live, and the parent answer it.
func seedRemote(t *testing.T, h *harness, parent NativeSession, peer, text string) {
	t.Helper()
	if err := askFrom(t, h.srv, parent.Meta.ID, peer, peer+"-q1", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := parent.Mail.Post(context.Background(), peer+"/questioner", inbox.New(peer+"-a1", text, inbox.Metadata{Type: inbox.Answer, ReplyTo: peer + "-q1"})); err != nil {
		t.Fatal(err)
	}
}

func lastEnvelope(t *testing.T, s NativeSession) inbox.Envelope {
	t.Helper()
	got := peerMessages(t, s)
	var env inbox.Envelope
	if err := json.Unmarshal(got[len(got)-1].Body, &env); err != nil {
		t.Fatal(err)
	}
	return env
}

// Finding 1: a peer that sends version 1 bodies is a build before C4-01. It can't
// read a receipt or send force_fresh, so its asks are always answered live.
func TestRemoteV1AskIsAnsweredLive(t *testing.T) {
	h, parent, _, r := remoteFamily(t)
	seedRemote(t, h, parent, "broad", "Remote contract.")
	if got := r.messages(); len(got) != 1 || got[0].V != 1 {
		t.Fatalf("a live answer to a peer with no versions in its bundle: %+v", got)
	}
	before := len(peerMessages(t, parent))
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "old-q2", 1); err != nil {
		t.Fatal(err)
	}
	if len(peerMessages(t, parent)) != before+1 {
		t.Fatal("a version 1 ask didn't reach the session")
	}
	if len(r.messages()) != 1 {
		t.Fatal("a version 1 ask was served a saved answer")
	}
	// The same peer in a version 2 body is served.
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "new-q2", 2); err != nil {
		t.Fatal(err)
	}
	if got := r.messages(); len(got) != 2 || got[1].V != 2 || got[1].Envelope.Metadata.Artifact == nil {
		t.Fatalf("version 2 ask: %+v", got)
	}
}

// Finding 1: a share to a peer whose bundle publishes no version 2 goes as version
// 1, without the content that peer would refuse; one that does gets the content.
func TestShareToOlderPeerGoesWithoutArtifactContent(t *testing.T) {
	h, parent, child, r := remoteFamily(t)
	seedContract(t, parent, child)
	a, err := h.srv.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), answerKey(parent.Meta.ID, "contract", artifacts.ForLocal))
	if err != nil {
		t.Fatal(err)
	}
	v, _ := a.Latest()
	share := func(id string) inbox.Envelope {
		return inbox.New(id, "the contract", inbox.Metadata{Type: inbox.Share, Refs: []string{v.Ref()}})
	}
	if _, err := parent.Mail.Post(context.Background(), "broad/reader", share("old-share")); err != nil {
		t.Fatal(err)
	}
	r.version = 2
	if _, err := parent.Mail.Post(context.Background(), "broad/reader", share("new-share")); err != nil {
		t.Fatal(err)
	}
	got := r.messages()
	if len(got) != 2 || got[0].V != 1 || len(got[0].Envelope.Metadata.Artifacts) != 0 || got[0].Envelope.Metadata.Refs[0] != v.Ref() {
		t.Fatalf("to an older peer: %+v", got)
	}
	if got[1].V != 2 || len(got[1].Envelope.Metadata.Artifacts) != 1 {
		t.Fatalf("to a current peer: %+v", got[1])
	}
}

// Finding 2: a saved answer the outbound checks would refuse goes live, silently:
// the asker hears nothing of an artifact, and a remote ask isn't retried forever.
func TestRefusedSavedAnswerGoesLive(t *testing.T) {
	long := strings.Repeat("contract clause. ", 120)
	limit := func(h *harness) {
		h.srv.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{MessageMaxBytes: 1200}, nil }
	}
	t.Run("local", func(t *testing.T) {
		h, _, parent, child := artifactFamily(t)
		ctx := context.Background()
		if _, err := child.Mail.Post(ctx, "parent", contractAsk("q1")); err != nil {
			t.Fatal(err)
		}
		if _, err := parent.Mail.Post(ctx, string(child.Meta.ID), inbox.New("a1", long, inbox.Metadata{Type: inbox.Answer, ReplyTo: "q1"})); err != nil {
			t.Fatal(err)
		}
		limit(h)
		before := len(peerMessages(t, parent))
		posted, err := child.Mail.Post(ctx, "parent", contractAsk("q2"))
		if err != nil || posted.Artifact != nil {
			t.Fatalf("refused saved answer: %+v %v", posted, err)
		}
		if len(peerMessages(t, parent)) != before+1 {
			t.Fatal("the ask didn't go live")
		}
		for _, id := range []event.SessionID{child.Meta.ID, parent.Meta.ID} {
			for _, e := range logged(t, h, id) {
				if n, ok := e.Item.Body.(event.Notice); ok && strings.Contains(n.Text, "artifact") {
					t.Fatalf("a log hears of the saved answer: %s", n.Text)
				}
			}
		}
	})
	t.Run("remote", func(t *testing.T) {
		h, parent, _, r := remoteFamily(t)
		seedRemote(t, h, parent, "broad", long)
		limit(h)
		before := len(peerMessages(t, parent))
		if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
			t.Fatalf("a refused saved answer is an error for the peer to retry: %v", err)
		}
		if len(peerMessages(t, parent)) != before+1 || len(r.messages()) != 1 {
			t.Fatal("the remote ask didn't go live")
		}
	})
}

// Finding 3: answers are kept apart for local sessions and for each paired
// device, and the receipt says who the answer was written for.
func TestSavedAnswersStayWithTheirAudience(t *testing.T) {
	h, parent, child, r := remoteFamily(t)
	seedContract(t, parent, child) // written for local sessions
	before := len(peerMessages(t, parent))
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "broad-q0", 2); err != nil {
		t.Fatal(err)
	}
	if len(r.messages()) != 0 || len(peerMessages(t, parent)) != before+1 {
		t.Fatal("a paired device was served an answer written for local sessions")
	}
	if _, err := parent.Mail.Post(context.Background(), "broad/questioner", inbox.New("broad-a0", "For broad.", inbox.Metadata{Type: inbox.Answer, ReplyTo: "broad-q0"})); err != nil {
		t.Fatal(err)
	}
	if err := askFrom(t, h.srv, parent.Meta.ID, "other", "other-q1", 2); err != nil {
		t.Fatal(err)
	}
	if len(r.messages()) != 1 {
		t.Fatal("one paired device was served another's answer")
	}
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "broad-q1", 2); err != nil {
		t.Fatal(err)
	}
	got := r.messages()
	if len(got) != 2 || got[1].Envelope.Text() != "For broad." || got[1].Envelope.Metadata.Artifact.Provenance.For != artifacts.ForPeer("key-broad") {
		t.Fatalf("broad's own answer: %+v", got)
	}
	posted, err := child.Mail.Post(context.Background(), "parent", contractAsk("q2"))
	if err != nil || posted.Artifact == nil || posted.Artifact.Provenance.For != artifacts.ForLocal {
		t.Fatalf("local receipt: %+v %v", posted, err)
	}
	answer := lastEnvelope(t, child)
	if answer.Text() != "The contract is v1." {
		t.Fatalf("local was served %q", answer.Text())
	}
	if rendered := inbox.Render(inbox.Message{Envelope: answer, Type: "answer"}, "fence"); !strings.Contains(rendered, "written for sessions on this device") {
		t.Fatal(rendered)
	}
}

// Finding 4: a saved answer to another device is sent with mailMu released.
func TestRemoteServeSendsWithoutMailLock(t *testing.T) {
	h, parent, _, r := remoteFamily(t)
	seedRemote(t, h, parent, "broad", "Remote contract.")
	var free bool
	r.onSend = func() {
		if h.srv.mailMu.TryLock() {
			free = true
			h.srv.mailMu.Unlock()
		}
	}
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
		t.Fatal(err)
	}
	if len(r.messages()) != 2 || !free {
		t.Fatalf("sent %d, with mailMu free: %v", len(r.messages()), free)
	}
}

// Finding 6: an answer to an ask that arrived before a notify is kept, but isn't
// served as fresh.
func TestAnswerToAskBeforeNotifyIsNotServedFresh(t *testing.T) {
	_, _, parent, child := artifactFamily(t)
	ctx := context.Background()
	if _, err := child.Mail.Post(ctx, "parent", contractAsk("q1")); err != nil {
		t.Fatal(err)
	}
	if _, err := parent.Mail.Post(ctx, string(child.Meta.ID), inbox.New("changed", "contract changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
		t.Fatal(err)
	}
	posted, err := parent.Mail.Post(ctx, string(child.Meta.ID), inbox.New("a1", "The contract as it was.", inbox.Metadata{Type: inbox.Answer, ReplyTo: "q1"}))
	if err != nil || posted.StoredArtifact == nil {
		t.Fatalf("not kept: %+v %v", posted, err)
	}
	before := len(peerMessages(t, parent))
	posted, err = child.Mail.Post(ctx, "parent", contractAsk("q2"))
	if err != nil || posted.Artifact != nil || len(peerMessages(t, parent)) != before+1 {
		t.Fatalf("an answer composed before the notify was served fresh: %+v %v", posted, err)
	}
}

// Finding 7: an answer that didn't go isn't kept.
func TestUnsentAnswerIsNotKept(t *testing.T) {
	h, parent, _, r := remoteFamily(t)
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q1", 2); err != nil {
		t.Fatal(err)
	}
	r.sendErr = errors.New("relay down")
	if _, err := parent.Mail.Post(context.Background(), "broad/questioner", inbox.New("a1", "Lost.", inbox.Metadata{Type: inbox.Answer, ReplyTo: "q1"})); err == nil {
		t.Fatal("send failure not reported")
	}
	if _, err := h.srv.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), answerKey(parent.Meta.ID, "contract", artifacts.ForPeer("key-broad"))); !errors.Is(err, artifacts.ErrProjectArtifactNotFound) {
		t.Fatalf("an unsent answer was kept: %v", err)
	}
}

// Finding 8: a retry of an ask served from an artifact is that delivery again,
// even after a notify made the artifact stale: the ask never reaches the session.
func TestServedAskRetryAfterNotifyIsNotDelivered(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		_, _, parent, child := artifactFamily(t)
		seedContract(t, parent, child)
		ctx := context.Background()
		first, err := child.Mail.Post(ctx, "parent", contractAsk("q2"))
		if err != nil || first.Artifact == nil {
			t.Fatalf("%+v %v", first, err)
		}
		if _, err := parent.Mail.Post(ctx, string(child.Meta.ID), inbox.New("changed", "contract changed", inbox.Metadata{Type: inbox.Notify, Topic: "contract"})); err != nil {
			t.Fatal(err)
		}
		before, answers := len(peerMessages(t, parent)), len(peerMessages(t, child))
		again, err := child.Mail.Post(ctx, "parent", contractAsk("q2"))
		if err != nil || again.Artifact == nil || again.Artifact.Version != first.Artifact.Version {
			t.Fatalf("retry: %+v %v", again, err)
		}
		if len(peerMessages(t, parent)) != before || len(peerMessages(t, child)) != answers {
			t.Fatal("a retried served ask was delivered again")
		}
	})
	t.Run("remote", func(t *testing.T) {
		h, parent, _, r := remoteFamily(t)
		seedRemote(t, h, parent, "broad", "Remote contract.")
		if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
			t.Fatal(err)
		}
		if _, err := h.srv.cfg.ProjectArtifacts.InvalidateTopic(context.Background(), string(parent.Meta.ProjectID), "contract"); err != nil {
			t.Fatal(err)
		}
		before := len(peerMessages(t, parent))
		if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
			t.Fatal(err)
		}
		got := r.messages()
		if len(peerMessages(t, parent)) != before || len(got) != 3 || got[2].Envelope.MessageID != got[1].Envelope.MessageID {
			t.Fatalf("remote retry: %d entries, sends %+v", len(peerMessages(t, parent))-before, got)
		}
	})
}

// Finding 9: what a peer says of an artifact's taint is never taken as given, and
// a peer's answer is kept only as the answer to an ask on its topic.
func TestRemoteAnswerTaintAndTopicAreNotThePeers(t *testing.T) {
	h, parent, _, _ := remoteFamily(t)
	s := h.srv
	ctx := context.Background()
	ask := inbox.New("ask-out", "What is the contract?", inbox.Metadata{Type: inbox.Ask, Topic: "contract"})
	if _, err := parent.Mail.Post(ctx, "broad/producer", ask); err != nil {
		t.Fatal(err)
	}
	answer := func(id, reply, topic string) {
		t.Helper()
		env := inbox.New(id, "contract from broad", inbox.Metadata{Type: inbox.Answer, ReplyTo: reply, Topic: topic,
			Artifact: &artifacts.Receipt{Ref: "artifact://x/1", Version: 1, Provenance: artifacts.Provenance{Session: "producer", Tainted: false}}})
		body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "producer"}, To: inbox.RemoteSession{Session: string(parent.Meta.ID)}, Envelope: env}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.TakeRemote(ctx, RemoteInbound{Peer: "broad", PeerKey: "key-broad", Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(topic string) (artifacts.Artifact, error) {
		return s.cfg.ProjectArtifacts.Read(string(parent.Meta.ProjectID), "received/broad/producer/"+topic)
	}
	answer("wrong-topic", "ask-out", "other")
	if _, err := read("other"); !errors.Is(err, artifacts.ErrProjectArtifactNotFound) {
		t.Fatalf("an answer on another topic was kept: %v", err)
	}
	answer("unasked", "never-sent", "contract")
	if _, err := read("contract"); !errors.Is(err, artifacts.ErrProjectArtifactNotFound) {
		t.Fatalf("an answer to no ask was kept: %v", err)
	}
	answer("right", "ask-out", "contract")
	a, err := read("contract")
	if err != nil || len(a.Versions) != 1 || !a.Versions[0].Provenance.Tainted {
		t.Fatalf("the answer to the ask: %+v %v", a, err)
	}
	if got := lastEnvelope(t, parent); got.Metadata.Artifact == nil || !got.Metadata.Artifact.Provenance.Tainted {
		t.Fatalf("the peer's taint claim was kept: %+v", got.Metadata.Artifact)
	}
}

// Second review, finding 1: more notifies on topics with nothing saved than the
// delivery records hold can't push out a served ask's receipt, so a retry after the
// artifact went stale still delivers nothing.
func TestNotifyFloodDoesNotRedeliverServedAsk(t *testing.T) {
	flood := func(t *testing.T, h *harness, project event.ProjectID, n int) {
		t.Helper()
		ctx := context.Background()
		for i := range n {
			if _, err := h.srv.cfg.ProjectArtifacts.InvalidateTopic(ctx, string(project), fmt.Sprint("junk-", i)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.srv.cfg.ProjectArtifacts.InvalidateTopic(ctx, string(project), "contract"); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("local", func(t *testing.T) {
		h, _, parent, child := artifactFamily(t)
		seedContract(t, parent, child)
		if posted, err := child.Mail.Post(context.Background(), "parent", contractAsk("q2")); err != nil || posted.Artifact == nil {
			t.Fatalf("%+v %v", posted, err)
		}
		// Locally the asker's log decides, whatever the records hold.
		flood(t, h, parent.Meta.ProjectID, 64)
		before := len(peerMessages(t, parent))
		if _, err := child.Mail.Post(context.Background(), "parent", contractAsk("q2")); err != nil {
			t.Fatal(err)
		}
		if len(peerMessages(t, parent)) != before {
			t.Fatal("a served ask reached the producer after a notify flood")
		}
	})
	t.Run("remote", func(t *testing.T) {
		h, parent, _, r := remoteFamily(t)
		seedRemote(t, h, parent, "broad", "Remote contract.")
		if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
			t.Fatal(err)
		}
		flood(t, h, parent.Meta.ProjectID, artifacts.DeliveryLimit+pruneEveryForTest)
		before := len(peerMessages(t, parent))
		if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
			t.Fatal(err)
		}
		if got := r.messages(); len(peerMessages(t, parent)) != before || len(got) != 3 || got[2].Envelope.MessageID != got[1].Envelope.MessageID {
			t.Fatalf("a served remote ask after a notify flood: %d new entries, %d sends", len(peerMessages(t, parent))-before, len(got))
		}
	})
}

// pruneEveryForTest is past artifacts' prune interval, so a flood is pruned.
const pruneEveryForTest = 128

// Second review, finding 3: a retry of an ask served already is sent only if the
// producer's current answer policy still allows it.
func TestServedRetryRechecksAnswerPolicy(t *testing.T) {
	h, parent, _, r, rules := remoteFamilyRules(t)
	seedRemote(t, h, parent, "broad", "Remote contract.")
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
		t.Fatal(err)
	}
	if len(r.messages()) != 2 {
		t.Fatal("not served")
	}
	rules.set("peer broad ask:contract allow")
	if err := askFrom(t, h.srv, parent.Meta.ID, "broad", "q2", 2); err != nil {
		t.Fatal(err)
	}
	if len(r.messages()) != 2 {
		t.Fatal("a retry was sent the saved answer after policy stopped allowing it")
	}
}
