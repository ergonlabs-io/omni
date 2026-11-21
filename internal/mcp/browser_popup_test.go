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
