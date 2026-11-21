package mcp

import (
	"bytes"
	"image/jpeg"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// pixel is the colour of one point of a screenshot, as 0 to 255.
func pixel(t *testing.T, data []byte, x, y int) [3]int {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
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

// BR-46: when marking fails, or the page takes the marks off, there is no picture.
func TestAScreenshotThatCantBeMaskedIsRefused(t *testing.T) {
	site := boundarySite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	for _, path := range []string{"/mask-throw", "/mask-strip"} {
		l.text("browser_navigate", map[string]any{"url": site.url(path)})
		res := l.browse("browser_screenshot", map[string]any{})
		if len(res.Images) != 0 || !strings.Contains(string(res.Output), "No screenshot was taken") {
			t.Errorf("%s: %d images, %s", path, len(res.Images), res.Output)
		}
	}
}
