package mcp

import (
	"bytes"
	"image/png"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// pixel is the colour of one point of a screenshot, as 0 to 255.
func pixel(t *testing.T, data []byte, x, y int) [3]int {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := img.At(x, y).RGBA()
	return [3]int{int(r >> 8), int(g >> 8), int(b >> 8)}
}

// BR-46: a password field is blacked out wherever it is a page's own: in the open and
// inside a closed shadow root.
func TestScreenshotsBlackOutPasswordFieldsInOpenAndClosedShadowRoots(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	root := t.TempDir()
	l.env.Images = &tools.ImageStore{Root: root, Session: "s"}
	for _, path := range []string{"/mask-open", "/mask-closed"} {
		l.text("browser_navigate", map[string]any{"url": site.url(path)})
		res := l.browse("browser_screenshot", map[string]any{})
		if len(res.Images) != 1 {
			t.Fatalf("%s: %s", path, res.Output)
		}
		data, ok := tools.LoadImage(root, res.Images[0])
		if !ok {
			t.Fatalf("%s: the picture isn't there", path)
		}
		if c := pixel(t, data, 140, 60); c[0] > 80 || c[1] > 80 || c[2] > 80 {
			t.Errorf("%s: the field shows as %v", path, c)
		}
		if c := pixel(t, data, 500, 300); c[0] < 200 {
			t.Errorf("%s: the page is blacked out where there is nothing: %v", path, c)
		}
	}
}

// shot takes a screenshot of path and returns its pixels' reader.
func shot(t *testing.T, l *live, root, path string) []byte {
	t.Helper()
	l.text("browser_navigate", map[string]any{"url": l.site.url(path)})
	res := l.browse("browser_screenshot", map[string]any{})
	if len(res.Images) != 1 || res.Images[0].MediaType != "image/png" {
		t.Fatalf("%s: %s", path, res.Output)
	}
	data, ok := tools.LoadImage(root, res.Images[0])
	if !ok {
		t.Fatalf("%s: the picture isn't there", path)
	}
	return data
}

func dark(c [3]int) bool { return c[0] < 60 && c[1] < 60 && c[2] < 60 }

// BR-46: nothing the page does can unmask a field. Each page below tries something
// against a mask: a throwing setAttribute, a MutationObserver taking marks off, a
// stylesheet and observer removing Playwright's overlay, and overridden DOM methods.
func TestAPageCantUnmaskAScreenshot(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	root := t.TempDir()
	l.env.Images = &tools.ImageStore{Root: root, Session: "s"}
	for _, path := range []string{"/mask-throw", "/mask-strip", "/mask-glass", "/mask-override"} {
		data := shot(t, l, root, path)
		for _, at := range [][2]int{{30, 30}, {140, 60}, {250, 90}} {
			if c := pixel(t, data, at[0], at[1]); !dark(c) {
				t.Errorf("%s: the field shows as %v at %v", path, c, at)
			}
		}
		if c := pixel(t, data, 500, 300); c[0] < 200 {
			t.Errorf("%s: blacked out where there is nothing: %v", path, c)
		}
	}
}

// BR-46: a field in a frame of the page's own origin is blacked out, and a frame omni
// can't look into is blacked out whole.
func TestScreenshotsBlackOutFramesTheyCantCheck(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	root := t.TempDir()
	l.env.Images = &tools.ImageStore{Root: root, Session: "s"}
	data := shot(t, l, root, "/mask-frames")
	for name, at := range map[string][2]int{"own-origin field": {400, 190}, "other site's frame": {100, 280}} {
		if c := pixel(t, data, at[0], at[1]); !dark(c) {
			t.Errorf("%s shows as %v", name, c)
		}
	}
	if c := pixel(t, data, 700, 500); c[0] < 200 {
		t.Errorf("blacked out where there is nothing: %v", c)
	}
}
