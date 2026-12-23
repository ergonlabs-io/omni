package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/peer"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The browser pane is a person's hand on a session's browser: taking it over, typing
// into it and steering it skip the plan, the rules and the questions an agent's steps
// meet, and what it shows is a capture. So a process a session started, which can
// reach the socket as a wrapped agent with network on can, gets none of it. Nor does
// one that left the session's tree but kept its terminal. The desktop app, which has
// no terminal and wasn't started by a session, and the person's own CLI, keep it.

const (
	theAgent   = 200 // a wrapped agent, under its launch, on the terminal the launch made
	agentsTool = 201 // a command the agent ran
	leftTree   = 303 // forked twice to leave the tree, on the agent's terminal still
	desktopApp = 400 // the desktop app: no terminal, and its parent is init
	freshPTY   = 77
)

type paneCase struct {
	*harness
	procs    *fakeProcs
	browsers *fakeBrowsers
	id       event.SessionID // a session with a browser and a capture
	capture  event.Capture
}

func newPaneCase(t *testing.T) *paneCase {
	t.Helper()
	f := newFakeProcs()
	b := &fakeBrowsers{}
	h := unstartedHarness(t, nil)
	sessions := filepath.Join(h.home, "sessions")
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self = f, f.connected, theDaemon
		s.now = f.now
		s.cfg.Browsers = b
		s.cfg.SessionFiles = sessions
	}
	h.start()
	pc := &paneCase{harness: h, procs: f, browsers: b}

	// A wrapped session, held by this process, launched from the person's terminal.
	h.wrap("wrapped")
	holder := os.Getpid()
	f.put(peer.Process{PID: holder, PPID: theirShell, PGID: holder, TPGID: theirClient, TTY: theirTTY}, theirShell)
	f.put(peer.Process{PID: theAgent, PPID: holder, PGID: theAgent, TPGID: theAgent, TTY: sessionTTY}, theAgent)
	f.put(peer.Process{PID: agentsTool, PPID: theAgent, PGID: theAgent, TPGID: theAgent, TTY: sessionTTY}, theAgent)
	f.put(peer.Process{PID: leftTree, PPID: 1, PGID: leftTree, TPGID: theAgent, TTY: sessionTTY}, theAgent)
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)

	owner := h.clientAs(f, theirClient, "cli")
	pc.id = h.session(owner, "m1").ID
	page, _ := json.Marshal(map[string]any{"output": "signed in as " + plantedCapture})
	var err error
	if pc.capture, err = (&tools.CaptureStore{Root: sessions, Session: pc.id}).Keep(page); err != nil {
		t.Fatal(err)
	}
	h.seed(pc.id, event.ToolCall{ToolCallID: "tc_1", Tool: "mcp", ToolKind: event.ToolKindOther,
		Title: "mcp omni.browser browser_snapshot", Status: event.ToolCompleted,
		RawInput: json.RawMessage(`{"server":"omni.browser","tool":"browser_snapshot"}`), Capture: &pc.capture})
	return pc
}

// paneCalls are the calls a person's pane makes, each as it would make it.
func (pc *paneCase) paneCalls() []struct {
	method string
	params any
} {
	ref := BrowserRef{SessionID: pc.id}
	return []struct {
		method string
		params any
	}{
		{"browser.takeover", ref},
		{"browser.input", BrowserInputParams{SessionID: pc.id, Events: []BrowserInput{{Type: "text", Text: "x"}}}},
		{"browser.handBack", ref},
		{"browser.navigate", BrowserURLParams{SessionID: pc.id, URL: "http://localhost:5173/"}},
		{"browser.open", BrowserOpenParams{SessionID: pc.id, URL: "http://localhost:5173/"}},
		{"browser.back", ref},
		{"browser.forward", ref},
		{"browser.reload", ref},
		{"browser.selectTab", BrowserTabParams{SessionID: pc.id, Tab: 1}},
		{"browser.closeTab", BrowserTabParams{SessionID: pc.id, Tab: 1}},
		{"browser.popOut", ref},
		{"browser.resize", BrowserResizeParams{SessionID: pc.id, Width: 800, Height: 600}},
		{"browser.watch", BrowserWatchParams{SessionID: pc.id, Frames: true}},
		{"browser.signIns", ref},
		{"browser.signOut", BrowserSignOutParams{SessionID: pc.id, Site: "shop.example"}},
		{"session.readCapture", ReadCaptureParams{SessionID: pc.id, SHA256: pc.capture.SHA256}},
	}
}

func TestAProcessASessionStartedCantTakeTheBrowserOrReadCaptures(t *testing.T) {
	for _, tc := range []struct {
		name string
		pid  int
		want string
	}{
		{"the agent", theAgent, "started by a session"},
		{"a command the agent ran", agentsTool, "started by a session"},
		{"left the tree, kept the agent's terminal", leftTree, "a session is running on this client's terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pc := newPaneCase(t)
			// The person has the browser taken over in the pane, as for a sign-in.
			pane := pc.clientAs(pc.procs, desktopApp, "desktop")
			rpc[BrowserState](t, pane, "browser.takeover", BrowserRef{SessionID: pc.id})
			before := len(pc.browsers.asked())

			c := pc.clientAs(pc.procs, tc.pid, "agent")
			for _, call := range pc.paneCalls() {
				e := refused(t, c, call.method, call.params, CodeNotPermitted)
				if !strings.Contains(e.Message, tc.want) {
					t.Errorf("%s: %q, want %q", call.method, e.Message, tc.want)
				}
			}
			if did := pc.browsers.asked()[before:]; len(did) != 0 {
				t.Fatalf("the browser was asked: %v", did)
			}
			// Still the person's.
			if st := rpc[BrowserState](t, pane, "browser.open", BrowserOpenParams{SessionID: pc.id}); st.Takeover != TakeoverYou {
				t.Fatalf("the takeover: %+v", st)
			}

			// Reading the log gets the steps, not what the page showed.
			read, _ := json.Marshal(rpc[ReadResult](t, c, "session.read", ReadParams{SessionID: pc.id}))
			if bytes.Contains(read, []byte(pc.capture.SHA256)) {
				t.Fatalf("the read names the capture: %s", read)
			}
		})
	}
}

// The desktop app's pane and the person's CLI go on as before: the pane takes over and
// types, the CLI sees it and hands back, and captures are read.
func TestThePersonsPaneAndCLIStillHaveTheBrowser(t *testing.T) {
	pc := newPaneCase(t)
	pane := pc.clientAs(pc.procs, desktopApp, "desktop")
	cli := pc.clientAs(pc.procs, theirClient, "cli")

	rpc[BrowserState](t, pane, "browser.navigate", BrowserURLParams{SessionID: pc.id, URL: "http://localhost:5173/"})
	if st := rpc[BrowserState](t, pane, "browser.takeover", BrowserRef{SessionID: pc.id}); st.Takeover != TakeoverYou {
		t.Fatalf("takeover: %+v", st)
	}
	for range 3 {
		rpc[Empty](t, pane, "browser.input", BrowserInputParams{SessionID: pc.id, Events: []BrowserInput{{Type: "text", Text: "typed"}}})
	}
	if st := rpc[BrowserState](t, cli, "browser.handBack", BrowserRef{SessionID: pc.id}); st.Takeover != TakeoverNone {
		t.Fatalf("hand back: %+v", st)
	}
	inputs := 0
	for _, did := range pc.browsers.asked() {
		if did["op"] == "input" {
			inputs++
		}
	}
	if inputs != 3 {
		t.Fatalf("%d inputs reached the browser, want 3", inputs)
	}
	for _, c := range []*Client{pane, cli} {
		got := rpc[ReadCaptureResult](t, c, "session.readCapture", ReadCaptureParams{SessionID: pc.id, SHA256: pc.capture.SHA256})
		if !bytes.Contains(got.Data, []byte(plantedCapture)) {
			t.Fatalf("the capture: %+v", got)
		}
	}
}

// A process the daemon can't place, or one that has gone, doesn't count as a person.
func TestAClientTheDaemonCantPlaceCantTakeTheBrowser(t *testing.T) {
	pc := newPaneCase(t)
	c := pc.clientAs(pc.procs, 999, "unknown")
	refused(t, c, "browser.takeover", BrowserRef{SessionID: pc.id}, CodeNotPermitted)
	refused(t, c, "session.readCapture", ReadCaptureParams{SessionID: pc.id, SHA256: pc.capture.SHA256}, CodeNotPermitted)
}

// What this doesn't stop, pinned so a change is seen: an agent's command that forks
// twice to leave the session's tree, calls setsid, and drops its terminal or opens a
// pty no session uses looks like the desktop app. Binding the pane to a client the
// person paired is what ends this, as for approvals; until then the docs say so.
func TestAnAgentThatLeavesItsTreeAndTerminalStillReachesThePane(t *testing.T) {
	for _, p := range []peer.Process{
		{PID: 301, PPID: 1, PGID: 301, TPGID: 301, TTY: freshPTY},
		{PID: 302, PPID: 1, PGID: 302, TPGID: -1},
	} {
		pc := newPaneCase(t)
		pc.procs.put(p, p.PID)
		c := pc.clientAs(pc.procs, p.PID, "escaped")
		if st := rpc[BrowserState](t, c, "browser.takeover", BrowserRef{SessionID: pc.id}); st.Takeover != TakeoverYou {
			t.Fatalf("pid %d: if this changed, the permissions docs need to say so: %+v", p.PID, st)
		}
	}
}

// Changing this machine's setup, its keys and sign-ins, who may connect, or what a
// project's sessions may reach, is a person's, as a session that could would widen
// its own reach or send every later prompt elsewhere. Every method that does more than
// observe either needs a person or is named here with why it doesn't, so a new one
// can't come in without someone deciding which it is.
const (
	reads       = "reads, and changes nothing"
	takesAway   = "only takes away or stops"
	connects    = "sets up the connection itself"
	tokenGuard  = "has its own check: a person's terminal token, or omni's own dialog"
	drives      = "drives a session within what it may already do"
	callerGuard = "places its caller in a session and gives it no more than that session's"
)

var readsOrTakesAway = map[string]string{
	"agent.command": reads, "agent.status": reads, "channel.list": reads, "daemon.settings": reads,
	"key.list": reads, "peer.links": reads, "subscription.list": reads, "gateway.list": reads,
	"gateway.test":    "sends one test request to a gateway already saved, and saves nothing",
	"model.refresh":   "asks the saved providers for their models again, and changes where nothing goes",
	"gateway.refresh": "asks a saved gateway for its models again, and changes where nothing goes",
	"mcpAuth.list":    reads, "mcpAuth.status": reads, "mcpAuth.findCommand": reads,
	"approval.list": reads, "document.pages": reads, "document.passwordAsks": reads, "task.readOutput": reads,

	"client.revoke": takesAway, "key.remove": takesAway, "peer.linkRevoke": takesAway,
	"mcpAuth.cancel": takesAway, "mcpAuth.signOut": takesAway, "mcpAuth.unsetEnv": takesAway,
	"project.clearBrowser": takesAway, "session.cancel": takesAway, "session.interrupt": takesAway,
	"session.stop": takesAway, "session.killWriter": takesAway, "session.gc": takesAway,
	"session.scrub": takesAway, "task.cancel": takesAway, "schedule.delete": takesAway,
	"escalation.dismiss": takesAway, "browser.unwatch": takesAway,
	"schedule.update": "pausing only takes away, and resume and extend place their caller as schedule.create does",

	"daemon.hello": connects, "daemon.version": connects, "approval.renounceApp": connects,
	"remote.connect": "reaches a paired device, whose own daemon judges what it may do",

	"approval.authenticate": tokenGuard, "approval.confirm": tokenGuard, "approval.decide": tokenGuard,
	"approval.challenge": "only names the process on this connection for its next approval.confirm, which has its own check",
	"memory.decide":      tokenGuard, "memory.forget": tokenGuard, "memory.update": tokenGuard,
	"skill.accept": tokenGuard, "skill.archive": tokenGuard, "skill.generate": tokenGuard,
	"skill.generate.prepare": tokenGuard, "skill.list": tokenGuard, "skill.purge": tokenGuard,
	"skill.record.control": tokenGuard, "skill.record.start": tokenGuard, "skill.record.stop": tokenGuard,
	"skill.reject": tokenGuard, "skill.result": tokenGuard, "skill.review": tokenGuard,
	"skill.rollback": tokenGuard, "skill.run": tokenGuard, "skill.scrub.prepare": tokenGuard,
	"skill.show": tokenGuard, "skill.trial.confirm": tokenGuard, "skill.try": tokenGuard,

	"schedule.create": callerGuard,

	"session.compact": drives, "session.fork": drives, "session.rename": drives, "session.resume": drives,
	"session.revert": drives, "session.setModel": drives, "task.writeStdin": drives,
	"artifact.begin": drives, "artifact.write": drives, "artifact.finish": drives, "artifact.discard": drives,

	"session.create": "needs a person when it has a path, which finds or makes a project; checked in the call",
	"session.submit": "a prompt is a session's input, which its own rules and questions then judge",
	"gateway.remove": "only takes away; removing the gateway in use leaves the next one the person saved",
}

func TestEveryMethodThatDoesMoreThanObserveIsDecided(t *testing.T) {
	for name, why := range readsOrTakesAway {
		if m, ok := methodTable[name]; !ok || m.person || m.grant == grantObserve || why == "" {
			t.Errorf("%s is listed as needing no person, and isn't a method that anyone may call to do more than observe", name)
		}
	}
	for name, m := range methodTable {
		if m.person {
			if !strings.HasSuffix(m.personWhy, "theirs") && !strings.HasSuffix(m.personWhy, "theirs to say") {
				t.Errorf("%s's refusal says %q", name, m.personWhy)
			}
			continue
		}
		if _, listed := readsOrTakesAway[name]; !listed && m.grant != grantObserve {
			t.Errorf("%s does more than observe, anything that opens the socket can call it, and nobody has said why that's right", name)
		}
	}
	for _, name := range []string{"project.config.set", "project.config.unset", "project.config.replace", "project.create", "project.update",
		"project.remove", "session.grantFolder", "session.grantNetwork", "session.grantGitWrite", "session.delete", "document.password",
		"gateway.save", "gateway.select", "gateway.setKey", "gateway.setCerts", "key.add", "key.scope", "client.register", "daemon.setModel"} {
		if m := methodTable[name]; !m.person {
			t.Errorf("%s needs no person", name)
		}
	}
}

// The check is the one dispatch makes: a session's process is refused before the call
// is read, saying why, and the person's own clients get through to the call.
func TestASessionsProcessCantChangeSetup(t *testing.T) {
	pc := newPaneCase(t)
	agent := pc.clientAs(pc.procs, agentsTool, "sh")
	left := pc.clientAs(pc.procs, leftTree, "sh")
	desktop := pc.clientAs(pc.procs, desktopApp, "desktop")
	cli := pc.clientAs(pc.procs, theirClient, "cli")
	for name, m := range methodTable {
		// What this daemon doesn't serve is refused for that, before anyone is asked.
		if f := featureOf(name); !m.person || m.personWhy == personsBrowser || (f != nil && !f.served(pc.srv.cfg)) {
			continue
		}
		for _, c := range []*Client{agent, left} {
			e := refused(t, c, name, struct{}{}, CodeNotPermitted)
			if !strings.Contains(e.Message, "Only a person's own client can use "+name+", as "+m.personWhy) {
				t.Errorf("%s: %s", name, e.Message)
			}
		}
		for _, c := range []*Client{desktop, cli} {
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			err := c.Call(ctx, name, struct{}{}, nil)
			cancel()
			if err != nil && strings.Contains(err.Error(), "Only a person's own client") {
				t.Errorf("%s: a person was refused: %v", name, err)
			}
		}
	}
}

// Starting a session with a path finds or makes its project, and folders, as
// project.create does, so it is a person's. Into a project that is there already, a
// session's process may start one. Giving a session a folder, and removing a project,
// are a person's too.
func TestASessionsProcessCantMakeAProjectOrGiveAFolder(t *testing.T) {
	pc := newPaneCase(t)
	agent := pc.clientAs(pc.procs, agentsTool, "sh")
	person := pc.clientAs(pc.procs, desktopApp, "desktop")
	dir := filepath.Join(pc.home, "work", "elsewhere")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	refused(t, agent, "session.create", CreateSessionParams{ClientMsgID: "a", Path: dir}, CodeNotPermitted)
	made := rpc[SessionResult](t, person, "session.create", CreateSessionParams{ClientMsgID: "p", Path: dir}).Session
	if got := rpc[SessionResult](t, agent, "session.create", CreateSessionParams{ClientMsgID: "a2", ProjectID: made.ProjectID}).Session; got.ProjectID != made.ProjectID {
		t.Fatalf("%+v", got)
	}

	extra := filepath.Join(pc.home, "work", "extra")
	if err := os.MkdirAll(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	grant := GrantFolderParams{SessionID: made.ID, ClientMsgID: "g", Path: extra, Access: event.AccessRO}
	refused(t, agent, "session.grantFolder", grant, CodeNotPermitted)
	rpc[SeqResult](t, person, "session.grantFolder", grant)

	gone := ProjectRef{ProjectID: made.ProjectID}
	refused(t, agent, "project.remove", gone, CodeNotPermitted)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := person.Call(ctx, "project.remove", gone, nil); err != nil {
		t.Fatal(err)
	}
}

// agentAndPerson is a daemon with a person's desktop app and a command the daemon
// runs for a session, both connected, and a session the person made.
func agentAndPerson(t *testing.T, native Native, tune func(*Server)) (agent, person *Client, s Session) {
	t.Helper()
	f := newFakeProcs()
	h := unstartedHarness(t, native)
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now
		tune(s)
	}
	h.start()
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	f.put(peer.Process{PID: agentsTool, PPID: theDaemon, PGID: agentsTool, TPGID: -1}, agentsTool)
	person = h.clientAs(f, desktopApp, "desktop")
	s = h.session(person, "m1")
	return h.clientAs(f, agentsTool, "sh"), person, s
}

// buryingNames is someNames for a daemon that deletes sessions.
type buryingNames struct{ someNames }

func (buryingNames) Bury(map[event.SessionID]event.ProjectID) error { return nil }

// Opening a session's network or git config widens what its commands reach, and
// deleting a session takes away the person's history, so a session's process gets
// none of them, and the person's client gets all three.
func TestASessionsProcessCantGrantAccessOrDeleteASession(t *testing.T) {
	agent, person, s := agentAndPerson(t, newFakeNative(), func(s *Server) { s.cfg.Names = buryingNames{} })
	for _, tc := range []struct {
		method string
		params any
	}{
		{"session.grantNetwork", GrantNetworkParams{SessionID: s.ID, ClientMsgID: "n", Allow: true}},
		{"session.grantGitWrite", GrantGitWriteParams{SessionID: s.ID, ClientMsgID: "g", Allow: true}},
		{"session.delete", SessionRef{SessionID: s.ID}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			refused(t, agent, tc.method, tc.params, CodeNotPermitted)
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			if err := person.Call(ctx, tc.method, tc.params, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	refused(t, person, "session.get", SessionRef{SessionID: s.ID}, CodeNotFound)
}

// A PDF's password is the person's to give.
func TestASessionsProcessCantGiveADocumentsPassword(t *testing.T) {
	k := &keyedNative{fakeNative: newFakeNative()}
	agent, person, s := agentAndPerson(t, k, func(*Server) {})
	give := DocumentPasswordParams{SessionID: s.ID, Hash: askedHash, Password: testPassword}
	refused(t, agent, "document.password", give, CodeNotPermitted)
	if len(k.given) != 0 {
		t.Fatal("a refused password reached the document")
	}
	rpc[Empty](t, person, "document.password", give)
	if len(k.given) != 1 {
		t.Fatalf("the person's password was tried %d times", len(k.given))
	}
}

// A message sent now lifts a no and a stop the person gave in the turn, live and when
// the turn is taken up again, so it is the person's, as giving a stop is: a command a
// session started is refused, and nothing reaches the log for the loop to read. Its
// steered message still goes in. The person's app and terminal still send now.
func TestASessionsProcessCantSendAMessageNow(t *testing.T) {
	f := newFakeProcs()
	h := unstartedHarness(t, newFakeNative())
	h.tune = func(s *Server) { s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now }
	h.start()
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	f.put(peer.Process{PID: agentsTool, PPID: theDaemon, PGID: agentsTool, TPGID: -1}, agentsTool)
	person := h.clientAs(f, desktopApp, "desktop")
	cli := h.clientAs(f, theirClient, "cli")
	agent := h.clientAs(f, agentsTool, "sh")
	s := h.session(person, "m1")

	now := func(id string) SubmitParams {
		return SubmitParams{SessionID: s.ID, ClientMsgID: id, Input: Input{Content: textParts(id)}, Mode: event.ModeNow}
	}
	e := refused(t, agent, "session.submit", now("agent-now"), CodeNotPermitted)
	if !strings.Contains(e.Message, "can't send a message now") {
		t.Fatalf("%+v", e)
	}
	rpc[SubmitResult](t, agent, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "agent-steer", Input: Input{Content: textParts("agent-steer")}})
	rpc[SubmitResult](t, person, "session.submit", now("app-now"))
	rpc[SubmitResult](t, cli, "session.submit", now("cli-now"))

	var nows, steered []string
	for _, e := range logged(t, h, s.ID) {
		m, ok := e.Item.Body.(event.UserMessage)
		if !ok || len(m.Content) == 0 {
			continue
		}
		if m.Now() {
			nows = append(nows, m.Content[0].Text)
		} else {
			steered = append(steered, m.Content[0].Text)
		}
	}
	if !slices.Equal(nows, []string{"app-now", "cli-now"}) || !slices.Contains(steered, "agent-steer") || slices.Contains(steered, "agent-now") {
		t.Fatalf("now: %q, steered: %q", nows, steered)
	}
}

// A message a program a session started sends is that program's, not the person's:
// it is a peer's, and taints the session first, as another session's message does,
// so it can't speak as the person or pass a tainted session's words on clean. The
// person's own, from the app or their own terminal, are theirs and taint nothing.
func TestASessionsProgramsMessageIsntThePersons(t *testing.T) {
	f := newFakeProcs()
	h := unstartedHarness(t, newFakeNative())
	h.tune = func(s *Server) { s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now }
	h.start()
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	f.put(peer.Process{PID: agentsTool, PPID: theDaemon, PGID: agentsTool, TPGID: -1}, agentsTool)
	person := h.clientAs(f, desktopApp, "desktop")
	cli := h.clientAs(f, theirClient, "cli")
	agent := h.clientAs(f, agentsTool, "sh")

	sources := func(id event.SessionID) map[string]event.MessageSource {
		out := map[string]event.MessageSource{}
		for _, e := range logged(t, h, id) {
			if m, ok := e.Item.Body.(event.UserMessage); ok && len(m.Content) > 0 && m.Source != event.SourceSystem {
				out[m.Content[0].Text] = m.Source
			}
		}
		return out
	}

	mine := h.session(person, "mine")
	say(t, person, mine.ID, "app", "app")
	say(t, cli, mine.ID, "cli", "cli")
	if isTainted(t, h, mine.ID) {
		t.Fatal("the person's own messages tainted the session")
	}
	say(t, agent, mine.ID, "agent", "agent")
	got := sources(mine.ID)
	if got["app"] != event.SourceHuman || got["cli"] != event.SourceHuman || got["agent"] != event.SourcePeer {
		t.Fatalf("sources: %v", got)
	}
	if !isTainted(t, h, mine.ID) {
		t.Fatal("a session's program's message didn't taint the session")
	}

	// A new session it starts with words in it is no cleaner.
	in := Input{Content: textParts("started")}
	fresh := rpc[SessionResult](t, agent, "session.create", CreateSessionParams{ClientMsgID: "fresh", ProjectID: mine.ProjectID, Input: &in}).Session
	if got := sources(fresh.ID); got["started"] != event.SourcePeer {
		t.Fatalf("sources: %v", got)
	}
	if !isTainted(t, h, fresh.ID) {
		t.Fatal("a session a session's program started with words isn't tainted")
	}
}

// When the daemon can't tell who a client is, its message is refused, rather than
// taken as the person's or marked for good.
func TestAMessageFromAClientTheDaemonCantPlaceIsRefused(t *testing.T) {
	f := newFakeProcs()
	h := unstartedHarness(t, newFakeNative())
	h.tune = func(s *Server) { s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now }
	h.start()
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	person := h.clientAs(f, desktopApp, "desktop")
	s := h.session(person, "s")
	f.breakTable(errors.New("the table is being rewritten"))
	e := refused(t, person, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "gone", Input: Input{Content: textParts("gone")}}, CodeNotPermitted)
	if e.Data.ReasonCode != callerUnknown || strings.Contains(e.Message, "daemon") {
		t.Fatalf("refused as %q: %s", e.Data.ReasonCode, e.Message)
	}
	if isTainted(t, h, s.ID) {
		t.Fatal("tainted")
	}
}

// What a program a session started types into a task, or answers on a form, is a
// peer's, as its messages are: the session is marked before it goes in, and the
// mark never lets it through. The person's own, from the app, mark nothing.
func TestASessionsProgramsTaskInputAndFormAnswersTaint(t *testing.T) {
	f := newFakeProcs()
	h := unstartedHarness(t, newFakeNative())
	h.tune = func(s *Server) { s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now }
	h.start()
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	f.put(peer.Process{PID: agentsTool, PPID: theDaemon, PGID: agentsTool, TPGID: -1}, agentsTool)
	person := h.clientAs(f, desktopApp, "desktop")
	agent := h.clientAs(f, agentsTool, "sh")

	// Task input: the session's task table is there, though the task has no
	// process, so the write itself fails after the mark.
	s := h.session(person, "stdin")
	h.seed(s.ID, event.Task{TaskID: "t1", TaskKind: "bash", State: event.TaskRunning})
	h.srv.mu.Lock()
	h.srv.tasks[s.ID] = &tools.Processes{}
	h.srv.mu.Unlock()
	refused(t, person, "task.writeStdin", WriteStdinParams{TaskID: "t1", ClientMsgID: "p", Data: "x"}, CodeNotFound)
	if isTainted(t, h, s.ID) {
		t.Fatal("the person's own task input tainted the session")
	}
	refused(t, agent, "task.writeStdin", WriteStdinParams{TaskID: "t1", ClientMsgID: "a", Data: "x"}, CodeNotFound)
	if !isTainted(t, h, s.ID) {
		t.Fatal("a session's program's task input didn't taint the session")
	}

	// A form's answer: the session is marked, and then the answer, from a client
	// without the person's token, is refused as one to a tainted session is.
	form := h.session(person, "form")
	h.seed(form.ID, event.ApprovalRequest{
		ApprovalID: "ask_1", Title: "t", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		Subject: event.Subject{Type: "ask", Source: "mcp:docs", ResponseSchema: json.RawMessage(`{"type":"object"}`)},
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := agent.Call(ctx, "approval.decide", DecideParams{SessionID: form.ID, ApprovalID: "ask_1", ClientMsgID: "a",
		Decision: event.AllowOnce, Response: json.RawMessage(`{"name":"Ada"}`)}, nil); err == nil {
		t.Fatal("a session's program answered a form")
	}
	if !isTainted(t, h, form.ID) {
		t.Fatal("a session's program's form answer didn't taint the session")
	}
	for _, e := range logged(t, h, form.ID) {
		if _, ok := e.Item.Body.(event.ApprovalDecision); ok {
			t.Fatalf("an answer went in: %+v", e.Item.Body)
		}
	}
}

// A yes is the person's alone: a program a session started can't allow its own
// clean session's ask, or any other, in any form. It is refused and the session
// is marked, and nothing is answered. A no from it still stops, and the person's
// own app allows as before.
func TestASessionsProgramCantSayYes(t *testing.T) {
	f := newFakeProcs()
	h := unstartedHarness(t, newFakeNative())
	h.tune = func(s *Server) { s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now }
	h.start()
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	f.put(peer.Process{PID: agentsTool, PPID: theDaemon, PGID: agentsTool, TPGID: -1}, agentsTool)
	person := h.clientAs(f, desktopApp, "desktop")
	agent := h.clientAs(f, agentsTool, "sh")

	decisions := func(id event.SessionID) map[event.ApprovalID]event.ApprovalOption {
		out := map[event.ApprovalID]event.ApprovalOption{}
		for _, e := range logged(t, h, id) {
			if d, ok := e.Item.Body.(event.ApprovalDecision); ok {
				out[d.ApprovalID] = d.Decision
			}
		}
		return out
	}

	s := h.session(person, "yes")
	asks := []event.ApprovalID{"a1", "a2", "a3", "a4"}
	for _, id := range asks {
		r := approval(string(id))
		r.Options = []event.ApprovalOption{event.AllowOnce, event.AllowAlways, event.RejectOnce}
		h.seed(s.ID, r)
	}
	if isTainted(t, h, s.ID) {
		t.Fatal("tainted before anything was asked")
	}
	for i, d := range []DecideParams{
		{ApprovalID: "a1", Decision: event.AllowOnce},
		{ApprovalID: "a1", Decision: event.AllowAlways},
		{ApprovalID: "a1", Decision: "something_new"},
		{ApprovalID: "a1", Decision: event.RejectAlways},
		{ApprovalID: "a1", Decision: event.RejectOnce, AmendPolicy: json.RawMessage(`{"allow":["bash"]}`)},
	} {
		d.SessionID, d.ClientMsgID = s.ID, fmt.Sprint("agent", i)
		refused(t, agent, "approval.decide", d, CodeNotPermitted)
	}
	if !isTainted(t, h, s.ID) {
		t.Fatal("a session's program's yes didn't mark the session")
	}
	if got := decisions(s.ID); len(got) != 0 {
		t.Fatalf("answered: %v", got)
	}
	// A no from it stops, as anyone's may.
	rpc[SeqResult](t, agent, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a2", ClientMsgID: "no", Decision: event.RejectOnce})

	// The person's own app allows a clean session's ask as before.
	clean := h.session(person, "clean")
	h.seed(clean.ID, approval("p1"))
	rpc[SeqResult](t, person, "approval.decide", DecideParams{SessionID: clean.ID, ApprovalID: "p1", ClientMsgID: "p", Decision: event.AllowOnce})
	cli := h.clientAs(f, theirClient, "cli")
	h.seed(clean.ID, approval("p2"))
	rpc[SeqResult](t, cli, "approval.decide", DecideParams{SessionID: clean.ID, ApprovalID: "p2", ClientMsgID: "c", Decision: event.AllowOnce})
	if got := decisions(clean.ID); got["p1"] != event.AllowOnce || got["p2"] != event.AllowOnce || isTainted(t, h, clean.ID) {
		t.Fatalf("the person's yes: %v, tainted %v", got, isTainted(t, h, clean.ID))
	}
	if got := decisions(s.ID); got["a2"] != event.RejectOnce || len(got) != 1 {
		t.Fatalf("decisions: %v", got)
	}
}

// A named client with its own credential is no different: run by a session's
// program, its yes is refused on the sharing socket as on the person's own.
func TestASessionsProgramCantSayYesWithACredential(t *testing.T) {
	sh, f, owner := procsSharingHarness(t)
	h, socket := sh.harness, sh.socket
	r := sh.enroll(owner, "controller")
	for i, at := range []string{h.socket, socket} {
		s := h.session(owner, fmt.Sprint("s", i))
		h.seed(s.ID, approval("a1"))
		sh.shareProject(s.ProjectID, entry(r.Name, "control"))
		f.connectAs(agentsTool)
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		c, _, err := Dial(ctx, at, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: r.Name}, Credential: r.Credential})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: "yes", Decision: event.AllowOnce}, CodeNotPermitted)
		if !isTainted(t, h, s.ID) {
			t.Fatalf("on %s, the yes didn't mark the session", at)
		}
		for _, e := range logged(t, h, s.ID) {
			if _, ok := e.Item.Body.(event.ApprovalDecision); ok {
				t.Fatalf("answered: %+v", e.Item.Body)
			}
		}
	}
}

// The person's own `omni approve`, on a terminal a session also runs on (a wrapped
// agent run in the background with &, say), is refused, since it can't be told from
// a program the session left on that terminal, but the session isn't marked for it,
// and the refusal says where the person can answer.
func TestAYesFromATerminalASessionSharesIsRefusedButMarksNothing(t *testing.T) {
	pc := newPaneCase(t)
	h, f := pc.harness, pc.procs
	// A headless run the person started from their own shell, still on its terminal.
	f.put(peer.Process{PID: 250, PPID: os.Getpid(), PGID: 250, TPGID: theirClient, TTY: theirTTY}, 250)
	s := h.session(h.clientAs(f, desktopApp, "desktop"), "clean")
	h.seed(s.ID, approval("a1"))
	for _, pid := range []int{theirClient, leftTree} {
		c := h.clientAs(f, pid, "cli")
		e := refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: fmt.Sprint("yes", pid), Decision: event.AllowOnce}, CodeNotPermitted)
		if !strings.Contains(e.Message, "omni app") || !strings.Contains(e.Message, "terminal") {
			t.Fatalf("pid %d refused with %q", pid, e.Message)
		}
	}
	if isTainted(t, h, s.ID) {
		t.Fatal("a yes from a shared terminal marked the session")
	}
	app := h.clientAs(f, desktopApp, "desktop")
	rpc[SeqResult](t, app, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: "app", Decision: event.AllowOnce})
	if isTainted(t, h, s.ID) {
		t.Fatal("tainted")
	}
}

// procsSharingHarness is a sharing harness with fake processes, the person's
// desktop app as the owner's client, and a command an agent ran.
func procsSharingHarness(t *testing.T) (*sharingHarness, *fakeProcs, *Client) {
	t.Helper()
	f := newFakeProcs()
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.procs, s.peerOf, s.self, s.now = f, f.connected, theDaemon, f.now
		s.cfg.Projects = &sharingProjects{s.cfg.Projects.(*fakeProjects), h.home}
		s.cfg.SharingClients = NewSharingClients(filepath.Join(h.home, "clients.json"))
	}
	h.start()
	socket := filepath.Join(h.home, "shared.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := h.srv.ServeSharing(ln); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	f.put(peer.Process{PID: desktopApp, PPID: 1, PGID: desktopApp, TPGID: -1}, desktopApp)
	f.put(peer.Process{PID: agentsTool, PPID: theDaemon, PGID: agentsTool, TPGID: -1}, agentsTool)
	owner := h.clientAs(f, desktopApp, "owner")
	return &sharingHarness{h, socket, owner}, f, owner
}

// The sharing socket now names the process behind each connection, and a process no
// session started passes sessionReach. What only the person's own client may do
// must still be refused there, by the client's scope, which every caller of
// sessionReach checks first: having omni ask the person, words or a stop with a no,
// and a message now. A message still marks the session as a shared client's.
func TestSharingClientsAreScopedBeforeReach(t *testing.T) {
	sh, f, owner := procsSharingHarness(t)
	h := sh.harness
	s := h.session(owner, "s")
	h.seed(s.ID, approval("a1"))
	r := sh.enroll(owner, "controller")
	sh.shareProject(s.ProjectID, entry(r.Name, "control"))
	f.connectAs(desktopApp)
	c := sh.shared(r)
	refused(t, c, "approval.challenge", ChallengeParams{ApprovalID: "apr_1", Decision: event.AllowOnce}, CodeNotPermitted)
	refused(t, c, "approval.confirm", ConfirmParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: "confirm", Decision: event.AllowOnce}, CodeNotPermitted)
	refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: "words", Decision: event.RejectOnce, Message: "not that"}, CodeNotPermitted)
	refused(t, c, "approval.decide", DecideParams{SessionID: s.ID, ApprovalID: "a1", ClientMsgID: "stop", Decision: event.RejectOnce, Stop: true}, CodeNotPermitted)
	refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "now", Input: Input{Content: textParts("now")}, Mode: event.ModeNow}, CodeNotPermitted)
	if isTainted(t, h, s.ID) {
		t.Fatal("tainted before the message")
	}
	say(t, c, s.ID, "m", "hello")
	if !isTainted(t, h, s.ID) {
		t.Fatal("a shared client's message didn't mark the session")
	}
}
