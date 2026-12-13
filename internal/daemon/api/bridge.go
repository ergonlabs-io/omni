package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const (
	// maxBridgeRequest bounds a request's body, well past the biggest message, so that
	// what refuses a big message is the check that can say why.
	maxBridgeRequest = 1 << 20
	// maxBridgeHeader is the most header a request has any use for.
	maxBridgeHeader = 16 << 10
	// bridgeReply is the tool a message tells a wrapped agent to reply with.
	bridgeReply = "send_message"
	// bridgePath is where a session's ID starts in a request's path.
	bridgePath = "/mcp/"
)

// reads reports whether a wrapped session can read messages now, which takes a launch
// process that offered the bridge and is still there. The offer is that process's
// word, so it counts for nothing with the gate shut.
func (s *Server) reads(ctx context.Context, id event.SessionID) bool {
	if s.bridgeGate() != nil {
		return false
	}
	r, done := s.bridgeLine(ctx, id)
	if r == nil {
		return false
	}
	defer done()
	return r.info.BridgeKey != ""
}

// bridgeLine is a session's launch process, with a use the caller ends.
func (s *Server) bridgeLine(ctx context.Context, id event.SessionID) (*remote, func()) {
	l := s.hub.writerLine(ctx, id)
	if l == nil {
		return nil, nil
	}
	return l.w.(*remote), func() { s.hub.done(l) }
}

// ServeBridge answers wrapped agents' relays on ln, until Close. It refuses to start
// with the gate shut, and the handler asks again for every request. Another user is
// refused before any request is read: see uidListener.
func (s *Server) ServeBridge(ln net.Listener) error {
	if err := s.bridgeGate(); err != nil {
		ln.Close()
		return err
	}
	server := &http.Server{
		Handler:           http.HandlerFunc(s.serveBridge),
		ReadHeaderTimeout: headerTimeout,
		MaxHeaderBytes:    maxBridgeHeader,
		ErrorLog:          s.cfg.Logger,
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ln.Close()
		return http.ErrServerClosed
	}
	s.bridges = append(s.bridges, server)
	s.mu.Unlock()
	return server.Serve(&uidListener{Listener: ln, s: s})
}

// serveBridge lets a request through only with the secret of the session it names, so
// every other way of being wrong gets the same answer and nothing goes further. Nothing
// here takes a lease or writes anything, whoever is asking.
func (s *Server) serveBridge(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, browserPath) {
		if s.bridgeGate() != nil {
			firstparty.Refuse(w)
			return
		}
		s.serveWrappedBrowser(w, r)
		return
	}
	name, ok := strings.CutPrefix(r.URL.Path, bridgePath)
	id := event.SessionID(name)
	if !ok || s.bridgeGate() != nil {
		firstparty.Refuse(w)
		return
	}
	if _, err := s.cfg.Sessions.Get(r.Context(), id); err != nil {
		firstparty.Refuse(w)
		return
	}
	line, done := s.bridgeLine(r.Context(), id)
	if line == nil {
		firstparty.Refuse(w)
		return
	}
	defer done()
	if line.info.BridgeKey == "" || !firstparty.Authorized(r, line.info.BridgeKey) {
		firstparty.Refuse(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBridgeRequest)
	bridge.Handler(&bridgeSession{s: s, id: id, line: line, request: r.Context()}).ServeHTTP(w, r)
}

// bridgeSession is a wrapped session as its bridge calls see it. Who it is was proved
// by the request: nothing below takes a session from anywhere else.
type bridgeSession struct {
	s    *Server
	id   event.SessionID
	line *remote
	// request ends when the agent's relay hangs up, which the MCP server's own context
	// for a call doesn't hear of.
	request context.Context
}

var _ bridge.Session = (*bridgeSession)(nil)

func (b *bridgeSession) mail() *nest { return &nest{s: b.s, id: b.id} }

// Begin implements bridge.Session.
func (b *bridgeSession) Begin(ctx context.Context, call event.ToolCallID, tool, title string, args json.RawMessage) error {
	return b.write(ctx, call, event.ToolCall{
		ToolCallID: call, Tool: tool, ToolKind: event.ToolKindOther, Title: title, Status: event.ToolInProgress,
		RawInput: args, StartedAtMs: time.Now().UnixMilli(),
	})
}

// End implements bridge.Session.
func (b *bridgeSession) End(ctx context.Context, call event.ToolCallID, tool, title string, args, output json.RawMessage, failed bool) {
	status := event.ToolCompleted
	if failed {
		status = event.ToolFailed
	}
	done := time.Now().UnixMilli()
	err := b.write(ctx, call, event.ToolCall{
		ToolCallID: call, Tool: tool, ToolKind: event.ToolKindOther, Title: title, Status: status,
		RawInput: args, RawOutput: output, CompletedAtMs: &done,
	})
	if err != nil {
		b.s.logf("api: bridge: %s: logging how %s ended: %v", b.id, call, err)
	}
}

func (b *bridgeSession) write(ctx context.Context, call event.ToolCallID, body event.ToolCall) error {
	_, err := b.line.once(ctx, event.Item{ID: tools.CallItemID(call), Body: body}, guardUpdate)
	return err
}

// Send implements bridge.Session. It takes the steps the message tool does, the tool's
// own rules (tool message, as AuthorizeCall asks them before a native session's message
// tool runs), then Find, the peer's rules and Post, as this is that handler with a
// different front. A message the rules ask
// about, or allow within a budget, is a question on the session's log, and the call
// waits for the answer: a client answers it through omni, and the message goes only on
// a yes. The call going first, by the agent giving up or its launch going, ends the
// question as a no.
func (b *bridgeSession) Send(ctx context.Context, id event.ToolCallID, args json.RawMessage, in loop.MessageInput) (string, loop.Posted, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if b.request != nil {
		defer context.AfterFunc(b.request, cancel)()
	}
	check, err := b.policy(ctx)
	if err != nil {
		return "", loop.Posted{}, err
	}
	mail := b.mail()
	call := tools.Call{ID: id, Name: "message", Input: args}
	env := tools.Env{Policy: personSends(check), Sink: lineSink{line: b.line}, Gate: lineGate{line: b.line}}
	if err := loop.AuthorizeCall(ctx, call, env); err != nil {
		return "", loop.Posted{}, err
	}
	envelope, peer, err := loop.PrepareMessage(ctx, mail, b.id, call, in, env)
	if err != nil {
		return "", loop.Posted{}, err
	}
	posted, err := mail.Post(ctx, string(peer.ID), envelope)
	return envelope.MessageID, posted, err
}

// policy is the check this session's messages go through, from the same rules a native
// session in its folders would run under. A daemon with none has allowed nothing.
func (b *bridgeSession) policy(ctx context.Context) (tools.Policy, error) {
	if b.s.cfg.Policy == nil {
		return nil, nil
	}
	meta, err := b.s.cfg.Sessions.Get(ctx, b.id)
	if err != nil {
		return nil, err
	}
	entries, err := b.line.entries(ctx)
	if err != nil {
		return nil, err
	}
	engine, err := b.s.cfg.Policy(ctx, meta, entries)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		q.Session, q.Tainted = b.id, b.line.view().tainted
		return engine.Check(ctx, q)
	}, nil
}

// personSends makes every question about a wrapped session's message a person's, so a
// yes takes the approval token, which a process in the session can't have. A wrapped
// agent runs as the person, with no sandbox of omni's around it, so it can reach the
// daemon and would otherwise answer its own question. An allow with a budget is asked
// about too, as nothing counts a budget yet (see permit in the loop), and so is a send
// with no rules at all, which a daemon with none hasn't allowed.
func personSends(check tools.Policy) tools.Policy {
	return func(ctx context.Context, q policy.Query) (policy.Verdict, error) {
		v := policy.Verdict{Decision: policy.Ask}
		if check != nil {
			var err error
			if v, err = check(ctx, q); err != nil {
				return v, err
			}
		}
		if v.Decision == policy.Ask || v.Decision == policy.Allow && len(v.Budgets) > 0 {
			v.Decision = policy.Person
		}
		return v, nil
	}
}

// Waiting implements bridge.Session.
func (b *bridgeSession) Waiting(context.Context) (int, error) { return b.line.unread(), nil }

// Read implements bridge.Session. A delivery is logged before the agent hears it, under
// an ID taken from the message, the same as for a native session, and the words are the
// ones that were logged. Each has a fence of its own. Reads go one at a time, so a
// message is handed over once.
func (b *bridgeSession) Read(ctx context.Context) ([]string, error) {
	done, err := b.s.bridgeReads.acquire(ctx, string(b.id))
	if err != nil {
		return nil, err
	}
	defer done()
	if b.line.unread() == 0 {
		return nil, nil
	}
	entries, err := b.line.entries(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range inbox.Take(inbox.Pending(entries)) {
		text := inbox.RenderFor(m, loop.Fence(), bridgeReply)
		item := event.Item{
			ID:      inbox.DeliveryID(m.ID),
			Version: event.Version,
			Body:    event.UserMessage{Hop: m.Hop, Content: []event.Part{{Type: event.PartText, Text: text}}, Source: event.SourcePeer},
		}
		if _, err := b.line.once(ctx, item, guardNone); err != nil {
			// What is logged as delivered has to reach the agent, and the rest stays
			// waiting for the next read.
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		out = append(out, text)
	}
	return out, nil
}

// Peers implements bridge.Session. A session gets to see only who it could actually
// message, so what it learns from this is what its rules already say. Parent and
// children are always that, and anyone else takes a rule.
func (b *bridgeSession) Peers(ctx context.Context) ([]bridge.Peer, error) {
	s := b.s
	check, err := b.policy(ctx)
	if err != nil {
		return nil, err
	}
	if s.cfg.Names == nil || check == nil {
		return []bridge.Peer{}, nil
	}
	sums, err := s.sums.all(ctx)
	if err != nil {
		return nil, err
	}
	self, err := s.cfg.Sessions.Get(ctx, b.id)
	if err != nil {
		return nil, err
	}
	children := b.line.view().children
	mail := b.mail()
	peers := []bridge.Peer{}
	for _, sum := range sums {
		meta := sum.meta
		if meta.ID == b.id || sum.fold.ended {
			continue
		}
		name, address := s.cfg.Names.Of(meta.ID, meta.ProjectID)
		v, err := check(ctx, policy.Query{
			Subject: event.Subject{Type: policy.SubjectMessage, Tool: "message"},
			Peer:    address,
			Scope:   policy.MessageScope(string(inbox.Chat), ""),
		})
		if err != nil {
			return nil, err
		}
		relation := relationTo(self, children, meta.ID)
		if v.Decision == policy.Deny && relation == "" {
			continue
		}
		if _, err := mail.Find(ctx, string(meta.ID)); err != nil {
			continue
		}
		peers = append(peers, bridge.Peer{Address: address, Name: name, Relation: relation})
	}
	return peers, nil
}

// relationTo says what a session is to the one with this record and these children.
func relationTo(self event.SessionMeta, children []childRef, id event.SessionID) string {
	switch {
	case self.Parent != nil && self.Parent.Session == id:
		return policy.PeerParent
	case slices.ContainsFunc(children, func(c childRef) bool { return c.id == id }):
		return policy.PeerChild
	}
	return ""
}
