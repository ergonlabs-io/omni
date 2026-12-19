package tools

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/image/bmp"
)

// photoOf is a generated picture: a gradient, with its left half marked.
func photoOf(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 60, 255}
			if x < w/8 && y < h/8 {
				c = color.RGBA{255, 0, 0, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// orientedEXIF is an EXIF segment saying how a camera was held, and where it was.
func orientedEXIF(orientation uint16) []byte {
	be := binary.BigEndian
	block := []byte("MM\x00*\x00\x00\x00\x08")
	block = be.AppendUint16(block, 2)
	for _, e := range [][2]uint16{{0x0112, orientation}, {0x0128, 2}} {
		block = be.AppendUint16(be.AppendUint16(block, e[0]), 3)
		block = be.AppendUint32(block, 1)
		block = be.AppendUint16(be.AppendUint16(block, e[1]), 0)
	}
	block = be.AppendUint32(block, 0)
	block = append(append([]byte("Exif\x00\x00"), block...), "GPSSECRET"...)
	seg := []byte{0xff, 0xe1}
	seg = be.AppendUint16(seg, uint16(len(block)+2))
	return append(seg, block...)
}

func cameraJPEG(t *testing.T, w, h int, orientation uint16) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, photoOf(w, h), &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	return append(append(data[:2:2], orientedEXIF(orientation)...), data[2:]...)
}

func sizeOf(t *testing.T, data []byte) (int, int) {
	t.Helper()
	conf, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return conf.Width, conf.Height
}

func kept(t *testing.T, store *ImageStore, data []byte) (string, []byte) {
	t.Helper()
	img, err := store.Keep(data)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := LoadImage(store.Root, img)
	if !ok || int64(len(got)) != img.Size {
		t.Fatal("what was kept didn't load")
	}
	return img.MediaType, got
}

func stripped(t *testing.T, data []byte) {
	t.Helper()
	for _, mark := range []string{"Exif", "GPSSECRET", "eXIf", "tEXt", "iTXt", "iCCP", "http://ns.adobe.com"} {
		if bytes.Contains(data, []byte(mark)) {
			t.Errorf("%q went with the picture", mark)
		}
	}
}

func TestAPhotoIsScaledToFit(t *testing.T) {
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	photo := cameraJPEG(t, 4032, 3024, 1)
	kind, got := kept(t, store, photo)
	if w, h := sizeOf(t, got); kind != "image/jpeg" || w != 1568 || h != 1176 {
		t.Fatalf("%s %dx%d", kind, w, h)
	}
	stripped(t, got)

	store.LongEdge = 800
	if w, h := sizeOfKept(t, store, photo); w != 800 || h != 600 {
		t.Errorf("with a setting of 800: %dx%d", w, h)
	}
}

func sizeOfKept(t *testing.T, store *ImageStore, data []byte) (int, int) {
	t.Helper()
	_, got := kept(t, store, data)
	return sizeOf(t, got)
}

// A phone held upright stores its pixels sideways and says so in the EXIF, which
// doesn't go with the picture, so the pixels are turned.
func TestASidewaysPhotoIsTurned(t *testing.T) {
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	for orientation, corner := range map[uint16]image.Point{1: {0, 0}, 3: {1, 1}, 6: {1, 0}, 8: {0, 1}} {
		_, got := kept(t, store, cameraJPEG(t, 640, 480, orientation))
		img, err := jpeg.Decode(bytes.NewReader(got))
		if err != nil {
			t.Fatal(err)
		}
		b := img.Bounds()
		wantW, wantH := 640, 480
		if orientation > 4 {
			wantW, wantH = 480, 640
		}
		if b.Dx() != wantW || b.Dy() != wantH {
			t.Errorf("orientation %d: %v", orientation, b)
			continue
		}
		r, g, _, _ := img.At(corner.X*(b.Dx()-11)+5, corner.Y*(b.Dy()-11)+5).RGBA()
		if r>>8 < 200 || g>>8 > 60 {
			t.Errorf("orientation %d: the marked corner isn't at %v", orientation, corner)
		}
		stripped(t, got)
	}
}

func TestASmallPictureIsNotEnlarged(t *testing.T) {
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	if w, h := sizeOfKept(t, store, cameraJPEG(t, 320, 200, 1)); w != 320 || h != 200 {
		t.Errorf("%dx%d", w, h)
	}
	if w, h := sizeOfKept(t, store, pngBytes(t, 3, 2)); w != 3 || h != 2 {
		t.Errorf("%dx%d", w, h)
	}
	if w, h := sizeOfKept(t, store, pngBytes(t, 1, maxImageSide+1)); w != 1 || h != DefaultImageLongEdge {
		t.Errorf("a sliver: %dx%d", w, h)
	}
}

// screenshot is dark strokes on white, as text is, two pixels wide.
func screenshot(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := color.RGBA{255, 255, 255, 255}
			if y%40 < 20 && x%12 < 2 {
				c = color.RGBA{0, 0, 0, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestAScreenshotStaysSharp(t *testing.T) {
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	for _, width := range []int{1200, 2880} {
		kind, got := kept(t, store, screenshot(t, width, width*5/8))
		if kind != "image/png" {
			t.Errorf("%d wide: kept as %s", width, kind)
		}
		img, _, err := image.Decode(bytes.NewReader(got))
		if err != nil {
			t.Fatal(err)
		}
		// The strokes and the ground between them are still told apart.
		low, high := uint32(0xffff), uint32(0)
		for x := range 100 {
			r, _, _, _ := img.At(x, 4).RGBA()
			low, high = min(low, r), max(high, r)
		}
		if low > 0x6000 || high < 0xf000 {
			t.Errorf("%d wide: the strokes run from %#x to %#x", width, low, high)
		}
	}
}

func TestShrinkAveragesTheAreaItStandsFor(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 3, 3))
	for i := range img.Pix {
		img.Pix[i] = 90
	}
	img.SetRGBA(0, 0, color.RGBA{180, 180, 180, 180})
	// The first pixel of two by two covers all of the marked one and, with it, one
	// and a quarter more.
	got := shrink(img, 2)
	if got.Bounds() != image.Rect(0, 0, 2, 2) || got.Pix[0] != 130 || got.Pix[got.Stride+4] != 90 {
		t.Errorf("%v %v", got.Bounds(), got.Pix)
	}
}

// bomb is a small file whose header says it holds a very large picture.
func bomb(w, h uint32) []byte {
	be := binary.BigEndian
	head := be.AppendUint32(be.AppendUint32([]byte("IHDR"), w), h)
	head = append(head, 8, 2, 0, 0, 0)
	b := be.AppendUint32([]byte("\x89PNG\r\n\x1a\n"), 13)
	return be.AppendUint32(append(b, head...), crc32.ChecksumIEEE(head))
}

func TestABombIsRefusedByItsHeader(t *testing.T) {
	for _, data := range [][]byte{bomb(100_000, 100_000), bomb(1<<31-1, 1<<31-1), bomb(9000, 8000)} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, _, err := FitImage(data, 0, t.TempDir())
		runtime.ReadMemStats(&after)
		if err == nil || !strings.Contains(err.Error(), "too large") && !strings.Contains(err.Error(), "can't be read") {
			t.Errorf("%v", err)
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
			t.Errorf("refusing it cost %d bytes", got)
		}
	}
}

// heicOf has the system write a HEIC of a picture, which only macOS can.
func heicOf(t *testing.T, jpegData []byte) []byte {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS converts HEIC")
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.jpg"), filepath.Join(dir, "out.heic")
	if err := os.WriteFile(in, jpegData, 0o600); err != nil {
		t.Fatal(err)
	}
	if said, err := exec.Command(sipsPath, "-s", "format", "heic", in, "--out", out).CombinedOutput(); err != nil {
		t.Skipf("this Mac can't write HEIC: %v: %s", err, said)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAHEICIsConverted(t *testing.T) {
	heic := heicOf(t, cameraJPEG(t, 4032, 3024, 6))
	if PictureFormat(heic) != "HEIC" {
		t.Fatalf("made %q", PictureFormat(heic))
	}
	root := t.TempDir()
	store := &ImageStore{Root: root, Session: "s"}
	kind, got := kept(t, store, heic)
	// Held upright, so it is taller than it is wide, with the marked corner of the
	// sensor's picture at the top right.
	img, err := jpeg.Decode(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); kind != "image/jpeg" || b.Dx() != 1176 || b.Dy() != 1568 {
		t.Fatalf("%s %v", kind, b)
	}
	if r, g, _, _ := img.At(1170, 5).RGBA(); r>>8 < 200 || g>>8 > 60 {
		t.Error("it is not the way up it was taken")
	}
	stripped(t, got)
	if left, _ := filepath.Glob(filepath.Join(root, "s", ".convert-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	small := heicOf(t, cameraJPEG(t, 320, 240, 1))
	if w, h := sizeOfKept(t, store, small); w != 320 || h != 240 {
		t.Errorf("a small HEIC: %dx%d", w, h)
	}
	if _, err := store.Keep(heic[:64]); err == nil {
		t.Error("the start of a HEIC was kept")
	}
}

func TestReadShowsAPhotoAndItsFactsAndLeavesItAlone(t *testing.T) {
	data := cameraJPEG(t, 4032, 3024, 1)
	dir := t.TempDir()
	path := filepath.Join(dir, "IMG_0001.jpg")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store := &ImageStore{Root: t.TempDir(), Session: "s"}
	res, err := Read{}.run(t.Context(), readInput{Path: path}, Env{Workspace: dir, Sandbox: Unconfined{}, Images: store})
	if err != nil || res.IsError || len(res.Images) != 1 {
		t.Fatalf("%v %s", err, res.Output)
	}
	for _, want := range []string{"shown below", "pixels: 4032 x 3024", "date taken"} {
		if !strings.Contains(string(res.Output), want) {
			t.Errorf("no %q in %s", want, res.Output)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, data) {
		t.Fatal("the person's file changed")
	}
}

// vp8lOf is a lossless WebP of one colour. Every code has a single symbol, so
// each pixel takes no bits and the header is the whole file.
func vp8lOf(w, h int) []byte {
	var bits []byte
	n := 0
	put := func(v, count int) {
		for i := range count {
			if n%8 == 0 {
				bits = append(bits, 0)
			}
			bits[n/8] |= byte(v>>i&1) << (n % 8)
			n++
		}
	}
	put(w-1, 14)
	put(h-1, 14)
	put(0, 1+3)                                         // no alpha, version 0
	put(0, 3)                                           // no transform, no colour cache, one group of codes
	for _, symbol := range []int{90, 200, 40, 255, 0} { // green, red, blue, alpha, distance
		put(1, 1) // a simple code
		put(0, 1) // of one symbol
		put(1, 1) // eight bits long
		put(symbol, 8)
	}
	chunk := append([]byte{0x2f}, bits...)
	size := len(chunk)
	if size%2 == 1 {
		chunk = append(chunk, 0)
	}
	le := binary.LittleEndian
	out := le.AppendUint32([]byte("RIFF"), uint32(12+len(chunk)))
	out = le.AppendUint32(append(out, "WEBPVP8L"...), uint32(size))
	return append(out, chunk...)
}

// sipsMade is a picture the system wrote in another format, which only macOS can.
func sipsMade(t *testing.T, format string, from []byte) []byte {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS writes and converts " + format)
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.jpg"), filepath.Join(dir, "out."+format)
	if err := os.WriteFile(in, from, 0o600); err != nil {
		t.Fatal(err)
	}
	said, err := exec.Command(sipsPath, "-s", "format", format, in, "--out", out).CombinedOutput()
	if err != nil {
		t.Skipf("this Mac can't write %s: %v: %s", format, err, said)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Skipf("this Mac can't write %s: %s", format, said)
	}
	return data
}

// Whatever a picture arrives as, what is sent is a new JPEG or PNG of the right
// size, never the file's own bytes.
func TestEveryFormatIsScaled(t *testing.T) {
	photo := cameraJPEG(t, 4032, 3024, 1)
	pic := photoOf(4032, 3024)
	encode := func(f func(*bytes.Buffer) error) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			var b bytes.Buffer
			if err := f(&b); err != nil {
				t.Fatal(err)
			}
			return b.Bytes()
		}
	}
	sips := func(format string) func(*testing.T) []byte {
		return func(t *testing.T) []byte { return sipsMade(t, format, photo) }
	}
	for _, c := range []struct {
		format string
		make   func(*testing.T) []byte
	}{
		{"JPEG", func(*testing.T) []byte { return photo }},
		{"PNG", encode(func(b *bytes.Buffer) error { return png.Encode(b, pic) })},
		{"GIF", encode(func(b *bytes.Buffer) error { return gif.Encode(b, pic, nil) })},
		{"BMP", encode(func(b *bytes.Buffer) error { return bmp.Encode(b, pic) })},
		{"WebP", func(*testing.T) []byte { return vp8lOf(4032, 3024) }},
		{"HEIC", sips("heic")},
		{"TIFF", sips("tiff")},
		{"PSD", sips("psd")},
		{"JPEG 2000", sips("jp2")},
	} {
		t.Run(c.format, func(t *testing.T) {
			data := c.make(t)
			if got := PictureFormat(data); got != c.format {
				t.Fatalf("made %q", got)
			}
			kind, got := kept(t, &ImageStore{Root: t.TempDir(), Session: "s"}, data)
			if w, h := sizeOf(t, got); w != 1568 || h != 1176 {
				t.Errorf("%dx%d", w, h)
			}
			if kind != "image/jpeg" && kind != "image/png" || len(got) > MaxImageBytes || bytes.Equal(got, data) {
				t.Errorf("sent as %s, %d bytes", kind, len(got))
			}
			stripped(t, got)
		})
	}
	// An icon is never large, so it is only rewritten.
	t.Run("ICO", func(t *testing.T) {
		data := sipsMade(t, "ico", cameraJPEG(t, 64, 64, 1))
		kind, got := kept(t, &ImageStore{Root: t.TempDir(), Session: "s"}, data)
		if w, h := sizeOf(t, got); PictureFormat(data) != "ICO" || w != 64 || h != 64 || kind == "image/x-icon" {
			t.Errorf("%s %dx%d", kind, w, h)
		}
	})
}

// Text that starts as a picture's header does is still text.
func TestTextIsNotAPicture(t *testing.T) {
	for _, text := range []string{"BM sales, first quarter, by region and month\n", "BMW\n", "8BPS is a file type\n"} {
		if got := PictureFormat([]byte(text)); got != "" {
			t.Errorf("%q is %s", text, got)
		}
	}
}

func TestABlackConversionIsNotShown(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 300))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255 // opaque black
	}
	encode := func() []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	if !blank(encode()) {
		t.Error("a black picture was not called blank")
	}
	for y := 100; y < 300; y++ { // blue water below a pale sky
		for x := 0; x < 200; x++ {
			img.SetRGBA(x, y, color.RGBA{30, 100, 220, 255})
		}
	}
	if blank(encode()) {
		t.Error("a picture of blue water was called blank")
	}
}

func TestAHEICKeepsItsColoursThroughTheConversion(t *testing.T) {
	data, _, err := FitImage(heicOf(t, cameraJPEG(t, 3024, 4032, 1)), 0, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if blank(data) {
		t.Fatal("a HEIC came out blank")
	}
}
