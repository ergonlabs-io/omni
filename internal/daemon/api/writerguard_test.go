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
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The writer socket of a wrapped session is under the daemon's run directory, which
// the wrapped agent's own sandbox is told to deny. Nothing in omni enforces that, so
// the socket takes nothing that reads or writes the session from a connection until
// it has proved to be the daemon's, with a secret kept where the run directory isn't
// (BR-22 F2). These tests cover what anything else that reaches it gets.

// The flags that make this test binary a helper process, which the kernel then names
// as a peer other than the test.
const (
	// listen socket item guard: a stranger, which serves listen ("" for nothing)
	// while it submits item with guard over socket, and prints the code.
	helperSubmitFlag = "-writer-guard-submit"
	// socket id secretHex guard item: the daemon's own dial and proof from a process
	// of its own, then a submit, and prints the code.
	helperDaemonFlag = "-writer-guard-daemon"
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
		r, err := dialWriter(ctx, event.SessionID(args[1]), args[0], testTimeout, func(event.SessionID) {}, nil, secret)
		if err != nil {
			fmt.Println(codeOf(err))
			return true
		}
		defer r.close()
		_, err = r.once(ctx, helperItem(args[4]), guard(args[3]))
		fmt.Println(codeOf(err))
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

func expecting(secret []byte) func(*Host) {
	return func(host *Host) {
		host.self = -1
		host.ExpectDaemon(secret)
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

// BR-22 F2, the probe flipped: a yes over the writer socket from something that isn't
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
	if err := submit(c, yesTo("apr_person"), guardDecision); err != nil {
		t.Fatalf("the daemon's token guard, proved: %v", err)
	}
	if d, ok := decided(w, "apr_person"); !ok || d.Decision != event.AllowOnce {
		t.Fatalf("not answered: %+v", d)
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
	w := h.wrapAs("wrapped", expecting(testSecret))
	personOnlyIn(t, w, true)
	socket := writerSocketOf(h, w.id)

	wrong := run(t, helperDaemonFlag, socket, string(w.id), hex.EncodeToString([]byte("another secret, as long as it is")), string(guardDecision), itemJSON(t, yesTo("apr_person")))
	if !strings.Contains(wrong, CodeNotPermitted) {
		t.Fatalf("a daemon with another secret: %s", wrong)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered by a daemon with another secret")
	}
	if got := run(t, helperDaemonFlag, socket, string(w.id), hex.EncodeToString(testSecret), string(guardDecision), itemJSON(t, yesTo("apr_person"))); got != "ok" {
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
	if codeOf(err) != CodeNotPermitted && !strings.Contains(err.Error(), CodeNotPermitted) {
		t.Fatalf("refused with %v", err)
	}
}

// The old way of telling the daemon was whoever served the daemon's socket, which
// anything in the run directory could put itself at. Serving it counts for nothing now.
func TestServingTheDaemonsSocketIsntTrusted(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", expecting(testSecret))
	personOnlyIn(t, w, true)
	daemonSock := filepath.Join(h.home, "daemon.sock")
	got := run(t, helperSubmitFlag, daemonSock, writerSocketOf(h, w.id), itemJSON(t, yesTo("apr_person")), string(guardDecision))
	if got != CodeNotPermitted {
		t.Fatalf("a yes from the process at the daemon's socket: %s", got)
	}
	if _, ok := decided(w, "apr_person"); ok {
		t.Fatal("answered")
	}
}

// A process of its own with no proof, to a host that has the secret, sending a yes
// with no guard.
func TestAnotherProcessCantAnswerOverTheWriterSocket(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", func(host *Host) { host.ExpectDaemon(testSecret) })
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
	t.Cleanup(func() {
		stdin.Close()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper: %q %v", line, err)
	}
	return cmd.Process.Pid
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
