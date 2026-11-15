package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
)

func answerKey(session event.SessionID, topic string) string {
	data, _ := json.Marshal([]string{"answer", string(session), topic})
	return string(data)
}

// AnswerTopic lets every message front authorize the actual question's scope.
func (n *nest) AnswerTopic(ctx context.Context, asker event.SessionID, reply string) (string, error) {
	env := inbox.Envelope{Metadata: inbox.Metadata{ReplyTo: reply}}
	err := n.s.answerTopic(ctx, n.id, asker, &env)
	return env.Metadata.Topic, err
}

// answerTopic derives the contract from the actual ask, not an answer's claim.
func (s *Server) answerTopic(ctx context.Context, session, asker event.SessionID, env *inbox.Envelope) error {
	entries, err := s.cfg.Sessions.Peek(ctx, session, 0)
	if err != nil {
		return err
	}
	q, ok := inbox.Question(entries, asker, env.Metadata.ReplyTo)
	if !ok {
		return fmt.Errorf("%s asked this session no question %q", asker, env.Metadata.ReplyTo)
	}
	if env.Metadata.Topic != "" && env.Metadata.Topic != q.Metadata.Topic {
		return errors.New("answer topic differs from the original ask")
	}
	env.Metadata.Topic = q.Metadata.Topic
	return nil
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

func (s *Server) keepAnswer(ctx context.Context, meta event.SessionMeta, env inbox.Envelope, tainted bool) (*artifacts.Version, error) {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || env.Metadata.Type != inbox.Answer || env.Metadata.Topic == "" {
		return nil, nil
	}
	v, err := s.cfg.ProjectArtifacts.Append(ctx, string(meta.ProjectID), answerKey(meta.ID, env.Metadata.Topic), artifacts.Version{
		Topic: env.Metadata.Topic, Content: env.Text(), Refs: env.Metadata.Refs, CreatedAt: s.now(),
		Provenance: artifacts.Provenance{Session: string(meta.ID), Message: env.MessageID, Tainted: tainted},
	})
	return &v, err
}

// takeArtifacts imports into the recipient's project, and records the peer from
// the authenticated route. Remote content is tainted regardless of its claims.
func (s *Server) takeArtifacts(ctx context.Context, meta event.SessionMeta, env *inbox.Envelope, peer string, tainted bool) error {
	store := s.cfg.ProjectArtifacts
	if store == nil || meta.ProjectID == "" {
		return nil
	}
	if env.Metadata.Type == inbox.Notify {
		return store.InvalidateTopic(ctx, string(meta.ProjectID), env.Metadata.Topic)
	}
	if env.Metadata.Type == inbox.Answer && env.Metadata.Topic != "" {
		_, err := store.Append(ctx, string(meta.ProjectID), "received/"+peer+"/"+env.Metadata.Topic, artifacts.Version{
			Topic: env.Metadata.Topic, Content: env.Text(), Refs: env.Metadata.Refs, CreatedAt: s.now(),
			Provenance: artifacts.Provenance{Session: peer, Message: env.MessageID, Peer: peer, Tainted: tainted},
		})
		return err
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
	return s.cfg.ProjectArtifacts.InvalidateTopic(ctx, string(meta.ProjectID), env.Metadata.Topic)
}

func (s *Server) cachedAnswer(meta event.SessionMeta, env inbox.Envelope) (artifacts.Version, bool, error) {
	if s.cfg.ProjectArtifacts == nil || meta.ProjectID == "" || env.Metadata.Type != inbox.Ask || env.Metadata.Topic == "" || env.Metadata.ForceFresh {
		return artifacts.Version{}, false, nil
	}
	a, err := s.cfg.ProjectArtifacts.Read(string(meta.ProjectID), answerKey(meta.ID, env.Metadata.Topic))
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
func (s *Server) messageVerdict(ctx context.Context, meta event.SessionMeta, view *fold, peer, key string, kind inbox.Type, topic string, tainted bool) (policy.Verdict, error) {
	if s.cfg.Policy == nil {
		return policy.Verdict{Decision: policy.Ask}, nil
	}
	engine, err := s.cfg.Policy(ctx, meta, view.grants)
	if err != nil {
		return policy.Verdict{}, err
	}
	return engine.Check(ctx, policy.Query{Session: meta.ID,
		Subject: event.Subject{Type: policy.SubjectMessage, Tool: "message"}, Peer: peer, PeerKey: key,
		Scope: policy.MessageScope(string(kind), topic), Tainted: tainted, TaintedBy: view.taintedBy,
	})
}

// serveLocal runs after the ask's checks and under mailMu. The producer never
// receives a pending ask, so there is no turn, model call, or ledger row for it.
func (s *Server) serveLocal(ctx context.Context, asker, producer *live, askerMeta, producerMeta event.SessionMeta, r reached, ask inbox.Envelope) (loop.Posted, bool, error) {
	if ask.Metadata.Type != inbox.Ask || ask.Metadata.Topic == "" || s.cfg.ProjectArtifacts == nil {
		return loop.Posted{}, false, nil
	}
	v, err := s.messageVerdict(ctx, askerMeta, asker.w.view(), r.peer, "", inbox.Ask, ask.Metadata.Topic, asker.w.view().tainted)
	if err != nil {
		return loop.Posted{}, false, err
	}
	if v.Decision == policy.Deny {
		return loop.Posted{}, false, errors.New("message refused: " + remotePolicyWords(v))
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return loop.Posted{}, false, nil
	}
	value, ok, err := s.cachedAnswer(producerMeta, ask)
	if !ok || err != nil {
		return loop.Posted{}, false, err
	}
	back, err := s.route(ctx, producerMeta, producer.w.view().children, string(asker.id))
	if err != nil {
		return loop.Posted{}, false, err
	}
	tainted := value.Provenance.Tainted || producer.w.view().tainted
	v, err = s.messageVerdict(ctx, producerMeta, producer.w.view(), back.peer, "", inbox.Answer, ask.Metadata.Topic, tainted)
	if err != nil {
		return loop.Posted{}, false, err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return loop.Posted{}, false, nil
	}
	env, err := s.deliveryEnvelope(ctx, producerMeta, string(asker.id), ask, value)
	if err != nil {
		return loop.Posted{}, false, err
	}
	tainted = env.Metadata.Artifact.Provenance.Tainted || producer.w.view().tainted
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

// The inbound ask's current grant was checked by TakeRemote before this lookup.
// The outgoing answer still has to pass the producer's current policy and all
// outbound checks. No grant from the original asker is reused.
func (s *Server) serveRemoteArtifact(ctx context.Context, producer *live, meta event.SessionMeta, in RemoteInbound, ask inbox.Remote) (RemoteDelivered, bool, error) {
	if s.cfg.Remote == nil {
		return RemoteDelivered{}, false, nil
	}
	value, ok, err := s.cachedAnswer(meta, ask.Envelope)
	if !ok || err != nil {
		return RemoteDelivered{}, false, err
	}
	// The transport will check the pin too; check it again before the reply.
	key, live, err := s.cfg.Remote.Peer(in.Peer)
	if err != nil {
		return RemoteDelivered{}, false, err
	}
	if !live || key != in.PeerKey {
		return RemoteDelivered{}, false, nil
	}
	tainted := value.Provenance.Tainted || producer.w.view().tainted
	v, err := s.messageVerdict(ctx, meta, producer.w.view(), in.Peer, in.PeerKey, inbox.Answer, ask.Envelope.Metadata.Topic, tainted)
	if err != nil {
		return RemoteDelivered{}, false, err
	}
	if v.Decision != policy.Allow || len(v.Budgets) > 0 {
		return RemoteDelivered{}, false, nil
	}
	env, err := s.deliveryEnvelope(ctx, meta, in.PeerKey+"/"+ask.From.Address(in.Peer), ask.Envelope, value)
	if err != nil {
		return RemoteDelivered{}, false, err
	}
	tainted = env.Metadata.Artifact.Provenance.Tainted || producer.w.view().tainted
	checked, err := s.checkOutbound(ctx, producer, meta, event.SessionMeta{ID: event.SessionID(ask.From.Address(in.Peer))}, &fold{}, env)
	if err != nil {
		return RemoteDelivered{}, false, err
	}
	body, err := (inbox.Remote{From: ask.To, To: ask.From, SenderTainted: tainted, Envelope: checked.env}).Marshal()
	if err != nil {
		return RemoteDelivered{}, false, err
	}
	sctx, cancel := context.WithTimeout(ctx, remoteSendWait)
	defer cancel()
	if err := s.cfg.Remote.Send(sctx, in.Peer, inbox.RemoteMsgID(string(meta.ID), env.MessageID), body); err != nil {
		return RemoteDelivered{}, false, err
	}
	return RemoteDelivered{Target: meta.ID, MessageID: ask.Envelope.MessageID, Type: string(inbox.Ask)}, true, nil
}

// A retry keeps the original age, version and bytes, including across restarts.
// Receipts are internal delivery records, not contract answers, and have no topic.
func (s *Server) deliveryEnvelope(ctx context.Context, meta event.SessionMeta, asker string, ask inbox.Envelope, value artifacts.Version) (inbox.Envelope, error) {
	keyBytes, _ := json.Marshal([]string{"delivery", string(meta.ID), asker, ask.MessageID})
	key := string(keyBytes)
	request, _ := json.Marshal(ask)
	type delivery struct {
		Request json.RawMessage `json:"request"`
		Answer  inbox.Envelope  `json:"answer"`
	}
	for {
		a, err := s.cfg.ProjectArtifacts.Read(string(meta.ProjectID), key)
		if err == nil {
			if len(a.Versions) != 1 {
				return inbox.Envelope{}, errors.New("invalid artifact delivery receipt")
			}
			var saved delivery
			if err := json.Unmarshal([]byte(a.Versions[0].Content), &saved); err != nil {
				return inbox.Envelope{}, err
			}
			if string(saved.Request) != string(request) {
				return inbox.Envelope{}, errors.New("message ID already used with different contents")
			}
			env := saved.Answer
			if env.Metadata.Artifact == nil {
				return inbox.Envelope{}, errors.New("artifact delivery has no receipt")
			}
			return env, nil
		}
		if !errors.Is(err, artifacts.ErrProjectArtifactNotFound) {
			return inbox.Envelope{}, err
		}
		env := s.artifactEnvelope(meta.ID, asker, ask, value)
		body, err := json.Marshal(delivery{Request: request, Answer: env})
		if err != nil {
			return inbox.Envelope{}, err
		}
		_, err = s.cfg.ProjectArtifacts.Put(ctx, string(meta.ProjectID), key, 0, artifacts.Version{Content: string(body), Provenance: value.Provenance})
		if errors.Is(err, artifacts.ErrConflict) {
			continue
		}
		return env, err
	}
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
