package mcp

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BR-45: a window the page opens doesn't take the agent's tab.
func TestAPopupDoesNotBecomeTheAgentsPage(t *testing.T) {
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

// BR-45: when the agent's tab closes and the only other tab is one a page opened, the
// agent doesn't get it. The pane's close runs the same choice as a tab closing itself.
func TestAClosedTabDoesNotHandOverAPopup(t *testing.T) {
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

// BR-45 (N9): when the agent's tab closes and another of its own takes over, it is
// told, and its refs from the closed tab are gone.
func TestTheAgentIsToldWhenItsTabClosesAndAnotherTakesOver(t *testing.T) {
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

// BR-45 (L3): popup blocking is on, so a page can't open a window without a click.
func TestAPopupWithoutAClickIsBlocked(t *testing.T) {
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
