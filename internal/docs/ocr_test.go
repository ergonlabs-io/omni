package docs_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// A local OCR model counts as installed only with its command and its weights:
// a command alone would fetch them. Nothing is downloaded: the command is a
// script and the weights an empty file.
func TestDetectOCR(t *testing.T) {
	home := t.TempDir()
	bin := t.TempDir()
	paths := map[string]string{}
	look := func(name string) (string, error) {
		if p, ok := paths[name]; ok {
			return p, nil
		}
		return "", os.ErrNotExist
	}
	probe := docs.OCRProbe{Home: home, LookPath: look, Getenv: func(string) string { return "" }}
	if got := docs.DetectOCR(probe); got != nil {
		t.Fatalf("found %s with nothing installed", got.Name())
	}
	paths["docling"] = filepath.Join(bin, "docling")
	if got := docs.DetectOCR(probe); got != nil {
		t.Fatalf("found %s with no weights", got.Name())
	}
	paths["paddleocr"] = filepath.Join(bin, "paddleocr")
	if err := os.MkdirAll(filepath.Join(home, ".paddlex", "official_models", "PaddleOCR-VL-0.9B"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := docs.DetectOCR(probe); got == nil || got.Name() != "PaddleOCR-VL" {
		t.Fatalf("found %v", got)
	}
	snap := filepath.Join(home, ".cache", "huggingface", "hub", "models--ibm-granite--granite-docling-258M", "snapshots", "abc")
	if err := os.MkdirAll(snap, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := docs.DetectOCR(probe); got == nil || got.Name() != "Granite-Docling-258M" {
		t.Fatalf("Granite-Docling isn't first: %v", got)
	}
	// HF_HOME moves the cache.
	probe.Getenv = func(k string) string {
		if k == "HF_HOME" {
			return filepath.Join(home, "elsewhere")
		}
		return ""
	}
	if got := docs.DetectOCR(probe); got == nil || got.Name() != "PaddleOCR-VL" {
		t.Fatalf("with HF_HOME elsewhere: %v", got)
	}
}

// The installed model runs as a command, offline, and what it wrote is what it
// read. The model here is a script that writes a fixed reading.
func TestLocalOCRRunsItsCommand(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
[ "$HF_HUB_OFFLINE" = 1 ] || { echo online >&2; exit 3; }
out=; pic=
while [ $# -gt 0 ]; do
  case "$1" in --output) out=$2; shift;; --*) [ "$1" = --to ] || [ "$1" = --pipeline ] || [ "$1" = --vlm-model ] && shift;; *) pic=$1;; esac
  shift
done
[ -f "$pic" ] || exit 4
echo "noise on stdout"
printf 'INVOICE 2291\nPAID IN FULL\n' > "$out/page.md"
`
	if err := os.WriteFile(filepath.Join(bin, "docling"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(home, ".cache", "huggingface", "hub", "models--ibm-granite--granite-docling-258M", "snapshots", "abc")
	if err := os.MkdirAll(snap, 0o755); err != nil {
		t.Fatal(err)
	}
	ocr := docs.DetectOCR(docs.OCRProbe{Home: home, LookPath: func(n string) (string, error) { return filepath.Join(bin, n), nil }, Getenv: func(string) string { return "" }})
	if ocr == nil {
		t.Fatal("not found")
	}
	dir := t.TempDir()
	pic := filepath.Join(dir, "page 0001.png")
	if err := os.WriteFile(pic, pngOf(t, 4, 4, false), 0o644); err != nil {
		t.Fatal(err)
	}
	text, err := ocr.Read(context.Background(), tools.Env{Sandbox: tools.Unconfined{}}, pic)
	if err != nil || text != "INVOICE 2291\nPAID IN FULL\n" {
		t.Fatalf("read %q %v", text, err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "read-*")); len(left) != 0 {
		t.Fatalf("left %q", left)
	}
	if _, err := ocr.Read(context.Background(), tools.Env{Sandbox: tools.Unconfined{}}, filepath.Join(dir, "missing.png")); err == nil || !strings.Contains(err.Error(), "exited 4") {
		t.Fatalf("a failed reading: %v", err)
	}
	if _, err := ocr.Read(context.Background(), tools.Env{}, pic); err == nil {
		t.Fatal("ran with no sandbox")
	}
}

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
