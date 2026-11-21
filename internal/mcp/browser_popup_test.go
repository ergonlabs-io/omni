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

// BR-45: a page that opens a popup and closes its own tab in one handler doesn't hand
// the popup to the agent. The agent is told the page closed and has no page.
func TestAPageThatClosesItselfDoesNotHandOverItsPopup(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup-close")})
	read := l.text("browser_read", map[string]any{})
	out := l.text("browser_click", map[string]any{"ref": ref(t, read, "button", "Accept")})
	if strings.Contains(out, site.other.URL) && strings.Contains(out, "Now at") {
		t.Fatalf("the popup became the agent's page: %s", out)
	}
	time.Sleep(time.Second)
	if out := l.text("browser_read", map[string]any{}); strings.Contains(out, "from "+site.other.URL) || strings.Contains(out, "Cross frame button") || strings.Contains(out, "MARK-cross-origin-iframe") {
		t.Fatalf("the agent reads the popup: %s", out)
	}
	t.Logf("click: %s", out)
}

// BR-45 (L3): popup blocking is on, so a page can't open a window without a click.
func TestAPopupWithoutAClickIsBlocked(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/popup-auto")})
	time.Sleep(2 * time.Second)
	if out := l.text("browser_read", map[string]any{}); strings.Contains(out, "left alone") {
		t.Errorf("a tab opened with no click: %s", out)
	}
}
