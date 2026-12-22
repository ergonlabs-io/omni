package api

import (
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/appsig"
	"github.com/ergonlabs-io/omni/internal/event"
)

// The signed app's press is the yes for a browser step in a tainted session, and
// nothing else's is. These stand in for the kernel with audit tokens a test hands
// out per connection, and for the code signing check with a set of tokens that pass;
// no test reads a real signature.

// fakeTokens gives each connection the token next names as it is accepted, and says
// a token is the signed app if it is in signed.
type fakeTokens struct {
	mu     sync.Mutex
	byConn map[net.Conn]appsig.Token
	next   appsig.Token
	signed map[appsig.Token]bool
	checks int
	last   net.Conn // the connection accepted last
}

var (
	appToken   = appsig.Token{501, 501, 20, 501, 20, theApp, 100, 7}
	otherToken = appsig.Token{501, 501, 20, 501, 20, lookAlike, 100, 9}
	// execToken is the app's PID after an exec: the same PID, another version.
	execToken = appsig.Token{501, 501, 20, 501, 20, theApp, 100, 8}
)

func (ft *fakeTokens) tune() func(*Server) {
	return func(s *Server) {
		connected := s.peerOf
		s.peerOf = func(nc net.Conn) int {
			ft.mu.Lock()
			ft.byConn[nc], ft.last = ft.next, nc
			ft.mu.Unlock()
			return connected(nc)
		}
		s.peerToken = func(nc net.Conn) (appsig.Token, error) {
			ft.mu.Lock()
			defer ft.mu.Unlock()
			t, ok := ft.byConn[nc]
			if !ok {
				return t, fmt.Errorf("no token")
			}
			return t, nil
		}
		s.signedApp = func(t appsig.Token) error {
			ft.mu.Lock()
			defer ft.mu.Unlock()
			ft.checks++
			if ft.signed[t] {
				return nil
			}
			return appsig.ErrNotTheApp
		}
	}
}

// become makes every connection token from had have token to: an exec, or another
// process using the socket last.
func (ft *fakeTokens) become(from, to appsig.Token) {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	for nc, t := range ft.byConn {
		if t == from {
			ft.byConn[nc] = to
		}
	}
}

func (ft *fakeTokens) connectAs(f *fakeProcs, pid int, t appsig.Token) {
	ft.mu.Lock()
	ft.next = t
	ft.mu.Unlock()
	f.connectAs(pid)
}

func onePressHarness(t *testing.T) (*harness, *fakeProcs, *fakePrompt, *fakeTokens) {
	t.Helper()
	ft := &fakeTokens{byConn: map[net.Conn]appsig.Token{}, signed: map[appsig.Token]bool{appToken: true}}
	h, f, p := confirmHarness(t, ft.tune())
	return h, f, p, ft
}

// browserStep is a browser step's request, as policy words one.
func browserStep(id string) event.ApprovalRequest {
	r := approval(id)
	r.Subject = event.Subject{Type: "tool", Tool: "browser_navigate",
		Action: &event.Action{Origin: "https://shop.example", Tier: event.TierAccounts, Class: event.ClassNavigate},
		Consequence: &event.Consequence{Summary: "Open https://shop.example for this task", Site: "https://shop.example",
			Browser: "omni's browser, with sites you signed in to", UndoText: "Nothing to undo."}}
	r.ReasonCode = event.ReasonAction
	r.Title = "Open https://shop.example for this task?"
	return r
}

// window is the app's window connection: it renounced first thing, as the app's
// main process has it do.
func window(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, tok appsig.Token) *websocket.Conn {
	t.Helper()
	ft.connectAs(f, theApp, tok)
	page := raw(t, h, localOrigin)
	if err := websocket.Message.Send(page, `{"jsonrpc":"2.0","method":"approval.renounceApp"}`); err != nil {
		t.Fatal(err)
	}
	hello := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{"protocol":%d,"client":{"name":"omni-desktop","version":"1"}}}`, ProtocolVersion)
	if e := exchange(t, page, hello).Error; e != nil {
		t.Fatal(e)
	}
	return page
}

// pressed is approval.confirm as the app sends it after a press.
func pressed(t *testing.T, c *Client, p PendingApproval, msg string) ConfirmParams {
	t.Helper()
	ch := rpc[ChallengeResult](t, c, "approval.challenge", challengeOf(p, event.AllowOnce)).Challenge
	if ch == "" {
		t.Fatal("no challenge")
	}
	params := confirmOf(p, msg)
	params.Pressed, params.Challenge = true, ch
	return params
}

// challengeOf is approval.challenge's params for a press on p's button for decision.
func challengeOf(p PendingApproval, decision event.ApprovalOption) ChallengeParams {
	return ChallengeParams{SessionID: p.SessionID, ApprovalID: p.Request.ApprovalID, Decision: decision}
}

func decidedConfirmed(t *testing.T, h *harness, id event.SessionID, approval event.ApprovalID) bool {
	t.Helper()
	for _, e := range logged(t, h, id) {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok && d.ApprovalID == approval && d.Confirmed && d.Decision == event.AllowOnce {
			return true
		}
	}
	return false
}

func TestTheSignedAppsPressAllowsABrowserStepWithNoPrompt(t *testing.T) {
	h, f, p, ft := onePressHarness(t)
	w, pending := waitingFor(t, h, browserStep("apr_1"))
	window(t, h, f, ft, appToken)
	ft.connectAs(f, theApp, appToken)
	app := h.client("omni-desktop-approve")

	if rpc[SeqResult](t, app, "approval.confirm", pressed(t, app, pending, "yes")).Seq == 0 {
		t.Fatal("no seq")
	}
	if len(p.questions()) != 0 {
		t.Fatalf("asked again after the app's press: %q", p.questions())
	}
	if !decidedConfirmed(t, h, w.id, "apr_1") {
		t.Fatal("no confirmed yes in the log")
	}
}

// A command in the same tainted session still needs omni's own prompt: only browser
// steps take the press alone.
func TestACommandStillNeedsThePromptAfterThePress(t *testing.T) {
	h, f, p, ft := onePressHarness(t)
	_, pending := waitingFor(t, h, curl("apr_1"))
	window(t, h, f, ft, appToken)
	ft.connectAs(f, theApp, appToken)
	app := h.client("omni-desktop-approve")
	refused(t, app, "approval.confirm", pressed(t, app, pending, "c"), CodeNotPermitted)
	if len(p.questions()) != 1 || !strings.Contains(p.questions()[0], "Allow omni to run this command?") {
		t.Fatalf("the prompt wasn't asked once: %q", p.questions())
	}
	p.says(true)
	f.advance(confirmQuiet)
	if rpc[SeqResult](t, app, "approval.confirm", pressed(t, app, pending, "c2")).Seq == 0 {
		t.Fatal("no seq after the prompt's yes")
	}
	if len(p.questions()) != 2 {
		t.Fatalf("asked %d times", len(p.questions()))
	}
}

// onePress is the one line that says which requests the press alone may answer.
func TestOnlyBrowserStepsTakeThePressAlone(t *testing.T) {
	only := browserStep("a")
	only.ReasonCode = event.ReasonPersonOnly
	files := browserStep("a")
	files.Subject.Action.Tier = event.TierFiles
	unknown := browserStep("a")
	unknown.Subject.Action.Tier = event.TierUnknown
	noAction := browserStep("a")
	noAction.Subject.Action = nil
	server := approval("a")
	server.ReasonCode = event.ReasonMCPServer
	for name, c := range map[string]struct {
		r    event.ApprovalRequest
		want bool
	}{
		"a browser step":  {browserStep("a"), true},
		"a command":       {curl("a"), false},
		"person only":     {only, false},
		"a files step":    {files, false},
		"an unknown tier": {unknown, false},
		"no action":       {noAction, false},
		"an MCP server":   {server, false},
	} {
		if got := onePress(c.r); got != c.want {
			t.Errorf("%s: onePress = %v", name, got)
		}
	}
}

// Every way the press might come from something other than the signed app's own
// connection, while its window is connected here, gets omni's prompt instead.
func TestAnythingButTheSignedAppsOwnPressGetsThePrompt(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams
	}{
		{"not the signed app", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, lookAlike, otherToken)
			c := h.client("omni-desktop-approve")
			return callPressed(t, c, pending)
		}},
		{"no window here", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			ft.connectAs(f, theApp, appToken)
			return callPressed(t, h.client("omni-desktop-approve"), pending)
		}},
		{"a window of another process", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, otherToken)
			ft.connectAs(f, theApp, appToken)
			return callPressed(t, h.client("omni-desktop-approve"), pending)
		}},
		{"no challenge", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, theApp, appToken)
			c := h.client("omni-desktop-approve")
			params := confirmOf(pending, "m")
			params.Pressed = true
			refused(t, c, "approval.confirm", params, CodeNotPermitted)
			return params
		}},
		{"another challenge", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, theApp, appToken)
			c := h.client("omni-desktop-approve")
			params := pressed(t, c, pending, "m")
			params.Challenge = "guess"
			refused(t, c, "approval.confirm", params, CodeNotPermitted)
			return params
		}},
		{"a challenge spent on an earlier call", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, theApp, appToken)
			c := h.client("omni-desktop-approve")
			params := pressed(t, c, pending, "m")
			stale := params
			stale.RequestDigest = "stale"
			refused(t, c, "approval.confirm", stale, CodeNotPermitted)
			refused(t, c, "approval.confirm", params, CodeNotPermitted)
			return params
		}},
		{"not pressed", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, theApp, appToken)
			c := h.client("omni-desktop-approve")
			params := pressed(t, c, pending, "m")
			params.Pressed = false
			refused(t, c, "approval.confirm", params, CodeNotPermitted)
			return params
		}},
		// A program asks for the challenge, then execs the app in its place (or
		// writes the yes and then does): the token at the yes isn't the challenge's.
		{"exec between the challenge and the yes", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, theApp, execToken)
			c := h.client("omni-desktop-approve")
			params := pressed(t, c, pending, "m")
			ft.become(execToken, appToken)
			refused(t, c, "approval.confirm", params, CodeNotPermitted)
			return params
		}},
		// The app used the socket last when the challenge was given, and something
		// else wrote the yes: the kernel names the writer then.
		{"another process writes the yes", func(t *testing.T, h *harness, f *fakeProcs, ft *fakeTokens, pending PendingApproval) ConfirmParams {
			window(t, h, f, ft, appToken)
			ft.connectAs(f, theApp, appToken)
			c := h.client("omni-desktop-approve")
			params := pressed(t, c, pending, "m")
			ft.mu.Lock()
			ft.byConn[ft.last] = otherToken
			ft.mu.Unlock()
			refused(t, c, "approval.confirm", params, CodeNotPermitted)
			return params
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f, p, ft := onePressHarness(t)
			w, pending := waitingFor(t, h, browserStep("apr_1"))
			tc.run(t, h, f, ft, pending)
			if len(p.questions()) != 1 {
				t.Fatalf("the prompt was asked %d times, not once", len(p.questions()))
			}
			if decidedConfirmed(t, h, w.id, "apr_1") {
				t.Fatal("a yes went in without the person's answer")
			}
		})
	}
}

// callPressed sends a press and expects the prompt's no.
func callPressed(t *testing.T, c *Client, pending PendingApproval) ConfirmParams {
	t.Helper()
	params := pressed(t, c, pending, "m")
	refused(t, c, "approval.confirm", params, CodeNotPermitted)
	return params
}

// The window's own connection renounced, so a page that sends the press itself, with
// a challenge it asked for, is refused before anything else.
func TestAPageCantPressOnItsOwnConnection(t *testing.T) {
	h, f, p, ft := onePressHarness(t)
	_, pending := waitingFor(t, h, browserStep("apr_1"))
	page := window(t, h, f, ft, appToken)
	if e := exchange(t, page, `{"jsonrpc":"2.0","id":2,"method":"approval.challenge","params":{"approvalId":"apr_1","decision":"allow_once"}}`).Error; e == nil || e.Data.Code != CodeNotPermitted {
		t.Fatalf("a renounced connection got a challenge: %+v", e)
	}
	params := confirmOf(pending, "page")
	params.Pressed, params.Challenge = true, "x"
	frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "approval.confirm", "params": params})
	if err != nil {
		t.Fatal(err)
	}
	if e := exchange(t, page, string(frame)).Error; e == nil || e.Data.Code != CodeNotPermitted {
		t.Fatalf("got %+v", e)
	}
	if len(p.questions()) != 0 || ft.checks != 0 {
		t.Fatalf("a page's press was looked at: asked %d, checked %d", len(p.questions()), ft.checks)
	}
}

// A press can't be what a session's own command sends, even from the signed app's
// binary run by a session: mayAsk refuses it first.
func TestASessionsProcessCantPress(t *testing.T) {
	h, f, p, ft := onePressHarness(t)
	waitingFor(t, h, browserStep("apr_1"))
	window(t, h, f, ft, appToken)
	ft.signed[otherToken] = true
	ft.connectAs(f, agentsChild, otherToken)
	c := h.client("agent")
	refused(t, c, "approval.challenge", ChallengeParams{ApprovalID: "apr_1", Decision: event.AllowOnce}, CodeNotPermitted)
	if len(p.questions()) != 0 {
		t.Fatalf("asked %q", p.questions())
	}
}

// A press is the yes to the one approval, and the one answer, the app named when it
// asked for the challenge: the button the person pressed. Anything else gets the prompt.
func TestThePressIsForTheApprovalAndAnswerItWasOn(t *testing.T) {
	h, f, p, ft := onePressHarness(t)
	w, first := waitingFor(t, h, browserStep("apr_1"))
	step := browserStep("apr_2")
	step.Options = append(step.Options, event.AllowAlways)
	w.append(t, step)
	second := listedOf(t, h.client("lister"), w.id, "apr_2")
	window(t, h, f, ft, appToken)
	ft.connectAs(f, theApp, appToken)
	app := h.client("omni-desktop-approve")

	// Pressed on the first, sent for the second.
	ch := rpc[ChallengeResult](t, app, "approval.challenge", challengeOf(first, event.AllowOnce)).Challenge
	params := confirmOf(second, "m1")
	params.Pressed, params.Challenge = true, ch
	refused(t, app, "approval.confirm", params, CodeNotPermitted)
	if len(p.questions()) != 1 {
		t.Fatalf("a press for another approval didn't get the prompt: %q", p.questions())
	}
	f.advance(maxConfirmQuiet)

	// Pressed on Allow once, sent as Allow always.
	ch = rpc[ChallengeResult](t, app, "approval.challenge", challengeOf(second, event.AllowOnce)).Challenge
	params = confirmOf(second, "m2")
	params.Decision, params.Pressed, params.Challenge = event.AllowAlways, true, ch
	refused(t, app, "approval.confirm", params, CodeNotPermitted)
	if len(p.questions()) != 2 {
		t.Fatalf("a wider answer than the button didn't get the prompt: %q", p.questions())
	}

	// A challenge needs the approval waiting, and says which button.
	refused(t, app, "approval.challenge", ChallengeParams{ApprovalID: "apr_9", Decision: event.AllowOnce}, CodeNotFound)
	refused(t, app, "approval.challenge", ChallengeParams{ApprovalID: "apr_1"}, CodeInvalidParams)
}

// The press is paced as the prompt is: not two inside the gap, and none while omni
// isn't asking after a no.
func TestThePressIsPacedAsThePromptIs(t *testing.T) {
	h, f, p, ft := onePressHarness(t)
	w1, first := waitingFor(t, h, browserStep("apr_1"))
	w1.append(t, browserStep("apr_2"))
	second := listedOf(t, h.client("lister"), w1.id, "apr_2")
	window(t, h, f, ft, appToken)
	ft.connectAs(f, theApp, appToken)
	app := h.client("omni-desktop-approve")

	rpc[SeqResult](t, app, "approval.confirm", pressed(t, app, first, "m1"))
	if e := refused(t, app, "approval.confirm", pressed(t, app, second, "m2"), CodeSessionBusy); e.Data.RetryAfterMs <= 0 {
		t.Fatalf("no wait said: %+v", e)
	}
	f.advance(promptGap + time.Second) // advance sets how far ahead the clock is
	rpc[SeqResult](t, app, "approval.confirm", pressed(t, app, second, "m3"))

	// A no in the prompt for a command in the session, then a press there.
	cmd := curl("apr_3")
	w1.append(t, cmd)
	third := listedOf(t, h.client("lister"), w1.id, "apr_3")
	f.advance(2 * (promptGap + time.Second))
	p.says(false)
	refused(t, app, "approval.confirm", confirmOf(third, "m4"), CodeNotPermitted)
	step := browserStep("apr_4")
	w1.append(t, step)
	fourth := listedOf(t, h.client("lister"), w1.id, "apr_4")
	f.advance(3 * (promptGap + time.Second))
	if e := refused(t, app, "approval.confirm", pressed(t, app, fourth, "m5"), CodeNotPermitted); e.Data.ReasonCode != asksPaused {
		t.Fatalf("a press after a no wasn't paused: %+v", e)
	}
	if len(p.questions()) != 1 {
		t.Fatalf("asked %q", p.questions())
	}
}
