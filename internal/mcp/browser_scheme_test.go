package mcp

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A step on a page that isn't http(s) or about:blank is refused. The page
// sends itself to a blob: address, which Chrome allows and which isn't a web page.
// (A file: tab can't be reached without a person at Chrome's address bar, and the
// check is on the scheme, so this stands for it.)
func TestAStepOnAPageThatIsNotWebIsRefused(t *testing.T) {
	t.Parallel()
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/blob")})
	if _, _, ok := testAppBrowser(); ok {
		// omni Browser refuses to take a tab off the web at all, so the tab stays on the
		// page that tried.
		if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, strings.TrimSuffix(site.url("/"), "/")) || strings.Contains(out, "BLOB-BAIT") {
			t.Fatalf("read: %s", out)
		}
		return
	}
	// The scheme check says which page it is on. A blob: address has no origin, so
	// without that check plan's own "No page is open yet" would still stop a step, and
	// this would pass for the wrong reason: the step must be refused by the scheme.
	const want = "This tab is on a blob page, which omni won't read or act on"
	var out string
	// sleep: deadline-bounded poll; the tab's own navigation has no event to wait on
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if out = l.text("browser_read", map[string]any{}); strings.Contains(out, want) {
			break
		}
	}
	if !strings.Contains(out, want) || strings.Contains(out, "BLOB-BAIT") {
		t.Fatalf("read: %s", out)
	}
	for _, step := range []struct {
		tool string
		args map[string]any
	}{
		{"browser_find", map[string]any{"text": "BLOB"}},
		{"browser_click", map[string]any{"ref": "e1"}},
		{"browser_type", map[string]any{"ref": "e1", "text": "x"}},
		{"browser_screenshot", map[string]any{}},
	} {
		if out := l.text(step.tool, step.args); !strings.Contains(out, want) || strings.Contains(out, "BLOB-BAIT") {
			t.Errorf("%s: %s", step.tool, out)
		}
	}
	// Opening a web page is how the agent leaves it.
	if out := l.text("browser_navigate", map[string]any{"url": site.url("/form")}); !strings.Contains(out, "Now at") {
		t.Errorf("navigate: %s", out)
	}
	if out := l.text("browser_read", map[string]any{}); !strings.Contains(out, "Sign in") {
		t.Errorf("read after: %s", out)
	}
}
