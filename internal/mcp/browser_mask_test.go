package mcp

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// noShot is the agent's text when a screenshot was refused, and fails the test if a
// picture came back.
func noShot(t *testing.T, l *live, path string) string {
	t.Helper()
	l.text("browser_navigate", map[string]any{"url": l.site.url(path)})
	if path == "/late" {
		time.Sleep(500 * time.Millisecond)
	}
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 {
		t.Fatalf("%s: a picture was shown", path)
	}
	out := string(res.Output)
	if !strings.Contains(out, "No screenshot was taken") || !strings.Contains(out, "browser_read") {
		t.Fatalf("%s: %s", path, out)
	}
	if strings.Contains(out, "hunter2") || strings.Contains(out, "4111") {
		t.Errorf("%s: the refusal shows a value: %s", path, out)
	}
	return out
}

// BR-46: a page with a password, card or code field gets no screenshot: in the open,
// in a closed shadow root, in a frame of its own origin, in a frame of another site
// (another process), and whatever the page does to hide it or confuse omni's own
// marks. The refusal says why and never what the field holds.
func TestScreenshotsAreRefusedOnPagesWithSecretFields(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	for _, path := range []string{"/mask-open", "/mask-closed", "/mask-frames", "/cross-pw", "/mask-throw", "/mask-strip", "/mask-glass", "/mask-override", "/late"} {
		noShot(t, l, path)
	}
}

// BR-46: a plain page still gets its screenshot, as a JPEG.
func TestAPlainPageStillGetsAScreenshot(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	root := t.TempDir()
	l.env.Images = &tools.ImageStore{Root: root, Session: "s"}
	l.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 1 || res.Images[0].MediaType != "image/jpeg" {
		t.Fatalf("no picture: %s", res.Output)
	}
	if _, ok := tools.LoadImage(root, res.Images[0]); !ok {
		t.Fatal("the picture isn't there")
	}
}

// BR-46: once text was typed on an origin, by the agent or by the person, that
// origin's pages get no screenshot for the rest of the session, whatever they show.
func TestScreenshotsAreRefusedOnceTextWasTypedOnTheOrigin(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.text("browser_navigate", map[string]any{"url": site.url("/plain")})
	read := l.text("browser_read", map[string]any{})
	l.text("browser_type", map[string]any{"ref": ref(t, read, "textbox", "Search"), "text": "some words"})
	if out := noShot(t, l, "/plain"); !strings.Contains(out, "typed") {
		t.Errorf("the refusal doesn't say why: %s", out)
	}

	// The person's typing counts the same, on another origin than the agent's.
	l2 := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	v, err := l2.launcher.View(browserName)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	l2.text("browser_navigate", map[string]any{"url": site.other.URL + "/inner"})
	paneDo(t, v, map[string]any{"op": "hold", "on": true})
	paneDo(t, v, map[string]any{"op": "input", "events": []map[string]any{{"type": "text", "text": "private words"}}})
	paneDo(t, v, map[string]any{"op": "hold", "on": false})
	l2.text("browser_navigate", map[string]any{"url": site.other.URL + "/inner"})
	res := l2.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 0 || !strings.Contains(string(res.Output), "typed") {
		t.Errorf("a screenshot after the person typed: %s", res.Output)
	}
}
