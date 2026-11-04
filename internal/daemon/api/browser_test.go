package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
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
func (v *fakeView) Close() {}
func (v *fakeView) Do(_ context.Context, args map[string]any) (json.RawMessage, error) {
	f := v.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, args)
	switch args["op"] {
	case "hold":
		f.held = args["on"] == true
	case "input":
		if !f.held {
			return nil, firstparty.Refusal("not held")
		}
	case "navigate", "open", "start":
		f.running = true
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
	refused(t, b, "browser.handBack", BrowserRef{SessionID: s.ID}, CodeNotTakenOver)
	rpc[Empty](t, a, "browser.input", keys)

	// The window that took over going away hands it back.
	a.Close()
	waitUntil(t, "the browser was handed back", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return !f.held
	})
	refused(t, b, "browser.input", keys, CodeNotTakenOver)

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
	time.Sleep(200 * time.Millisecond)
	for len(other.Notifications()) > 0 {
		if n := <-other.Notifications(); bytes.Contains(n.Params, []byte("frame-pixels")) || strings.HasPrefix(n.Method, "browser.") {
			t.Errorf("another client got %s", n.Method)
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

