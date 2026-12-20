package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
)

// paneTabs is what the server says the tabs are.
type paneTabs struct {
	Tabs []struct {
		ID     int    `json:"id"`
		URL    string `json:"url"`
		Agent  bool   `json:"agent"`
		Active bool   `json:"active"`
	} `json:"tabs"`
	Held   bool `json:"held"`
	Headed bool `json:"headed"`
	// Viewers is how many frames streams the browser has open.
	Viewers int `json:"viewers"`
}

func paneDo(t *testing.T, v *firstparty.Viewer, args map[string]any) (paneTabs, error) {
	t.Helper()
	raw, err := v.Do(context.Background(), args)
	var out paneTabs
	if err == nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %s", args["op"], raw)
		}
	}
	return out, err
}

// A person's pane on the agent's browser: frames, their own navigation, and
// taking it over, against a mock site with no model.
func TestThePaneWatchesNavigatesAndTakesOver(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	origin := strings.TrimSuffix(site.url("/"), "/")

	// The agent goes somewhere and reads it, so it has refs.
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read := l.text("browser_read", map[string]any{})
	email := ref(t, read, "textbox", "Email")
	// It leaves the password field focused, for the person to type into.
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "textbox", "Password")}); !strings.Contains(out, "Now at") {
		t.Fatalf("click: %s", out)
	}

	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	st := v.Status()
	if st.Step == nil || st.Step.Phase != firstparty.StepDone || st.Step.Action.Class != event.ClassType || st.Step.Action.Origin != origin || st.Step.Point == nil {
		t.Fatalf("the agent's last step, as the pane has it: %+v", st.Step)
	}

	// Frames come on a stream of their own, as JPEGs, with the tabs.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream, err := v.Frames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	sawTabs, sawFrame := false, false
	sc := bufio.NewScanner(stream)
	sc.Buffer(nil, 8<<20)
	for (!sawTabs || !sawFrame) && sc.Scan() {
		var line struct {
			T    string `json:"t"`
			Data string `json:"data"`
			W    int    `json:"w"`
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		switch line.T {
		case "tabs":
			sawTabs = true
		case "frame":
			jpeg, err := base64.StdEncoding.DecodeString(line.Data)
			if err != nil || len(jpeg) < 3 || jpeg[0] != 0xFF || jpeg[1] != 0xD8 || line.W != 1280 {
				t.Fatalf("a frame that isn't a 1280-wide JPEG: %d bytes, w %d, %v", len(jpeg), line.W, err)
			}
			sawFrame = true
		}
	}
	if !sawTabs || !sawFrame {
		t.Fatalf("stream ended: tabs %v, frame %v, %v", sawTabs, sawFrame, sc.Err())
	}

	tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil || len(tabs.Tabs) != 1 || !tabs.Tabs[0].Agent || !strings.HasPrefix(tabs.Tabs[0].URL, site.url("/form")) {
		t.Fatalf("tabs: %+v %v", tabs, err)
	}

	// Input before taking over is refused.
	if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": "x"}}}); err == nil || !strings.Contains(err.Error(), "only while you have taken it over") {
		t.Fatalf("input without a takeover: %v", err)
	}

	// Taking over stops every step, reads included.
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil || !tabs.Held {
		t.Fatalf("hold: %+v %v", tabs, err)
	}
	if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "taken over the browser") {
		t.Fatalf("a read while the person held it: %s", out)
	}
	// A new session taking its turn doesn't end it.
	l.servers.Close()
	other := l.next(t, "ses_other")
	if out := other.text("browser_read", map[string]any{}); !strings.Contains(out, "taken over the browser") {
		t.Fatalf("a new session's read ended the takeover: %s", out)
	}
	other.servers.Close()

	// The person types a password into the page and sends it, and nothing keeps it.
	// The field has a value already, so they select it first, with the key that does
	// that where Chrome runs: Command on a Mac, Control elsewhere.
	const typed = "pane-typed-secret-4417"
	selectKey := "Control"
	if runtime.GOOS == "darwin" {
		selectKey = "Meta"
	}
	if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{
		{"type": "keydown", "key": selectKey}, {"type": "keydown", "key": "a"}, {"type": "keyup", "key": "a"}, {"type": "keyup", "key": selectKey},
		{"type": "text", "text": typed},
		{"type": "keydown", "key": "Enter"}, {"type": "keyup", "key": "Enter"},
	}}); err != nil {
		t.Fatalf("input while held: %v", err)
	}
	waitFor(t, "the person's own submit reaches the site", func() bool {
		for _, hit := range site.hits() {
			if form, err := url.ParseQuery(hit); err == nil && form.Get("password") == typed {
				return true
			}
		}
		return false
	})
	if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil || tabs.Held {
		t.Fatalf("hand back: %+v %v", tabs, err)
	}

	// The next session finds the page as the person left it, and none of what they typed.
	back := l.next(t, "ses_back")
	if out := back.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read = back.text("browser_read", map[string]any{})
	if strings.Contains(read, typed) {
		t.Fatalf("what the person typed reached a read:\n%s", read)
	}
	if !strings.Contains(read, "Email") {
		t.Fatalf("read after hand-back: %s", read)
	}
	email = ref(t, read, "textbox", "Email")
	if out := back.text("browser_type", map[string]any{"ref": email, "text": "person@example.invalid"}); !strings.Contains(out, "Now at") {
		t.Fatalf("type after hand-back: %s", out)
	}
	for _, b := range []*bench{l.bench, other.bench, back.bench} {
		b.log.mu.Lock()
		data, _ := json.Marshal(b.log.items)
		b.log.mu.Unlock()
		if strings.Contains(string(data), typed) {
			t.Errorf("what the person typed is in a session's log")
		}
	}

	// A person going somewhere is theirs: the agent has to read again.
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": site.url("/form")}); err != nil {
		t.Fatalf("pane navigate: %v", err)
	}
	if out := back.text("browser_type", map[string]any{"ref": email, "text": "x"}); !strings.Contains(out, "Read it again") {
		t.Fatalf("an agent's ref outlived a person's navigation: %s", out)
	}

	// The pane is held to the browser's level, as the agent is.
	if _, err := paneDo(t, v, map[string]any{"op": "navigate", "url": "https://example.invalid/"}); err == nil || !strings.Contains(err.Error(), "only sites on this computer") {
		t.Fatalf("the pane went off this computer: %v", err)
	}
	// A tab the person opens is theirs.
	tabs, err = paneDo(t, v, map[string]any{"op": "open", "url": site.url("/list")})
	if err != nil || len(tabs.Tabs) != 2 {
		t.Fatalf("open: %+v %v", tabs, err)
	}
	for _, tab := range tabs.Tabs {
		if tab.Active && tab.Agent {
			t.Errorf("a tab the person opened is marked as the agent's: %+v", tab)
		}
	}
	if tabs, err = paneDo(t, v, map[string]any{"op": "close", "tab": tabs.Tabs[1].ID}); err != nil || len(tabs.Tabs) != 1 {
		t.Fatalf("close: %+v %v", tabs, err)
	}
	// The page takes the pane's size, and goes back to its own once no pane watches.
	var sized struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	}
	raw, err := v.Do(context.Background(), map[string]any{"op": "viewport", "width": 584, "height": 766})
	if err != nil || json.Unmarshal(raw, &sized) != nil || sized.Width != 584 || sized.Height != 766 {
		t.Fatalf("viewport: %s %v", raw, err)
	}
	// A site nothing was typed on: the agent's screenshot says the page's size.
	back.text("browser_navigate", map[string]any{"url": strings.Replace(site.other.URL, "localhost", "fresh.localhost", 1) + "/inner"})
	if out := back.text("browser_screenshot", map[string]any{}); !strings.Contains(out, "584x766") {
		t.Errorf("the agent's screenshot doesn't say the page's size: %.300s", out)
	}
	stream.Close()
	waitFor(t, "the page's own size again", func() bool {
		raw, err := v.Do(context.Background(), map[string]any{"op": "tabs"})
		return err == nil && json.Unmarshal(raw, &sized) == nil && sized.Width == 1280
	})
}

// A computer with no screen to show Chrome on, as over SSH, can't pop it out: the
// browser says so in a sentence, tells the pane before it asks, and stays headless with
// its tabs.
func TestPopOutIsRefusedWithoutAScreen(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLiveWith(t, site, filepath.Join(shortDir(t), "profile"), false, "--no-gui")
	refusal := "no screen"
	if _, _, ok := testAppBrowser(); ok {
		// omni Browser never has a window, screen or not.
		refusal = "doesn't open a window of its own"
	}
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	raw, err := v.Do(context.Background(), map[string]any{"op": "tabs"})
	if err != nil || !strings.Contains(string(raw), refusal) {
		t.Errorf("the pane isn't told before it asks: %s %v", raw, err)
	}
	if _, err := paneDo(t, v, map[string]any{"op": "popout"}); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("pop out with no screen: %v", err)
	}
	tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil || len(tabs.Tabs) != 1 || !strings.HasSuffix(tabs.Tabs[0].URL, "/form") {
		t.Errorf("the tabs after a refused pop out: %+v %v", tabs, err)
	}
}

// Popping out a headless browser opens it again with a window, on the same profile, with
// the same tabs in the same order and the same one active. It needs a window, so
// it runs only when asked to: OMNI_TEST_HEADED=1. The profile is a temporary one.
func TestPopOutKeepsTheTabsAndComesBack(t *testing.T) {
	t.Parallel()
	if os.Getenv("OMNI_TEST_HEADED") == "" {
		t.Skip("opens a window: set OMNI_TEST_HEADED=1")
	}
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Fatalf("navigate: %s", out)
	}
	read := l.text("browser_read", map[string]any{})
	if !strings.Contains(read, "Email") {
		t.Fatalf("read: %s", read)
	}
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if _, err := paneDo(t, v, map[string]any{"op": "open", "url": site.url("/list")}); err != nil {
		t.Fatal(err)
	}
	if _, err := paneDo(t, v, map[string]any{"op": "open", "url": site.url("/article")}); err != nil {
		t.Fatal(err)
	}
	before, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil || len(before.Tabs) != 3 {
		t.Fatalf("tabs before: %+v %v", before, err)
	}
	// The person picks the middle one, and holds the browser.
	if before, err = paneDo(t, v, map[string]any{"op": "select", "tab": before.Tabs[1].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := paneDo(t, v, map[string]any{"op": "popout"}); err != nil {
		t.Fatalf("pop out: %v", err)
	}
	after, err := paneDo(t, v, map[string]any{"op": "tabs"})
	if err != nil || len(after.Tabs) != 3 {
		t.Fatalf("tabs after: %+v %v", after, err)
	}
	for i := range before.Tabs {
		a, b := before.Tabs[i], after.Tabs[i]
		if a.URL != b.URL || a.Active != b.Active || a.Agent != b.Agent {
			t.Errorf("tab %d was %+v and is %+v", i, a, b)
		}
	}
	if !after.Headed || !after.Held {
		t.Errorf("a window and the person's takeover are both wanted: %+v", after)
	}
	// The agent reads again: its refs went with the old browser, and it is still held.
	if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "taken over") {
		t.Errorf("a takeover in progress, across the relaunch: %.200s", out)
	}
	if _, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil {
		t.Fatal(err)
	}
	if out := l.text("browser_click", map[string]any{"ref": "e1"}); strings.Contains(out, "Now at") {
		t.Errorf("a ref from before the relaunch worked: %.200s", out)
	}
	if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "Untrusted content") {
		t.Errorf("read after: %.200s", out)
	}

	// The person closes the window, here by quitting its Chrome (by its PID, which is
	// the temporary profile's own). A pane still watches, so Chrome comes back
	// headless with the same tabs.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	stream, err := v.Frames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, stream)
	quitChrome(t, l.profile)
	waitFor(t, "headless again, with the tabs", func() bool {
		got, err := paneDo(t, v, map[string]any{"op": "tabs"})
		return err == nil && !got.Headed && len(got.Tabs) == 3 && got.Tabs[1].Active
	})
	// Pop out again, and close the window with nobody watching: Chrome stays stopped
	// until the browser is used, and then opens headless with the tabs.
	if _, err := paneDo(t, v, map[string]any{"op": "popout"}); err != nil {
		t.Fatal(err)
	}
	stream.Close()
	waitFor(t, "no one watching", func() bool {
		got, err := paneDo(t, v, map[string]any{"op": "tabs"})
		return err == nil && got.Viewers == 0
	})
	quitChrome(t, l.profile)
	waitFor(t, "stopped", func() bool {
		got, err := paneDo(t, v, map[string]any{"op": "tabs"})
		return err == nil && len(got.Tabs) == 0
	})
	got, err := paneDo(t, v, map[string]any{"op": "start"})
	if err != nil || got.Headed || len(got.Tabs) != 3 || !got.Tabs[1].Active {
		t.Errorf("used again: %+v %v", got, err)
	}
}

// quitChrome ends the main process of the Chrome that has profile, as closing its last
// window does. It finds it by its profile, which a test made for this.
func quitChrome(t *testing.T, profile string) {
	t.Helper()
	out, err := exec.Command("/bin/ps", "-ww", "-ax", "-o", "pid=,command=").Output()
	if err != nil {
		t.Fatal(err)
	}
	flag := "--user-data-dir=" + profile
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, flag) && !strings.Contains(line, " --type=") {
			var pid int
			if _, err := fmt.Sscanf(strings.TrimSpace(line), "%d", &pid); err == nil && pid > 1 {
				syscall.Kill(pid, syscall.SIGTERM)
				return
			}
		}
	}
	t.Fatal("no Chrome with that profile")
}

// What the person types in a takeover no session asked for (browser_request_takeover)
// is theirs to send: no session may send a page from then on, not one that typed into
// it first, nor one that held the browser at the time, until the page is opened afresh.
func TestWhatThePersonTypesInATakeoverNoSessionAskedForIsntSent(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	typeInPane := func(text string) {
		t.Helper()
		if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil || !tabs.Held {
			t.Fatalf("hold: %+v %v", tabs, err)
		}
		if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": text}}}); err != nil {
			t.Fatalf("input: %v", err)
		}
		if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil || tabs.Held {
			t.Fatalf("hand back: %+v %v", tabs, err)
		}
	}
	openForm := func() string {
		t.Helper()
		if out := l.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
			t.Fatalf("navigate: %s", out)
		}
		return l.text("browser_read", map[string]any{})
	}
	const refused = "The person typed into this page while they had the browser"

	// The session holds the browser, but asked for no takeover.
	read := openForm()
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "textbox", "Email")}); !strings.Contains(out, "Now at") {
		t.Fatalf("click: %s", out)
	}
	typeInPane("held@example.invalid")
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Continue")}); !strings.Contains(out, refused) {
		t.Fatalf("the session holding the browser could send what the person typed unasked: %s", out)
	}

	// The session typed first, its turn ended, and the person typed into the same page.
	read = openForm()
	if out := l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Email"), "text": "agent@example.invalid"}); !strings.Contains(out, "Now at") {
		t.Fatalf("type: %s", out)
	}
	l.servers.LetGoOfBrowser()
	typeInPane("unasked")
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Continue")}); !strings.Contains(out, refused) {
		t.Fatalf("the session that typed first could send what the person typed: %s", out)
	}
	other := l.next(t, "ses_other")
	l.servers.LetGoOfBrowser()
	// Another session starts on a blank tab: the page the person typed into is gone.
	if out := other.text("browser_read", map[string]any{}); strings.Contains(out, "Continue") {
		t.Fatalf("another session found the page the person typed into: %s", out)
	}
	for _, f := range site.hits() {
		if strings.Contains(f, "unasked") || strings.Contains(f, "held@") {
			t.Fatalf("what the person typed was sent: %s", f)
		}
	}
	// Opened afresh, the page is the session's again.
	read = other.text("browser_navigate", map[string]any{"url": site.url("/form")})
	read = other.text("browser_read", map[string]any{})
	if out := other.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Continue")}); strings.Contains(out, "typed into this page") {
		t.Fatalf("a page opened afresh was still refused: %s", out)
	}
}

// What the person types in a takeover the session asked for (browser_request_takeover)
// is that session's to send, on a yes, and never shown to the model: the hold the
// person's pane makes while the session waits is for that session.
func TestWhatThePersonTypesInAnAskedTakeoverIsThatSessions(t *testing.T) {
	t.Parallel()
	if os.Getenv("OMNI_TEST_HEADED") == "" {
		t.Skip("opens a window: set OMNI_TEST_HEADED=1")
	}
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), true)
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	l.text("browser_navigate", map[string]any{"url": site.url("/form")})
	read := l.text("browser_read", map[string]any{})
	if out := l.text("browser_click", map[string]any{"ref": ref(t, read, "textbox", "Email")}); !strings.Contains(out, "Now at") {
		t.Fatalf("click: %s", out)
	}
	const typed = "asked@example.invalid"
	var held error
	l.gate.before = func(r event.ApprovalRequest) {
		if r.Subject.Tool != takeoverTool {
			return
		}
		// The person, in the window, while the session waits on its question.
		if tabs, err := paneDo(t, v, map[string]any{"op": "hold", "on": true}); err != nil || !tabs.Held {
			held = fmt.Errorf("hold: %+v %v", tabs, err)
			return
		}
		if _, err := paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": typed}}}); err != nil {
			held = fmt.Errorf("input: %v", err)
			return
		}
		if _, err := paneDo(t, v, map[string]any{"op": "hold", "on": false}); err != nil {
			held = fmt.Errorf("hand back: %v", err)
		}
	}
	out := l.text("browser_request_takeover", map[string]any{"reason": "Type the email address."})
	if held != nil {
		t.Fatal(held)
	}
	if !strings.Contains(out, "handed the browser back") {
		t.Fatalf("takeover: %s", out)
	}
	l.gate.before = nil
	// Not shown to the model, though it is the session's to send.
	if read := l.text("browser_read", map[string]any{}); strings.Contains(read, typed) {
		t.Errorf("a read shows what the person typed: %s", read)
	}
	read = l.text("browser_read", map[string]any{})
	asked := l.gate.count()
	out = l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Continue")})
	if strings.Contains(out, "typed into this page") {
		t.Fatalf("the session that asked couldn't send what the person typed for it: %s", out)
	}
	if l.gate.count() != asked+1 {
		t.Errorf("the send wasn't asked: %s", out)
	}
	if hits := site.hits(); !slices.ContainsFunc(hits, func(h string) bool {
		return strings.Contains(h, "asked%40example.invalid") || strings.Contains(h, typed)
	}) {
		t.Errorf("what the person typed wasn't sent: %v", hits)
	}
}
