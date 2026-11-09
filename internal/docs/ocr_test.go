package docs_test

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func pngOf(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for y := range h {
		for x := range w {
			c := color.RGBA{200, 200, 200, 255}
			if noisy {
				c = color.RGBA{uint8(r.IntN(256)), uint8(r.IntN(256)), uint8(r.IntN(256)), 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A page's picture that is too big for a provider is sent as a smaller JPEG; one
// that fits goes as the worker drew it.
func TestFitImage(t *testing.T) {
	small := pngOf(t, 100, 100, false)
	if got, err := docs.FitImage(small); err != nil || !bytes.Equal(got, small) {
		t.Fatalf("a picture that fits was changed: %v", err)
	}
	big := pngOf(t, 1600, 1600, true)
	if len(big) <= tools.MaxImageBytes {
		t.Fatalf("the big picture is only %d bytes", len(big))
	}
	got, err := docs.FitImage(big)
	if err != nil {
		t.Fatal(err)
	}
	kind, err := tools.CheckImage(got)
	if err != nil || kind != "image/jpeg" {
		t.Fatalf("%s %v", kind, err)
	}
}
