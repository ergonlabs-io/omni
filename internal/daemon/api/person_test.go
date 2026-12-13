package api

import (
	"bytes"
	"context"
	"encoding/json"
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
// its own reach or send every later prompt elsewhere. Every method of those kinds
// either needs a person or is named here as one that only reads or takes away, so a
// new one can't come in without someone deciding which it is.
var readsOrTakesAway = []string{
	"daemon.settings", "agent.status", "agent.command", "model.refresh", "key.list",
	"gateway.list", "gateway.test", "gateway.refresh", "gateway.remove", "key.remove",
	"peer.links", "peer.linkRevoke", "client.revoke", "subscription.list", "channel.list",
	"project.remove", "project.clearBrowser",
	"mcpAuth.list", "mcpAuth.status", "mcpAuth.cancel", "mcpAuth.signOut", "mcpAuth.findCommand", "mcpAuth.unsetEnv",
}

// setsUp says a method is of the kinds above.
func setsUp(m method) bool {
	switch m.grant {
	case grantConfigure, grantGateway, grantMCPAuth:
		return true
	}
	return strings.HasPrefix(m.name, "project.") && m.grant != grantObserve
}

func TestEveryMethodThatChangesSetupNeedsAPerson(t *testing.T) {
	for _, name := range readsOrTakesAway {
		if m, ok := methodTable[name]; !ok || !setsUp(m) || m.person {
			t.Errorf("%s is listed as reading or taking away, and isn't a method of setup that anyone may call", name)
		}
	}
	n := 0
	for name, m := range methodTable {
		if !setsUp(m) || slices.Contains(readsOrTakesAway, name) {
			continue
		}
		n++
		if !m.person {
			t.Errorf("%s changes setup and anything that opens the socket can call it", name)
		}
		if !strings.HasSuffix(m.personWhy, "theirs") && !strings.HasSuffix(m.personWhy, "theirs to say") {
			t.Errorf("%s's refusal says %q", name, m.personWhy)
		}
	}
	for _, name := range []string{"project.config.set", "project.config.unset", "project.config.replace", "project.create", "project.update",
		"gateway.save", "gateway.select", "gateway.setKey", "gateway.setCerts", "key.add", "key.scope", "client.register", "daemon.setModel"} {
		if m := methodTable[name]; !m.person {
			t.Errorf("%s needs no person", name)
		}
	}
	if n < 20 {
		t.Fatalf("only %d methods of setup were found", n)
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
