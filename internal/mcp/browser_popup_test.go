package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// A window the page opens doesn't take the agent's tab.
func TestAPopupDoesNotBecomeTheAgentsPage(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Open it")})
	if strings.Contains(out, "steps now act on it") || !strings.Contains(out, "Now at "+site.url("/popup")) {
		t.Fatalf("click: %s", out)
	}
	// The tab is reported once, by the click or by the read after it, and the agent
	// stays on its own page.
	told := strings.Contains(out, "left alone")
	// sleep: deadline-bounded poll; a tab Chrome opens has no event to wait on
	for deadline := time.Now().Add(5 * time.Second); !told && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		read = l.text("browser_read", map[string]any{})
		told = strings.Contains(read, "left alone")
	}
	if !told {
		t.Fatalf("no popup was reported: %s", read)
	}
	read = l.text("browser_read", map[string]any{})
	if !strings.Contains(read, "from "+site.main.URL+":") || strings.Contains(read, "MARK-cross-origin-iframe") || strings.Contains(read, "left alone") {
		t.Errorf("read: %s", read)
	}
}

// When the agent's tab closes and the only other tab is one a page opened, the
// agent doesn't get it. The pane's close runs the same choice as a tab closing itself.
func TestAClosedTabDoesNotHandOverAPopup(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	l.text("browser_navigate", map[string]any{"url": site.url("/popup")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Open it")})
	var agent, stranger int
	// sleep: deadline-bounded poll; a tab Chrome opens has no event to wait on
	for deadline := time.Now().Add(5 * time.Second); stranger == 0 && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
		if err != nil {
			t.Fatal(err)
		}
		for _, tab := range tabs.Tabs {
			if tab.Active && tab.Agent {
				agent = tab.ID
			} else if strings.HasPrefix(tab.URL, site.other.URL) {
				stranger = tab.ID
			}
		}
	}
	if agent == 0 || stranger == 0 {
		t.Fatalf("no popup tab to test with: agent %d, popup %d", agent, stranger)
	}
	tabs, err := paneDo(t, v, map[string]any{"op": "close", "tab": agent})
	if err != nil {
		t.Fatal(err)
	}
	for _, tab := range tabs.Tabs {
		if tab.Active && tab.Agent && strings.HasPrefix(tab.URL, site.other.URL) {
			t.Fatalf("the popup became the agent's tab: %+v", tabs)
		}
	}
	if out := l.text("browser_read", map[string]any{}); strings.Contains(out, "from "+site.other.URL) {
		t.Fatalf("the agent reads the popup: %s", out)
	}
}

// When the agent's tab closes and another of its own takes over, it is
// told, and its refs from the closed tab are gone.
func TestTheAgentIsToldWhenItsTabClosesAndAnotherTakesOver(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	l.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	l.text("browser_read", map[string]any{})
	tabs, err := paneDo(t, v, map[string]any{"op": "open", "url": site.url("/plain")})
	if err != nil || len(tabs.Tabs) != 2 {
		t.Fatalf("open: %+v %v", tabs, err)
	}
	// The agent reads the second tab, so its refs are that tab's, then that tab closes.
	read := l.text("browser_read", map[string]any{})
	search := ref(t, read, "textbox", "Search")
	for _, tab := range tabs.Tabs {
		if tab.Active {
			if _, err := paneDo(t, v, map[string]any{"op": "close", "tab": tab.ID}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Its ref is the closed tab's: on the first tab, which has no read of its own now,
	// it must not work.
	if out := l.text("browser_type", map[string]any{"ref": search, "text": "x"}); !strings.Contains(out, "Read it again") {
		t.Errorf("a closed tab's ref still works: %s", out)
	}
	if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "The tab you were on closed") {
		t.Errorf("not told: %s", out)
	}
}

// Popup blocking is on, so a page can't open a window without a click.
func TestAPopupWithoutAClickIsBlocked(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup-auto")})
	// The page has tried, and window.open gave it nothing back: a blocked popup.
	site.await(t, "auto-blocked")
	v, err := l.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	// A tab Chrome opens reaches omni a moment after window.open: look for a while.
	// sleep: a window that must never open has no event to wait on
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		tabs, err := paneDo(t, v, map[string]any{"op": "tabs"})
		if err != nil {
			t.Fatal(err)
		}
		for _, tab := range tabs.Tabs {
			if strings.HasPrefix(tab.URL, site.other.URL) {
				t.Fatalf("a tab opened with no click: %+v", tabs)
			}
		}
	}
	if out := l.text("browser_read", map[string]any{}); strings.Contains(out, "left alone") {
		t.Errorf("a tab opened with no click: %s", out)
	}
}

// A tab a page opened is the agent's only through its own step, judged on the tab's
// site: omni names the tab by number, steps stay where they were until then, and a
// tab omni didn't name can't be switched to.
func TestTheAgentSwitchesToATabOnlyByItsOwnStep(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Open it")})
	m := regexp.MustCompile(`tab (\d+), opened by itself`).FindStringSubmatch(out)
	// sleep: deadline-bounded poll; a tab Chrome opens has no event to wait on
	for deadline := time.Now().Add(5 * time.Second); m == nil && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		out = l.text("browser_read", map[string]any{})
		m = regexp.MustCompile(`tab (\d+), opened by itself`).FindStringSubmatch(out)
	}
	if m == nil {
		t.Fatalf("no tab was named: %s", out)
	}
	n, _ := strconv.Atoi(m[1])
	if read := l.text("browser_read", map[string]any{}); !strings.Contains(read, "from "+site.main.URL+":") {
		t.Fatalf("steps moved by themselves: %s", read)
	}
	// Not a tab omni named, nor the one steps are on.
	for _, bad := range []int{n + 50, n - 1} {
		if out := l.text("browser_switch_tab", map[string]any{"tab": bad}); !strings.Contains(out, "hasn't told you of an open tab") && !strings.Contains(out, "already act") {
			t.Errorf("tab %d: %s", bad, out)
		}
	}
	out = l.text("browser_switch_tab", map[string]any{"tab": n})
	if !strings.Contains(out, "Steps now act on tab "+m[1]) || !strings.Contains(out, "Now at "+site.other.URL) {
		t.Fatalf("switch: %s", out)
	}
	if a := l.lastAction(); a.Class != event.ClassNavigate || a.Origin != site.other.URL || a.Flow != event.FlowNone {
		t.Errorf("judged as %+v", a)
	}
	// A ref from the tab before is gone.
	old := ref(t, read, "button", "Open it")
	if out := l.text("browser_click", map[string]any{"ref": old}); !strings.Contains(out, "There is no "+old+" in the last read") {
		t.Errorf("a ref from the tab before still works: %s", out)
	}
	if read := l.text("browser_read", map[string]any{}); !strings.Contains(read, "from "+site.other.URL+":") || !strings.Contains(read, "Cross frame button") {
		t.Errorf("read after the switch: %s", read)
	}
	// The agent's first tab is open, but omni never told it of that one as a tab that
	// opened by itself: it isn't one a switch takes.
	if out := l.text("browser_switch_tab", map[string]any{"tab": n - 1}); !strings.Contains(out, "hasn't told you of an open tab") {
		t.Errorf("switched back to an untold tab: %s", out)
	}
}

// A browser launched with popup blocking off is refused, whatever started it: the
// driver reads the browser's own command line. The same wrapper without the switch
// starts, so the refusal is the switch's.
func TestABrowserWithPopupBlockingOffIsRefused(t *testing.T) {
	t.Parallel()
	if _, _, ok := testAppBrowser(); ok {
		t.Skip("a Chrome switch: omni Browser has no popup blocker, and the driver opens what it allows itself")
	}
	chrome, err := driver.FindChrome()
	if err != nil {
		livePrerequisiteMissing(t, err)
	}
	takeBrowserSlot(t)
	for _, c := range []struct {
		name, extra string
		refused     bool
	}{
		{"as given", "", false},
		{"with --disable-popup-blocking", " --disable-popup-blocking", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := shortDir(t)
			wrapper := filepath.Join(dir, "chrome")
			body := "#!/bin/sh\nexec " + strconv.Quote(chrome.Path) + ` "$@"` + c.extra + "\n"
			if err := os.WriteFile(wrapper, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
			site := newMockSite(t)
			l := newLiveWith(t, site, filepath.Join(dir, "profile"), false, "--chrome", wrapper)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			raw, err := json.Marshal(map[string]any{"server": browserName, "tool": "browser_navigate", "arguments": map[string]any{"url": site.url("/form")}})
			if err != nil {
				t.Fatal(err)
			}
			res, _ := l.runCtx(ctx, string(raw))
			if ctx.Err() != nil {
				out, _ := exec.Command("/bin/ps", "-ww", "-ax", "-o", "pid=,ppid=,command=").Output()
				for _, line := range strings.Split(string(out), "\n") {
					if strings.Contains(line, dir) || strings.Contains(line, "browser.js") {
						t.Log(line[:min(len(line), 300)])
					}
				}
				t.Fatalf("the launch didn't answer within 60s: %s", res.Output)
			}
			out := string(res.Output)
			if opened := strings.Contains(out, "Now at "); opened == c.refused {
				t.Fatalf("navigate: %s", out)
			}
			if c.refused {
				// The server stopped, and says why, as the pane shows it.
				v, err := l.launcher.View(browserName)
				if err != nil {
					t.Fatal(err)
				}
				defer v.Close()
				st := v.Status()
				if st.Running || st.Failure == nil || !strings.Contains(st.Failure.Error(), "lets pages open windows without a click") {
					t.Errorf("not refused for the switch: %s; status %+v", out, st)
				}
			}
		})
	}
}

// waitTab is the number omni gave the tab that opened by itself, from out or the
// reads after it.
func waitTab(t *testing.T, l *live, out string) int {
	t.Helper()
	named := regexp.MustCompile(`tab (\d+), opened by itself`)
	m := named.FindStringSubmatch(out)
	// sleep: deadline-bounded poll; a tab Chrome opens has no event to wait on
	for deadline := time.Now().Add(5 * time.Second); m == nil && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		m = named.FindStringSubmatch(l.text("browser_read", map[string]any{}))
	}
	if m == nil {
		t.Fatalf("no tab was named: %s", out)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// A form that sends into a new tab carries what was typed there too: switching to
// that tab doesn't get a screenshot of where it went.
func TestATypedFormsNewTabGetsNoScreenshot(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/blank-submit")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Name"), "text": "some words", "submit": true})
	if _, _, ok := testAppBrowser(); ok {
		// omni Browser opens no window a page posts into: the post is not sent.
		if strings.Contains(out, "opened by itself") {
			t.Fatalf("a posted form opened a tab: %s", out)
		}
		// And the agent is told, so it doesn't wait on a tab that never comes.
		if !strings.Contains(out, "sends a form") {
			t.Fatalf("the agent wasn't told the window wasn't opened: %s", out)
		}
		return
	}
	n := waitTab(t, l, out)
	tab := l.text("browser_switch_tab", map[string]any{"tab": n})
	// The tab may still be on its way: wait until it has landed.
	// sleep: deadline-bounded poll; the new tab's redirect has no event to wait on
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(tab, site.other.URL+"/landing") && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		tab = l.text("browser_read", map[string]any{})
	}
	if !strings.Contains(tab, site.other.URL) {
		t.Fatalf("the new tab: %s", tab)
	}
	if res := l.browse("browser_screenshot", map[string]any{}); len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot where the typed form sent: %s", res.Output)
	}
}

// A switch holds only while the tab is where the person was asked about: one that
// moves on while they decide isn't switched to.
func TestASwitchToATabThatMovedIsRefused(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/pop-mover")})
	read := l.text("browser_read", map[string]any{})
	n := waitTab(t, l, l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Open it")}))
	l.gate.before = func(event.ApprovalRequest) {
		// sleep: the tab moves on 1.5 s after it opens; the person takes longer to answer
		time.Sleep(2500 * time.Millisecond)
	}
	out := l.text("browser_switch_tab", map[string]any{"tab": n})
	l.gate.before = nil
	if !strings.Contains(out, "closed or moved after this step was approved") {
		t.Errorf("switch: %s", out)
	}
	if read := l.text("browser_read", map[string]any{}); !strings.Contains(read, "Mover") || !strings.Contains(read, "from "+site.main.URL+":") {
		t.Errorf("steps moved: %s", read)
	}
}

// The agent can switch away from a tab that isn't a web page, which is how it leaves
// one, as navigating is.
func TestASwitchLeavesATabThatIsNotAWebPage(t *testing.T) {
	t.Parallel()
	if _, _, ok := testAppBrowser(); ok {
		t.Skip("omni Browser never takes a tab off the web (TestAStepOnAPageThatIsNotWebIsRefused)")
	}
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup")})
	read := l.text("browser_read", map[string]any{})
	n := waitTab(t, l, l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Open it")}))
	l.text("browser_navigate", map[string]any{"url": site.url("/blob")})
	// sleep: deadline-bounded poll; the tab's own navigation has no event to wait on
	for deadline := time.Now().Add(8 * time.Second); !strings.Contains(read, "blob page") && time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		read = l.text("browser_read", map[string]any{})
	}
	if !strings.Contains(read, "blob page") {
		t.Fatalf("the tab didn't leave the web: %s", read)
	}
	if out := l.text("browser_switch_tab", map[string]any{"tab": n}); !strings.Contains(out, "Steps now act on tab") {
		t.Errorf("switch from a blob page: %s", out)
	}
}

// The session that takes the browser over next was told of no tab, so it can't
// switch to one another session was told of.
func TestOnlyTheToldSessionSwitches(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup")})
	read := l.text("browser_read", map[string]any{})
	n := waitTab(t, l, l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Open it")}))
	l.servers.Close()
	next := l.next(t, "ses_two")
	if out := next.text("browser_switch_tab", map[string]any{"tab": n}); !strings.Contains(out, "hasn't told you of an open tab") {
		t.Errorf("another session switched: %s", out)
	}
}

// omni's browser offers tools only: a prompt, a resource or a completion asked of it
// is refused before the browser starts, whatever a driver offers.
func TestTheBrowserOffersToolsOnly(t *testing.T) {
	t.Parallel()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	for _, ask := range []string{`"prompt":"p"`, `"resource":"file:///etc/hosts"`, `"complete":"x"`} {
		l.refused(`{"server":"`+browserName+`",`+ask+`}`, "offers tools only")
	}
	if running, _ := l.launcher.Browsing(""); running {
		t.Error("a refused call started the browser")
	}
}
