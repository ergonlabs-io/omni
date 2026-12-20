package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/project"
)

// fakeBrowsers is a project browser that records what the pane asked of it, and
// streams frames from a pipe the test writes.
type fakeBrowsers struct {
	mu      sync.Mutex
	running bool
	refused error
	did     []map[string]any
	held    bool
	frames  *io.PipeWriter
	wake    []chan struct{}
	views   int
	// cookies is what the profile holds, as the server lists it.
	cookies string
	// signedOut is the server's answer to a sign-out, when not the usual one.
	signedOut string
	// failStep fails every step, as a launch that is refused does.
	failStep error
	// noSignIns is why the browser keeps no sign-ins, or nil for one that keeps them,
	// as omni's does at the signed-in level.
	noSignIns error
}

func (f *fakeBrowsers) View(context.Context, event.SessionMeta) (BrowserView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.views++
	v := &fakeView{f: f, wake: make(chan struct{}, 1)}
	f.wake = append(f.wake, v.wake)
	return v, nil
}

func (f *fakeBrowsers) DevServers(context.Context, event.SessionMeta) []DevServer {
	return []DevServer{{URL: "http://localhost:5173", Port: 5173, Name: "node"}}
}

func (f *fakeBrowsers) asked() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.did...)
}

type fakeView struct {
	f    *fakeBrowsers
	wake chan struct{}
}

func (v *fakeView) Changed() <-chan struct{} { return v.wake }
func (v *fakeView) Refused() error {
	v.f.mu.Lock()
	defer v.f.mu.Unlock()
	return v.f.refused
}
func (v *fakeView) Status() firstparty.ViewStatus {
	v.f.mu.Lock()
	defer v.f.mu.Unlock()
	return firstparty.ViewStatus{Running: v.f.running}
}
func (v *fakeView) SignIns() error {
	v.f.mu.Lock()
	defer v.f.mu.Unlock()
	return v.f.noSignIns
}
func (v *fakeView) Close() {}
func (v *fakeView) Do(_ context.Context, args map[string]any) (json.RawMessage, error) {
	f := v.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, args)
	if f.failStep != nil {
		return nil, f.failStep
	}
	switch args["op"] {
	case "hold":
		f.held = args["on"] == true
	case "input":
		if !f.held {
			return nil, firstparty.Refusal("not held")
		}
	case "navigate", "open", "start":
		f.running = true
	case "signins":
		f.running = true
		return json.RawMessage(f.cookies), nil
	case "signout":
		if f.signedOut != "" {
			return json.RawMessage(f.signedOut), nil
		}
		return json.Marshal(map[string]any{"site": args["site"], "removed": 2, "left": 0})
	}
	return json.RawMessage(`{}`), nil
}
func (v *fakeView) Frames(context.Context) (io.ReadCloser, error) {
	r, w := io.Pipe()
	v.f.mu.Lock()
	v.f.frames = w
	v.f.mu.Unlock()
	return r, nil
}

func newBrowsing(t *testing.T) (*harness, *fakeBrowsers, *ruleList) {
	t.Helper()
	f := &fakeBrowsers{}
	rules := &ruleList{}
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) { s.cfg.Browsers, s.cfg.Policy = f, rules.engine }
	h.start()
	return h, f, rules
}

func TestBrowserLaunchRefusalsKeepTheirCodeAndSentence(t *testing.T) {
	_, missing := (driver.CfT{Root: t.TempDir(), Version: "158.0.8127.107", Archive: driver.Archive{Size: 200_359_156}}).Find()
	if !errors.Is(missing, driver.ErrNoCfT) {
		t.Fatalf("missing Chrome for Testing: %v", missing)
	}
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"missing", missing, CodeChromeNotInstalled},
		{"wrapped", fmt.Errorf("omni.browser: %w", missing), CodeChromeNotInstalled},
		{"other", errors.New("The browser couldn't start."), CodeBrowserRefused},
		{"same words", errors.New(missing.Error()), CodeBrowserRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, f, _ := newBrowsing(t)
			c := h.client("desktop")
			s := h.session(c, "m1")
			f.failStep = tc.err
			for _, method := range []string{"browser.open", "browser.navigate", "browser.signIns", "browser.signOut"} {
				e := refused(t, c, method, map[string]any{
					"sessionId": s.ID, "url": "http://localhost:5173/", "site": "example.com",
				}, tc.code)
				if e.Message != tc.err.Error() {
					t.Errorf("%s: sentence %q, want %q", method, e.Message, tc.err.Error())
				}
			}
		})
	}
}

func TestBrowserHandlersRecognizeWrappedMissingChrome(t *testing.T) {
	projects := &fakeProjects{store: project.NewStore(t.TempDir())}
	p, err := projects.CreateProject("browser", "browser", nil)
	if err != nil {
		t.Fatal(err)
	}
	missing := fmt.Errorf("omni.browser: %w: run omni setup chrome", driver.ErrNoCfT)
	for _, tc := range []struct {
		err  error
		code string
	}{
		{missing, CodeChromeNotInstalled},
		{errors.New(missing.Error()), CodeBrowserRefused},
		{firstparty.Refusal("That step isn't allowed."), CodeBrowserRefused},
	} {
		f := &fakeBrowsers{failStep: tc.err}
		c := &call{ctx: context.Background(), s: &Server{cfg: Config{Projects: projects, Browsers: f}}}
		for _, method := range []string{"browser.open", "browser.signIns"} {
			var err error
			switch method {
			case "browser.open":
				_, err = c.browserOpen(BrowserOpenParams{ProjectID: p.ID})
			case "browser.signIns":
				_, err = c.browserSignIns(BrowserRef{ProjectID: p.ID})
			}
			var got *Error
			if !errors.As(err, &got) || got.Data.Code != tc.code || got.Message != tc.err.Error() {
				t.Errorf("%s: got %v, want %s with the same sentence", method, err, tc.code)
			}
		}
	}
}

func TestAPhoneCantSeeOrTouchTheBrowser(t *testing.T) {
	h, _, _ := newBrowsing(t)
	owner := h.client("desktop")
	s := h.session(owner, "m1")
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval, grantSchedulePause} }
	phone := h.client("phone")
	for _, m := range []string{"browser.watch", "browser.navigate", "browser.takeover", "browser.input"} {
		refused(t, phone, m, map[string]any{"sessionId": s.ID, "url": "http://localhost:1/", "events": []any{}}, CodeNotPermitted)
	}
}

func TestInputGoesThroughOnlyFromTheWindowThatTookOver(t *testing.T) {
	h, f, _ := newBrowsing(t)
	a := h.client("desktop")
	b := h.client("desktop-2")
	s := h.session(a, "m1")
	rpc[BrowserState](t, a, "browser.navigate", BrowserURLParams{SessionID: s.ID, URL: "http://localhost:5173/"})
	keys := BrowserInputParams{SessionID: s.ID, Events: []BrowserInput{{Type: "text", Text: "typed-in-the-pane-9931"}}}

	refused(t, a, "browser.input", keys, CodeNotTakenOver)
	if st := rpc[BrowserState](t, a, "browser.takeover", BrowserRef{SessionID: s.ID}); st.Takeover != TakeoverYou {
		t.Fatalf("takeover: %+v", st)
	}
	refused(t, b, "browser.input", keys, CodeNotTakenOver)
	refused(t, b, "browser.takeover", BrowserRef{SessionID: s.ID}, CodeSessionBusy)
	rpc[Empty](t, a, "browser.input", keys)

	// The window that took over going away leaves the browser held: handing back is
	// said, never a side effect. Nobody's input goes through meanwhile.
	a.Close()
	waitUntil(t, "the takeover was left", func() bool {
		return rpc[BrowserState](t, b, "browser.open", BrowserOpenParams{SessionID: s.ID}).Takeover == TakeoverLeft
	})
	f.mu.Lock()
	held := f.held
	f.mu.Unlock()
	if !held {
		t.Fatal("the browser was handed back when the window went")
	}
	refused(t, b, "browser.input", keys, CodeNotTakenOver)
	// Another of the person's windows picks it up, and then its input goes through.
	if st := rpc[BrowserState](t, b, "browser.takeover", BrowserRef{SessionID: s.ID}); st.Takeover != TakeoverYou {
		t.Fatalf("picking up a left takeover: %+v", st)
	}
	rpc[Empty](t, b, "browser.input", keys)
	if st := rpc[BrowserState](t, b, "browser.handBack", BrowserRef{SessionID: s.ID}); st.Takeover != TakeoverNone {
		t.Fatalf("hand back: %+v", st)
	}
	refused(t, b, "browser.handBack", BrowserRef{SessionID: s.ID}, CodeNotTakenOver)

	// What was typed went to the browser and nowhere else: not the daemon's log, and not
	// the session's.
	var sent bool
	for _, did := range f.asked() {
		if did["op"] == "input" {
			sent = true
		}
	}
	if !sent {
		t.Fatal("input never reached the browser")
	}
	if strings.Contains(h.logged(), "typed-in-the-pane") {
		t.Error("typed input is in the daemon's log")
	}
	if found := grepTree(t, h.home, "typed-in-the-pane"); found != "" {
		t.Errorf("typed input is on disk, in %s", found)
	}
}

func TestFramesGoToTheWatcherAndNowhereElse(t *testing.T) {
	h, f, _ := newBrowsing(t)
	a := h.client("desktop")
	other := h.client("observer")
	s := h.session(a, "m1")
	rpc[SubscribeResult](t, other, "session.subscribe", SubscribeParams{SessionID: s.ID})
	rpc[BrowserState](t, a, "browser.open", BrowserOpenParams{SessionID: s.ID, URL: "http://localhost:5173/"})
	watch := rpc[BrowserWatchResult](t, a, "browser.watch", BrowserWatchParams{SessionID: s.ID, Frames: true})
	if watch.State.Status != BrowserOpen {
		t.Fatalf("state: %+v", watch.State)
	}
	waitUntil(t, "the frame stream is open", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.frames != nil
	})
	f.mu.Lock()
	w := f.frames
	f.mu.Unlock()
	const pixels = "/9j/frame-pixels-0423"
	io.WriteString(w, `{"t":"tabs","running":true,"tabs":[{"id":1,"url":"http://localhost:5173/a?q=1","title":"App","agent":false,"active":true}],"back":true,"forward":false,"held":false,"headed":false,"width":1280,"height":800}`+"\n")
	io.WriteString(w, `{"t":"frame","tab":1,"data":"`+pixels+`","w":1280,"h":800}`+"\n")

	var frame BrowserFrameParams
	var state BrowserStateParams
	deadline := time.After(testTimeout)
	for frame.Data == "" || len(state.State.Tabs) == 0 {
		select {
		case n := <-a.Notifications():
			switch n.Method {
			case NotifyBrowserFrame:
				if err := json.Unmarshal(n.Params, &frame); err != nil {
					t.Fatal(err)
				}
			case NotifyBrowserState:
				if err := json.Unmarshal(n.Params, &state); err != nil {
					t.Fatal(err)
				}
			}
		case <-deadline:
			t.Fatalf("frame %+v, state %+v", frame, state)
		}
	}
	if frame.Data != pixels || frame.SubscriptionID != watch.SubscriptionID || frame.Width != 1280 {
		t.Fatalf("frame: %+v", frame)
	}
	if tab := state.State.Tabs[0]; tab.Origin != "http://localhost:5173" || !state.State.Back {
		t.Errorf("state: %+v", state.State)
	}

	// Nothing of it reaches another client's subscription, the daemon's log or disk.
	// A reply on another connection doesn't order it after what was queued for it by
	// others, so the signal is an entry the other client does get: the log's entries go
	// to a subscription in order, and one written now would come after any frame data
	// that was put in front of it.
	say(t, a, s.ID, "after-frame", "words-after-the-frame")
	reached := false
	deadline = time.After(testTimeout)
	for !reached {
		select {
		case n := <-other.Notifications():
			if bytes.Contains(n.Params, []byte("frame-pixels")) || strings.HasPrefix(n.Method, "browser.") {
				t.Errorf("another client got %s", n.Method)
			}
			reached = bytes.Contains(n.Params, []byte("words-after-the-frame"))
		case <-deadline:
			t.Fatal("the other client never got the entry written after the frame")
		}
	}
	if strings.Contains(h.logged(), "frame-pixels") {
		t.Error("a frame is in the daemon's log")
	}
	if found := grepTree(t, h.home, "frame-pixels"); found != "" {
		t.Errorf("a frame is on disk, in %s", found)
	}
	rpc[Empty](t, a, "browser.unwatch", UnwatchParams{SubscriptionID: watch.SubscriptionID})
}

func TestATypedAddressMeetsTheSessionsRules(t *testing.T) {
	h, f, rules := newBrowsing(t)
	a := h.client("desktop")
	s := h.session(a, "m1")
	rules.set("tool mcp:omni.browser/* origin:http://localhost:6000 deny", "tool mcp:omni.browser/* origin:http://localhost:7000 ask")
	e := refused(t, a, "browser.navigate", BrowserURLParams{SessionID: s.ID, URL: "http://localhost:6000/admin"}, CodeBrowserRefused)
	if !strings.Contains(e.Message, "rules don't allow going to http://localhost:6000") {
		t.Errorf("message: %s", e.Message)
	}
	refused(t, a, "browser.open", BrowserOpenParams{SessionID: s.ID, URL: "http://localhost:6000/"}, CodeBrowserRefused)
	refused(t, a, "browser.navigate", BrowserURLParams{SessionID: s.ID, URL: "javascript:alert(1)"}, CodeBrowserRefused)
	// A rule that would ask the person lets the person go there.
	rpc[BrowserState](t, a, "browser.navigate", BrowserURLParams{SessionID: s.ID, URL: "http://localhost:7000/"})
	for _, did := range f.asked() {
		if strings.Contains(did["url"].(string), "6000") {
			t.Errorf("a denied address reached the browser: %v", did)
		}
	}
}

func TestARefusedBrowserIsAStateNotAnError(t *testing.T) {
	h, f, _ := newBrowsing(t)
	a := h.client("desktop")
	s := h.session(a, "m1")
	f.mu.Lock()
	f.refused = firstparty.Refusal("omni's browser is off until a hosted AI model may drive it.")
	f.mu.Unlock()
	watch := rpc[BrowserWatchResult](t, a, "browser.watch", BrowserWatchParams{SessionID: s.ID})
	if watch.State.Status != BrowserRefused || !strings.Contains(watch.State.Text, "hosted AI model") {
		t.Fatalf("state: %+v", watch.State)
	}
	refused(t, a, "browser.navigate", BrowserURLParams{SessionID: s.ID, URL: "http://localhost:5173/"}, CodeBrowserRefused)
	// The empty pane offers the project's dev server.
	f.mu.Lock()
	f.refused = nil
	f.mu.Unlock()
	again := rpc[BrowserWatchResult](t, a, "browser.watch", BrowserWatchParams{SessionID: s.ID})
	if again.State.Status != BrowserOff || len(again.State.DevServers) != 1 || again.State.DevServers[0].Port != 5173 {
		t.Fatalf("state: %+v", again.State)
	}
}

// grepTree is the first file under dir with s in it.
func grepTree(t *testing.T, dir, s string) string {
	t.Helper()
	found := ""
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || found != "" || info.Mode()&os.ModeType != 0 {
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(s)) {
			found = path
		}
		return nil
	})
	return found
}

// The person signs in from one client and hands back from another, such as the CLI
// after signing in at Chrome's own window. Taint is what it was: neither the
// takeover nor the hand-back writes to the session's log.
func TestATakeoverIsHandedBackFromTheCLIAndLeavesTaintAlone(t *testing.T) {
	h, f, _ := newBrowsing(t)
	pane := h.client("desktop")
	s := h.session(pane, "m1")
	rpc[BrowserState](t, pane, "browser.navigate", BrowserURLParams{SessionID: s.ID, URL: "http://localhost:5173/"})
	taint(t, h, s.ID)
	before := history(t, h, s.ID)
	if !isTainted(t, h, s.ID) {
		t.Fatal("the session should start tainted")
	}

	rpc[BrowserState](t, pane, "browser.takeover", BrowserRef{SessionID: s.ID})
	rpc[Empty](t, pane, "browser.input", BrowserInputParams{SessionID: s.ID, Events: []BrowserInput{{Type: "text", Text: "hunter2-signin-77"}}})

	cli := h.client("cli")
	if st := rpc[BrowserState](t, cli, "browser.open", BrowserOpenParams{SessionID: s.ID}); st.Takeover != TakeoverOther {
		t.Fatalf("the CLI sees: %+v", st)
	}
	// The CLI can't type into it: only the window that took it over can.
	refused(t, cli, "browser.input", BrowserInputParams{SessionID: s.ID, Events: []BrowserInput{{Type: "text", Text: "x"}}}, CodeNotTakenOver)
	if st := rpc[BrowserState](t, cli, "browser.handBack", BrowserRef{SessionID: s.ID}); st.Takeover != TakeoverNone {
		t.Fatalf("hand back from the CLI: %+v", st)
	}
	f.mu.Lock()
	held := f.held
	f.mu.Unlock()
	if held {
		t.Fatal("the browser is still held after the hand-back")
	}
	refused(t, pane, "browser.input", BrowserInputParams{SessionID: s.ID, Events: []BrowserInput{{Type: "text", Text: "x"}}}, CodeNotTakenOver)

	after := history(t, h, s.ID)
	if len(after) != len(before) {
		t.Fatalf("the takeover wrote %d entries to the session's log", len(after)-len(before))
	}
	if !isTainted(t, h, s.ID) {
		t.Fatal("the hand-back cleaned the session's taint")
	}
	if strings.Contains(h.logged(), "hunter2-signin") {
		t.Error("typed input is in the daemon's log")
	}
	if found := grepTree(t, h.home, "hunter2-signin"); found != "" {
		t.Errorf("typed input is on disk, in %s", found)
	}
}

// A person with no session in mind, as at the CLI, names the project.
func TestAProjectsBrowserIsReachedWithoutASession(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("cli")
	s := h.session(c, "m1")
	refused(t, c, "browser.takeover", BrowserRef{}, CodeInvalidParams)
	if st := rpc[BrowserState](t, c, "browser.takeover", BrowserRef{ProjectID: s.ProjectID}); st.Takeover != TakeoverYou {
		t.Fatalf("takeover by project: %+v", st)
	}
	// The session's view of the same project sees the same takeover.
	other := h.client("desktop")
	if st := rpc[BrowserState](t, other, "browser.open", BrowserOpenParams{SessionID: s.ID}); st.Takeover != TakeoverOther {
		t.Fatalf("the session's pane sees: %+v", st)
	}
	rpc[BrowserState](t, other, "browser.handBack", BrowserRef{SessionID: s.ID})
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held {
		t.Fatal("still held")
	}
}

// Below the signed-in level a person can't take the browser over, from the pane or
// the CLI, and the browser never hears of it. Listing what it holds, and taking a
// site away, still work, and say the cookies go when the browser next starts.
func TestATakeoverIsRefusedWhileTheBrowserKeepsNoSignIns(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.noSignIns = errors.New("omni can't offer the browser on websites you're signed in to yet")
	st := rpc[BrowserState](t, c, "browser.open", BrowserOpenParams{SessionID: s.ID})
	if !strings.Contains(st.TakeoverRefusal, "keeps no sign-ins") {
		t.Errorf("the pane wasn't told: %q", st.TakeoverRefusal)
	}
	e := refused(t, c, "browser.takeover", BrowserRef{SessionID: s.ID}, CodeBrowserRefused)
	if !strings.Contains(e.Message, "keeps no sign-ins") || !strings.Contains(e.Message, "signed in to yet") {
		t.Errorf("refused with %q", e.Message)
	}
	for _, args := range f.asked() {
		if args["op"] == "hold" {
			t.Fatalf("the browser was asked to hold: %v", args)
		}
	}
	refused(t, c, "browser.input", BrowserInputParams{SessionID: s.ID, Events: []BrowserInput{{Type: "text", Text: "x"}}}, CodeNotTakenOver)

	f.cookies = `{"osKeys":true,"cookies":[{"domain":".shop.example","expires":1900000000}]}`
	got := rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{SessionID: s.ID})
	if len(got.Sites) != 1 || !got.OSKeyed || !strings.Contains(got.AtRest, "go when the browser next starts") {
		t.Errorf("sign-ins: %+v", got)
	}
	if out := rpc[BrowserSignOutResult](t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "shop.example"}); out.Removed != 2 {
		t.Errorf("sign out: %+v", out)
	}

	// At the signed-in level, the same browser is taken over as before, and its
	// cookies are kept.
	f.noSignIns = nil
	if st := rpc[BrowserState](t, c, "browser.takeover", BrowserRef{SessionID: s.ID}); st.Takeover != TakeoverYou {
		t.Fatalf("takeover: %+v", st)
	}
	got = rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{SessionID: s.ID})
	if strings.Contains(got.AtRest, "next starts") {
		t.Errorf("sign-ins at the signed-in level: %+v", got)
	}
}

// Below the signed-in level a person can't pop the browser out into a window either,
// where they could sign in: the pane is told why, and the browser never hears of it.
// At the level, it pops out as before.
func TestAPopOutIsRefusedWhileTheBrowserKeepsNoSignIns(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.noSignIns = errors.New("omni can't offer the browser on websites you're signed in to yet")
	st := rpc[BrowserState](t, c, "browser.open", BrowserOpenParams{SessionID: s.ID})
	if !strings.Contains(st.PopOutRefusal, "keeps no sign-ins") {
		t.Errorf("the pane wasn't told: %q", st.PopOutRefusal)
	}
	e := refused(t, c, "browser.popOut", BrowserRef{SessionID: s.ID}, CodeBrowserRefused)
	if !strings.Contains(e.Message, "keeps no sign-ins") || !strings.Contains(e.Message, "signed in to yet") {
		t.Errorf("refused with %q", e.Message)
	}
	for _, args := range f.asked() {
		if args["op"] == "popout" {
			t.Fatalf("the browser was asked to pop out: %v", args)
		}
	}

	f.noSignIns = nil
	if st := rpc[BrowserState](t, c, "browser.open", BrowserOpenParams{SessionID: s.ID}); st.PopOutRefusal != "" {
		t.Errorf("refused at the signed-in level: %q", st.PopOutRefusal)
	}
	rpc[Empty](t, c, "browser.popOut", BrowserRef{SessionID: s.ID})
	popped := false
	for _, args := range f.asked() {
		popped = popped || args["op"] == "popout"
	}
	if !popped {
		t.Error("the browser wasn't asked to pop out at the signed-in level")
	}
}

// Sign-ins are listed by site, never by cookie, and taken away one site at a time.
func TestSignInsAreListedAndRemovedBySite(t *testing.T) {
	h, f, _ := newBrowsing(t)
	c := h.client("desktop")
	s := h.session(c, "m1")
	f.cookies = `{"osKeys":false,"cookies":[` +
		`{"domain":".shop.example.co.uk","expires":1900000000},{"domain":"example.co.uk","expires":-1},` +
		`{"domain":"localhost","expires":-1},{"domain":"127.0.0.1","expires":1800000000},` +
		`{"domain":".a.b.example.com","expires":1700000000}]}`
	got := rpc[BrowserSignIns](t, c, "browser.signIns", BrowserRef{ProjectID: s.ProjectID})
	want := []BrowserSite{
		{Site: "127.0.0.1", Cookies: 1, Until: 1800000000},
		{Site: "example.co.uk", Cookies: 2, Until: 1900000000},
		{Site: "example.com", Cookies: 1, Until: 1700000000},
		{Site: "localhost", Cookies: 1},
	}
	if fmt.Sprint(got.Sites) != fmt.Sprint(want) || got.OSKeyed || !strings.Contains(got.AtRest, "fixed key") {
		t.Fatalf("sign-ins: %+v", got)
	}

	for _, bad := range []string{"", "co.uk", "com", "shop.example.co.uk", "exa mple.com", "*.example.com", "example.com/x"} {
		refused(t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: bad}, CodeInvalidParams)
	}
	out := rpc[BrowserSignOutResult](t, c, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "Example.CO.uk"})
	if out.Site != "example.co.uk" || out.Removed != 2 {
		t.Fatalf("sign out: %+v", out)
	}
	var asked []string
	for _, did := range f.asked() {
		if did["op"] == "signout" {
			asked = append(asked, fmt.Sprint(did["site"]))
		}
	}
	if fmt.Sprint(asked) != "[example.co.uk]" {
		t.Fatalf("the browser was asked to sign out of %v", asked)
	}

	// A phone can't see them or take one away.
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval, grantSchedulePause} }
	phone := h.client("phone")
	refused(t, phone, "browser.signIns", BrowserRef{SessionID: s.ID}, CodeNotPermitted)
	refused(t, phone, "browser.signOut", BrowserSignOutParams{SessionID: s.ID, Site: "localhost"}, CodeNotPermitted)
}
