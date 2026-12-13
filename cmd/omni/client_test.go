//go:build unix

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// dialDaemon connects the way any other client would, for what a test needs done
// to a session from outside the command it is testing.
func dialDaemon(t *testing.T, home string) *api.Client {
	t.Helper()
	c, _, err := api.Dial(context.Background(), daemon.PathsFor(home).Socket, api.HelloParams{
		Protocol: api.ProtocolVersion,
		Client:   api.ClientInfo{Name: "test", ID: t.Name()},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func createSession(t *testing.T, c *api.Client, name string) api.Session {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var got api.SessionResult
	err = c.Call(context.Background(), "session.create", api.CreateSessionParams{ClientMsgID: "create-" + name, Path: dir, Name: name}, &got)
	if err != nil {
		t.Fatal(err)
	}
	return got.Session
}

func submit(t *testing.T, c *api.Client, id event.SessionID, msgID, text string) uint64 {
	t.Helper()
	var r api.SubmitResult
	err := c.Call(context.Background(), "session.submit", api.SubmitParams{
		SessionID:   id,
		ClientMsgID: msgID,
		Input:       api.Input{Content: []event.Part{{Type: event.PartText, Text: text}}},
	}, &r)
	if err != nil {
		t.Fatal(err)
	}
	return r.Seq
}

// cannotRun marks the rows of a session saying it has no model. These tests' homes
// have none, and they are about following a session, so they're left out here.
// native_test.go is where a session says so.
const cannotRun = "session_cannot_run"

func withoutCannotRun(out string) string {
	var kept strings.Builder
	for line := range strings.Lines(out) {
		if !strings.Contains(line, cannotRun) {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

// running is a command left running, whose stdout a test reads a line at a time.
type running struct {
	t     *testing.T
	cmd   *exec.Cmd
	lines chan string
	errb  *strings.Builder
	done  chan struct{}
}

func startOmni(t *testing.T, home string, stdin io.Reader, args ...string) *running {
	t.Helper()
	return startOmniIn(t, "", false, home, stdin, args...)
}

// startOmniIn is startOmni in a directory, and with every row if all is set.
func startOmniIn(t *testing.T, dir string, all bool, home string, stdin io.Reader, args ...string) *running {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), leashEnv(t), config.HomeEnvVar+"="+home)
	cmd.Stdin = stdin
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	r := &running{t: t, cmd: cmd, lines: make(chan string, 1024), errb: &strings.Builder{}, done: make(chan struct{})}
	cmd.Stderr = r.errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(r.lines)
		s := bufio.NewScanner(out)
		for s.Scan() {
			if all || !strings.Contains(s.Text(), cannotRun) {
				r.lines <- s.Text()
			}
		}
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		r.wait()
	})
	return r
}

func (r *running) line() string {
	r.t.Helper()
	select {
	case line, ok := <-r.lines:
		if !ok {
			r.t.Fatalf("output ended early; stderr: %s", r.errb)
		}
		return line
	case <-time.After(15 * time.Second):
		r.t.Fatal("timed out waiting for a line")
	}
	return ""
}

func (r *running) wait() int {
	for range r.lines { // everything has to be read before Wait can run
	}
	select {
	case <-r.done:
	default:
		close(r.done)
		r.cmd.Wait()
	}
	return r.cmd.ProcessState.ExitCode()
}

func TestSessionsLists(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	stdout, stderr, err := omni(t, env, "session")
	if err != nil || stdout != "" || !strings.Contains(stderr, "no sessions yet") {
		t.Fatalf("empty: %v %q %q", err, stdout, stderr)
	}

	c := dialDaemon(t, home) // the command above started it
	first := createSession(t, c, "backend-orders")
	// The daemon refuses a name like this now, and it may still have an old one.
	second := api.Session{ID: "ses_second"}
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	l, lease, err := store.Create(context.Background(), event.SessionMeta{ID: second.ID, Kind: "wrapped:claude", Name: "web\x1b[31m-ui"})
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	submit(t, c, first.ID, "m1", "hello")

	stdout, _, err = omni(t, env, "session")
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(rows) != 3 || !strings.HasPrefix(rows[0], "ID ") || !strings.Contains(stdout, "backend-orders") {
		t.Fatalf("table: %q", stdout)
	}
	if strings.Contains(stdout, "\x1b") {
		t.Fatalf("a name reached the terminal unclean: %q", stdout)
	}

	stdout, _, err = omni(t, env, "session", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		SchemaVersion int           `json:"schema_version"`
		Sessions      []api.Session `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("%q: %v", stdout, err)
	}
	got := doc.Sessions
	if doc.SchemaVersion != 1 || len(got) != 2 || got[0].ID != first.ID || got[1].ID != second.ID || got[0].LastSeq == 0 {
		t.Fatalf("json: %+v", got)
	}
}

func TestSessionsNeedsAHome(t *testing.T) {
	t.Parallel()
	home := filepath.Join(serveHome(t), "missing")
	_, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "session")
	if code := exitCode(t, err); code != exitConfig || !strings.Contains(stderr, "omni init") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("a command made the home")
	}
}

func TestTwoAttachedTerminalsSeeTheSameEntries(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "shared")
	submit(t, c, s.ID, "before", "before anyone attached")

	a := startOmni(t, home, nil, "attach", "shared", "--json")
	b := startOmni(t, home, nil, "attach", string(s.ID), "--json")
	human := startOmni(t, home, nil, "attach", "shared")
	first := a.line()
	if line := b.line(); line != first {
		t.Fatalf("replay differs:\n%s\n%s", first, line)
	}
	if line := human.line(); line != "you: before anyone attached" {
		t.Fatalf("text row: %q", line)
	}

	for i := range 20 {
		seq := submit(t, c, s.ID, fmt.Sprintf("m%d", i), fmt.Sprintf("line %d", i))
		left, right := a.line(), b.line()
		if left != right {
			t.Fatalf("entry %d differs:\n%s\n%s", i, left, right)
		}
		var e event.Entry
		if err := json.Unmarshal([]byte(left), &e); err != nil {
			t.Fatal(err)
		}
		if e.Seq != seq || e.Item.Text() != fmt.Sprintf("you: line %d", i) {
			t.Fatalf("entry %d: %s", i, left)
		}
		if line := human.line(); line != e.Item.Text() {
			t.Fatalf("text row %d: %q", i, line)
		}
	}
}

func TestAttachStartsWhereItIsTold(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "cursor")
	var seqs [3]uint64
	for i := range seqs {
		seqs[i] = submit(t, c, s.ID, fmt.Sprintf("m%d", i), fmt.Sprintf("line %d", i))
	}

	from := startOmni(t, home, nil, "attach", "cursor", "--from", fmt.Sprint(seqs[1]))
	tail := startOmni(t, home, nil, "attach", "cursor", "--tail")
	if line := from.line(); line != "you: line 1" {
		t.Fatalf("--from: %q", line)
	}
	if line := from.line(); line != "you: line 2" {
		t.Fatalf("--from: %q", line)
	}
	// Nothing says when --tail has subscribed, and an entry from before that is
	// history. So keep sending until one shows.
	for i := 3; ; i++ {
		submit(t, c, s.ID, fmt.Sprintf("m%d", i), "line")
		select {
		case line := <-tail.lines:
			if line != "you: line" {
				t.Fatalf("--tail: %q", line)
			}
		case <-time.After(50 * time.Millisecond):
			continue
		}
		break
	}

	_, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "cursor", "--from", "9999")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "past the end") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestAttachLeavesWhenTheSessionEnds(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "ending")
	submit(t, c, s.ID, "m1", "hello")

	r := startOmni(t, home, nil, "attach", "ending")
	if line := r.line(); line != "you: hello" {
		t.Fatalf("got %q", line)
	}
	err := c.Call(context.Background(), "session.cancel", api.CancelParams{SessionID: s.ID, ClientMsgID: "bye"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.line() // the cancellation's own row
	if code := r.wait(); code != exitOK {
		t.Fatalf("exit %d, stderr %s", code, r.errb)
	}
	if !strings.Contains(r.errb.String(), "session ended") {
		t.Fatalf("stderr: %q", r.errb)
	}

	// One that has already ended shows its history and goes.
	stdout, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ending")
	if err != nil || !strings.HasPrefix(withoutCannotRun(stdout), "you: hello\n") {
		t.Fatalf("%v %q", err, stdout)
	}
}

func TestAttachSurvivesADaemonRestart(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	serve := startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "restart")
	submit(t, c, s.ID, "m1", "one")

	r := startOmni(t, home, nil, "attach", "restart")
	if line := r.line(); line != "you: one" {
		t.Fatalf("got %q", line)
	}

	serve.Process.Signal(syscall.SIGTERM)
	serve.Wait()
	startServe(t, home)
	c = dialDaemon(t, home)
	submit(t, c, s.ID, "m2", "two")
	if line := r.line(); line != "you: two" {
		t.Fatalf("got %q; stderr: %s", line, r.errb)
	}
}

func TestSessionNames(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	env := []string{config.HomeEnvVar + "=" + home}
	s := createSession(t, c, "orders")
	createSession(t, c, "ordrs-two")
	submit(t, c, s.ID, "m1", "hello")
	if err := c.Call(context.Background(), "session.cancel", api.CancelParams{SessionID: s.ID, ClientMsgID: "bye"}, nil); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := omni(t, env, "attach", string(s.ID)[:16])
	if err != nil || !strings.HasPrefix(withoutCannotRun(stdout), "you: hello\n") {
		t.Fatalf("by the start of an ID: %v %q", err, stdout)
	}

	_, stderr, err := omni(t, env, "attach", "orderz")
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "did you mean: orders") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}

	_, stderr, err = omni(t, env, "attach", "ses_")
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "ambiguous") || !strings.Contains(stderr, "ordrs-two") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestRenameAndDelete(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	env := []string{config.HomeEnvVar + "=" + home}
	s := createSession(t, c, "orders")
	if s.Address == "" {
		t.Fatalf("%+v", s)
	}
	submit(t, c, s.ID, "m1", "hello") // a run stays open a while after its last turn

	stdout, stderr, err := omni(t, env, "session", "rename", "orders", "payments")
	if err != nil || !strings.HasSuffix(strings.TrimSpace(stdout), "/payments") {
		t.Fatalf("rename: %q %q %v", stdout, stderr, err)
	}
	// By the name it used to have, and by the address that went with it.
	for _, old := range []string{"orders", s.Address} {
		if _, stderr, err := omni(t, env, "session", "delete", old); exitCode(t, err) != exitUsage || !strings.Contains(stderr, string(s.ID)) {
			t.Fatalf("%s: %q %v", old, stderr, err)
		}
	}
	list, _, err := omni(t, env, "session")
	if err != nil || !strings.Contains(list, strings.TrimSpace(stdout)) {
		t.Fatalf("no address in the list: %q %v", list, err)
	}

	if _, stderr, err := omni(t, env, "session", "delete", "payments", "--yes"); err != nil {
		t.Fatalf("delete: %q %v", stderr, err)
	}
	_, stderr, err = omni(t, env, "attach", "orders")
	if code := exitCode(t, err); code != exitUsage || !strings.Contains(stderr, "gone") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestChatSendsLinesAndShowsTheSession(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "talk")
	watcher := startOmni(t, home, nil, "attach", "talk")

	stdin, in := io.Pipe()
	chat := startOmni(t, home, stdin, "chat", "talk")
	fmt.Fprintln(in, "first line")
	if line := chat.line(); line != "you: first line" {
		t.Fatalf("chat: %q; stderr: %s", line, chat.errb)
	}
	if line := watcher.line(); line != "you: first line" {
		t.Fatalf("watcher: %q", line)
	}

	// Someone else's message shows up while chat waits for input.
	submit(t, c, s.ID, "other", "from elsewhere")
	if line := chat.line(); line != "you: from elsewhere" {
		t.Fatalf("chat: %q", line)
	}

	fmt.Fprint(in, "\n   \nlast line, no newline")
	in.Close()
	if line := chat.line(); line != "you: last line, no newline" {
		t.Fatalf("chat: %q", line)
	}
	if code := chat.wait(); code != exitUnavailable {
		t.Fatalf("exit %d, stderr %s", code, chat.errb)
	}
}

func TestChatPipedLeavesAfterItsLinesAreIn(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	createSession(t, dialDaemon(t, home), "piped")
	r := startOmni(t, home, strings.NewReader("one\ntwo\n"), "chat", "piped", "--json")
	var rows []string
	for line := range r.lines {
		var e event.Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		rows = append(rows, e.Item.Text())
	}
	if code := r.wait(); code != exitUnavailable {
		t.Fatalf("exit %d, stderr %s", code, r.errb)
	}
	if strings.Join(rows, "|") != "you: one|you: two" {
		t.Fatalf("rows: %q", rows)
	}
}

func TestChatWithNoInputLeavesAfterTheHistory(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "silent")
	submit(t, c, s.ID, "m1", "hello")
	stdout, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "chat", "silent")
	if err != nil || withoutCannotRun(stdout) != "you: hello\n" {
		t.Fatalf("%v %q", err, stdout)
	}
}

func TestChatOnAnEndedSessionFails(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	startServe(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "over")
	if err := c.Call(context.Background(), "session.cancel", api.CancelParams{SessionID: s.ID, ClientMsgID: "bye"}, nil); err != nil {
		t.Fatal(err)
	}
	r := startOmni(t, home, strings.NewReader("anyone there?\n"), "chat", "over")
	if code := r.wait(); code != exitUnavailable {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(r.errb.String(), "has ended") || !strings.Contains(r.errb.String(), "omni attach") {
		t.Fatalf("stderr: %q", r.errb)
	}
}

func TestAttachExplainsASessionAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	// Only a daemon's refusal is at issue, so a fake one can make it.
	home := serveHome(t)
	fakeDaemon(t, home, func(c *fakeCall) bool {
		switch c.method {
		case "session.get":
			c.reply(api.SessionResult{Session: api.Session{ID: "ses_A"}})
		case "session.subscribe":
			c.refuse(api.CodeSessionBusy, "another process is writing this session")
		}
		return true
	})
	_, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ses_A")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "run this again once the agent has exited") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestProtocolMismatchIsSaidPlainly(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	fakeDaemon(t, home, nil, "this daemon speaks protocol 7, and the client speaks 0; update whichever is older")
	_, stderr, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "session")
	if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "omni: this daemon speaks protocol 7") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
}

func TestAttachPicksUpAfterAGap(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	var mu sync.Mutex
	var froms []uint64
	fakeDaemon(t, home, func(c *fakeCall) bool {
		switch c.method {
		case "session.get":
			c.reply(api.SessionResult{Session: api.Session{ID: "ses_A"}})
		case "session.subscribe":
			var p api.SubscribeParams
			json.Unmarshal(c.params, &p)
			mu.Lock()
			froms = append(froms, *p.From)
			mu.Unlock()
			if *p.From == 0 {
				c.reply(snapshot(api.StateIdle, 2))
				c.entry(1, userItem("one"))
				c.notify(api.NotifyGap, api.GapParams{SessionID: "ses_A", LastSeq: 1})
			} else {
				c.reply(snapshot(api.StateEnded, 2))
				c.entry(2, userItem("two"))
			}
		}
		return true
	})
	stdout, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ses_A")
	if err != nil || stdout != "you: one\nyou: two\n" {
		t.Fatalf("%v %q", err, stdout)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(froms) != 2 || froms[0] != 0 || froms[1] != 2 {
		t.Fatalf("subscribed from %v", froms)
	}
}

func TestAttachShowsWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	unknown := `{"id":"itm_1","kind":"acme:thing","shiny":true}`
	daemonWith := func(t *testing.T, item string) string {
		home := serveHome(t)
		fakeDaemon(t, home, func(c *fakeCall) bool {
			switch c.method {
			case "session.get":
				c.reply(api.SessionResult{Session: api.Session{ID: "ses_A"}})
			case "session.subscribe":
				c.reply(snapshot(api.StateEnded, 1))
				c.entry(1, item)
			}
			return true
		})
		return home
	}

	home := daemonWith(t, unknown)
	stdout, _, err := omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ses_A")
	if err != nil || stdout != "[acme:thing]\n" {
		t.Fatalf("text: %v %q", err, stdout)
	}
	stdout, _, err = omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ses_A", "--json")
	if err != nil || !strings.Contains(stdout, unknown) {
		t.Fatalf("--json must pass it through whole: %v %q", err, stdout)
	}

	// A kind it does know, broken, is shown as one it can't read, so it doesn't hide
	// the rest of the session, and --json passes it through whole.
	broken := `{"id":"itm_1","kind":"user_message"}`
	home = daemonWith(t, broken)
	stdout, _, err = omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ses_A")
	if err != nil || stdout != "[user_message, which this omni can't read]\n" {
		t.Fatalf("text: %v %q", err, stdout)
	}
	stdout, _, err = omni(t, []string{config.HomeEnvVar + "=" + home}, "attach", "ses_A", "--json")
	if err != nil || !strings.Contains(stdout, broken) {
		t.Fatalf("--json: %v %q", err, stdout)
	}
}

func TestChatRetriesASubmitWithTheSameKey(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	var mu sync.Mutex
	var keys []string
	var identities []string
	fakeDaemon(t, home, func(c *fakeCall) bool {
		switch c.method {
		case "session.get":
			c.reply(api.SessionResult{Session: api.Session{ID: "ses_A"}})
		case "session.subscribe":
			var p api.SubscribeParams
			json.Unmarshal(c.params, &p)
			c.reply(snapshot(api.StateIdle, *p.From))
			if *p.From == 2 {
				c.entry(2, userItem("hello"))
			}
		case "session.submit":
			var p api.SubmitParams
			json.Unmarshal(c.params, &p)
			mu.Lock()
			defer mu.Unlock()
			keys = append(keys, p.ClientMsgID)
			identities = append(identities, c.clientID)
			if len(keys) == 1 {
				return false // the connection dies before the reply
			}
			c.reply(api.SubmitResult{Accepted: true, Seq: 2})
		}
		return true
	})
	r := startOmni(t, home, strings.NewReader("hello\n"), "chat", "ses_A", "--from", "2")
	if line := r.line(); line != "you: hello" {
		t.Fatalf("got %q; stderr %s", line, r.errb)
	}
	if code := r.wait(); code != exitOK {
		t.Fatalf("exit %d, stderr %s", code, r.errb)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || keys[0] != keys[1] || identities[0] != identities[1] {
		t.Fatalf("keys %q, identities %q", keys, identities)
	}
}

func TestReservedWords(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"sessions", "attach", "chat", "approve", "ask", "inbox"} {
		inv, err := ParseArgs([]string{name, "x", "--json"})
		if err != nil || inv.Subcommand != name || len(inv.SubcommandArgs) != 2 {
			t.Errorf("%s: %+v %v", name, inv, err)
		}
	}
}

func TestFollowUsage(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	for _, args := range [][]string{
		{"attach"},
		{"chat"},
		{"attach", "a", "b"},
		{"attach", "a", "--wat"},
		{"attach", "a", "--from"},
		{"attach", "a", "--from", "x"},
		{"attach", "a", "--from=x"},
		{"attach", "a", "--from", "1", "--tail"},
		{"session", "--wat"},
	} {
		if _, _, err := omni(t, env, args...); exitCode(t, err) != exitUsage {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{"attach", "--help"}, {"chat", "-h"}, {"session", "--help"}} {
		stdout, _, err := omni(t, env, args...)
		if err != nil || !strings.HasPrefix(stdout, "omni "+args[0]+" — ") {
			t.Errorf("%v: %v %q", args, err, stdout)
		}
	}
	if pid := lockPid(home); pid != 0 {
		t.Fatal("a usage error started the daemon")
	}
}

// fakeCall is one request to a fakeDaemon.
type fakeCall struct {
	method   string
	params   json.RawMessage
	clientID string
	id       json.RawMessage
	ws       *websocket.Conn
}

func (c *fakeCall) reply(result any) {
	websocket.JSON.Send(c.ws, map[string]any{"jsonrpc": "2.0", "id": c.id, "result": result})
}

func (c *fakeCall) refuse(code, message string) {
	websocket.JSON.Send(c.ws, map[string]any{"jsonrpc": "2.0", "id": c.id,
		"error": map[string]any{"code": -32000, "message": message, "data": map[string]string{"code": code}}})
}

func (c *fakeCall) notify(method string, params any) {
	websocket.JSON.Send(c.ws, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *fakeCall) entry(seq uint64, item string) {
	c.notify(api.NotifyEntry, map[string]any{"subscriptionId": "sub_1", "entry": map[string]any{
		"seq": seq, "sessionId": "ses_A", "epoch": 1, "emittedAtMs": 1, "item": json.RawMessage(item),
	}})
}

func userItem(text string) string {
	return fmt.Sprintf(`{"id":"itm_%s","v":1,"kind":"user_message","content":[{"type":"text","text":%q}],"source":"human"}`, text, text)
}

func snapshot(state string, head uint64) api.SubscribeResult {
	return api.SubscribeResult{SubscriptionID: "sub_1", SessionState: api.SessionState{
		Session: api.Session{ID: "ses_A", State: state, LastSeq: head},
		HeadSeq: head,
	}}
}

// fakeDaemon answers on home's socket by calling handle for everything but hello.
// handle returns false to drop the connection instead. It is for what a real
// daemon can't be made to do on cue. A refusal, if given, is what hello gets.
func fakeDaemon(t *testing.T, home string, handle func(*fakeCall) bool, refuseHello ...string) {
	t.Helper()
	paths := daemon.PathsFor(home)
	if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", paths.Socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: websocket.Server{Handler: func(ws *websocket.Conn) {
		clientID := ""
		for {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := websocket.JSON.Receive(ws, &req); err != nil {
				return
			}
			c := &fakeCall{method: req.Method, params: req.Params, id: req.ID, ws: ws}
			if req.Method == "daemon.hello" {
				if len(refuseHello) > 0 {
					c.refuse(api.CodeVersionMismatch, refuseHello[0])
					continue
				}
				var p api.HelloParams
				json.Unmarshal(req.Params, &p)
				clientID = p.Client.ID
				c.reply(api.HelloResult{Grants: []string{"*"}})
				continue
			}
			c.clientID = clientID
			// With no handle, hello is all this fake answers: anything after it ends
			// the connection, as calling a nil handle panicked the server.
			if handle == nil || !handle(c) {
				return
			}
		}
	}}}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// omni session shows who follows a session through sharing: here a named client,
// enrolled and given the project, following it over the sharing socket.
func TestSessionsShowWhoIsWatching(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	if _, _, err := omni(t, env, "session"); err != nil {
		t.Fatal(err)
	}
	c := dialDaemon(t, home)
	s := createSession(t, c, "shared-work")
	ctx := context.Background()
	var enrolled api.RegisterClientResult
	if err := c.Call(ctx, "client.register", api.RegisterClientParams{Name: "reviewer"}, &enrolled); err != nil {
		t.Fatal(err)
	}
	set := api.ProjectConfigSetParams{ProjectConfigRef: api.ProjectConfigRef{ProjectID: s.ProjectID}, Key: "sharing", Value: `[{audience="client:reviewer",level="view"}]`, Confirm: true}
	if err := c.Call(ctx, "project.config.set", set, nil); err != nil {
		t.Fatal(err)
	}
	reviewer, _, err := api.Dial(ctx, daemon.PathsFor(home).Sharing, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: enrolled.Name}, Credential: enrolled.Credential})
	if err != nil {
		t.Fatal(err)
	}
	defer reviewer.Close()
	if err := reviewer.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: s.ID}, nil); err != nil {
		t.Fatal(err)
	}
	stdout, _, err := omni(t, env, "session")
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if len(rows) != 2 || !strings.HasSuffix(strings.TrimSpace(rows[0]), "WATCHING") || !strings.HasSuffix(strings.TrimSpace(rows[1]), "client:reviewer") {
		t.Fatalf("table: %q", stdout)
	}
	reviewer.Close()
	// sleep: poll interval of a deadline-bounded poll; the watcher's departure has no event on this side
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		stdout, _, _ = omni(t, env, "session", "--json")
		if !strings.Contains(stdout, `"watchers"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still watching: %s", stdout)
		}
	}
	if _, stderr, err := omni(t, env, "session", "--device"); err == nil || !strings.Contains(stderr, "--device takes") {
		t.Fatalf("%v %s", err, stderr)
	}
}
