package api

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The writer socket of a wrapped session is under the daemon's run directory, which
// the wrapped agent's own sandbox is told to deny. Nothing in omni enforces that, so
// the socket takes nothing that reads or writes the session from a connection until
// it has proved to be the daemon's, with a secret kept where the run directory isn't
// These tests cover what anything else that reaches it gets.

// The flags that make this test binary a helper process, which the kernel then names
// as a peer other than the test.
const (
	// listen socket item guard: a stranger, which serves listen ("" for nothing)
	// while it submits item with guard over socket, and prints the code.
	helperSubmitFlag = "-writer-guard-submit"
	// socket id secretHex guard item lock: the daemon's own dial and proof from a
	// process of its own, holding the daemon's lock at lock as the daemon does
	// ("" for not), then a submit, and prints the code.
	helperDaemonFlag = "-writer-guard-daemon"
	// nothing: waits until stdin closes, standing for the agent a launch started.
	helperIdleFlag = "-writer-guard-idle"
	// listen target: passes every connection to listen on to target, until stdin
	// closes.
	helperRelayFlag = "-writer-guard-relay"
)

func writerGuardHelper(flag string, args []string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	switch flag {
	case helperSubmitFlag:
		if args[0] != "" {
			ln, err := net.Listen("unix", args[0])
			if err != nil {
				fmt.Println("error", err)
				os.Exit(1)
			}
			defer ln.Close()
		}
		item := helperItem(args[2])
		c, err := connect(ctx, args[1])
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		defer c.Close()
		fmt.Println(codeOf(c.Call(ctx, methodWriterSubmit, writerSubmit{item, guard(args[3])}, nil)))
	case helperDaemonFlag:
		secret, err := hex.DecodeString(args[2])
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		if path, ok := strings.CutPrefix(args[5], "write:"); ok {
			// Only says it's the owner, in the file, as anything that can write there can.
			if err := os.WriteFile(path, fmt.Appendf(nil, "%d\n", os.Getpid()), 0o600); err != nil {
				fmt.Println("error", err)
				os.Exit(1)
			}
		} else if args[5] != "" {
			f := holdOwnerLock(args[5])
			defer f.Close()
		}
		r, err := dialWriter(ctx, event.SessionID(args[1]), args[0], testTimeout, func(event.SessionID) {}, nil, secret)
		if err != nil {
			fmt.Println(codeOf(err))
			return true
		}
		defer r.close()
		_, err = r.once(ctx, helperItem(args[4]), guard(args[3]))
		fmt.Println(codeOf(err))
	case helperIdleFlag:
		if len(args) > 0 {
			f := holdOwnerLock(args[0])
			defer f.Close()
		}
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	case helperRelayFlag:
		ln, err := net.Listen("unix", args[0])
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		go func() {
			for {
				in, err := ln.Accept()
				if err != nil {
					return
				}
				out, err := net.Dial("unix", args[1])
				if err != nil {
					in.Close()
					continue
				}
				go func() { _, _ = io.Copy(out, in); out.Close() }()
				go func() { _, _ = io.Copy(in, out); in.Close() }()
			}
		}()
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		ln.Close()
	default:
		return false
	}
	return true
}

// holdOwnerLock holds the fcntl lock on path, as the daemon does on its owner file,
// or only a read lock, with a "read:" in front.
func holdOwnerLock(path string) *os.File {
	kind := int16(syscall.F_WRLCK)
	if p, ok := strings.CutPrefix(path, "read:"); ok {
		path, kind = p, syscall.F_RDLCK
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err == nil {
		lk := syscall.Flock_t{Type: kind}
		err = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk)
	}
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	return f
}

func helperItem(s string) event.Item {
	var item event.Item
	if err := json.Unmarshal([]byte(s), &item); err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	return item
}

// wrapAs is harness.wrap with the host tuned before anything can connect.
func (h *harness) wrapAs(id event.SessionID, tune func(*Host)) *wrapped {
	h.t.Helper()
	ctx := context.Background()
	log, lease, err := h.store.Create(ctx, event.SessionMeta{ID: id, Kind: "wrapped:claude"})
	if err != nil {
		h.t.Fatal(err)
	}
	host, err := NewHost(ctx, id, log, lease)
	if err != nil {
		h.t.Fatal(err)
	}
	if tune != nil {
		tune(host)
	}
	h.listen(host, id)
	w := &wrapped{id: id, host: host, lease: lease}
	h.t.Cleanup(w.exit)
	return w
}

// aStranger is a host that doesn't take this process as its own, as it would a
// connection from any other.
func aStranger(host *Host) { host.self = -1 }

var testSecret = []byte("0123456789abcdef0123456789abcdef")

// expectingAt is expecting with the daemon's owner lock and socket, and the process
// that stands for the agent, all set before the host serves, as the launch sets them.
// It pins nothing: the tests that use it pin as they go.
func expectingAt(lock, socket string, agent int) func(*Host) {
	return func(host *Host) {
		host.self, host.agentRoot = -1, agent
		host.secret, host.lock, host.daemonSocket = testSecret, lock, socket
	}
}

func expecting(secret []byte) func(*Host) {
	return func(host *Host) {
		host.self = -1
		host.ExpectDaemon(secret, "", "")
	}
}

// personOnlyIn is a wrapped session, tainted if asked, with a person-only browser
// takeover up, as the wrapped browser asks one.
func personOnlyIn(t *testing.T, w *wrapped, tainted bool) event.ApprovalRequest {
	t.Helper()
	if tainted {
		w.append(t, event.Taint{Reason: "a page was read", Source: "browser", By: event.TaintPage})
	}
	ask := approval("apr_person")
	ask.Subject = event.Subject{Type: "tool", Tool: "mcp:omni.browser/browser_request_takeover"}
	ask.ReasonCode = event.ReasonPersonOnly
	w.append(t, ask)
	return ask
}

func writerSocketOf(h *harness, id event.SessionID) string {
	return WriterSocket(filepath.Join(h.home, "w"), id)
}

func writerClient(t *testing.T, h *harness, id event.SessionID) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, err := connect(ctx, writerSocketOf(h, id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func wcall(c *Client, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	return c.Call(ctx, method, params, out)
}

func submit(c *Client, item event.Item, g guard) error {
	return wcall(c, methodWriterSubmit, writerSubmit{item, g}, nil)
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Data.Code
	}
	if err == nil {
		return "ok"
	}
	return err.Error()
}

func decided(w *wrapped, id event.ApprovalID) (event.ApprovalDecision, bool) {
	d, ok := w.host.w.view().decided[id]
	return d, ok
}

func yesTo(id event.ApprovalID) event.Item {
	return event.Item{ID: event.ItemID("dec_" + id), Version: event.Version, Body: event.ApprovalDecision{ApprovalID: id, Decision: event.AllowOnce, By: "the person"}}
}

// A yes over the writer socket from something that isn't
// the daemon is refused whatever guard it names, in a tainted session or a clean one,
// and so is a no: only the daemon answers there.
func TestTheWriterSocketRefusesAYesThatIsntFromTheDaemon(t *testing.T) {
	for _, tainted := range []bool{true, false} {
		h := newHarness(t)
		w := h.wrapAs("wrapped", aStranger)
		personOnlyIn(t, w, tainted)
		w.append(t, approval("apr_plain"))
		c := writerClient(t, h, w.id)

		for _, id := range []event.ApprovalID{"apr_person", "apr_plain"} {
			for _, g := range []guard{guardNone, guardDecision, guardCleanDecision, guardUpdate, guardOpen, guardCleanGrant, folderGrantGuard(0), "anything"} {
				if got := codeOf(submit(c, yesTo(id), g)); got != CodeNotPermitted {
					t.Errorf("tainted %v: a yes to %s with guard %q: %s, want %s", tainted, id, g, got, CodeNotPermitted)
				}
			}
		}
		no := event.Item{ID: "dec_no", Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_plain", Decision: event.RejectOnce, By: "anyone"}}
		if got := codeOf(submit(c, no, guardCleanDecision)); got != CodeNotPermitted {
			t.Errorf("tainted %v: a no: %s", tainted, got)
		}
		if f := w.host.w.view(); len(f.decided) != 0 {
			t.Fatalf("tainted %v: answered: %+v", tainted, f.decided)
		}
	}
}

// A grant from something that isn't the daemon goes nowhere, whatever guard it names,
// in a clean session as much as a tainted one.
func TestTheWriterSocketRefusesAGrantThatIsntFromTheDaemon(t *testing.T) {
	for _, tainted := range []bool{true, false} {
		h := newHarness(t)
		w := h.wrapAs("wrapped", aStranger)
		if tainted {
			w.append(t, event.Taint{Reason: "a page was read", Source: "browser", By: event.TaintPage})
		}
		c := writerClient(t, h, w.id)
		grants := map[string]event.Body{
			"network":     event.NetworkGrant{Allow: true},
			"network-off": event.NetworkGrant{Allow: false},
			"git-write":   event.GitWriteGrant{Allow: true},
			"folder-rw":   event.FolderGrant{Path: t.TempDir(), Access: event.AccessRW},
		}
		for name, body := range grants {
			for _, g := range []guard{guardNone, guardCleanGrant, guardUpdate, folderGrantGuard(0), "anything"} {
				item := event.Item{ID: event.ItemID("grant_" + name + "_" + string(g)), Version: event.Version, Body: body}
				if got := codeOf(submit(c, item, g)); got != CodeNotPermitted {
					t.Errorf("tainted %v: %s with guard %q: %s, want %s", tainted, name, g, got, CodeNotPermitted)
				}
			}
		}
		if f := w.host.w.view(); len(f.grants) != 0 {
			t.Fatalf("a folder grant landed: %+v", f.grants)
		}
	}
}

// Nor does it write anything else, taint the session or read its log: a request a
// later yes could match, a message in the person's name, a notice, or what the
// session has said. Hello, ping and the challenge are all it has.
func TestTheWriterSocketGivesAStrangerOnlyHello(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", aStranger)
	ask := personOnlyIn(t, w, true)
	c := writerClient(t, h, w.id)

	ask.ReasonCode = ""
	bodies := map[string]event.Body{"request": ask, "message": event.UserMessage{}, "notice": event.Notice{Code: "x", Text: "y"}}
	for name, body := range bodies {
		for _, g := range []guard{guardNone, guardUpdate, guardOpen} {
			id := event.ItemID("other_" + name + string(g))
			if name == "request" {
				id = event.ItemID("approval:" + ask.ApprovalID)
			}
			if got := codeOf(submit(c, event.Item{ID: id, Version: event.Version, Body: body}, g)); got != CodeNotPermitted {
				t.Errorf("%s with guard %q: %s, want %s", name, g, got, CodeNotPermitted)
			}
		}
	}
	if got := codeOf(wcall(c, methodWriterSubscribe, writerSubscribe{0}, nil)); got != CodeNotPermitted {
		t.Errorf("subscribe: %s", got)
	}
	if got := codeOf(wcall(c, methodWriterTaint, event.Taint{Reason: "r", Source: "s"}, nil)); got != CodeNotPermitted {
		t.Errorf("taint: %s", got)
	}
	var info WriterInfo
	if err := wcall(c, methodWriterHello, writerHello{WriterProtocol}, &info); err != nil || info.Session != w.id {
		t.Errorf("hello: %+v %v", info, err)
	}
	if err := wcall(c, methodWriterPing, struct{}{}, nil); err != nil {
		t.Errorf("ping: %v", err)
	}
	f := w.host.w.view()
	if len(f.pending) != 1 || f.pending[0].ReasonCode != event.ReasonPersonOnly {
		t.Fatalf("the request changed: %+v", f.pending)
	}
}

// The proof is the secret over this connection's own challenge, naming the PIDs the
// kernel gave each end. Anything else is refused, and a refusal leaves the connection
// free to try again, which then works.
func TestTheWriterTakesOnlyTheDaemonsProof(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", expecting(testSecret))
	personOnlyIn(t, w, true)
	c := writerClient(t, h, w.id)
	me := os.Getpid()
	challenge := func() string {
		t.Helper()
		var ch writerChallenge
		if err := wcall(c, methodWriterChallenge, struct{}{}, &ch); err != nil || ch.Nonce == "" {
			t.Fatalf("challenge: %+v %v", ch, err)
		}
		return ch.Nonce
	}
	prove := func(p writerProof) string { return codeOf(wcall(c, methodWriterProve, p, nil)) }
	right := func(nonce string) writerProof {
		return writerProof{MAC: writerProofMAC(testSecret, w.id, nonce, me, c.server), Daemon: me, Host: c.server}
	}
	if c.server != me {
		t.Fatalf("the kernel gave %d for the server, want %d", c.server, me)
	}

	if got := prove(right("never-asked")); got != CodeNotPermitted {
		t.Errorf("a proof with no challenge: %s", got)
	}
	n := challenge()
	if got := prove(writerProof{MAC: writerProofMAC([]byte("another secret, as long as it is"), w.id, n, me, me), Daemon: me, Host: me}); got != CodeNotPermitted {
		t.Errorf("another secret: %s", got)
	}
	if got := prove(right(n)); got != CodeNotPermitted {
		t.Errorf("a used challenge: %s", got)
	}
	n = challenge()
	if got := prove(writerProof{MAC: writerProofMAC(testSecret, "another", n, me, me), Daemon: me, Host: me}); got != CodeNotPermitted {
		t.Errorf("another session's proof: %s", got)
	}
	// A relay: the daemon's real answer, for the process it reached, which was another.
	n = challenge()
	if got := prove(writerProof{MAC: writerProofMAC(testSecret, w.id, n, me, me+1), Daemon: me, Host: me + 1}); got != CodeNotPermitted {
		t.Errorf("a proof for another host: %s", got)
	}
	n = challenge()
	if got := prove(writerProof{MAC: writerProofMAC(testSecret, w.id, n, me+1, me), Daemon: me + 1, Host: me}); got != CodeNotPermitted {
		t.Errorf("a proof from another daemon: %s", got)
	}
	if got := codeOf(submit(c, yesTo("apr_person"), guardDecision)); got != CodeNotPermitted {
		t.Fatalf("after failed proofs: %s", got)
	}

	if got := prove(right(challenge())); got != "ok" {
		t.Fatalf("the right proof: %s", got)
	}
	// Proved, it reads and writes the session. This process holds no daemon's lock,
	// so it still answers only as a client with no token would.
	if err := wcall(c, methodWriterSubscribe, writerSubscribe{0}, nil); err != nil {
		t.Fatalf("subscribe, proved: %v", err)
	}
	err := submit(c, yesTo("apr_person"), guardDecision)
	if got := codeOf(err); got != CodeNotPermitted {
		t.Fatalf("a yes to a person-only question from a proof not the daemon's: %s", got)
	}
	// The refusal says why the floor applied, which a person can act on.
	if !strings.Contains(err.Error(), "can't tell this connection is the daemon's") {
		t.Errorf("refused with %q", err)
	}
	// Nor does it write anything else but more taint: an allow-list, not a deny-list.
	others := map[string]event.Body{
		"notice":  event.Notice{Level: "info", Code: "breaker_cleared", Text: "a person cleared the cap"},
		"message": event.UserMessage{},
		"sign-in": event.MCPSignIn{},
		"peer":    event.PeerMessage{Grant: &event.MessageGrant{Source: "x"}},
		"request": approval("apr_new"),
	}
	for name, body := range others {
		if got := codeOf(submit(c, event.Item{ID: event.ItemID("other_" + name), Version: event.Version, Body: body}, guardNone)); got != CodeNotPermitted {
			t.Errorf("%s from a proof not the daemon's: %s", name, got)
		}
	}
	// It can add taint, which only takes away, but not say what kind: a rule can
	// match one, and that is the daemon's to say.
	if err := submit(c, event.Item{ID: "more_taint", Version: event.Version, Body: event.Taint{Reason: "r", Source: "s", By: event.TaintFile}}, guardNone); err != nil {
		t.Errorf("more taint: %v", err)
	}
	if err := wcall(c, methodWriterTaint, event.Taint{Reason: "r2", Source: "s2", By: event.TaintPage}, nil); err != nil {
		t.Errorf("taint: %v", err)
	}
	found := 0
	for _, e := range logged(t, h, w.id) {
		if tt, ok := e.Item.Body.(event.Taint); ok && (tt.Reason == "r" || tt.Reason == "r2") {
			found++
			if tt.By != event.TaintPeer {
				t.Errorf("a taint from a proof not the daemon's is %q", tt.By)
			}
		}
	}
	if found != 2 {
		t.Errorf("%d of the two taints logged", found)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered")
	}
}

// The writer proves itself to the daemon too, over the daemon's own nonce, so a
// writer without the secret is never taken at its word.
func TestTheWriterAnswersTheDaemonsChallenge(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", expecting(testSecret))
	c := writerClient(t, h, w.id)
	var ch writerChallenge
	if err := wcall(c, methodWriterChallenge, writerChallengeParams{"mine"}, &ch); err != nil {
		t.Fatal(err)
	}
	if ch.MAC != writerHostMAC(testSecret, w.id, "mine", c.server, os.Getpid()) {
		t.Fatalf("the writer's answer %q", ch.MAC)
	}
	if ch.MAC == writerProofMAC(testSecret, w.id, "mine", os.Getpid(), c.server) {
		t.Fatal("the writer's answer is the daemon's")
	}
}

// The daemon's own path still works: a person with a token says yes to a person-only
// question in a tainted wrapped session.
func TestTheDaemonStillAnswersOverTheWriterSocket(t *testing.T) {
	h, _ := terminalHarness(t)
	w := h.wrapAs("wrapped", nil)
	personOnlyIn(t, w, true)
	c := h.client("person")

	p := DecideParams{SessionID: w.id, ApprovalID: "apr_person", ClientMsgID: "no-token", Decision: event.AllowOnce}
	refused(t, c, "approval.decide", p, CodeNotPermitted)
	p.ClientMsgID, p.Token = "yes", tokenOf(t, c)
	if rpc[SeqResult](t, c, "approval.decide", p).Seq == 0 {
		t.Fatal("no seq")
	}
	if d, ok := decided(w, "apr_person"); !ok || d.Decision != event.AllowOnce {
		t.Fatalf("the person's yes didn't land: %+v", d)
	}
}

func itemJSON(t *testing.T, item event.Item) string {
	t.Helper()
	b, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The daemon in a process of its own: the kernel's PIDs, the daemon's own dial and
// proof. With the secret it answers with its token guard; with another it can't so
// much as connect for good.
func TestADaemonInAnotherProcessProvesItself(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(h.home, "daemon.owner")
	// The agent is a process of its own, which this daemon wasn't started from.
	w := h.wrapAs("wrapped", expectingAt(lock, "", helper(t, helperIdleFlag)))
	personOnlyIn(t, w, true)
	socket := writerSocketOf(h, w.id)

	wrong := run(t, helperDaemonFlag, socket, string(w.id), hex.EncodeToString([]byte("another secret, as long as it is")), string(guardDecision), itemJSON(t, yesTo("apr_person")), lock)
	if !strings.Contains(wrong, "can't verify") {
		t.Fatalf("a daemon with another secret: %s", wrong)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered by a daemon with another secret")
	}
	// Without the lock, the proof holds and the yes doesn't: it isn't the daemon.
	if got := run(t, helperDaemonFlag, socket, string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), ""); got != CodeNotPermitted {
		t.Fatalf("a proved process not holding the lock: %s", got)
	}
	if got := run(t, helperDaemonFlag, socket, string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), lock); got != "ok" {
		t.Fatalf("the daemon: %s", got)
	}
	if d, ok := decided(w, "apr_person"); !ok || d.Decision != event.AllowOnce {
		t.Fatalf("the daemon's yes didn't land: %+v", d)
	}
}

// Something that put its own socket where the daemon looks, and passes everything to
// the real one, gets the daemon's proof for itself, and the writer refuses it: the
// daemon named the PID it reached, which isn't the writer's.
func TestARelayCantPassTheDaemonsProofOn(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", expecting(testSecret))
	personOnlyIn(t, w, true)
	relay := filepath.Join(h.home, "relay.sock")
	helper(t, helperRelayFlag, relay, writerSocketOf(h, w.id))

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	r, err := dialWriter(ctx, w.id, relay, testTimeout, func(event.SessionID) {}, nil, testSecret)
	if err == nil {
		r.close()
		t.Fatal("the daemon's proof went through a relay")
	}
	var unverified *unverifiedError
	if !errors.As(err, &unverified) {
		t.Fatalf("refused with %v", err)
	}
}

// Claude Code with its sandbox off can read the secret. A process
// the agent started, that read it, holds the daemon's lock (as one can when no daemon
// runs) and proves itself with its own PID, still can't say yes to a person-only
// question: it is in the agent's process tree.
func TestAChildOfTheAgentWithTheSecretIsntTheDaemon(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(h.home, "daemon.owner")
	// The agent is this test process, and the helper its child.
	w := h.wrapAs("wrapped", expectingAt(lock, "", os.Getpid()))
	personOnlyIn(t, w, true)
	got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), lock)
	if got != CodeNotPermitted {
		t.Fatalf("a yes from the agent's child: %s", got)
	}
	grant := event.Item{ID: "grant_net", Version: event.Version, Body: event.NetworkGrant{Allow: true}}
	if got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardNone), itemJSON(t, grant), lock); got != CodeNotPermitted {
		t.Fatalf("a grant from the agent's child: %s", got)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered")
	}
}

// In a clean session too, the agent's child with the secret can only say no: a yes
// is the person's, whichever guard it names.
func TestAChildOfTheAgentWithTheSecretCantSayYesInACleanSession(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(h.home, "daemon.owner")
	w := h.wrapAs("wrapped", expectingAt(lock, "", os.Getpid()))
	w.append(t, approval("apr_plain"))
	w.append(t, approval("apr_no"))
	for _, d := range []event.ApprovalOption{event.AllowOnce, event.AllowAlways, event.RejectAlways} {
		for _, g := range []guard{guardDecision, guardCleanDecision, guardNone} {
			yes := event.Item{ID: event.ItemID("dec_" + string(d) + string(g)), Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_plain", Decision: d, By: "the person"}}
			if got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(g), itemJSON(t, yes), lock); got != CodeNotPermitted {
				t.Fatalf("%s with guard %q from the agent's child: %s", d, g, got)
			}
		}
	}
	if w.host.Tainted() {
		t.Fatal("the session is tainted, which isn't what this tests")
	}
	if _, ok := decided(w, "apr_plain"); ok {
		t.Fatal("answered")
	}
	no := event.Item{ID: "dec_no", Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_no", Decision: event.RejectOnce, By: "anyone"}}
	if got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, no), lock); got != "ok" {
		t.Fatalf("a no from the agent's child: %s", got)
	}
	if d, ok := decided(w, "apr_no"); !ok || d.Decision != event.RejectOnce {
		t.Fatalf("the no: %+v %v", d, ok)
	}
}

// The daemon is whoever the kernel says holds the owner lock. A process that
// only writes its PID into the file, as anything that can write the run directory can,
// isn't it, while the lock is another's.
func TestWritingThePIDIntoTheOwnerFileIsntHoldingIt(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(h.home, "daemon.owner")
	holder := helper(t, helperIdleFlag, lock)
	// The holder stands for the agent too: it isn't an ancestor of the next helper.
	w := h.wrapAs("wrapped", expectingAt(lock, "", holder))
	personOnlyIn(t, w, true)
	if got := lockHolder(lock); got != holder {
		t.Fatalf("the kernel names %d, want %d", got, holder)
	}
	got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), "write:"+lock)
	if got != CodeNotPermitted {
		t.Fatalf("a yes from a process that wrote its PID in the owner file: %s", got)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered")
	}
}

// Being unverified says nothing of being alive. When what answers on the socket
// isn't the process holding the lease, here a relay put in its place, the writer
// counts as not answering, and in time is shown as stuck.
func TestAnUnverifiedWritersSocketMustBeTheHoldersToCountAsAlive(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneForStuck
	h.restart()
	child := startWriterChild(t, h, "other", "stop", "API_WRITER_SECRET=another secret, as long as it is")
	c := h.client("owner")
	session := func() Session {
		return rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "other"}).Session
	}
	waitUntilTrue(t, "unverified", func() bool { return session().UnverifiedWriter != nil })
	socket := writerSocketOf(h, "other")
	aside := filepath.Join(h.home, "aside.sock")
	if err := os.Rename(socket, aside); err != nil {
		t.Fatal(err)
	}
	helper(t, helperRelayFlag, socket, aside)
	waitUntilTrue(t, "stuck", func() bool {
		s := session()
		return s.StuckWriter != nil && s.StuckWriter.PID == child.cmd.Process.Pid
	})
}

func waitUntilTrue(t *testing.T, what string, cond func() bool) {
	t.Helper()
	if !pollUntil(testTimeout, cond) {
		t.Fatalf("timed out waiting: %s", what)
	}
}

// A read lock on the owner file needs only reading the run directory, so it
// counts for nobody, and a write lock names its holder.
func TestOnlyAWriteLockOnTheOwnerFileCounts(t *testing.T) {
	lock := filepath.Join(t.TempDir(), "daemon.owner")
	reader := helper(t, helperIdleFlag, "read:"+lock)
	if got := lockHolder(lock); got != 0 {
		t.Fatalf("a read lock held by %d is named %d", reader, got)
	}
	other := filepath.Join(t.TempDir(), "daemon.owner")
	writer := helper(t, helperIdleFlag, other)
	if got := lockHolder(other); got != writer {
		t.Fatalf("a write lock held by %d is named %d", writer, got)
	}
}

// The owner lock's holder must also be the process serving the daemon's socket,
// so a file swapped in for the owner's, which ends the real daemon, doesn't make
// whatever locks it the daemon while something else answers there.
func TestTheOwnerMustServeTheDaemonsSocket(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(h.home, "daemon.owner")
	// Something else serves the daemon's socket.
	other := filepath.Join(h.home, "d.sock")
	server := helper(t, helperRelayFlag, other, filepath.Join(h.home, "nowhere.sock"))
	w := h.wrapAs("wrapped", expectingAt(lock, other, helper(t, helperIdleFlag)))
	personOnlyIn(t, w, true)
	if got := serverOf(other); got != server {
		t.Fatalf("the kernel names %d for the socket, want %d", got, server)
	}
	got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), lock)
	if got != CodeNotPermitted {
		t.Fatalf("a yes from the owner lock's holder that doesn't serve the daemon's socket: %s", got)
	}
}

// The launch pins the daemon it saw. Another process, even one that holds the
// owner lock now (as one can for a moment, with the real file moved aside and put back
// before the daemon looks), isn't the daemon while the pinned one runs; once that one
// has gone, the next that holds the lock is, and is pinned in its place.
func TestTheLaunchPinsItsDaemon(t *testing.T) {
	h := newHarness(t)
	lock := filepath.Join(h.home, "daemon.owner")
	agent := helper(t, helperIdleFlag)
	// The daemon as the launch starts: it holds the owner lock, and is pinned, as the
	// host is told before it serves.
	first, stopFirst := stoppable(t, helperIdleFlag, lock)
	w := h.wrapAs("wrapped", func(host *Host) {
		host.self, host.agentRoot = -1, agent
		host.ExpectDaemon(testSecret, lock, "")
	})
	personOnlyIn(t, w, true)
	if got := pinned(w.host); got != first {
		t.Fatalf("pinned %d, want %d", got, first)
	}
	// Something else moves the owner file aside, locks a new one in its place while the
	// first runs on, and proves itself.
	if err := os.Rename(lock, lock+".aside"); err != nil {
		t.Fatal(err)
	}
	stand := lock
	got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), stand)
	if got != CodeNotPermitted {
		t.Fatalf("a yes from a stand-in while the pinned daemon runs: %s", got)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered")
	}

	// Once the pinned daemon has gone, a new one counts.
	stopFirst()
	if got := run(t, helperDaemonFlag, writerSocketOf(h, w.id), string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person")), stand); got != "ok" {
		t.Fatalf("the daemon after the pinned one went: %s", got)
	}
	if got := pinned(w.host); got == first || got == 0 {
		t.Fatalf("still pinned to %d", got)
	}
}

func pinned(h *Host) int {
	h.pinMu.Lock()
	defer h.pinMu.Unlock()
	return h.pinPID
}

// A writer that answers and can't be verified, here one with another secret, is shown
// as that with the reason, never as stuck, however many sweeps go by, and can't be
// killed.
func TestAnUnverifiedWriterIsntStuck(t *testing.T) {
	h := newHarness(t)
	h.tune = tuneForStuck
	h.restart()
	child := startWriterChild(t, h, "other", "stop", "API_WRITER_SECRET=another secret, as long as it is")
	c := h.client("owner")
	var s Session
	pollUntil(testTimeout, func() bool {
		s = rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "other"}).Session
		return s.UnverifiedWriter != nil
	})
	if s.UnverifiedWriter == nil || !strings.Contains(s.UnverifiedWriter.Reason, "secret") {
		t.Fatalf("not shown as unverified: %+v", s)
	}
	// Many more sweeps than make a writer stuck.
	for range 2 * h.srv.hub.stuckProbes {
		h.srv.hub.sweep(context.Background())
	}
	s = rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "other"}).Session
	if s.StuckWriter != nil || s.UnverifiedWriter == nil {
		t.Fatalf("after sweeps: %+v", s)
	}
	refused(t, c, "session.killWriter", KillWriterParams{SessionID: "other", PID: child.cmd.Process.Pid}, CodeWriterNotStuck)
	if err := syscall.Kill(child.cmd.Process.Pid, 0); err != nil {
		t.Fatal(err)
	}
}

// A process of its own with no proof, to a host that has the secret, sending a yes
// with no guard.
func TestAnotherProcessCantAnswerOverTheWriterSocket(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", func(host *Host) { host.ExpectDaemon(testSecret, "", "") })
	personOnlyIn(t, w, true)
	if got := run(t, helperSubmitFlag, "", writerSocketOf(h, w.id), itemJSON(t, yesTo("apr_person")), string(guardNone)); got != CodeNotPermitted {
		t.Fatalf("a yes from another process: %s", got)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered")
	}
}

// helper starts this binary as a helper that serves, and returns once it is.
func helper(t *testing.T, args ...string) int {
	t.Helper()
	pid, _ := stoppable(t, args...)
	return pid
}

// stoppable is helper with a way to end it, which returns once it has.
func stoppable(t *testing.T, args ...string) (int, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := sync.OnceFunc(func() {
		stdin.Close()
		_ = cmd.Wait()
	})
	t.Cleanup(stop)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper: %q %v", line, err)
	}
	return cmd.Process.Pid, stop
}

// run runs this binary as a helper to the end and returns what it printed.
func run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command(os.Args[0], args...).Output()
	if err != nil {
		t.Fatalf("helper: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}
