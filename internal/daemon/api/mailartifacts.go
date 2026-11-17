package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// answerKey is a producer's saved answer on a topic for one audience: its own
// device's sessions (artifacts.ForLocal), or one paired device (artifacts.ForPeer).
// An answer written for one is never served to another.
func answerKey(session event.SessionID, topic, audience string) string {
	data, _ := json.Marshal([]string{"answer", string(session), audience, topic})
	return string(data)
}

// AnswerTopic lets every message front authorize the actual question's scope.
func (n *nest) AnswerTopic(ctx context.Context, asker event.SessionID, reply string) (string, error) {
	env := inbox.Envelope{Metadata: inbox.Metadata{ReplyTo: reply}}
	_, err := n.s.answerTopic(ctx, n.id, asker, &env)
	return env.Metadata.Topic, err
}

// answerTopic derives the contract from the actual ask, not an answer's claim, and
// says when the ask arrived.
func (s *Server) answerTopic(ctx context.Context, session, asker event.SessionID, env *inbox.Envelope) (time.Time, error) {
	entries, err := s.cfg.Sessions.Peek(ctx, session, 0)
	if err != nil {
		return time.Time{}, err
	}
	q, at, ok := inbox.QuestionAt(entries, asker, env.Metadata.ReplyTo)
	if !ok {
		return time.Time{}, fmt.Errorf("%s asked this session no question %q", asker, env.Metadata.ReplyTo)
	}
	if env.Metadata.Topic != "" && env.Metadata.Topic != q.Metadata.Topic {
		return time.Time{}, errors.New("answer topic differs from the original ask")
	}
	env.Metadata.Topic = q.Metadata.Topic
	return at, nil
}

// prepareShare resolves immutable references in the sender's own project. A model
// can name a version, but cannot manufacture its content or provenance.
func (s *Server) prepareShare(meta event.SessionMeta, env *inbox.Envelope) error {
	env.Metadata.Artifact, env.Metadata.Artifacts = nil, nil
	if env.Metadata.Type != inbox.Share {
		return nil
	}
	for _, ref := range env.Metadata.Refs {
		if !strings.HasPrefix(ref, "artifact://") {
			continue
		}
		if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" {
			return errors.New("project artifacts are unavailable")
		}
		v, err := s.cfg.ProjectArtifacts.Resolve(string(meta.ProjectID), ref)
		if err != nil {
			return err
		}
		env.Metadata.Artifacts = append(env.Metadata.Artifacts, v)
	}
	return nil
}

// keepAnswer saves an answer that has been delivered, under mailMu, for the
// audience it was written for. askedAt is when its question arrived: an answer to
// one asked before the topic's latest invalidation doesn't make it fresh again.
// Saving is the cache's, not the delivery's: a failure is logged, and the answer
// has gone all the same.
func (s *Server) keepAnswer(ctx context.Context, meta event.SessionMeta, env inbox.Envelope, tainted bool, audience string, askedAt time.Time) *artifacts.Version {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || env.Metadata.Type != inbox.Answer || env.Metadata.Topic == "" {
		return nil
	}
	v, err := s.cfg.ProjectArtifacts.Append(ctx, string(meta.ProjectID), answerKey(answerProducer(meta), env.Metadata.Topic, audience), artifacts.Version{
		Topic: env.Metadata.Topic, Content: env.Text(), Refs: env.Metadata.Refs, CreatedAt: s.now(), AskedAt: askedAt,
		Provenance: artifacts.Provenance{Session: string(meta.ID), Message: env.MessageID, For: audience, Tainted: tainted},
	})
	if err != nil {
		s.logf("answer %s from %s delivered and not saved: %v", env.MessageID, meta.ID, err)
		return nil
	}
	return &v
}

// keepReceived saves a delivered answer in its recipient's project, so it can be
// shared on. askedAt is when the question went.
func (s *Server) keepReceived(ctx context.Context, meta event.SessionMeta, env inbox.Envelope, from string, tainted bool, askedAt time.Time) {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || env.Metadata.Type != inbox.Answer || env.Metadata.Topic == "" {
		return
	}
	_, err := s.cfg.ProjectArtifacts.Append(ctx, string(meta.ProjectID), "received/"+from+"/"+env.Metadata.Topic, artifacts.Version{
		Topic: env.Metadata.Topic, Content: env.Text(), Refs: env.Metadata.Refs, CreatedAt: s.now(), AskedAt: askedAt,
		Provenance: artifacts.Provenance{Session: from, Message: env.MessageID, Peer: from, Tainted: tainted},
	})
	if err != nil {
		s.logf("answer %s from %s delivered and not saved: %v", env.MessageID, from, err)
	}
}

// takeArtifacts imports shared versions into the recipient's project, recording
// the peer from the authenticated route, and applies a notify there. Both happen
// before delivery: a share's refs are rewritten to the imports, and a notify fails
// closed. Remote content is tainted regardless of its claims.
func (s *Server) takeArtifacts(ctx context.Context, meta event.SessionMeta, env *inbox.Envelope, peer string, tainted bool) error {
	store := s.cfg.ProjectArtifacts
	if store == nil || meta.ProjectID == "" {
		return nil
	}
	if env.Metadata.Type == inbox.Notify {
		return s.invalidate(ctx, meta, env.Metadata.Topic)
	}
	if env.Metadata.Type != inbox.Share {
		return nil
	}
	env.Metadata.Artifacts = slices.Clone(env.Metadata.Artifacts)
	env.Metadata.Refs = slices.Clone(env.Metadata.Refs)
	for i, v := range env.Metadata.Artifacts {
		v.Provenance.Peer = peer
		v.Provenance.Tainted = v.Provenance.Tainted || tainted
		// Retain the origin version as well as the local import's own version.
		sourceRef := v.Ref()
		key := importedKey(peer, sourceRef)
		v.SourceRef = sourceRef
		imported, err := store.Append(ctx, string(meta.ProjectID), key, v)
		if err != nil {
			return err
		}
		env.Metadata.Artifacts[i] = imported
		for j, ref := range env.Metadata.Refs {
			if ref == sourceRef {
				env.Metadata.Refs[j] = imported.Ref()
			}
		}
	}
	return nil
}

func (s *Server) invalidateSent(ctx context.Context, meta event.SessionMeta, env inbox.Envelope) error {
	if env.Metadata.Type != inbox.Notify || s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" {
		return nil
	}
	return s.invalidate(ctx, meta, env.Metadata.Topic)
}

// invalidate marks a topic stale in meta's project. An artifact file that can't be
// read is skipped and logged, so it can't stop the rest.
func (s *Server) invalidate(ctx context.Context, meta event.SessionMeta, topic string) error {
	skipped, err := s.cfg.ProjectArtifacts.InvalidateTopic(ctx, string(meta.ProjectID), topic)
	if len(skipped) > 0 {
		s.logf("notify in project %s skipped artifact files it couldn't read: %s", meta.ProjectID, strings.Join(skipped, ", "))
	}
	return err
}

func (s *Server) cachedAnswer(meta event.SessionMeta, env inbox.Envelope, audience string) (artifacts.Version, bool, error) {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || env.Metadata.Type != inbox.Ask || env.Metadata.Topic == "" || env.Metadata.ForceFresh {
		return artifacts.Version{}, false, nil
	}
	a, err := s.cfg.ProjectArtifacts.Read(string(meta.ProjectID), answerKey(meta.ID, env.Metadata.Topic, audience))
	if errors.Is(err, artifacts.ErrProjectArtifactNotFound) {
		return artifacts.Version{}, false, nil
	}
	if err != nil {
		return artifacts.Version{}, false, err
	}
	v, ok := a.Latest()
	return v, ok, nil
}

// messageVerdict is the same query a live message's front makes. An automatic
// answer can use only an unconditional allow; approval or budget goes live.
func (s *Server) messageVerdict(ctx context.Context, meta event.SessionMeta, view *fold, peer, key string, link *policy.Link, kind inbox.Type, topic string, tainted bool) (policy.Verdict, error) {
	if s.cfg.Policy == nil {
		return policy.Verdict{Decision: policy.Ask}, nil
	}
	engine, err := s.cfg.Policy(ctx, meta, view.grants)
	if err != nil {
		return policy.Verdict{}, err
	}
	return engine.Check(ctx, policy.Query{Session: meta.ID,
		Subject: event.Subject{Type: policy.SubjectMessage, Tool: "message"}, Peer: peer, PeerKey: key, Link: link,
		Scope: policy.MessageScope(string(kind), topic), Tainted: tainted, TaintedBy: view.taintedBy,
	})
}

// servedLocally finds an ask this asker already had answered from an artifact, so
// a retry gets the same receipt and the ask is never delivered as well, even once
// the artifact has gone stale. The asker's log decides: only the daemon puts an
// answer with a receipt there, and it outlasts any delivery record. When the
// record is still kept, the same ID with other contents is refused, as a live
// retry's would be.
func (s *Server) servedLocally(ctx context.Context, asker, producer *live, producerMeta event.SessionMeta, ask inbox.Envelope) (*artifacts.Receipt, bool, error) {
	if ask.Metadata.Type != inbox.Ask || ask.Metadata.Topic == "" || s.cfg.ProjectArtifacts == nil || producerMeta.ProjectID == "" {
		return nil, false, nil
	}
	entries, err := s.cfg.Sessions.Peek(ctx, asker.id, 0)
	if err != nil {
		return nil, false, err
	}
	var receipt *artifacts.Receipt
	for _, e := range entries {
		p, ok := e.Item.Body.(event.PeerMessage)
		if !ok || p.From != string(producer.id) || p.Type != string(inbox.Answer) {
			continue
		}
		var answer inbox.Envelope
		if json.Unmarshal(p.Body, &answer) == nil && answer.Metadata.ReplyTo == ask.MessageID && answer.Metadata.Artifact != nil {
			receipt = answer.Metadata.Artifact
			break
		}
	}
	if receipt == nil {
		return nil, false, nil
	}
	if _, _, err := s.savedDelivery(producerMeta, artifacts.ForLocal, string(asker.id), ask); err != nil {
		return nil, false, err
	}
	return receipt, true, nil
}

// serveLocal runs after the ask's checks and under mailMu. The producer never
// receives a pending ask, so there is no turn, model call, or ledger row for it.
// Once there is a saved answer, anything that stops serving it sends the ask to
// the session instead, as if there were none: the asker learns nothing of an
// artifact it wasn't given.
func (s *Server) serveLocal(ctx context.Context, asker, producer *live, askerMeta, producerMeta event.SessionMeta, r reached, ask inbox.Envelope) (loop.Posted, bool, error) {
	if ask.Metadata.Type != inbox.Ask || ask.Metadata.Topic == "" || s.cfg.ProjectArtifacts == nil {
		return loop.Posted{}, false, nil
	}
	v, err := s.messageVerdict(ctx, askerMeta, asker.w.view(), r.peer, "", nil, inbox.Ask, ask.Metadata.Topic, asker.w.view().tainted)
	if err != nil {
		return loop.Posted{}, false, err
	}
	if v.Decision == policy.Deny {
		return loop.Posted{}, false, final(errors.New("message refused: " + remotePolicyWords(v)))
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return loop.Posted{}, false, nil
	}
	value, ok, err := s.cachedAnswer(producerMeta, ask, artifacts.ForLocal)
	if err != nil {
		s.logf("saved answer for %s not read, so the ask goes to it: %v", producer.id, err)
		return loop.Posted{}, false, nil
	}
	if !ok {
		return loop.Posted{}, false, nil
	}
	goLive := func(why string, err error) (loop.Posted, bool, error) {
		if err != nil {
			s.logf("saved answer for %s not served (%s), so the ask goes to it: %v", producer.id, why, err)
		}
		return loop.Posted{}, false, nil
	}
	back, err := s.route(ctx, producerMeta, producer.w.view().children, string(asker.id))
	if err != nil {
		return goLive("route", err)
	}
	tainted := value.Provenance.Tainted || producer.w.view().tainted
	v, err = s.messageVerdict(ctx, producerMeta, producer.w.view(), back.peer, "", nil, inbox.Answer, ask.Metadata.Topic, tainted)
	if err != nil {
		return goLive("policy", err)
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return goLive("policy", nil)
	}
	env, err := s.deliveryEnvelope(ctx, producerMeta, artifacts.ForLocal, string(asker.id), ask, value)
	if err != nil {
		return goLive("receipt", err)
	}
	tainted = env.Metadata.Artifact.Provenance.Tainted || producer.w.view().tainted
	// The asker may not be able to read what the answer names, or take its size.
	// That is the producer's to deal with live, not the asker's to hear of here.
	if reason, err := s.outboundRefusal(producer, producerMeta, askerMeta, asker.w.view(), env); err != nil || reason != "" {
		return goLive("outbound", err)
	}
	checked, err := s.checkOutbound(ctx, producer, producerMeta, askerMeta, asker.w.view(), env)
	if err != nil {
		return loop.Posted{}, false, err
	}
	body, err := json.Marshal(checked.env)
	if err != nil {
		return loop.Posted{}, false, err
	}
	askBody, err := json.Marshal(ask)
	if err != nil {
		return loop.Posted{}, false, err
	}
	askHop, err := s.admitMail(ctx, asker, producer, ask, askBody)
	if err != nil {
		return loop.Posted{}, false, err
	}
	hop, err := s.admitMail(ctx, producer, asker, checked.env, body, askHop+1)
	if err != nil {
		return loop.Posted{}, false, err
	}
	if err := receive(ctx, asker, itemIDFor("message\x00"+string(producer.id)+"\x00"+env.MessageID), event.PeerMessage{
		Hop: hop, From: string(producer.id), Type: string(inbox.Answer), Body: body, Authority: back.authority, SenderTainted: tainted,
	}); err != nil {
		return loop.Posted{}, false, err
	}
	return loop.Posted{To: producer.id, Artifact: env.Metadata.Artifact, Redacted: checked.redacted}, true, nil
}

func (s *Server) artifactEnvelope(producer event.SessionID, asker string, ask inbox.Envelope, value artifacts.Version) inbox.Envelope {
	id := "artifact_" + strings.TrimPrefix(inbox.NewID(producer, event.ToolCallID(asker+"\x00"+ask.MessageID)), "msg_")
	return inbox.New(id, value.Content, inbox.Metadata{Type: inbox.Answer,
		ReplyTo: ask.MessageID, Topic: ask.Metadata.Topic, Refs: value.Refs, Artifact: value.Receipt(s.now()),
	})
}

// remoteServe is a saved answer ready to go to another device. It is sent once
// mailMu is released, so a slow relay holds up no other mail.
type remoteServe struct {
	peer  string
	msgID [16]byte
	body  []byte
	out   RemoteDelivered
}

// serveRemoteArtifact runs under mailMu, after TakeRemote checked the ask against
// the asker's current grant. The answer still has to pass the producer's current
// policy and all outbound checks; no grant of the original asker's is reused. Only
// an ask in a body of version 2 or later is served, as only such a peer reads a
// receipt, and only from what was written for that peer. A retry of an ask served
// already gets what it got then, even once the artifact is stale. Anything that
// stops serving it delivers the ask instead, as if nothing were saved.
func (s *Server) serveRemoteArtifact(ctx context.Context, producer *live, meta event.SessionMeta, in RemoteInbound, ask inbox.Remote) (remoteServe, bool) {
	if s.cfg.Remote == nil || s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || ask.V < 2 || ask.Envelope.Metadata.Type != inbox.Ask {
		return remoteServe{}, false
	}
	goLive := func(why string, err error) (remoteServe, bool) {
		if err != nil {
			s.logf("saved answer for %s not served to %s (%s), so the ask goes to it: %v", meta.ID, in.Peer, why, err)
		}
		return remoteServe{}, false
	}
	asker := in.PeerKey + "/" + ask.From.Address(in.Peer)
	target := event.SessionMeta{ID: event.SessionID(ask.From.Address(in.Peer))}
	// The transport will check the pin too; check it again before the reply.
	if key, pinned, err := s.cfg.Remote.Peer(in.Peer); err != nil || !pinned || key != in.PeerKey {
		return goLive("pin", err)
	}
	env, served, err := s.savedDelivery(meta, artifacts.ForPeer(in.PeerKey), asker, ask.Envelope)
	if err != nil {
		return goLive("receipt", err)
	}
	if !served {
		value, ok, err := s.cachedAnswer(meta, ask.Envelope, artifacts.ForPeer(in.PeerKey))
		if err != nil || !ok {
			return goLive("read", err)
		}
		if !s.answerAllowed(ctx, producer, meta, in, ask, value.Provenance.Tainted) {
			return goLive("policy", nil)
		}
		// Checked before the receipt is kept, so a refused answer leaves nothing a
		// retry would send.
		if reason, err := s.outboundRefusal(producer, meta, target, &fold{}, s.artifactEnvelope(meta.ID, asker, ask.Envelope, value)); err != nil || reason != "" {
			return goLive("outbound", err)
		}
		if env, err = s.deliveryEnvelope(ctx, meta, artifacts.ForPeer(in.PeerKey), asker, ask.Envelope, value); err != nil {
			return goLive("receipt", err)
		}
	}
	// A retry of an ask served already is a new send: the producer's current policy
	// has to allow it, as it did the first. If not, the ask goes to the session,
	// whose own answer policy refuses it the same way.
	if served && !s.answerAllowed(ctx, producer, meta, in, ask, env.Metadata.Artifact.Provenance.Tainted) {
		return goLive("policy", nil)
	}
	tainted := env.Metadata.Artifact.Provenance.Tainted || producer.w.view().tainted
	if reason, err := s.outboundRefusal(producer, meta, target, &fold{}, env); err != nil || reason != "" {
		return goLive("outbound", err)
	}
	checked, err := s.checkOutbound(ctx, producer, meta, target, &fold{}, env)
	if err != nil {
		return goLive("outbound", err)
	}
	version := min(ask.V, inbox.RemoteVersionFor(inbox.RemoteVersions))
	reply := ask.Reply()
	reply.SenderTainted, reply.Envelope = tainted, checked.env
	body, err := reply.MarshalAt(version)
	if err != nil {
		return goLive("encode", err)
	}
	return remoteServe{
		peer: in.Peer, msgID: inbox.RemoteMsgID(string(meta.ID), env.MessageID), body: body,
		out: RemoteDelivered{Target: meta.ID, MessageID: ask.Envelope.MessageID, Type: string(inbox.Ask)},
	}, true
}

// answerAllowed is whether the producer's current policy allows an answer on the
// ask's topic to the peer with no person or budget: the only verdict a saved
// answer goes out on.
func (s *Server) answerAllowed(ctx context.Context, producer *live, meta event.SessionMeta, in RemoteInbound, ask inbox.Remote, tainted bool) bool {
	link := s.messageLink(in.PeerKey, ask.Link)
	if link != nil {
		link.Solicited = true // it answers the ask that came through the link
	}
	v, err := s.messageVerdict(ctx, meta, producer.w.view(), in.Peer, in.PeerKey, link, inbox.Answer, ask.Envelope.Metadata.Topic, tainted || producer.w.view().tainted)
	if err != nil {
		s.logf("saved answer for %s not served to %s: its policy can't be read: %v", meta.ID, in.Peer, err)
		return false
	}
	return v.Decision == policy.Allow && len(v.Budgets) == 0
}

// delivery is a served ask's record: the request it answered, and the answer, so a
// retry keeps the original age, version and bytes, including across restarts.
type delivery struct {
	Request json.RawMessage `json:"request"`
	Answer  inbox.Envelope  `json:"answer"`
}

func deliveryKey(producer event.SessionID, asker, askID string) string {
	key, _ := json.Marshal([]string{"delivery", string(producer), asker, askID})
	return string(key)
}

func (d delivery) check(ask inbox.Envelope) (inbox.Envelope, error) {
	request, _ := json.Marshal(ask)
	if string(d.Request) != string(request) {
		return inbox.Envelope{}, errors.New("message ID already used with different contents")
	}
	if d.Answer.Metadata.Artifact == nil {
		return inbox.Envelope{}, errors.New("artifact delivery has no receipt")
	}
	return d.Answer, nil
}

// savedDelivery is the answer an ask was served already, if it was.
func (s *Server) savedDelivery(meta event.SessionMeta, audience, asker string, ask inbox.Envelope) (inbox.Envelope, bool, error) {
	data, ok, err := s.cfg.ProjectArtifacts.LookupDelivery(string(meta.ProjectID), artifacts.BucketServed(audience), deliveryKey(meta.ID, asker, ask.MessageID))
	if !ok || err != nil {
		return inbox.Envelope{}, false, err
	}
	var d delivery
	if err := json.Unmarshal(data, &d); err != nil {
		return inbox.Envelope{}, false, nil // a bad record is no record
	}
	env, err := d.check(ask)
	return env, err == nil, err
}

// deliveryEnvelope is the answer for a served ask: the one it got before, or a new
// one from value, kept for retries. Delivery records are bounded and expire (see
// artifacts.DeliveryTTL), and no notify reads them.
func (s *Server) deliveryEnvelope(ctx context.Context, meta event.SessionMeta, audience, asker string, ask inbox.Envelope, value artifacts.Version) (inbox.Envelope, error) {
	request, err := json.Marshal(ask)
	if err != nil {
		return inbox.Envelope{}, err
	}
	data, err := s.cfg.ProjectArtifacts.Delivery(ctx, string(meta.ProjectID), artifacts.BucketServed(audience), deliveryKey(meta.ID, asker, ask.MessageID), func() ([]byte, error) {
		return json.Marshal(delivery{Request: request, Answer: s.artifactEnvelope(meta.ID, asker, ask, value)})
	})
	if err != nil {
		return inbox.Envelope{}, err
	}
	var d delivery
	if err := json.Unmarshal(data, &d); err != nil {
		return inbox.Envelope{}, err
	}
	return d.check(ask)
}

// remoteAsked is an ask sent to another device, kept so its answer can be checked
// against it before the answer is saved.
type remoteAsked struct {
	Topic string    `json:"topic"`
	At    time.Time `json:"at"`
}

func remoteAskKey(session event.SessionID, peerKey, askID string) string {
	key, _ := json.Marshal([]string{"asked", string(session), peerKey, askID})
	return string(key)
}

// noteRemoteAsk records an ask with a topic that is going to another device.
func (s *Server) noteRemoteAsk(ctx context.Context, meta event.SessionMeta, peerKey string, env inbox.Envelope) error {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || env.Metadata.Type != inbox.Ask || env.Metadata.Topic == "" {
		return nil
	}
	_, err := s.cfg.ProjectArtifacts.Delivery(ctx, string(meta.ProjectID), artifacts.BucketAsked, remoteAskKey(meta.ID, peerKey, env.MessageID), func() ([]byte, error) {
		return json.Marshal(remoteAsked{Topic: env.Metadata.Topic, At: time.Now().UTC()})
	})
	return err
}

// remoteAsk is the ask a remote answer replies to, if this session sent one to
// that device.
func (s *Server) remoteAsk(meta event.SessionMeta, peerKey, askID string) (remoteAsked, bool) {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || askID == "" {
		return remoteAsked{}, false
	}
	data, ok, err := s.cfg.ProjectArtifacts.LookupDelivery(string(meta.ProjectID), artifacts.BucketAsked, remoteAskKey(meta.ID, peerKey, askID))
	var a remoteAsked
	if !ok || err != nil || json.Unmarshal(data, &a) != nil {
		return remoteAsked{}, false
	}
	return a, true
}

// joinedKey names a channel join a session sent to a paired device.
func joinedKey(session event.SessionID, peerKey, channel, topic string) string {
	key, _ := json.Marshal([]string{string(session), peerKey, channel, topic})
	return string(key)
}

// noteJoined records that a session joined channel on topic on the paired device
// with peerKey. A renewal notes it again, so it lasts while the member renews
// within artifacts.DeliveryTTL.
func (s *Server) noteJoined(ctx context.Context, meta event.SessionMeta, peerKey, channel, topic string) error {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" {
		return nil
	}
	return s.cfg.ProjectArtifacts.NoteDelivery(ctx, string(meta.ProjectID), artifacts.BucketJoined, joinedKey(meta.ID, peerKey, channel, topic), []byte("{}"))
}

// joinedRemote says whether a session joined channel on topic on that device.
func (s *Server) joinedRemote(meta event.SessionMeta, peerKey, channel, topic string) bool {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" {
		return false
	}
	_, ok, err := s.cfg.ProjectArtifacts.LookupDelivery(string(meta.ProjectID), artifacts.BucketJoined, joinedKey(meta.ID, peerKey, channel, topic))
	return ok && err == nil
}

// remoteVersion is the body version to send the paired device called peer.
func (s *Server) remoteVersion(peer string) int {
	if v, ok := s.cfg.Remote.(interface {
		MessageVersion(string) (int, error)
	}); ok {
		if n, err := v.MessageVersion(peer); err == nil && n >= 1 {
			return n
		}
	}
	return 1
}

// Taint belongs to the content, even if a clean session forwards an old version.
func artifactTainted(env inbox.Envelope, sender bool) bool {
	if sender {
		return true
	}
	if env.Metadata.Artifact != nil && env.Metadata.Artifact.Provenance.Tainted {
		return true
	}
	for _, v := range env.Metadata.Artifacts {
		if v.Provenance.Tainted {
			return true
		}
	}
	return false
}

func importedKey(peer, ref string) string {
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		ref = ref[:i]
	}
	return "import/" + peer + "/" + ref
}

// A wake answers on behalf of its source, but keeps fork provenance.
func answerProducer(meta event.SessionMeta) event.SessionID {
	if meta.Wake != nil {
		return meta.ForkOf
	}
	return meta.ID
}
