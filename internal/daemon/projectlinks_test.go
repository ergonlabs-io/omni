package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/pairing"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/projectlink"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// Project links (C3-17) between two daemons paired through a relay, the whole way:
// the person's peer.link* calls, signed statements through the relay and the peer
// inbox, and sessions' messages through the link, checked on both sides.

// sendLine is a prompt that makes a scripted session send one message.
var sendLine = regexp.MustCompile(`SEND to=(\S+) type=(\w+) text=(\w+)`)

func linkScript(body string) replaybackend.Exchange {
	if answered(body) {
		return text("done")
	}
	if m := sendLine.FindStringSubmatch(body); m != nil {
		in := map[string]any{"to": m[1], "type": m[2], "text": m[3]}
		switch m[2] {
		case "ask":
			in["topic"] = "orders"
		case "subscribe":
			in["topic"], in["paths"] = "contract", []string{"contract.md"}
		case "notify":
			in["topic"] = "contract"
		}
		return toolCall("message", in)
	}
	return text("nothing to do")
}

// wireLog is every message body a node opened, as it was sealed: what crossed the
// wire, before anything here read it.
type wireLog struct {
	mu     sync.Mutex
	bodies []string
}

func (w *wireLog) hook(o *PeerLinkOptions) {
	o.openHook = func(d *peerproto.Delivered) error {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.bodies = append(w.bodies, d.Type+" "+string(d.Body))
		return nil
	}
}

func (w *wireLog) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.bodies)
}

// linkPair is two paired daemons, a project on each, and an idle session called
// backend in the back's.
type linkPair struct {
	r                   *testRelay
	fd, bd              *testDevice
	front, back         *peerNode
	frontDir, backDir   string
	frontPrj, backPrj   event.ProjectID
	frontend, backend   event.SessionID
	frontArts, backArts *artifacts.ProjectStore
	wire                *wireLog
	n                   int
}

// withStores gives a node a project artifact store, for subscriptions, and a day
// ledger, for wakes.
func withStores(d *testDevice, arts **artifacts.ProjectStore) func(*api.Config) {
	return func(c *api.Config) {
		*arts = artifacts.NewProjectStore(d.home)
		c.ProjectArtifacts = *arts
		c.Spend = breaker.OpenDay(filepath.Join(d.home, "spend"))
		c.NotificationWindow = 20 * time.Millisecond
	}
}

func newLinkPair(t *testing.T, frontName, backName, frontRules, backRules string, pairOpts ...func(*pairing.Options)) *linkPair {
	t.Helper()
	p := &linkPair{r: runRelay(t, "", ""), wire: &wireLog{}}
	p.fd, p.bd = pairedDevice(t, frontName), pairedDevice(t, backName)
	pairDevices(t, p.r.origin, p.fd, p.bd, pairOpts...)
	p.front = startPeerNodeLink(t, p.fd, p.r.origin, frontRules, true, linkScript, p.wire.hook, withStores(p.fd, &p.frontArts))
	p.back = startPeerNodeLink(t, p.bd, p.r.origin, backRules, true, linkScript, p.wire.hook, withStores(p.bd, &p.backArts))
	waitConnected(t, p.front.link, p.back.link)
	p.frontDir, p.backDir = folder(t), folder(t)
	frontend := p.front.sessionIn(t, p.frontDir, "frontend", "")
	p.frontend, p.frontPrj = frontend.ID, frontend.ProjectID
	backend := p.back.sessionIn(t, p.backDir, "backend", "")
	p.backend, p.backPrj = backend.ID, backend.ProjectID
	return p
}

func (n *peerNode) sessionIn(t *testing.T, dir, name, prompt string) api.Session {
	t.Helper()
	params := api.CreateSessionParams{ClientMsgID: "make-" + name, Path: dir, Model: "claude-test", Name: name}
	if prompt != "" {
		params.Input = &api.Input{Content: []event.Part{{Type: event.PartText, Text: prompt}}}
	}
	return nativeCall[api.SessionResult](t, n.c, "session.create", params).Session
}

// send has a new session in dir send one message, and returns its message call
// once it has ended.
func (p *linkPair) send(t *testing.T, n *peerNode, dir, to, kind string) (event.SessionID, event.ToolCall) {
	t.Helper()
	p.n++
	name := fmt.Sprintf("sender-%d", p.n)
	id := n.sessionIn(t, dir, name, fmt.Sprintf("SEND to=%s type=%s text=word%d", to, kind, p.n)).ID
	var call event.ToolCall
	n.waitFor(t, id, func(entries []event.Entry) bool {
		for _, e := range entries {
			if c, ok := e.Item.Body.(event.ToolCall); ok && c.Tool == "message" && (c.Status == event.ToolCompleted || c.Status == event.ToolFailed) {
				call = c
				return true
			}
		}
		return false
	})
	return id, call
}

func (n *peerNode) links(t *testing.T) []api.ProjectLink {
	t.Helper()
	return nativeCall[api.PeerLinksResult](t, n.c, "peer.links", api.Empty{}).Links
}

func (n *peerNode) linkState(t *testing.T, id string) string {
	t.Helper()
	for _, l := range n.links(t) {
		if l.ID == id {
			return l.State
		}
	}
	return ""
}

func (n *peerNode) waitLink(t *testing.T, id, state string) api.ProjectLink {
	t.Helper()
	waitUntil(t, "link "+id+" "+state+" on "+string(n.dev.device), nativeTimeout, func() bool { return n.linkState(t, id) == state })
	for _, l := range n.links(t) {
		if l.ID == id {
			return l
		}
	}
	return api.ProjectLink{}
}

// offer has the front offer the back a link: the front calls the back's project
// orders-api, gives give and wants want.
func (p *linkPair) offer(t *testing.T, give, want []string) string {
	t.Helper()
	got := nativeCall[api.PeerLinkResult](t, p.front.c, "peer.linkOffer", api.PeerLinkOfferParams{
		Device: string(p.bd.device), ProjectID: p.frontPrj, Name: "orders-api", Give: give, Want: want,
	}).Link
	if got.State != "offered" || got.Role != "proposer" {
		t.Fatalf("the offer: %+v", got)
	}
	p.back.waitLink(t, got.ID, "incoming")
	return got.ID
}

// link makes a link both owners signed: the back calls the front's project
// storefront.
func (p *linkPair) link(t *testing.T, give, want []string) string {
	t.Helper()
	id := p.offer(t, give, want)
	nativeCall[api.PeerLinkResult](t, p.back.c, "peer.linkAccept", api.PeerLinkAcceptParams{LinkID: id, ProjectID: p.backPrj, Name: "storefront"})
	p.front.waitLink(t, id, "active")
	return id
}

// craft sends the back a session message from the front's daemon as it is, past
// the front's own checks, to see what the back does with it.
func (p *linkPair) craft(t *testing.T, r inbox.Remote) {
	t.Helper()
	body, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	if err := remoteMail(p.front.link).Send(ctx, string(p.bd.device), inbox.RemoteMsgID("crafted", r.Envelope.MessageID), body); err != nil {
		t.Fatal(err)
	}
}

func (p *linkPair) waitRefused(t *testing.T, reason string, n int64) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d refused for %s", n, reason), nativeTimeout, func() bool {
		_, in := p.back.link.Status()
		return in.Refused[reason] >= n
	})
}

func (n *peerNode) project(t *testing.T, id event.ProjectID) (project.Project, error) {
	t.Helper()
	return nativeCall[api.ProjectResult](t, n.c, "project.get", api.ProjectRef{ProjectID: id}).Project, nil
}

// writeRules replaces a node's owner's policy file. It is read at each check.
func writeRules(n *peerNode, rules string) error {
	return os.WriteFile(config.UserPolicyPath(n.dev.home), []byte(rules), 0o600)
}

func peerMessagesFrom(entries []event.Entry, from string) int {
	n := 0
	for _, m := range peerMessagesOn(entries) {
		if m.From == from {
			n++
		}
	}
	return n
}

// A link needs both owners' signatures. An offer alone grants nothing either way,
// and the other side can't widen it: an accept over terms it changed, signed by it
// alone, is dropped, and the offer stays an offer.
func TestAProjectLinkTakesBothOwnersSignatures(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	// The front gives read and wants ask: each side sees the same terms from its own
	// end.
	id := p.offer(t, []string{"read"}, []string{"ask"})
	to := "backend-box/orders-api/backend"

	// The offer alone: the front can't send through it.
	_, call := p.send(t, p.front, p.frontDir, to, "chat")
	if call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "offered") {
		t.Fatalf("a message through an offer: %s %s", call.Status, call.RawOutput)
	}

	// The back widens what it gets (wake in the front's project) and signs alone.
	stored, ok, err := p.back.link.plinks.Get(id)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	offer, err := projectlink.Parse(stored.Statement)
	if err != nil {
		t.Fatal(err)
	}
	widened := offer
	widened.Terms.ToAcceptor |= projectlink.Ask | projectlink.Wake
	forged, err := widened.Accept(p.bd.key)
	if err != nil {
		t.Fatal(err)
	}
	_, recipient, err := p.back.link.linkRecipient(p.fd.key.Public())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	if err := p.back.link.sendLink(ctx, recipient, forged); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the forged accept dropped", nativeTimeout, func() bool {
		return strings.Contains(p.front.logs.String(), "project link accept dropped")
	})
	if got := p.front.linkState(t, id); got != "offered" {
		t.Fatalf("a widened accept made the link %s", got)
	}

	// Accepted as offered, it holds on both sides, with the grants both signed.
	accepted := nativeCall[api.PeerLinkResult](t, p.back.c, "peer.linkAccept", api.PeerLinkAcceptParams{LinkID: id, ProjectID: p.backPrj, Name: "storefront"}).Link
	if accepted.State != "active" || !slices.Equal(accepted.Gives, []string{"ask"}) || !slices.Equal(accepted.Receives, []string{"read"}) {
		t.Fatalf("accepted: %+v", accepted)
	}
	front := p.front.waitLink(t, id, "active")
	if !slices.Equal(front.Gives, []string{"read"}) || !slices.Equal(front.Receives, []string{"ask"}) {
		t.Fatalf("the front's link: %+v", front)
	}
	_, call = p.send(t, p.front, p.frontDir, to, "chat")
	if call.Status != event.ToolCompleted {
		t.Fatalf("a message through the link: %s %s", call.Status, call.RawOutput)
	}
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
}

// Each side chooses its own name for the other's project, and the messages say
// neither project's own name: the back sees the front's sessions as
// frontend-box/storefront/..., and the front sees the back's as
// backend-box/orders-api/..., whatever the projects are called. Nothing that
// crosses the wire, link statements or session messages, holds either project's
// folder, ID or name.
func TestEachSideNamesTheOthersProjectAndNoPathCrosses(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	p.link(t, []string{"ask"}, []string{"ask"})

	rename := func(n *peerNode, id event.ProjectID, name string) {
		nativeCall[api.ProjectResult](t, n.c, "project.update", api.UpdateProjectParams{ProjectID: id, Name: &name})
	}
	rename(p.front, p.frontPrj, "zebra-front-secret")
	rename(p.back, p.backPrj, "yak-back-secret")
	sender, call := p.send(t, p.front, p.frontDir, "backend-box/orders-api/backend", "chat")
	if call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	got := p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
	from := fmt.Sprintf("frontend-box/storefront/sender-%d", p.n)
	if peerMessagesFrom(got, from) != 1 {
		t.Fatalf("the message isn't from %s: %+v", from, peerMessagesOn(got))
	}
	// The back replies to the address it saw, through the same link.
	_, call = p.send(t, p.back, p.backDir, from, "chat")
	if call.Status != event.ToolCompleted {
		t.Fatalf("the reply: %s %s", call.Status, call.RawOutput)
	}
	back := p.front.waitFor(t, sender, peerMessageOfType("chat"))
	if m := peerMessagesOn(back); len(m) != 1 || !strings.HasPrefix(m[0].From, "backend-box/orders-api/") {
		t.Fatalf("the reply came from %+v", m)
	}

	frontProject, err := p.front.project(t, p.frontPrj)
	if err != nil {
		t.Fatal(err)
	}
	backProject, err := p.back.project(t, p.backPrj)
	if err != nil {
		t.Fatal(err)
	}
	secret := []string{p.frontDir, p.backDir, string(p.frontPrj), string(p.backPrj), frontProject.Name, backProject.Name, p.fd.home, p.bd.home}
	wire := p.wire.all()
	var links, sessions int
	for _, body := range wire {
		switch {
		case strings.HasPrefix(body, projectlink.MessageType+" "):
			links++
		case strings.HasPrefix(body, inbox.RemoteType+" "):
			sessions++
		}
		for _, s := range secret {
			if s != "" && strings.Contains(body, s) {
				t.Fatalf("%q crossed the wire in %q", s, body)
			}
		}
	}
	if links < 2 || sessions < 2 {
		t.Fatalf("saw %d link statements and %d session messages", links, sessions)
	}
}

// Either side revokes alone, and the next message is refused: a message the other
// side sent before it heard is refused here, and once it has heard, it refuses to
// send at all.
func TestEitherSideRevokesAndTheNextMessageIsRefused(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	id := p.link(t, []string{"ask"}, []string{"ask"})
	to := "backend-box/orders-api/backend"
	if _, call := p.send(t, p.front, p.frontDir, to, "chat"); call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))

	// The front doesn't hear of the revoke yet.
	if _, _, err := cliStore(t, p.fd).Pause(); err != nil {
		t.Fatal(err)
	}
	revoked := nativeCall[api.PeerLinkResult](t, p.back.c, "peer.linkRevoke", api.PeerLinkRef{LinkID: id}).Link
	if revoked.State != "revoked" || revoked.RevokedBy != "me" {
		t.Fatalf("%+v", revoked)
	}
	if _, call := p.send(t, p.front, p.frontDir, to, "chat"); call.Status != event.ToolCompleted {
		t.Fatalf("the front, not knowing: %s %s", call.Status, call.RawOutput)
	}
	p.waitRefused(t, api.RemoteNoLink, 1)
	if n := len(peerMessagesOn(p.back.entries(t, p.backend))); n != 1 {
		t.Fatalf("%d messages on the back's session after the revoke", n)
	}

	// Now the front hears, and refuses to send through it.
	if _, _, err := cliStore(t, p.fd).Resume(); err != nil {
		t.Fatal(err)
	}
	if l := p.front.waitLink(t, id, "revoked"); l.RevokedBy != "peer" {
		t.Fatalf("%+v", l)
	}
	if _, call := p.send(t, p.front, p.frontDir, to, "chat"); call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "revoked") {
		t.Fatalf("after the revoke: %s %s", call.Status, call.RawOutput)
	}
	// And a revoked link can't be accepted back into being.
	callErr(t, p.back.c, "peer.linkAccept", api.PeerLinkAcceptParams{LinkID: id, ProjectID: p.backPrj, Name: "storefront"})
}

// Ask, read and wake are the link's, not the peer's. With every peer rule the back
// could write for the front, the front gets what the link gives and no more, and
// what the link gives needs no peer rule at all.
func TestGrantsAttachToTheLinkNotThePeer(t *testing.T) {
	broad := "peer frontend-box * allow\npeer key:%s * allow\npeer device:* * allow\npeer frontend-box wake allow\n"
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	id := p.link(t, nil, []string{"read"}) // the back gives the front read alone
	if err := writeRules(p.back, fmt.Sprintf(broad, identity.Fingerprint(p.fd.key.Public()))); err != nil {
		t.Fatal(err)
	}
	ask := inbox.Remote{From: inbox.RemoteSession{Session: "asker"}, To: inbox.RemoteSession{Session: "backend"}, Link: id,
		Envelope: inbox.New("crafted-ask", "what is the contract?", inbox.Metadata{Type: inbox.Ask, Topic: "orders"})}
	p.craft(t, ask)
	p.waitRefused(t, api.RemotePolicy, 1)
	chat := ask
	chat.Envelope = inbox.New("crafted-chat", "hello", inbox.Metadata{Type: inbox.Chat})
	p.craft(t, chat)
	p.waitRefused(t, api.RemotePolicy, 2)
	if n := len(peerMessagesOn(p.back.entries(t, p.backend))); n != 0 {
		t.Fatalf("%d messages the link doesn't grant got in", n)
	}
	// The front's own side goes by the same grants: it was given no ask.
	if _, call := p.send(t, p.front, p.frontDir, "backend-box/orders-api/backend", "chat"); call.Status != event.ToolFailed {
		t.Fatalf("the front sent what the link doesn't give it: %s %s", call.Status, call.RawOutput)
	}

	// A second link, giving ask, with no peer rules at all: in.
	if err := writeRules(p.back, ""); err != nil {
		t.Fatal(err)
	}
	other := p.back.sessionIn(t, folder(t), "other-backend", "")
	id2 := nativeCall[api.PeerLinkResult](t, p.front.c, "peer.linkOffer", api.PeerLinkOfferParams{Device: "backend-box", ProjectID: p.frontPrj, Name: "billing", Want: []string{"ask"}}).Link.ID
	p.back.waitLink(t, id2, "incoming")
	nativeCall[api.PeerLinkResult](t, p.back.c, "peer.linkAccept", api.PeerLinkAcceptParams{LinkID: id2, ProjectID: other.ProjectID, Name: "storefront-2"})
	p.front.waitLink(t, id2, "active")
	if _, call := p.send(t, p.front, p.frontDir, "backend-box/billing/other-backend", "chat"); call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	p.back.waitFor(t, other.ID, peerMessageOfType("chat"))
}

// A session in a linked project is reached from another device only through a
// link: not by its project's name, not by its ID, whatever the peer rules say; a
// link reaches only its own project's sessions; and a linked project's sessions
// send to other devices only through links of their own project's.
func TestALinkedProjectIsReachedOnlyThroughALink(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "peer backend-box * allow\n", "peer frontend-box * allow\n")
	id := p.link(t, []string{"ask"}, []string{"ask"})
	backProject, err := p.back.project(t, p.backPrj)
	if err != nil {
		t.Fatal(err)
	}
	// Crafted, past the front's own checks: by the project's own name, then by ID.
	byName := inbox.Remote{From: inbox.RemoteSession{Session: "x"}, To: inbox.RemoteSession{Project: backProject.Name, Session: "backend"},
		Envelope: inbox.New("by-name", "hello", inbox.Metadata{Type: inbox.Chat})}
	p.craft(t, byName)
	p.waitRefused(t, api.RemoteNoLink, 1)
	byID := byName
	byID.To, byID.Envelope = inbox.RemoteSession{Session: string(p.backend)}, inbox.New("by-id", "hello", inbox.Metadata{Type: inbox.Chat})
	p.craft(t, byID)
	// An ID with no project names a session with none, so this one isn't there.
	p.waitRefused(t, api.RemoteNoTarget, 1)
	// Through the link, to a session of another project on the back.
	elsewhere := p.back.sessionIn(t, folder(t), "elsewhere", "")
	stray := inbox.Remote{From: inbox.RemoteSession{Session: "x"}, To: inbox.RemoteSession{Session: "elsewhere"}, Link: id,
		Envelope: inbox.New("stray", "hello", inbox.Metadata{Type: inbox.Chat})}
	p.craft(t, stray)
	p.waitRefused(t, api.RemoteNoTarget, 2)
	if n := len(peerMessagesOn(p.back.entries(t, p.backend))) + len(peerMessagesOn(p.back.entries(t, elsewhere.ID))); n != 0 {
		t.Fatalf("%d messages got in around the link", n)
	}
	// The same rules still reach a project with no link, as before links.
	unlinked := p.back.sessionIn(t, folder(t), "unlinked", "")
	plain := byName
	plain.To, plain.Envelope = inbox.RemoteSession{Session: "unlinked"}, inbox.New("plain", "hello", inbox.Metadata{Type: inbox.Chat})
	unlinkedProject, err := p.back.project(t, unlinked.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	plain.To.Project = unlinkedProject.Name
	p.craft(t, plain)
	p.back.waitFor(t, unlinked.ID, peerMessageOfType("chat"))

	// On the front: a session of another project can't use the link's name, and a
	// session of the linked project can't go around it.
	if _, call := p.send(t, p.front, folder(t), "backend-box/orders-api/backend", "chat"); call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "another project") {
		t.Fatalf("another project through the link: %s %s", call.Status, call.RawOutput)
	}
	if _, call := p.send(t, p.front, p.frontDir, "backend-box/"+unlinkedProject.Name+"/unlinked", "chat"); call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "only through a project link") {
		t.Fatalf("a linked project around its link: %s %s", call.Status, call.RawOutput)
	}
}

// Two devices of one person link their projects the same way, with nothing for
// being one person's: a rule for all of the person's own devices doesn't reach a
// linked project, and the link does.
func TestOnePersonsDevicesLinkTheSameWay(t *testing.T) {
	p := newLinkPair(t, "vignesh-laptop", "vignesh-phone", "peer device:* * allow\n", "peer device:* * allow\n")
	backProject, err := p.back.project(t, p.backPrj)
	if err != nil {
		t.Fatal(err)
	}
	id := p.link(t, []string{"ask"}, []string{"ask"})
	p.craft(t, inbox.Remote{From: inbox.RemoteSession{Session: "x"}, To: inbox.RemoteSession{Project: backProject.Name, Session: "backend"},
		Envelope: inbox.New("own-device", "hello", inbox.Metadata{Type: inbox.Chat})})
	p.waitRefused(t, api.RemoteNoLink, 1)
	if _, call := p.send(t, p.front, p.frontDir, "vignesh-phone/orders-api/backend", "chat"); call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	got := p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
	if m := peerMessagesOn(got); len(m) != 1 || !strings.HasPrefix(m[0].From, "vignesh-laptop/storefront/") {
		t.Fatalf("%+v", m)
	}
	if l := p.back.links(t); len(l) != 1 || l[0].ID != id || l[0].Peer != "vignesh-laptop" {
		t.Fatalf("%+v", l)
	}
}

// A device whose omni doesn't read version 6 bodies is never offered a link, so no
// link field can go to it.
func TestAnOlderDeviceIsNeverOfferedALink(t *testing.T) {
	old := func(o *pairing.Options) { o.MessageVersions = []uint8{1, 2, 3, 4, 5} }
	p := newLinkPair(t, "frontend-box", "backend-box", "", "", old)
	e := callErr(t, p.front.c, "peer.linkOffer", api.PeerLinkOfferParams{Device: "backend-box", ProjectID: p.frontPrj, Name: "orders-api", Want: []string{"ask"}})
	if !strings.Contains(e.Message, "update omni") {
		t.Fatalf("%+v", e)
	}
	if l := p.front.links(t); len(l) != 0 {
		t.Fatalf("an offer kept for an older device: %+v", l)
	}
	// A note sent after it, over the same relay, has been opened by the time any
	// statement sent before it would have been.
	sendNote(t, p.front.link, p.fd, "backend-box", "after the refused offer")
	waitUntil(t, "the note to cross the wire", nativeTimeout, func() bool {
		return slices.Contains(p.wire.all(), "test.note after the refused offer")
	})
	for _, body := range p.wire.all() {
		if strings.HasPrefix(body, projectlink.MessageType) {
			t.Fatal("a link statement went to an older device")
		}
	}
}

// fakeLinks is a link store with no relays behind it, for a daemon with a fake
// transport.
type fakeLinks struct{ store *projectlink.Store }

func (f fakeLinks) Store() *projectlink.Store { return f.store }
func (fakeLinks) Offer(context.Context, string, event.ProjectID, string, projectlink.Grants, projectlink.Grants) (projectlink.Record, error) {
	return projectlink.Record{}, errors.New("no relays")
}
func (fakeLinks) Accept(context.Context, string, event.ProjectID, string) (projectlink.Record, error) {
	return projectlink.Record{}, errors.New("no relays")
}
func (f fakeLinks) Revoke(_ context.Context, id string) (projectlink.Record, error) {
	return f.store.Revoke(id, projectlink.ByMe)
}

// linkedTransport is the wake fixture's transport to a device that reads links.
type linkedTransport struct{ *wakeTransport }

func (linkedTransport) MessageVersion(string) (int, error) { return inbox.LinkVersion, nil }

// newLinkedWake is a wake fixture whose owner's project is linked with the asking
// peer, the link giving it gives.
func newLinkedWake(t *testing.T, rules string, gives projectlink.Grants, script ...replaybackend.Exchange) (*wakeFixture, string) {
	t.Helper()
	var store *projectlink.Store
	f := newWakeFixtureWith(t, rules, api.Budget{}, func(f *wakeFixture, c *api.Config) {
		store = projectlink.Open(f.home)
		c.Links = fakeLinks{store}
		c.Remote = linkedTransport{f.remote}
	}, script...)
	id := projectlink.NewID().String()
	if err := store.AddOffered(projectlink.Record{ID: id, PeerKey: wakePeerKey, Peer: "friend-box", Project: f.owner.ProjectID, Name: "friend-project",
		Gives: gives, Receives: projectlink.Ask, Created: time.Now(), Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Activate(id, []byte("link")); err != nil {
		t.Fatal(err)
	}
	return f, id
}

func (f *wakeFixture) askThrough(t *testing.T, link, id, text string) api.RemoteDelivered {
	t.Helper()
	body, err := (inbox.Remote{From: inbox.RemoteSession{Session: "asker"}, To: inbox.RemoteSession{Session: f.to.Session}, Link: link,
		Envelope: inbox.New(id, text, inbox.Metadata{Type: inbox.Ask, Topic: "orders-" + id})}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.s.TakeRemote(context.Background(), api.RemoteInbound{Peer: "friend-box", PeerKey: wakePeerKey, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Wake is the link's grant: a link that gives it wakes a session with no peer rule
// at all, and a link that doesn't give read wakes a fork that reads nothing. Its
// answer goes back through the link, with no project named.
func TestALinksWakeGrantWakesAndItsReadGrantBoundsTheFork(t *testing.T) {
	f, link := newLinkedWake(t, "", projectlink.Ask|projectlink.Wake,
		toolCallAs("read1", "read", map[string]any{"path": "contract.txt"}), text("From what I remember, 201."))
	if err := os.WriteFile(filepath.Join(f.root, "contract.txt"), []byte("current contract\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := f.askThrough(t, link, "q1", "what does POST /orders return?"); out.Waiting {
		t.Fatal("a link's wake grant didn't wake")
	}
	f.waitNotice(t)
	forks := f.forks(t)
	if len(forks) != 1 || forks[0].Wake.Link != link || !forks[0].Wake.NoReads || forks[0].Wake.From != "friend-box/friend-project/asker" {
		t.Fatalf("forks: %+v", forks[0].Wake)
	}
	read := toolOutput(f.entries(t, forks[0].ID), "read")
	if read == nil || read.Status == event.ToolCompleted || strings.Contains(string(read.RawOutput), "current contract") {
		t.Fatalf("a fork with no read grant read: %+v", read)
	}
	wakeWait(t, "the answer", func() bool { return len(f.remote.messages()) == 1 })
	answer := f.remote.messages()[0]
	if answer.Link != link || answer.From.Project != "" || answer.To.Project != "" || answer.To.Session != "asker" || answer.Envelope.Metadata.Type != inbox.Answer {
		t.Fatalf("answer: %+v", answer)
	}
}

// A peer's wake rule is no wake grant for a linked project: only the link's is.
func TestAPeerWakeRuleDoesNotWakeALinkedProject(t *testing.T) {
	f, link := newLinkedWake(t, "peer friend-box * allow\npeer friend-box wake allow", projectlink.Ask|projectlink.Read, text("never sent"))
	out := f.askThrough(t, link, "q1", "what does POST /orders return?")
	if !out.Waiting || len(f.forks(t)) != 0 || len(f.backend.Requests()) != 0 {
		t.Fatal("a peer rule woke a linked project")
	}
	if req := f.approval(t); !strings.Contains(req.Title, "no wake grant") || req.Wake == nil || req.Wake.Link != link || req.Wake.NoReads {
		t.Fatalf("%s %+v", req.Title, req.Wake)
	}
}

// craftTo is a crafted message from the front through link to a session on the
// back.
func craftTo(link, to, id string, meta inbox.Metadata) inbox.Remote {
	return inbox.Remote{From: inbox.RemoteSession{Session: "frontend"}, To: inbox.RemoteSession{Session: to}, Link: link,
		Envelope: inbox.New(id, "words", meta)}
}

func askedID(t *testing.T, entries []event.Entry, kind string) string {
	t.Helper()
	for _, m := range peerMessagesOn(entries) {
		if m.Type == kind {
			var env inbox.Envelope
			if err := json.Unmarshal(m.Body, &env); err != nil {
				t.Fatal(err)
			}
			return env.MessageID
		}
	}
	t.Fatalf("no %s", kind)
	return ""
}

// A reply through a link counts as one only when it answers something sent through
// that link: an answer this session's ask, a review comment its review request, a
// notify its subscription's topic. Anything else is an unsolicited message and
// needs the link's ask grant, which the back here doesn't give.
func TestAnUnsolicitedReplyThroughALinkNeedsAsk(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	link := p.link(t, []string{"ask", "read"}, []string{"read"}) // the back gives the front read alone
	p.craft(t, craftTo(link, "backend", "a1", inbox.Metadata{Type: inbox.Answer, ReplyTo: "msg_never_asked"}))
	p.waitRefused(t, api.RemotePolicy, 1)
	p.craft(t, craftTo(link, "backend", "r1", inbox.Metadata{Type: inbox.ReviewComment, ReplyTo: "msg_never_asked"}))
	p.waitRefused(t, api.RemotePolicy, 2)
	p.craft(t, craftTo(link, "backend", "n1", inbox.Metadata{Type: inbox.Notify, Topic: "contract"}))
	p.waitRefused(t, api.RemotePolicy, 3)
	if n := len(peerMessagesOn(p.back.entries(t, p.backend))); n != 0 {
		t.Fatalf("%d unsolicited replies got in", n)
	}

	// The back asks and subscribes through the link; the replies to those get in,
	// and only to the session that sent them.
	asker, call := p.send(t, p.back, p.backDir, "frontend-box/storefront/frontend", "ask")
	if call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	askerName := fmt.Sprintf("sender-%d", p.n)
	asked := askedID(t, p.front.waitFor(t, p.frontend, peerMessageOfType("ask")), "ask")
	if err := os.WriteFile(filepath.Join(p.frontDir, "contract.md"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	subscriber, call := p.send(t, p.back, p.backDir, "frontend-box/storefront/frontend", "subscribe")
	if call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	subscriberName := fmt.Sprintf("sender-%d", p.n)

	p.craft(t, craftTo(link, "backend", "a2", inbox.Metadata{Type: inbox.Answer, ReplyTo: asked}))
	p.waitRefused(t, api.RemotePolicy, 4) // another session's ask
	p.craft(t, craftTo(link, askerName, "a3", inbox.Metadata{Type: inbox.Answer, ReplyTo: asked}))
	p.back.waitFor(t, asker, peerMessageOfType("answer"))
	p.craft(t, craftTo(link, subscriberName, "n2", inbox.Metadata{Type: inbox.Notify, Topic: "contract"}))
	p.back.waitFor(t, subscriber, peerMessageOfType("notify"))
	p.craft(t, craftTo(link, subscriberName, "n3", inbox.Metadata{Type: inbox.Notify, Topic: "billing"}))
	p.waitRefused(t, api.RemotePolicy, 5) // a topic it didn't subscribe to
}

// The owner's rules still narrow a link: a rule that asks a person keeps a message
// out that the link would let in, as a message from another device can't wait for
// a person.
func TestAnOwnerAskRuleStillNarrowsALink(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "peer frontend-box chat ask\n")
	link := p.link(t, nil, []string{"ask"})
	p.craft(t, craftTo(link, "backend", "c1", inbox.Metadata{Type: inbox.Chat}))
	p.waitRefused(t, api.RemotePolicy, 1)
	if err := writeRules(p.back, ""); err != nil {
		t.Fatal(err)
	}
	p.craft(t, craftTo(link, "backend", "c2", inbox.Metadata{Type: inbox.Chat}))
	p.back.waitFor(t, p.backend, peerMessageOfType("chat"))
}

// A name this device gives a project link is never also the peer's own name for a
// project it sends from without one: such a message would read here as one from
// the linked project.
func TestALinkNameIsNeverAnUnlinkedProjectsName(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "peer frontend-box * allow\n")
	p.link(t, []string{"ask"}, []string{"ask"}) // the back calls the front's project storefront
	other := p.back.sessionIn(t, folder(t), "other", "")
	otherProject, _ := p.back.project(t, other.ProjectID)
	posing := inbox.Remote{From: inbox.RemoteSession{Project: "storefront", Session: "x"}, To: inbox.RemoteSession{Project: otherProject.Name, Session: "other"},
		Envelope: inbox.New("posing", "hello", inbox.Metadata{Type: inbox.Chat})}
	p.craft(t, posing)
	p.waitRefused(t, api.RemoteNoLink, 1)
	posing.Envelope = inbox.New("posing-sub", "", inbox.Metadata{Type: inbox.Subscribe, Topic: "contract", Paths: []string{"contract.md"}})
	p.craft(t, posing)
	p.waitRefused(t, api.RemoteNoLink, 2)
	if subs, err := p.backArts.Subscriptions(context.Background(), string(other.ProjectID), time.Now()); err != nil || len(subs) != 0 {
		t.Fatalf("%+v %v", subs, err)
	}
	// Another name is the peer's own, as before links.
	honest := posing
	honest.From.Project, honest.Envelope = "elsewhere", inbox.New("honest", "hello", inbox.Metadata{Type: inbox.Chat})
	p.craft(t, honest)
	got := p.back.waitFor(t, other.ID, peerMessageOfType("chat"))
	if peerMessagesFrom(got, "frontend-box/elsewhere/x") != 1 {
		t.Fatalf("%+v", peerMessagesOn(got))
	}
}

// A subscription made through a link goes with that link, and a new link under the
// same names doesn't bring it back.
func TestASubscriptionGoesWithItsLink(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	link := p.link(t, []string{"ask"}, []string{"ask", "read"})
	if err := os.WriteFile(filepath.Join(p.backDir, "contract.md"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, call := p.send(t, p.front, p.frontDir, "backend-box/orders-api/backend", "subscribe"); call.Status != event.ToolCompleted {
		t.Fatalf("%s %s", call.Status, call.RawOutput)
	}
	subs := func() []artifacts.Subscription {
		got, err := p.backArts.Subscriptions(context.Background(), string(p.backPrj), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	waitUntil(t, "the subscription", nativeTimeout, func() bool { return len(subs()) == 1 })
	if got := subs()[0]; got.Link != link || got.Subscriber != "frontend-box/storefront/sender-1" {
		t.Fatalf("%+v", got)
	}
	nativeCall[api.PeerLinkResult](t, p.front.c, "peer.linkRevoke", api.PeerLinkRef{LinkID: link})
	waitUntil(t, "the subscription dropped", nativeTimeout, func() bool { return len(subs()) == 0 })
	// A new link, under the same names both sides.
	again := p.link(t, []string{"ask"}, []string{"ask", "read"})
	p.back.waitLink(t, again, "active")
	// A note sent from the front once the new link is up, over the same relay, has been
	// opened by the back by the time any subscription the front re-sent with the link would have been.
	sendNote(t, p.front.link, p.fd, "backend-box", "after the new link")
	waitUntil(t, "the note to cross the wire", nativeTimeout, func() bool {
		return slices.Contains(p.wire.all(), "test.note after the new link")
	})
	if n := len(subs()); n != 0 {
		t.Fatalf("%d subscriptions came back with a new link", n)
	}
}

// Nothing any linked message sends names either project or a folder: asks, the
// answer a woken session sends back, subscriptions with their paths and receipts,
// notifies, and an escalation to the other side's person.
func TestNoLinkedMessageNamesAProject(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "peer backend-box escalate allow\n", "peer frontend-box escalate allow\n")
	link := p.link(t, []string{"ask", "read"}, []string{"ask", "read", "wake"})
	rename := func(n *peerNode, id event.ProjectID, name string) {
		nativeCall[api.ProjectResult](t, n.c, "project.update", api.UpdateProjectParams{ProjectID: id, Name: &name})
	}
	rename(p.front, p.frontPrj, "zebra-front-secret")
	rename(p.back, p.backPrj, "yak-back-secret")
	if err := os.WriteFile(filepath.Join(p.backDir, "contract.md"), []byte("v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("back log:\n%s\nbackend:%s", p.back.logs, describe(p.back.entries(t, p.backend)))
		}
	})
	// An ask wakes the idle backend, and its answer comes back through the link.
	asker, call := p.send(t, p.front, p.frontDir, "backend-box/orders-api/backend", "ask")
	if call.Status != event.ToolCompleted {
		t.Fatalf("ask: %s %s", call.Status, call.RawOutput)
	}
	p.front.waitFor(t, asker, peerMessageOfType("answer"))
	// A subscription with paths, and its receipt.
	subscriber, call := p.send(t, p.front, p.frontDir, "backend-box/orders-api/backend", "subscribe")
	if call.Status != event.ToolCompleted || !strings.Contains(string(call.RawOutput), "contract.md") {
		t.Fatalf("subscribe: %s %s", call.Status, call.RawOutput)
	}
	// A notify back to it.
	if _, call := p.send(t, p.back, p.backDir, fmt.Sprintf("frontend-box/storefront/sender-%d", p.n), "notify"); call.Status != event.ToolCompleted {
		t.Fatalf("notify: %s %s", call.Status, call.RawOutput)
	}
	p.front.waitFor(t, subscriber, peerMessageOfType("notify"))
	// An escalation from the linked project to the back's person.
	if _, call := p.send(t, p.front, p.frontDir, "backend-box", "escalate"); call.Status != event.ToolCompleted {
		t.Fatalf("escalate: %s %s", call.Status, call.RawOutput)
	}
	waitUntil(t, "the escalation", nativeTimeout, func() bool {
		return len(nativeCall[api.ListEscalationsResult](t, p.back.c, "escalations.list", api.Empty{}).Escalations) == 1
	})

	secret := []string{p.frontDir, p.backDir, string(p.frontPrj), string(p.backPrj), "zebra-front-secret", "yak-back-secret", p.fd.home, p.bd.home}
	kinds := map[string]bool{}
	for _, body := range p.wire.all() {
		for _, k := range []string{`"ask"`, `"answer"`, `"subscribe"`, `"subscription"`, `"notify"`, `"escalate"`} {
			if strings.Contains(body, k) {
				kinds[k] = true
			}
		}
		for _, s := range secret {
			if strings.Contains(body, s) {
				t.Fatalf("%q crossed the wire in %q", s, body)
			}
		}
	}
	if len(kinds) != 6 {
		t.Fatalf("saw only %v on the wire", kinds)
	}
	_ = link
}

// The owner's wake rules still narrow a link's wake grant: a rule that asks queues
// the wake for the owner, and an allow's budget counts.
func TestOwnerWakeRulesNarrowALinksWake(t *testing.T) {
	f, link := newLinkedWake(t, "peer friend-box wake ask", projectlink.Ask|projectlink.Wake, text("never sent"))
	if out := f.askThrough(t, link, "q1", "what does POST /orders return?"); !out.Waiting || len(f.forks(t)) != 0 {
		t.Fatal("a link woke past the owner's ask rule")
	}
	g, link := newLinkedWake(t, "peer friend-box wake allow budget=1wakes/day", projectlink.Ask|projectlink.Wake, text("the answer"), text("never sent"))
	if out := g.askThrough(t, link, "q1", "first?"); out.Waiting {
		t.Fatal("the first wake within budget queued")
	}
	g.waitNotice(t)
	if out := g.askThrough(t, link, "q2", "second?"); !out.Waiting {
		t.Fatal("a second wake went past the rule's budget")
	}
	if req := g.approval(t); !strings.Contains(req.Title, "budget") {
		t.Fatal(req.Title)
	}
}

// A link goes with the pairing it was made under: once the pin is revoked, pairing
// the same device again doesn't bring the link or its grants back.
func TestALinkDoesNotOutliveItsPairing(t *testing.T) {
	p := newLinkPair(t, "frontend-box", "backend-box", "", "")
	link := p.link(t, nil, []string{"ask"})
	if err := cliStore(t, p.bd).Revoke(identity.IdentityHash(p.fd.key.Public())); err != nil {
		t.Fatal(err)
	}
	pairDevices(t, p.r.origin, p.fd, p.bd)
	p.craft(t, craftTo(link, "backend", "after-repair", inbox.Metadata{Type: inbox.Chat}))
	p.waitRefused(t, api.RemoteNoLink, 1)
	for _, l := range p.back.links(t) {
		if l.ID == link && (l.State != "revoked" || l.RevokedBy != "pin") {
			t.Fatalf("%+v", l)
		}
	}
	if n := len(peerMessagesOn(p.back.entries(t, p.backend))); n != 0 {
		t.Fatalf("%d messages through a link from an old pairing", n)
	}
}
