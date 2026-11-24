package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Two daemons, each in a fake home of its own, paired through a relay on loopback,
// with scripted models. Every message goes the whole way: a session's message tool,
// the sender's policy and outbound checks, a sealed envelope through the relay, the
// receiver's link and peer inbox, its inbound authorization, and the target's log
// and model.

// peerNode is one of the two daemons.
type peerNode struct {
	dev     *testDevice
	link    *PeerLink
	srv     *api.Server
	c       *api.Client
	store   sessionlog.Store
	names   *Names
	backend *replaybackend.Backend
	logs    *lockedBuffer
}

// startPeerNode runs a daemon for dev, connected to the relay at origin, with rules as
// its owner's policy file. With deliver false nothing takes messages out of its peer
// inbox until the test calls StartDelivery.
func startPeerNode(t *testing.T, dev *testDevice, origin, rules string, deliver bool, respond func(string) replaybackend.Exchange, opts ...func(*api.Config)) *peerNode {
	t.Helper()
	return startPeerNodeLink(t, dev, origin, rules, deliver, respond, nil, opts...)
}

// startPeerNodeLink is startPeerNode with edit changing its peer link's options.
func startPeerNodeLink(t *testing.T, dev *testDevice, origin, rules string, deliver bool, respond func(string) replaybackend.Exchange, edit func(*PeerLinkOptions), opts ...func(*api.Config)) *peerNode {
	t.Helper()
	home := dev.home
	if err := identity.SetDeviceName(home, string(dev.device)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.UserPolicyPath(home), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := replaybackend.Respond(func(body []byte) replaybackend.Exchange { return respond(string(body)) })
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	n := &peerNode{dev: dev, backend: backend, logs: &lockedBuffer{}}
	root := filepath.Join(home, "sessions")
	n.store = sessionlog.NewStore(root)
	n.names = NewNames(home, n.store)
	attached, err := artifacts.New(root, filepath.Join(home, "staging"), artifacts.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	n.link = startLink(t, dev, []string{origin}, func(o *PeerLinkOptions) {
		o.Log = slog.New(slog.NewTextHandler(n.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		o.pauseCheck, o.recheck = 20*time.Millisecond, 100*time.Millisecond
		if edit != nil {
			edit(o)
		}
	})
	rulesFiles := PolicyFiles{User: config.UserPolicyPath(home), Session: n.store.Get}
	projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return n.srv.Live(id) })
	cfg := api.Config{
		Sessions:  n.store,
		Projects:  projects,
		Names:     n.names,
		Artifacts: attached,
		Native: &Native{
			Root: root,
			Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
				p, err := provider.NewAnthropic(provider.Options{BaseURL: upstream.URL})
				return p, Reach{}, err
			},
			Capacity: capacity.New(capacity.Options{}),
			Confine:  func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil },
			Policy:   rulesFiles.For,
			Limits:   loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour, EventSettle: time.Millisecond, AskCheck: 20 * time.Millisecond},
		},
		TreeLimits: func(event.ProjectID) api.TreeLimits { return api.DefaultTreeLimits() },
		Policy:     rulesFiles.Of,
		Peers:      vouching(n.link),
		Remote:     remoteMail(n.link),
		Links:      linking(n.link),
		Version:    "test",
		Logger:     log.New(io.Discard, "", 0),
	}
	for _, o := range opts {
		o(&cfg)
	}
	n.srv = api.New(cfg)
	// A socket's path has a short limit, and a test's temporary directory is long.
	sockDir, err := os.MkdirTemp("", "omni-pm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	ln, err := net.Listen("unix", filepath.Join(sockDir, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- n.srv.Serve(ln) }()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	n.c, _, err = api.Dial(ctx, filepath.Join(sockDir, "s.sock"), api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		n.c.Close()
		n.link.Close() // before the server, so nothing delivers to a closed one
		n.srv.Close()
		<-served
	})
	if deliver {
		n.link.StartDelivery(n.srv)
	}
	return n
}

// session starts a native session by name, with a prompt or none.
func (n *peerNode) session(t *testing.T, name, prompt string) (event.SessionID, string) {
	t.Helper()
	params := api.CreateSessionParams{ClientMsgID: "make-" + name, Path: folder(t), Model: "claude-test", Name: name}
	if prompt != "" {
		params.Input = &api.Input{Content: []event.Part{{Type: event.PartText, Text: prompt}}}
	}
	s := nativeCall[api.SessionResult](t, n.c, "session.create", params).Session
	_, addr := n.names.Of(s.ID, s.ProjectID)
	return s.ID, addr
}

// as is a session's address on this node as the other device writes it, with its
// own name for this one.
func as(t *testing.T, addr, device string) string {
	t.Helper()
	a, err := address.Parse(addr)
	if err != nil {
		t.Fatal(err)
	}
	a.Device = device
	return a.String()
}

func (n *peerNode) entries(t *testing.T, id event.SessionID) []event.Entry {
	t.Helper()
	entries, err := n.store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func (n *peerNode) waitFor(t *testing.T, id event.SessionID, ok func([]event.Entry) bool) []event.Entry {
	t.Helper()
	var entries []event.Entry
	if !pollUntil(nativeTimeout, 5*time.Millisecond, func() bool {
		entries = n.entries(t, id)
		return ok(entries)
	}) {
		t.Fatalf("timed out on %s: %s\nlink log:\n%s", id, describe(n.entries(t, id)), n.logs)
	}
	return entries
}

// modelSaw reports whether any request this node's model was sent holds s.
func (n *peerNode) modelSaw(s string) bool {
	return slices.ContainsFunc(n.backend.Requests(), func(body []byte) bool { return strings.Contains(string(body), s) })
}

// release is a gate a scripted model waits at, so that a turn is still going when a
// message comes, as on a machine where someone is working.
type release struct {
	once sync.Once
	ch   chan struct{}
}

func newRelease() *release { return &release{ch: make(chan struct{})} }
func (r *release) open()   { r.once.Do(func() { close(r.ch) }) }
func (r *release) wait() {
	select {
	case <-r.ch:
	case <-time.After(nativeTimeout):
	}
}

var (
	remoteArrived = regexp.MustCompile(`Message (msg_[0-9a-f]+) has arrived from the session on another device at (\S+?)\.`)
	fromAnother   = "has arrived from the session on another device"
)

func peerMessageOfType(kind string) func([]event.Entry) bool {
	return func(entries []event.Entry) bool {
		return slices.ContainsFunc(peerMessagesOn(entries), func(m event.PeerMessage) bool { return m.Type == kind })
	}
}

func countNotices(entries []event.Entry, code string) int {
	n := 0
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == code {
			n++
		}
	}
	return n
}

// The C3 acceptance scenario. On one machine a frontend session asks a backend
// session on another to agree the orders API's contract; the backend's model reads
// the question as a remote peer's words, answers it, and the frontend's model gets
// the answer. Each daemon's own policy lets in only what its owner allowed from the
// other device, by the name its owner gave it.
func TestFrontendAndBackendAgreeAContractAcrossTwoDaemons(t *testing.T) {
	r := runRelay(t, "", "")
	fd, bd := pairedDevice(t, "frontend-box"), pairedDevice(t, "backend-box")
	pairDevices(t, r.origin, fd, bd)

	const question = "Shall POST /orders return 201 with a body of {id, status}?"
	const reply = "Agreed: POST /orders returns 201 with {id, status}; 422 lists the fields that failed."
	askIn, answerIn := newRelease(), newRelease()
	var backendAddr string

	back := startPeerNode(t, bd, r.origin, "peer frontend-box ask allow\npeer frontend-box answer allow\n", true, func(body string) replaybackend.Exchange {
		found := remoteArrived.FindAllStringSubmatch(body, -1)
		switch {
		case len(found) > 0 && answered(body):
			return text("answered the frontend")
		case len(found) > 0:
			last := found[len(found)-1]
			return toolCall("message", map[string]any{"to": last[2], "type": "answer", "reply_to": last[1], "text": reply})
		case strings.Contains(body, "work on the orders service"):
			askIn.wait() // busy with its own work when the question comes
			return text("orders work done")
		}
		return text("nothing to do")
	})
	front := startPeerNode(t, fd, r.origin, "peer backend-box ask allow\npeer backend-box answer allow\n", true, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, fromAnother):
			return text("contract agreed with the backend")
		case strings.Contains(body, "agree the orders contract") && answered(body):
			answerIn.wait()
			return text("asked the backend; its answer will come")
		case strings.Contains(body, "agree the orders contract"):
			return toolCall("message", map[string]any{"to": backendAddr, "type": "ask", "topic": "orders", "text": question})
		}
		return text("nothing to do")
	})
	waitConnected(t, front.link, back.link)

	backend, baddr := back.session(t, "backend", "work on the orders service")
	backendAddr = as(t, baddr, "backend-box")
	frontend, faddr := front.session(t, "frontend", "agree the orders contract with the backend")

	asked := back.waitFor(t, backend, peerMessageOfType("ask"))
	askIn.open()
	got := peerMessagesOn(asked)[0]
	if got.Authority != inbox.AuthorityPeer || got.From != as(t, faddr, "frontend-box") || got.Urgent || !got.SenderTainted {
		t.Fatalf("the ask on the backend's log: %+v", got)
	}
	// The backend is tainted before the message is on its log.
	taint, message := -1, -1
	for i, e := range asked {
		switch b := e.Item.Body.(type) {
		case event.Taint:
			if taint < 0 && b.By == event.TaintPeer {
				taint = i
			}
		case event.PeerMessage:
			message = i
		}
	}
	if taint < 0 || taint > message {
		t.Fatalf("taint at %d, message at %d:\n%s", taint, message, describe(asked))
	}

	answeredLog := front.waitFor(t, frontend, peerMessageOfType("answer"))
	answerIn.open()
	var q, a inbox.Envelope
	if err := json.Unmarshal(got.Body, &q); err != nil {
		t.Fatal(err)
	}
	ans := peerMessagesOn(answeredLog)[0]
	if err := json.Unmarshal(ans.Body, &a); err != nil {
		t.Fatal(err)
	}
	if a.Metadata.ReplyTo != q.MessageID || ans.From != backendAddr || ans.Authority != inbox.AuthorityPeer {
		t.Fatalf("answer %+v to %q", ans, q.MessageID)
	}
	front.waitFor(t, frontend, func(entries []event.Entry) bool { return countNotices(entries, loop.NoticeTurnCompleted) == 2 })
	if !front.modelSaw(reply) || !front.modelSaw("Your owner's policy lets backend-box send this session answer messages, and grants it nothing more.") {
		t.Fatal("the answer never reached the frontend's model, quoted as a peer's")
	}
	if !back.modelSaw(question) {
		t.Fatal("the question never reached the backend's model")
	}
	sent := toolOutput(front.entries(t, frontend), "message")
	if !strings.Contains(string(sent.RawOutput), `"remote":true`) {
		t.Fatalf("%s", sent.RawOutput)
	}
	for _, n := range []*peerNode{front, back} {
		if _, in := n.link.Status(); in.Delivered != 1 || len(in.Refused) != 0 || len(in.Dropped) != 0 {
			t.Fatalf("%s: %+v\n%s", n.dev.device, in, n.logs)
		}
		if !strings.Contains(n.logs.String(), "peer message delivered") {
			t.Fatalf("%s logged no delivery:\n%s", n.dev.device, n.logs)
		}
	}
}

// refusalPair is a frontend daemon whose sessions can send anything to the backend
// device, and a backend daemon with the given rules and an idle backend session.
type refusalPair struct {
	r           *testRelay
	fd, bd      *testDevice
	front, back *peerNode
	backend     event.SessionID
	backendAddr string // as the frontend writes it
	frontAddr   string // a frontend session's address on its own device
}

func newRefusalPair(t *testing.T, backRules string, deliver bool, backOpts ...func(*api.Config)) *refusalPair {
	t.Helper()
	return newRefusalPairLink(t, backRules, deliver, nil, backOpts...)
}

// newRefusalPairLink is newRefusalPair with edit changing the backend's peer link's options.
func newRefusalPairLink(t *testing.T, backRules string, deliver bool, edit func(*PeerLinkOptions), backOpts ...func(*api.Config)) *refusalPair {
	t.Helper()
	p := &refusalPair{r: runRelay(t, "", "")}
	p.fd, p.bd = pairedDevice(t, "frontend-box"), pairedDevice(t, "backend-box")
	pairDevices(t, p.r.origin, p.fd, p.bd)
	p.back = startPeerNodeLink(t, p.bd, p.r.origin, backRules, deliver, func(body string) replaybackend.Exchange {
		return text("backend turn")
	}, edit, backOpts...)
	p.front = startPeerNode(t, p.fd, p.r.origin, "peer backend-box * allow\n", true, func(string) replaybackend.Exchange {
		return text("frontend turn")
	})
	waitConnected(t, p.front.link, p.back.link)
	var addr string
	p.backend, addr = p.back.session(t, "backend", "")
	p.backendAddr = as(t, addr, "backend-box")
	_, p.frontAddr = p.front.session(t, "frontend", "")
	return p
}

// send seals a session message from the frontend device to the backend device, as
// the frontend's daemon would, to the session at to (an address as the frontend
// writes it). It returns what was sealed.
func (p *refusalPair) send(t *testing.T, to, kind, words string) peerproto.Sealed {
	t.Helper()
	target, err := address.Parse(to)
	if err != nil {
		t.Fatal(err)
	}
	me, _ := address.Parse(p.frontAddr)
	env := inbox.New("msg_"+strings.ReplaceAll(words, " ", "")[:8], words, inbox.Metadata{Type: inbox.Type(kind)})
	body, err := inbox.Remote{
		From:     inbox.RemoteSession{Project: me.Project, Session: me.Session},
		To:       inbox.RemoteSession{Project: target.Project, Session: target.Session},
		Envelope: env,
	}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return p.sendBody(t, p.front.link, target.Device, body)
}

func (p *refusalPair) sendBody(t *testing.T, link *PeerLink, device string, body []byte) peerproto.Sealed {
	t.Helper()
	to, err := link.liveRecipient(device)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sealed, err := link.Send(ctx, to, peerproto.Message{Type: inbox.RemoteType, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// neverSeen checks that nothing of words is on the backend session's log or reached
// its model, after a person has given that session a turn of its own.
func (p *refusalPair) neverSeen(t *testing.T, words string) {
	t.Helper()
	nativeCall[api.SubmitResult](t, p.back.c, "session.submit", api.SubmitParams{
		SessionID: p.backend, ClientMsgID: "check-" + words[:4], Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "anything new?"}}},
	})
	entries := p.back.waitFor(t, p.backend, logHasNotice(loop.NoticeTurnCompleted))
	if got := peerMessagesOn(entries); len(got) != 0 {
		t.Fatalf("a refused message is on the log: %+v", got)
	}
	for _, e := range entries {
		data, _ := json.Marshal(e.Item.Body)
		if strings.Contains(string(data), words) {
			t.Fatalf("the log holds the refused words: %s", data)
		}
	}
	if p.back.modelSaw(words) {
		t.Fatal("a refused message reached the model")
	}
}

func (p *refusalPair) waitLogged(t *testing.T, what string) {
	t.Helper()
	waitUntil(t, "the log to say "+what, nativeTimeout, func() bool { return strings.Contains(p.back.logs.String(), what) })
}

// A device the backend never paired, that has the backend's key and envelope key, as
// anyone the backend has messaged could. Under a device id of its own it is unknown;
// under the id of a device the backend did pair it is someone posing as that device.
func TestAMessageFromAnUnpairedDeviceIsRefused(t *testing.T) {
	for device, why := range map[identity.DeviceID]string{"mallory-box": "unknown_sender", "frontend-box": "key_changed"} {
		t.Run(why, func(t *testing.T) {
			p := newRefusalPair(t, "peer device:* * allow\n", true)
			stranger := pairedDevice(t, string(device))
			sl := startLink(t, stranger, []string{p.r.origin}, nil)
			waitConnected(t, sl)
			words := "stranger danger from an unpaired device"
			target, _ := address.Parse(p.backendAddr)
			body, err := inbox.Remote{
				From:     inbox.RemoteSession{Session: "frontend"},
				To:       inbox.RemoteSession{Project: target.Project, Session: target.Session},
				Envelope: inbox.New("msg_stranger", words, inbox.Metadata{Type: inbox.Chat}),
			}.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if _, err := sl.Send(ctx, p.bd.recipient(), peerproto.Message{Type: inbox.RemoteType, Body: body}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the envelope dropped", nativeTimeout, func() bool { return dropped(p.back.link, why) == 1 })
			p.waitLogged(t, "why="+why)
			p.neverSeen(t, words)
		})
	}
}

func TestAMessageFromARevokedDeviceIsRefused(t *testing.T) {
	p := newRefusalPair(t, "peer frontend-box * allow\n", true)
	if _, _, err := cliStore(t, p.bd).RevokeName("frontend-box", false); err != nil {
		t.Fatal(err)
	}
	words := "revoked device still talking"
	p.send(t, p.backendAddr, "chat", words)
	waitUntil(t, "the envelope dropped", nativeTimeout, func() bool { return dropped(p.back.link, "revoked") == 1 })
	p.waitLogged(t, "why=revoked")
	p.neverSeen(t, words)
}

// A device revoked after its message was stored, and before it was delivered: the
// pin is read again at delivery, so it never goes in.
func TestAMessageStoredBeforeARevokeIsRefusedAtDelivery(t *testing.T) {
	p := newRefusalPair(t, "peer frontend-box * allow\n", false)
	words := "sent just before the revoke"
	p.send(t, p.backendAddr, "chat", words)
	waitUntil(t, "the message stored", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Stored == 1 })
	if _, _, err := cliStore(t, p.bd).RevokeName("frontend-box", false); err != nil {
		t.Fatal(err)
	}
	p.back.link.StartDelivery(p.back.srv)
	waitUntil(t, "the refusal", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Refused[remoteNotPaired] == 1 })
	p.waitLogged(t, `msg="peer message refused" why=not_paired`)
	// The refusal is counted and logged before the message leaves the inbox.
	waitUntil(t, "the inbox emptied", nativeTimeout, func() bool {
		msgs, err := p.back.link.Inbox().Messages()
		return err == nil && len(msgs) == 0
	})
	p.neverSeen(t, words)
}

func TestAPausedDaemonDeliversNothingUntilResumed(t *testing.T) {
	p := newRefusalPair(t, "peer frontend-box * allow\n", true)
	store := cliStore(t, p.bd)
	if _, _, err := store.Pause(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the daemon to see the pause", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Paused })
	words := "while the switch was thrown"
	p.send(t, p.backendAddr, "chat", words)
	waitUntil(t, "the envelope held", nativeTimeout, func() bool { return heldCount(p.back.link, "paused") >= 1 })
	p.waitLogged(t, "inbound peer traffic paused")
	p.neverSeen(t, words)
	// Resumed, it comes through the usual checks, and this policy lets it in.
	if _, _, err := store.Resume(); err != nil {
		t.Fatal(err)
	}
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
}

// A pause thrown while a message is in the inbox and not yet delivered holds it there.
func TestAPauseHoldsWhatIsStoredAndNotDelivered(t *testing.T) {
	passes := make(chan struct{}, 1024)
	p := newRefusalPairLink(t, "peer frontend-box * allow\n", false, func(o *PeerLinkOptions) {
		o.pausedPass = func() { passes <- struct{}{} }
	})
	words := "stored before the pause"
	p.send(t, p.backendAddr, "chat", words)
	waitUntil(t, "the message stored", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Stored == 1 })
	store := cliStore(t, p.bd)
	if _, _, err := store.Pause(); err != nil {
		t.Fatal(err)
	}
	p.back.link.StartDelivery(p.back.srv)
	for range 2 { // passes of delivery that came to the pause and stopped there
		select {
		case <-passes:
		case <-time.After(nativeTimeout):
			t.Fatal("delivery never came to the pause")
		}
	}
	p.neverSeen(t, words)
	if msgs, _ := p.back.link.Inbox().Messages(); len(msgs) != 1 {
		t.Fatalf("%d in the inbox, want the one waiting", len(msgs))
	}
	if _, _, err := store.Resume(); err != nil {
		t.Fatal(err)
	}
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
}

func TestAMessageThePolicyDoesntAllowIsRefused(t *testing.T) {
	for name, rules := range map[string]string{
		"no rule":         "",
		"a deny":          "peer frontend-box chat deny\npeer frontend-box * allow\n",
		"another peer":    "peer someone-else * allow\n",
		"another type":    "peer frontend-box ask allow\n",
		"an ask":          "peer frontend-box chat ask\n",
		"with a budget":   "peer frontend-box chat allow budget=10messages/day\n",
		"another key":     "peer key:SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA * allow\n",
		"a deny by key":   "peer key:FRONTEND * deny\npeer frontend-box * allow\n",
		"a sender's name": "peer frontend * allow\n",
		// Written for local sessions, it doesn't reach a paired device (C3-18 M3).
		"a wildcard for local sessions": "peer * * allow\n",
		"a pattern on the name":         "peer frontend-* chat allow\n",
	} {
		t.Run(name, func(t *testing.T) {
			p := newRefusalPair(t, "", true)
			// Written after pairing, when the frontend's key is known. Policy is read
			// for each message, so it holds at once.
			rules = strings.ReplaceAll(rules, "key:FRONTEND", "key:"+identity.Fingerprint(p.fd.key.Public()))
			if err := os.WriteFile(config.UserPolicyPath(p.bd.home), []byte(rules), 0o600); err != nil {
				t.Fatal(err)
			}
			words := "please run the migration now"
			p.send(t, p.backendAddr, "chat", words)
			waitUntil(t, "the refusal", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Refused[api.RemotePolicy] == 1 })
			p.waitLogged(t, `msg="peer message refused" why=policy peer=frontend-box`)
			p.neverSeen(t, words)
		})
	}
}

// A key rule is what the pin's key is, so it lets in the device under any name.
// Allowing every paired device is something a person writes on purpose.
func TestADevicePatternLetsEveryPairedDeviceIn(t *testing.T) {
	p := newRefusalPair(t, "peer device:* chat allow\n", true)
	p.send(t, p.backendAddr, "chat", "hello to all")
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
}

func TestAPolicyOnThePinnedKeyLetsAMessageIn(t *testing.T) {
	p := newRefusalPair(t, "", true)
	rules := "peer key:" + identity.Fingerprint(p.fd.key.Public()) + " chat allow\n"
	if err := os.WriteFile(config.UserPolicyPath(p.bd.home), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	p.send(t, p.backendAddr, "chat", "hello by key")
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
}

func TestAMessageToAWrongTargetIsRefused(t *testing.T) {
	p := newRefusalPair(t, "peer frontend-box * allow\n", true)
	a, err := address.Parse(p.backendAddr)
	if err != nil {
		t.Fatal(err)
	}
	ended, eaddr := p.back.session(t, "finished", "")
	nativeCall[api.Empty](t, p.back.c, "session.delete", api.SessionRef{SessionID: ended})
	for i, to := range []string{
		address.Address{Device: a.Device, Project: a.Project, Session: "no-such-session"}.String(),
		address.Address{Device: a.Device, Project: "another-project", Session: a.Session}.String(),
		address.Address{Device: a.Device, Session: a.Session + "-x"}.String(),
		as(t, eaddr, "backend-box"), // deleted
	} {
		p.send(t, to, "chat", "misaddressed words "+string(rune('a'+i)))
	}
	waitUntil(t, "the refusals", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Refused[api.RemoteNoTarget] == 4 })
	p.waitLogged(t, `why=no_target`)
	p.neverSeen(t, "misaddressed words")
}

// The same envelope again, as a relay or anyone on the path could send it, and the
// same message sealed again by its sender: each is taken once.
func TestAReplayedMessageIsTakenOnce(t *testing.T) {
	p := newRefusalPair(t, "peer frontend-box * allow\n", true)
	words := "deploy the orders service once"
	sealed := p.send(t, p.backendAddr, "chat", words)
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))

	// The relay keeps what it was given once, so the replay comes as an untrusted relay
	// would make it: delivered on the backend's connection again.
	if ack, _ := p.back.link.receive(p.back.link.links[0], sealed.Envelope); !ack {
		t.Fatal("a replay was left to come again")
	}
	waitUntil(t, "the replay taken as one already in", nativeTimeout, func() bool {
		_, in := p.back.link.Status()
		return in.Duplicates+in.Dropped["replay"] >= 1
	})
	p.waitLogged(t, "peer envelope already taken")

	// The same session message in a new envelope, as a sender's daemon that crashed
	// and tried again would seal it.
	target, _ := address.Parse(p.backendAddr)
	me, _ := address.Parse(p.frontAddr)
	body, err := inbox.Remote{
		From:     inbox.RemoteSession{Project: me.Project, Session: me.Session},
		To:       inbox.RemoteSession{Project: target.Project, Session: target.Session},
		Envelope: inbox.New("msg_"+strings.ReplaceAll(words, " ", "")[:8], words, inbox.Metadata{Type: inbox.Chat}),
	}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	p.sendBody(t, p.front.link, "backend-box", body)
	waitUntil(t, "the second envelope delivered", nativeTimeout, func() bool { _, in := p.back.link.Status(); return in.Delivered == 2 })

	nativeCall[api.SubmitResult](t, p.back.c, "session.submit", api.SubmitParams{
		SessionID: p.backend, ClientMsgID: "go", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "go on"}}},
	})
	entries := p.back.waitFor(t, p.backend, logHasNotice(loop.NoticeTurnCompleted))
	if got := peerMessagesOn(entries); len(got) != 1 {
		t.Fatalf("%d messages on the log, want 1", len(got))
	}
	n := 0
	for _, body := range p.back.backend.Requests() {
		n = max(n, strings.Count(string(body), words))
	}
	if n != 1 {
		t.Fatalf("the model read it %d times", n)
	}
}

// What the sender's daemon can't send, it says so to the sender's model, and nothing
// goes: a device not paired, a type that stays on one device, an answer to nothing.
func TestASenderIsToldWhatCantGoToAnotherDevice(t *testing.T) {
	r := runRelay(t, "", "")
	fd, bd := pairedDevice(t, "frontend-box"), pairedDevice(t, "backend-box")
	pairDevices(t, r.origin, fd, bd)
	var to, kind string
	front := startPeerNode(t, fd, r.origin, "peer device:* * allow\n", true, func(body string) replaybackend.Exchange {
		if answered(body) {
			return text("done")
		}
		input := map[string]any{"to": to, "type": kind, "text": "hello"}
		if kind == "answer" {
			input["reply_to"] = "msg_nothing"
		}
		if kind == "result" {
			input["status"] = "completed"
		}
		return toolCall("message", input)
	})
	waitConnected(t, front.link)
	for i, c := range []struct{ to, kind, want string }{
		{"stranger-box/p/s", "chat", "not a paired device"},
		{"backend-box/p/s", "result", "can't go to a session on another device"},
		{"backend-box/p/s", "answer", "asked this session no question"},
	} {
		to, kind = c.to, c.kind
		id, _ := front.session(t, "sender-"+string(rune('a'+i)), "send it")
		out := toolOutput(front.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted)), "message")
		if !strings.Contains(string(out.RawOutput), c.want) {
			t.Fatalf("%s %s: %s", c.to, c.kind, out.RawOutput)
		}
	}
	if _, _, err := cliStore(t, fd).RevokeName("backend-box", false); err != nil {
		t.Fatal(err)
	}
	to, kind = "backend-box/p/s", "chat"
	id, _ := front.session(t, "sender-revoked", "send it")
	out := toolOutput(front.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted)), "message")
	if !strings.Contains(string(out.RawOutput), "revoked") {
		t.Fatalf("%s", out.RawOutput)
	}
	if n := len(waiting(r, bd)); n != 0 {
		t.Fatalf("%d envelopes went to the relay", n)
	}
}
