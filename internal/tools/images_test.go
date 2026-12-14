package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gifBytes(t *testing.T, frames int) []byte {
	t.Helper()
	all := &gif.GIF{}
	for range frames {
		all.Image = append(all.Image, image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White}))
		all.Delay = append(all.Delay, 1)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, all); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestKeepThenLoad(t *testing.T) {
	root := t.TempDir()
	store := &ImageStore{Root: root, Session: "ses_a"}
	data := pngBytes(t, 4, 4)
	img, err := store.Keep(data)
	if err != nil {
		t.Fatal(err)
	}
	if img.MediaType != "image/png" || img.Session != "ses_a" || img.Size != int64(len(data)) {
		t.Errorf("image = %+v", img)
	}
	got, ok := LoadImage(root, img)
	if !ok || int64(len(got)) != img.Size {
		t.Fatal("what went in didn't come back")
	}

	// A fork's copied entry still names the session that holds the copy.
	if _, ok := LoadImage(root, event.Image{SHA256: img.SHA256, Session: "ses_b"}); ok {
		t.Error("another session's store held it")
	}
}

func TestKeepRefuses(t *testing.T) {
	whole := pngBytes(t, 4, 4)
	cases := map[string][]byte{
		"not an image": []byte("hello"),
		"cut short":    whole[:len(whole)-8],
		"too large":    bomb(100_000, 100_000),
		"too heavy":    append(bytes.Clone(whole), make([]byte, MaxSourceImageBytes)...),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := (&ImageStore{Root: t.TempDir(), Session: "s"}).Keep(data); err == nil {
				t.Error("it was kept")
			}
		})
	}
}

// An animation is shown as its first frame.
func TestKeepTakesAStillOfAnAnimation(t *testing.T) {
	img, err := (&ImageStore{Root: t.TempDir(), Session: "s"}).Keep(gifBytes(t, 3))
	if err != nil || img.MediaType != "image/png" {
		t.Fatalf("%+v, %v", img, err)
	}
}

func TestKeepTakesAStillGIF(t *testing.T) {
	img, err := (&ImageStore{Root: t.TempDir(), Session: "s"}).Keep(gifBytes(t, 1))
	if err != nil || img.MediaType != "image/png" {
		t.Fatalf("%+v, %v", img, err)
	}
}

func TestLoadTrustsOnlyTheDigest(t *testing.T) {
	root := t.TempDir()
	img, err := (&ImageStore{Root: root, Session: "s"}).Keep(pngBytes(t, 2, 2))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "secret")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../../secret", "", strings.Repeat("g", 64)} {
		if _, ok := LoadImage(root, event.Image{SHA256: bad, Session: "s"}); ok {
			t.Errorf("%q loaded", bad)
		}
	}
	if _, ok := LoadImage(root, event.Image{SHA256: img.SHA256, Session: "../s"}); ok {
		t.Error("a session that names a path loaded")
	}
	matches, _ := filepath.Glob(filepath.Join(root, "s", imagesDir, "*"))
	if len(matches) != 1 {
		t.Fatalf("%v", matches)
	}
	if err := os.WriteFile(matches[0], []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadImage(root, img); ok {
		t.Error("a changed file was sent")
	}
}

func readFor(t *testing.T, name string, data []byte, store *ImageStore) Result {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Read{}.run(context.Background(), readInput{Path: path}, Env{Workspace: dir, Sandbox: Unconfined{}, Images: store})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestReadShowsAnImage(t *testing.T) {
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	res := readFor(t, "a.dat", pngBytes(t, 2, 2), store) // by what it is, not its name
	if res.IsError || len(res.Images) != 1 {
		t.Fatalf("%s %+v", res.Output, res)
	}
	var out readOutput
	if err := json.Unmarshal(res.Output, &out); err != nil || !strings.Contains(out.Note, "shown below") {
		t.Errorf("%s, %v", res.Output, err)
	}
}

func TestReadSaysWhyAnImageCantBeShown(t *testing.T) {
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	data := pngBytes(t, 4, 4)
	res := readFor(t, "a.png", data[:len(data)-8], store)
	if res.IsError || !strings.Contains(string(res.Output), "can't be shown") || !strings.Contains(string(res.Output), "pixels: 4 x 4") || len(res.Images) != 0 {
		t.Errorf("%s", res.Output)
	}
}
