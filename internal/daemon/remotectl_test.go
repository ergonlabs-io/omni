package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/peerproto"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Remote control end to end: two daemons, each in a fake home of its own with a key
// made for the test, paired through a relay on loopback, with scripted models. A
// client on one device goes through its own daemon, the relay and the other daemon's
// authorization to a session there, exactly as omni attach does.

// ctlNode is one daemon.
type ctlNode struct {
	dev     *testDevice
	link    *PeerLink
	srv     *api.Server
	sock    string
	c       *api.Client // a local client with every grant
	store   sessionlog.Store
	names   *Names
	backend *replaybackend.Backend
	logs    *lockedBuffer
	apiLogs *lockedBuffer
}

func startCtlNode(t *testing.T, dev *testDevice, origin, rules string, respond func(string) replaybackend.Exchange) *ctlNode {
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

	n := &ctlNode{dev: dev, backend: backend, logs: &lockedBuffer{}, apiLogs: &lockedBuffer{}}
	root := filepath.Join(home, "sessions")
	n.store = sessionlog.NewStore(root)
	names := NewNames(home, n.store)
	n.names = names
	attached, err := artifacts.New(root, filepath.Join(home, "staging"), artifacts.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	n.link = startLink(t, dev, []string{origin}, func(o *PeerLinkOptions) {
		o.Log = slog.New(slog.NewTextHandler(n.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		o.pauseCheck, o.recheck = 20*time.Millisecond, 100*time.Millisecond
	})
	rulesFiles := PolicyFiles{User: config.UserPolicyPath(home), Session: n.store.Get}
	projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return n.srv.Live(id) })
	n.srv = api.New(api.Config{
		Sessions:  n.store,
		Projects:  projects,
		Names:     names,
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
		TreeLimits:     func(event.ProjectID) api.TreeLimits { return api.DefaultTreeLimits() },
		Policy:         rulesFiles.Of,
		Peers:          vouching(n.link),
		PeerControl:    peerControl(n.link),
		SharingClients: api.NewSharingClients(filepath.Join(home, "clients.json")),
		SharingPeer: func(name string) (api.SharingPeer, error) {
			pins, err := peerproto.OpenPinnedPeers(home)
			if err != nil {
				return api.SharingPeer{}, err
			}
			return sharingPeer(pins, name)
		},
		Version: "test",
		Logger:  log.New(n.apiLogs, "", 0),
	})
	// A socket's path has a short limit, and a test's temporary directory is long.
	sockDir, err := os.MkdirTemp("", "omni-rc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	n.sock = filepath.Join(sockDir, "s.sock")
	ln, err := net.Listen("unix", n.sock)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- n.srv.Serve(ln) }()
	n.c = n.dial(t, "local")
	n.link.StartRemoteControl(n.srv)
	t.Cleanup(func() {
		n.link.Close() // before the server, so remote clients are told why
		n.srv.Close()
		<-served
	})
	return n
}

func (n *ctlNode) dial(t *testing.T, id string) *api.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	c, _, err := api.Dial(ctx, n.sock, hello(id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func hello(id string) api.HelloParams {
	return api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "omni-cli", ID: id}}
}

// remote dials, through n's daemon, the paired device n calls device.
func (n *ctlNode) remote(t *testing.T, device string) (*api.Client, api.HelloResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	c, h, _, err := api.DialVia(ctx, n.sock, hello("cli-local"), device, hello("cli-remote"))
	if err == nil {
		t.Cleanup(func() { c.Close() })
	}
	return c, h, err
}

func (n *ctlNode) mustRemote(t *testing.T, device string) (*api.Client, api.HelloResult) {
	t.Helper()
	c, h, err := n.remote(t, device)
	if err != nil {
		t.Fatalf("remote.connect to %s: %v\n%s link log:\n%s", device, err, n.dev.device, n.logs)
	}
	return c, h
}

func (n *ctlNode) entries(t *testing.T, id event.SessionID) []event.Entry {
	t.Helper()
	entries, err := n.store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// allow sets what the device dev calls name may do as a remote client, as omni
// peers allow does from another process.
func allow(t *testing.T, dev *testDevice, name string, grants ...string) {
	t.Helper()
	if _, err := cliStore(t, dev).SetRemote(name, grants); err != nil {
		t.Fatal(err)
	}
}

// feed is what a client's subscription delivers: each entry as the daemon framed
// it, and how the connection ended.
type feed struct {
	mu      sync.Mutex
	entries map[uint64]json.RawMessage
	closed  *api.RemoteClosedParams
	done    chan struct{}
}

func follow(t *testing.T, c *api.Client, id event.SessionID) (*feed, api.SubscribeResult) {
	t.Helper()
	f := &feed{entries: map[uint64]json.RawMessage{}, done: make(chan struct{})}
	go func() {
		defer close(f.done)
		for n := range c.Notifications() {
			switch n.Method {
			case api.NotifyEntry:
				var p struct {
					Entry json.RawMessage `json:"entry"`
				}
				var e struct {
					Seq uint64 `json:"seq"`
				}
				if json.Unmarshal(n.Params, &p) != nil || json.Unmarshal(p.Entry, &e) != nil {
					continue
				}
				f.mu.Lock()
				f.entries[e.Seq] = p.Entry
				f.mu.Unlock()
			case api.NotifyRemoteClosed:
				var p api.RemoteClosedParams
				json.Unmarshal(n.Params, &p)
				f.mu.Lock()
				f.closed = &p
				f.mu.Unlock()
			}
		}
	}()
	from := uint64(0)
	snap := nativeCall[api.SubscribeResult](t, c, "session.subscribe", api.SubscribeParams{SessionID: id, From: &from})
	return f, snap
}

func (f *feed) has(seq uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.entries[seq]
	return ok
}

func (f *feed) get(seq uint64) json.RawMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.entries[seq]
}

func (f *feed) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.entries)
}

// waitEnded waits for the connection to close, and says why the other device said
// it did.
func (f *feed) waitEnded(t *testing.T, within time.Duration) *api.RemoteClosedParams {
	t.Helper()
	select {
	case <-f.done:
	case <-time.After(within):
		t.Fatal("the remote client is still connected")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// sameAs fails unless f, a paired device's feed, holds the same typed events as
// other, a local one, 1 to head: every entry in its place, of the same kind, and
// the conversation itself byte for byte. What a shared client isn't shown (a model
// call, say) is in its place as a sharing_entry_omitted notice, and other items
// keep their kind with fields scrubbed.
func (f *feed) sameAs(t *testing.T, other *feed, head uint64) {
	t.Helper()
	waitUntil(t, "both feeds to reach the head", nativeTimeout, func() bool { return f.has(head) && other.has(head) })
	kind := func(raw json.RawMessage) (string, string) {
		var e struct {
			Item struct {
				Kind string `json:"kind"`
				Code string `json:"code"`
			} `json:"item"`
		}
		json.Unmarshal(raw, &e)
		return e.Item.Kind, e.Item.Code
	}
	for seq := uint64(1); seq <= head; seq++ {
		a, b := f.get(seq), other.get(seq)
		if a == nil {
			t.Fatalf("entry %d missing remotely", seq)
		}
		ak, code := kind(a)
		bk, _ := kind(b)
		switch {
		case ak == "notice" && code == "sharing_entry_omitted":
			if bk == "user_message" || bk == "assistant_message" {
				t.Fatalf("entry %d, a %s, was withheld", seq, bk)
			}
		case ak != bk:
			t.Fatalf("entry %d differs in kind:\nremote %s\nlocal  %s", seq, a, b)
		case (ak == "user_message" || ak == "assistant_message") && string(a) != string(b):
			t.Fatalf("entry %d differs:\nremote %s\nlocal  %s", seq, a, b)
		}
	}
}

func callErr(t *testing.T, c *api.Client, method string, params any) *api.Error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	err := c.Call(ctx, method, params, nil)
	var refused *api.Error
	if !errors.As(err, &refused) {
		t.Fatalf("%s: want a refusal, got %v", method, err)
	}
	return refused
}

func pendingApproval(t *testing.T, c *api.Client, id event.SessionID) event.ApprovalRequest {
	t.Helper()
	waitForState(t, c, id, func(s api.Session) bool { return s.State == api.StateRequiresAction })
	pending := nativeCall[api.ListApprovalsResult](t, c, "approval.list", api.ListApprovalsParams{SessionID: id})
	if len(pending.Approvals) != 1 {
		t.Fatalf("%+v", pending)
	}
	return pending.Approvals[0].Request
}

// controlPair is a laptop that holds the sessions and a phone that drives them,
// paired through a relay. The laptop calls the phone "sam-phone", and the phone calls
// the laptop "sam-laptop".
type controlPair struct {
	r             *testRelay
	laptop, phone *ctlNode
}

func newControlPair(t *testing.T, rules string, respond func(string) replaybackend.Exchange) *controlPair {
	t.Helper()
	r := runRelay(t, "", "")
	ld, pd := pairedDevice(t, "sam-laptop"), pairedDevice(t, "sam-phone")
	pairDevices(t, r.origin, ld, pd)
	p := &controlPair{r: r}
	p.laptop = startCtlNode(t, ld, r.origin, rules, respond)
	p.phone = startCtlNode(t, pd, r.origin, "", func(string) replaybackend.Exchange { return text("nothing here") })
	waitConnected(t, p.laptop.link, p.phone.link)
	// The phone is the laptop's person's own, as omni peers mine says.
	if _, err := cliStore(t, ld).SetOwn("sam-phone", true); err != nil {
		t.Fatal(err)
	}
	return p
}

// makeAFile is a model that runs a command when asked, and answers a greeting.
func makeAFile(body string) replaybackend.Exchange {
	switch {
	case strings.Contains(body, "the remote says hi"):
		return text("hi from the laptop")
	case strings.Contains(body, `"tool_use_id"`):
		return text("done")
	case strings.Contains(body, "make a file"):
		return anthropicReply("", "touch ran")
	}
	return text("ok")
}

// session is a session on the laptop that the laptop's person shares with their
// own devices, at control.
func (p *controlPair) session(t *testing.T) event.SessionID {
	t.Helper()
	id := p.privateSession(t, "make", "work")
	p.laptop.share(t, id, event.SharingEntry{Audience: "my-devices", Level: "control"})
	return id
}

// privateSession is a session on the laptop that nothing is shared with.
func (p *controlPair) privateSession(t *testing.T, key, name string) event.SessionID {
	t.Helper()
	return nativeCall[api.SessionResult](t, p.laptop.c, "session.create", api.CreateSessionParams{
		ClientMsgID: key, Path: folder(t), Model: "claude-test", Name: name,
	}).Session.ID
}

// share sets a session's own sharing list, as its owner, confirming the loosening.
func (n *ctlNode) share(t *testing.T, id event.SessionID, entries ...event.SharingEntry) {
	t.Helper()
	if entries == nil {
		entries = []event.SharingEntry{}
	}
	nativeCall[api.SeqResult](t, n.c, "session.sharing", api.SessionSharingParams{
		SessionID: id, Entries: entries, Confirm: true, ClientMsgID: "share-" + string(id) + "-" + time.Now().Format("150405.000000000"),
	})
}

func submit(t *testing.T, c *api.Client, id event.SessionID, key, line string) {
	t.Helper()
	nativeCall[api.SubmitResult](t, c, "session.submit", api.SubmitParams{
		SessionID: id, ClientMsgID: key, Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: line}}},
	})
}

// The acceptance scenario. A phone attaches to a session on a laptop through the
// relay and sees the same typed events a local attach does, byte for byte. It
// chats: what it types is the session's next turn. It can answer the approval that
// turn raises only once the laptop's person grants it that.
func TestRemoteAttachChatAndApproveAcrossTwoDaemons(t *testing.T) {
	p := newControlPair(t, "tool bash * ask\n", makeAFile)
	allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt")
	id := p.session(t)

	rc, h := p.phone.mustRemote(t, "sam-laptop")
	if h.Daemon.Device != "sam-laptop" || !slices.Equal(h.Grants, []string{"session.observe", "session.prompt"}) {
		t.Fatalf("hello through the relay: %+v", h)
	}
	// The phone finds the session by its address on the laptop, as omni attach does.
	meta := nativeCall[api.SessionResult](t, p.laptop.c, "session.get", api.SessionRef{SessionID: id}).Session
	_, addr := p.laptop.names.Of(id, meta.ProjectID)
	if !strings.HasPrefix(addr, "sam-laptop/") {
		t.Fatalf("address %q", addr)
	}
	got := nativeCall[api.SessionResult](t, rc, "session.resolve", api.ResolveAddressParams{Address: addr})
	if got.Session.ID != id {
		t.Fatalf("%s is %s, want %s", addr, got.Session.ID, id)
	}
	remote, _ := follow(t, rc, id)
	local, _ := follow(t, p.laptop.dial(t, "attach-here"), id)

	// Chat from the phone.
	submit(t, rc, id, "m1", "please make a file")
	req := pendingApproval(t, p.laptop.c, id)
	// Approving is its own grant.
	if e := callErr(t, rc, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: req.ApprovalID, ClientMsgID: "d0", Decision: event.AllowOnce}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("approve with no grant: %+v", e)
	}
	if e := callErr(t, rc, "approval.list", api.ListApprovalsParams{SessionID: id}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("approval.list with no grant: %+v", e)
	}
	head := p.laptop.entries(t, id)[len(p.laptop.entries(t, id))-1].Seq
	remote.sameAs(t, local, head)

	// The laptop's person grants approving. What the phone may do changed, so its
	// connection is cut and it connects again, with the new grant.
	allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt", "approval.decide")
	if why := remote.waitEnded(t, 5*time.Second); why == nil || why.Reason != remoteWhyGrantsChanged {
		t.Fatalf("closed with %+v", why)
	}
	rc2, h2 := p.phone.mustRemote(t, "sam-laptop")
	if !slices.Contains(h2.Grants, "approval.decide") {
		t.Fatalf("%+v", h2)
	}
	remote2, _ := follow(t, rc2, id)
	nativeCall[api.SeqResult](t, rc2, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: req.ApprovalID, ClientMsgID: "d1", Decision: event.AllowOnce})
	waitForState(t, p.laptop.c, id, func(s api.Session) bool { return s.State == api.StateIdle && s.LastSeq > head+2 })
	submit(t, rc2, id, "m2", "the remote says hi")
	waitUntil(t, "the second turn", nativeTimeout, func() bool {
		return countTurnNotices(p.laptop.entries(t, id), loop.NoticeTurnCompleted) == 2
	})

	entries := p.laptop.entries(t, id)
	head = entries[len(entries)-1].Seq
	remote2.sameAs(t, local, head)
	// The decision says which device made it, by the laptop's name for it.
	var by string
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
			by = d.By
		}
	}
	if !strings.Contains(by, "peer:sam-phone/omni-cli") {
		t.Fatalf("decided by %q", by)
	}
	if !p.laptop.sawText("the remote says hi") {
		t.Fatal("the phone's message never reached the model")
	}
	// Nothing a client sent or was sent is in either daemon's logs.
	for _, n := range []*ctlNode{p.laptop, p.phone} {
		for _, secret := range []string{"please make a file", "the remote says hi", "hi from the laptop", "touch ran"} {
			if strings.Contains(n.logs.String(), secret) || strings.Contains(n.apiLogs.String(), secret) {
				t.Fatalf("%s logged %q:\n%s\n%s", n.dev.device, secret, n.logs, n.apiLogs)
			}
		}
	}
	if !strings.Contains(p.laptop.apiLogs.String(), "remote call refused: peer=sam-phone method=approval.decide why=no_grant") {
		t.Fatalf("the refused approval isn't logged:\n%s", p.laptop.apiLogs)
	}
}

// Without a grant to attach, nothing opens; with only another grant, a stream opens
// and attaching is refused.
func TestRemoteControlNeedsAGrant(t *testing.T) {
	p := newControlPair(t, "", makeAFile)
	id := p.session(t)

	_, _, err := p.phone.remote(t, "sam-laptop")
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeNotPermitted || !strings.Contains(refused.Message, "omni peers allow") {
		t.Fatalf("no grant: %v", err)
	}
	if !strings.Contains(p.laptop.logs.String(), "why=no_grant") {
		t.Fatalf("the refusal isn't logged:\n%s", p.laptop.logs)
	}

	allow(t, p.laptop.dev, "sam-phone", "approval.decide")
	rc, h := p.phone.mustRemote(t, "sam-laptop")
	if !slices.Equal(h.Grants, []string{"approval.decide"}) {
		t.Fatalf("%+v", h)
	}
	from := uint64(0)
	if e := callErr(t, rc, "session.subscribe", api.SubscribeParams{SessionID: id, From: &from}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("attach with only approve: %+v", e)
	}
	if logs := p.laptop.apiLogs.String(); !strings.Contains(logs, "remote call refused: peer=sam-phone method=session.subscribe why=no_grant") {
		t.Fatalf("an attach without the observe grant wasn't logged:\n%s", logs)
	}
	if e := callErr(t, rc, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "x", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "hi"}}}}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("chat with only approve: %+v", e)
	}
	// Nothing a pin lists makes a remote client hold more than RemoteGrantable.
	allow(t, p.laptop.dev, "sam-phone", "*", "session.manage", "approval.decide", "daemon.configure")
	rc, h = p.phone.mustRemote(t, "sam-laptop")
	if !slices.Equal(h.Grants, []string{"approval.decide", "session.manage"}) {
		t.Fatalf("%+v", h)
	}
	// And control is only over what is shared: never a session in a folder of its
	// choosing.
	if e := callErr(t, rc, "session.create", api.CreateSessionParams{ClientMsgID: "c", Path: folder(t), Model: "claude-test"}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("%+v", e)
	}
	// A remote client can't go on to a third device, and can't pass for the daemon.
	if e := callErr(t, rc, "remote.connect", api.RemoteConnectParams{Device: "sam-phone"}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("%+v", e)
	}
	// And a local client can't pass for a remote one.
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	if _, _, err := api.Dial(ctx, p.laptop.sock, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "peer:sam-phone/omni-cli"}}); err == nil {
		t.Fatal("a local client took a remote client's name")
	}
}

// A device that isn't paired gets nothing: the other daemon can't open what it
// sends, so it never answers.
func TestAnUnpairedDeviceGetsNoRemoteControl(t *testing.T) {
	old := remoteDialWait
	remoteDialWait = 2 * time.Second
	t.Cleanup(func() { remoteDialWait = old })
	p := newControlPair(t, "", makeAFile)
	allow(t, p.laptop.dev, "sam-phone", "session.observe")

	// A stranger pins the laptop on its own side: the laptop never paired with it.
	sd := pairedDevice(t, "eve-stranger")
	lap, _, err := cliStore(t, p.laptop.dev).ByName("sam-phone")
	if err != nil {
		t.Fatal(err)
	}
	_ = lap
	laptopBundle, err := identity.CurrentBundle(p.laptop.dev.home, p.laptop.dev.device, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sd.peers.PinPaired(peerproto.NewPin{Name: "sam-laptop", Device: p.laptop.dev.device, Identity: p.laptop.dev.key.Public(),
		Bundle: laptopBundle.Marshal(), GrantUntil: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	stranger := startCtlNode(t, sd, p.r.origin, "", makeAFile)
	waitConnected(t, stranger.link)
	_, _, err = stranger.remote(t, "sam-laptop")
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Data.Code != api.CodeUnreachable {
		t.Fatalf("an unpaired device: %v", err)
	}
	waitUntil(t, "the laptop to drop the open", 5*time.Second, func() bool { return dropped(p.laptop.link, "unknown_sender") > 0 })
	if strings.Contains(p.laptop.logs.String(), "remote control opened") {
		t.Fatalf("%s", p.laptop.logs)
	}
}

// A revoked device gets nothing, and a revoke while it is attached cuts it off at
// once, from either side.
func TestARevokeCutsOffRemoteControl(t *testing.T) {
	old := remoteDialWait
	remoteDialWait = 2 * time.Second
	t.Cleanup(func() { remoteDialWait = old })

	for _, side := range []string{"sam-laptop", "sam-phone"} {
		t.Run("revoked on the "+side, func(t *testing.T) {
			p := newControlPair(t, "", makeAFile)
			allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt")
			id := p.session(t)
			rc, _ := p.phone.mustRemote(t, "sam-laptop")
			f, _ := follow(t, rc, id)

			start := time.Now()
			if side == "sam-laptop" {
				_, _, err := cliStore(t, p.laptop.dev).RevokeName("sam-phone", false)
				if err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := cliStore(t, p.phone.dev).RevokeName("sam-laptop", false); err != nil {
				t.Fatal(err)
			}
			why := f.waitEnded(t, 5*time.Second)
			if why == nil || why.Reason != remoteWhyRevoked {
				t.Fatalf("closed with %+v", why)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("cut off after %v", d)
			}
			// The client is gone, and nothing it asks reaches the session.
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := rc.Call(ctx, "session.get", api.SessionRef{SessionID: id}, nil); err == nil {
				t.Fatal("a call after the revoke was answered")
			}
			// And it can't come back.
			if _, _, err := p.phone.remote(t, "sam-laptop"); err == nil {
				t.Fatal("a revoked device connected again")
			}
			if side == "sam-laptop" {
				waitUntil(t, "the laptop to drop the open", 5*time.Second, func() bool { return dropped(p.laptop.link, "revoked") > 0 })
			}
		})
	}
}

// A pause on either device cuts an attached client off at once, and nothing gets
// through until resume.
func TestAPauseCutsOffRemoteControl(t *testing.T) {
	for _, side := range []string{"sam-laptop", "sam-phone"} {
		t.Run("paused on the "+side, func(t *testing.T) {
			p := newControlPair(t, "", makeAFile)
			allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt")
			id := p.session(t)
			rc, _ := p.phone.mustRemote(t, "sam-laptop")
			f, _ := follow(t, rc, id)

			dev := p.laptop.dev
			if side == "sam-phone" {
				dev = p.phone.dev
			}
			start := time.Now()
			if _, _, err := cliStore(t, dev).Pause(); err != nil {
				t.Fatal(err)
			}
			why := f.waitEnded(t, 5*time.Second)
			if why == nil || why.Reason != remoteWhyPaused {
				t.Fatalf("closed with %+v", why)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("cut off after %v", d)
			}
			seen := f.count()
			// What happens on the session now reaches nobody on the phone.
			submit(t, p.laptop.c, id, "local", "make a file")
			_, _, err := p.phone.remote(t, "sam-laptop")
			if err == nil {
				t.Fatal("connected while paused")
			}
			if f.count() != seen {
				t.Fatal("entries arrived after the pause")
			}
			if _, _, err := cliStore(t, dev).Resume(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := p.phone.remote(t, "sam-laptop"); err != nil {
				t.Fatalf("after resume: %v", err)
			}
		})
	}
}

// The terminal rule holds over the relay: a remote client has no terminal
// on this device, so it gets no approval token, and its yes to a tainted session's approval is refused.
// Its no still counts.
func TestARemoteYesToATaintedSessionNeedsATerminalHere(t *testing.T) {
	p := newControlPair(t, "", func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, `"tool_use_id"`):
			return text("that didn't happen")
		case strings.Contains(body, "notes.txt"):
			return anthropicReply("", "touch ran")
		}
		return text("hello")
	})
	allow(t, p.laptop.dev, "sam-phone", "session.observe", "session.prompt", "approval.decide")
	id := p.session(t)
	attachFile(t, p.laptop, id, "notes.txt", "from somewhere else")
	rc, _ := p.phone.mustRemote(t, "sam-laptop")
	req := pendingApproval(t, rc, id)

	if e := callErr(t, rc, "approval.authenticate", api.Empty{}); e.Data.Code != api.CodeNotPermitted || !strings.Contains(e.Message, "terminal on this device") {
		t.Fatalf("a remote token: %+v", e)
	}
	if e := callErr(t, rc, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: req.ApprovalID, ClientMsgID: "yes", Decision: event.AllowOnce}); e.Data.Code != api.CodeNotPermitted {
		t.Fatalf("a remote yes: %+v", e)
	}
	nativeCall[api.SeqResult](t, rc, "approval.decide", api.DecideParams{SessionID: id, ApprovalID: req.ApprovalID, ClientMsgID: "no", Decision: event.RejectOnce})
	waitForState(t, p.laptop.c, id, func(s api.Session) bool { return s.State == api.StateIdle })
	if _, err := os.Stat(filepath.Join(p.laptop.dev.home, "ran")); err == nil {
		t.Fatal("it ran")
	}
}

// attachFile submits a file to a session, which taints it.
func attachFile(t *testing.T, n *ctlNode, id event.SessionID, name, content string) {
	t.Helper()
	data := []byte(content)
	begun := nativeCall[api.ArtifactBeginResult](t, n.c, "artifact.begin", api.ArtifactBeginParams{ClientMsgID: "up", Name: name, Size: int64(len(data))})
	nativeCall[api.ArtifactWriteResult](t, n.c, "artifact.write", api.ArtifactWriteParams{ID: begun.ID, Offset: 0, Data: data})
	sum := sha256.Sum256(data)
	finished := nativeCall[api.ArtifactFinishResult](t, n.c, "artifact.finish", api.ArtifactFinishParams{ID: begun.ID, SHA256: hex.EncodeToString(sum[:])})
	input := api.Input{Content: []event.Part{{Type: event.PartArtifact, Artifact: &event.Artifact{ID: finished.Artifact.ID}}}}
	nativeCall[api.SubmitResult](t, n.c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "up", Input: input})
}

var _ = io.Discard

func countTurnNotices(entries []event.Entry, code string) int {
	n := 0
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.Notice); ok && b.Code == code {
			n++
		}
	}
	return n
}

// sawText reports whether any request n's model was sent holds s.
func (n *ctlNode) sawText(s string) bool {
	return slices.ContainsFunc(n.backend.Requests(), func(body []byte) bool { return strings.Contains(string(body), s) })
}
