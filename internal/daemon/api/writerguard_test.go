package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// the socket takes the guard a caller names only from the daemon (BR-22 F2). These
// tests cover what anything else that reaches it gets.

// The flags that make this test binary a helper process, which the kernel then names
// as a peer other than the test.
const (
	helperServeFlag  = "-writer-guard-serve"  // socket: serve it until stdin closes
	helperSubmitFlag = "-writer-guard-submit" // socket item guard: submit, print the code
)

func writerGuardHelper(flag string, args []string) bool {
	switch flag {
	case helperServeFlag:
		ln, err := net.Listen("unix", args[0])
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		// Connections stay open until the client hangs up, as the daemon's do: one
		// closed at once can leave the client's side with no peer to name.
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					_, _ = c.Read(make([]byte, 1))
					c.Close()
				}()
			}
		}()
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		ln.Close()
	case helperSubmitFlag:
		var item event.Item
		if err := json.Unmarshal([]byte(args[1]), &item); err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		c, err := connect(ctx, args[0])
		if err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		defer c.Close()
		err = c.Call(ctx, methodWriterSubmit, writerSubmit{item, guard(args[2])}, nil)
		var e *Error
		switch {
		case err == nil:
			fmt.Println("ok")
		case errors.As(err, &e):
			fmt.Println(e.Data.Code)
		default:
			fmt.Println("error", err)
		}
	default:
		return false
	}
	return true
}

// wrapAs is harness.wrap with the host's word on who the daemon is replaced before
// anything can connect.
func (h *harness) wrapAs(id event.SessionID, fromDaemon func(pid int) bool, tune func(*Host)) *wrapped {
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
	if fromDaemon != nil {
		host.fromDaemon = fromDaemon
	}
	if tune != nil {
		tune(host)
	}
	h.listen(host, id)
	w := &wrapped{id: id, host: host, lease: lease}
	h.t.Cleanup(w.exit)
	return w
}

func notTheDaemon(int) bool { return false }

// personOnlyInTaint is a tainted wrapped session with a person-only browser takeover
// up, as the wrapped browser asks one.
func personOnlyInTaint(t *testing.T, w *wrapped) event.ApprovalRequest {
	t.Helper()
	w.append(t, event.Taint{Reason: "a page was read", Source: "browser", By: event.TaintPage})
	ask := approval("apr_person")
	ask.Subject = event.Subject{Type: "tool", Tool: "mcp:omni.browser/browser_request_takeover"}
	ask.ReasonCode = event.ReasonPersonOnly
	w.append(t, ask)
	return ask
}

func writerClient(t *testing.T, h *harness, id event.SessionID) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, err := connect(ctx, WriterSocket(filepath.Join(h.home, "w"), id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func submit(c *Client, item event.Item, g guard) error {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	return c.Call(ctx, methodWriterSubmit, writerSubmit{item, g}, nil)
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

func decided(t *testing.T, w *wrapped, id event.ApprovalID) (event.ApprovalDecision, bool) {
	t.Helper()
	d, ok := w.host.w.view().decided[id]
	return d, ok
}

// BR-22 F2, the probe flipped: a yes to a person-only question in a tainted wrapped
// session, sent over the writer socket by something that isn't the daemon, is refused
// whatever guard it names: none, the daemon's token guard, one that skips the checks,
// or one the writer doesn't know.
func TestTheWriterSocketRefusesAYesThatIsntFromTheDaemon(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", notTheDaemon, nil)
	personOnlyInTaint(t, w)
	c := writerClient(t, h, w.id)

	yes := event.Item{ID: "dec_self", Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_person", Decision: event.AllowOnce, By: "the person"}}
	for _, g := range []guard{guardNone, guardDecision, guardUpdate, guardOpen, guardCleanGrant, folderGrantGuard(0), "anything"} {
		if got := codeOf(submit(c, yes, g)); got != CodeNotPermitted {
			t.Errorf("a yes with guard %q: %s, want %s", g, got, CodeNotPermitted)
		}
	}
	if d, ok := decided(t, w, "apr_person"); ok {
		t.Fatalf("the question was answered: %+v", d)
	}

	// A plain no needs no token, from anyone, as on the daemon's socket.
	no := event.Item{ID: "dec_no", Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_person", Decision: event.RejectOnce, By: "anyone"}}
	if err := submit(c, no, guardNone); err != nil {
		t.Fatal(err)
	}
	if d, ok := decided(t, w, "apr_person"); !ok || d.Decision != event.RejectOnce {
		t.Fatalf("the no didn't land: %+v", d)
	}
}

// A grant from something that isn't the daemon can't give a tainted session more,
// whatever guard it names, and can still take access away.
func TestTheWriterSocketRefusesAGrantThatIsntFromTheDaemon(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", notTheDaemon, nil)
	w.append(t, event.Taint{Reason: "a page was read", Source: "browser", By: event.TaintPage})
	c := writerClient(t, h, w.id)

	grants := map[string]event.Body{
		"network":   event.NetworkGrant{Allow: true},
		"git-write": event.GitWriteGrant{Allow: true},
		"folder-rw": event.FolderGrant{Path: t.TempDir(), Access: event.AccessRW},
		"folder-ro": event.FolderGrant{Path: t.TempDir(), Access: event.AccessRO},
	}
	for name, body := range grants {
		for _, g := range []guard{guardNone, guardUpdate, folderGrantGuard(0), "anything"} {
			item := event.Item{ID: event.ItemID("grant_" + name + "_" + string(g)), Version: event.Version, Body: body}
			if got := codeOf(submit(c, item, g)); got != CodeNotPermitted {
				t.Errorf("%s with guard %q: %s, want %s", name, g, got, CodeNotPermitted)
			}
		}
	}
	f := w.host.w.view()
	if len(f.grants) != 0 {
		t.Fatalf("a folder grant landed: %+v", f.grants)
	}

	off := event.Item{ID: "grant_off", Version: event.Version, Body: event.NetworkGrant{Allow: false}}
	if err := submit(c, off, guardNone); err != nil {
		t.Fatalf("taking the network away: %v", err)
	}
}

// Everything else on a session's log is the daemon's to write, checked on its own
// socket first, so nothing else writes it here: a request a later yes could match, a
// message in the person's name, or a notice.
func TestTheWriterSocketTakesOnlyAnswersAndGrantsFromAnythingElse(t *testing.T) {
	h := newHarness(t)
	w := h.wrapAs("wrapped", notTheDaemon, nil)
	ask := personOnlyInTaint(t, w)
	c := writerClient(t, h, w.id)

	// The same request again with the person-only mark taken off, as an update.
	ask.ReasonCode = ""
	bodies := map[string]event.Body{
		"request": ask,
		"message": event.UserMessage{},
		"notice":  event.Notice{Code: "x", Text: "y"},
	}
	for name, body := range bodies {
		for _, g := range []guard{guardNone, guardUpdate, guardOpen} {
			id := event.ItemID("approval:" + ask.ApprovalID)
			if name != "request" {
				id = event.ItemID("other_" + name + string(g))
			}
			if got := codeOf(submit(c, event.Item{ID: id, Version: event.Version, Body: body}, g)); got != CodeNotPermitted {
				t.Errorf("%s with guard %q: %s, want %s", name, g, got, CodeNotPermitted)
			}
		}
	}
	f := w.host.w.view()
	if len(f.pending) != 1 || f.pending[0].ReasonCode != event.ReasonPersonOnly {
		t.Fatalf("the request changed: %+v", f.pending)
	}
}

// The daemon's own path still works: a person with a token says yes to a person-only
// question in a tainted wrapped session, and the daemon's guard is what it names. A
// connection from the daemon may name the token guard, which one from anything else
// may not.
func TestTheDaemonStillAnswersOverTheWriterSocket(t *testing.T) {
	h, _ := terminalHarness(t)
	w := h.wrapAs("wrapped", nil, nil)
	personOnlyInTaint(t, w)
	c := h.client("person")

	p := DecideParams{SessionID: w.id, ApprovalID: "apr_person", ClientMsgID: "no-token", Decision: event.AllowOnce}
	refused(t, c, "approval.decide", p, CodeNotPermitted)
	p.ClientMsgID, p.Token = "yes", tokenOf(t, c)
	if rpc[SeqResult](t, c, "approval.decide", p).Seq == 0 {
		t.Fatal("no seq")
	}
	if d, ok := decided(t, w, "apr_person"); !ok || d.Decision != event.AllowOnce {
		t.Fatalf("the person's yes didn't land: %+v", d)
	}
}

// The daemon is told apart by the kernel: this process, or whichever serves the
// daemon's socket. A PID the kernel won't give is never the daemon.
func TestTheWriterKnowsTheDaemonByItsSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "wg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "d.sock")
	child := helper(t, helperServeFlag, socket)

	h := &Host{}
	if h.isDaemon(0) || h.isDaemon(-1) {
		t.Error("no PID is the daemon")
	}
	if !h.isDaemon(os.Getpid()) {
		t.Error("this process isn't trusted")
	}
	if h.isDaemon(child) {
		t.Error("a process trusted with no daemon socket named")
	}
	h.ExpectDaemon(socket)
	if !h.isDaemon(child) {
		t.Error("the process serving the daemon's socket isn't the daemon")
	}
	if h.isDaemon(os.Getppid()) {
		t.Error("a process not serving the daemon's socket is the daemon")
	}
	h.ExpectDaemon(filepath.Join(dir, "missing.sock"))
	if h.isDaemon(child) {
		t.Error("the daemon with no socket served")
	}
}

// The whole path with the kernel's word: a process of its own, not the daemon, sends
// a yes with no guard to a host that expects the daemon on its socket.
func TestAnotherProcessCantAnswerOverTheWriterSocket(t *testing.T) {
	h, _ := terminalHarness(t)
	w := h.wrapAs("wrapped", nil, func(host *Host) { host.ExpectDaemon(h.socket) })
	personOnlyInTaint(t, w)

	yes, err := json.Marshal(event.Item{ID: "dec_child", Version: event.Version, Body: event.ApprovalDecision{ApprovalID: "apr_person", Decision: event.AllowOnce, By: "the person"}})
	if err != nil {
		t.Fatal(err)
	}
	out := run(t, helperSubmitFlag, WriterSocket(filepath.Join(h.home, "w"), w.id), string(yes), string(guardNone))
	if out != CodeNotPermitted {
		t.Fatalf("a yes from another process: %s", out)
	}
	if d, ok := decided(t, w, "apr_person"); ok {
		t.Fatalf("the question was answered: %+v", d)
	}
}

// helper starts this binary as a helper that serves, and returns its PID once it is.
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
