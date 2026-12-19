package artifacts

import (
	"bytes"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// attachPicture sends data as a person's attached file and claims it for a session.
func attachPicture(t *testing.T, name string, data []byte) (Attached, string) {
	t.Helper()
	s, _ := open(t, DefaultLimits())
	target := Target{Images: true}
	started, err := s.Begin(alice, "k", name, int64(len(data)), "", target)
	if err != nil {
		t.Fatal(err)
	}
	for offset := 0; offset < len(data); {
		n := min(s.limits.MaxChunkBytes, len(data)-offset)
		if _, err := s.Write(alice, started.ID, int64(offset), data[offset:offset+n]); err != nil {
			t.Fatal(err)
		}
		offset += n
	}
	a, err := s.Finish(alice, started.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Claim(alice, "ses_a", []event.ArtifactID{a.ID}, target)
	if err != nil {
		t.Fatal(err)
	}
	return got[0], s.root
}

func largePhoto(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 4032, 3024)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// colourPhoto is a picture with something in it: a Mac that turns a photo
// all black is refused, so a test of HEIC needs a photo that is not black.
func colourPhoto(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4032, 3024))
	for y := 0; y < 3024; y++ {
		for x := 0; x < 4032; x++ {
			img.Pix[y*img.Stride+x*4] = uint8(x * 255 / 4032)
			img.Pix[y*img.Stride+x*4+1] = uint8(y * 255 / 3024)
			img.Pix[y*img.Stride+x*4+2] = 128
			img.Pix[y*img.Stride+x*4+3] = 255
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func shownAt(t *testing.T, root string, a Attached) image.Config {
	t.Helper()
	if a.Image == nil {
		t.Fatal("no picture for the model")
	}
	data, ok := tools.LoadImage(root, *a.Image)
	if !ok {
		t.Fatal("it didn't load")
	}
	conf, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return conf
}

// The model is shown a scaled copy, and the file it can read is as it was sent.
func TestAnAttachedPhotoIsScaledOnTheCopy(t *testing.T) {
	data := largePhoto(t)
	got, root := attachPicture(t, "IMG_0001.jpg", data)
	if conf := shownAt(t, root, got); conf.Width != 1568 || conf.Height != 1176 {
		t.Errorf("%dx%d", conf.Width, conf.Height)
	}
	if on, err := os.ReadFile(got.Path); err != nil || !bytes.Equal(on, data) {
		t.Fatal("the attached file changed")
	}
}

func TestAnAttachedHEICIsShown(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("only macOS converts HEIC")
	}
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.jpg"), filepath.Join(dir, "out.heic")
	if err := os.WriteFile(in, colourPhoto(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if said, err := exec.Command("/usr/bin/sips", "-s", "format", "heic", in, "--out", out).CombinedOutput(); err != nil {
		t.Skipf("this Mac can't write HEIC: %v: %s", err, said)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got, root := attachPicture(t, "IMG_0002.HEIC", data)
	if got.Artifact.MediaType != "image/heic" {
		t.Errorf("media type %q", got.Artifact.MediaType)
	}
	if conf := shownAt(t, root, got); conf.Width != 1568 {
		t.Errorf("%dx%d", conf.Width, conf.Height)
	}
}
