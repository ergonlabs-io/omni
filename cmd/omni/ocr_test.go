package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
)

// Fetching names the model, its licence, where it comes from and its size
// before anything is fetched; it fetches only with local OCR on and a yes; and a
// file that isn't the one pinned is refused. Nothing real is downloaded: the
// server is a fake, whose files can't match TeleOCR's pins.
func TestOCRFetchAsksAndChecks(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte("not the model"))
	}))
	defer srv.Close()
	probe := docs.OCRProbe{OmniHome: t.TempDir()}
	o := docs.FetchOptions{BaseURL: srv.URL, Client: srv.Client()}
	run := func(on, yes bool) (int, string, string) {
		var out, errOut bytes.Buffer
		code := ocrFetch(context.Background(), strings.NewReader("y\n"), &out, &errOut, probe, on, yes, o)
		return code, out.String(), errOut.String()
	}

	if code, out, errOut := run(false, true); code != exitConfig || out != "" || !strings.Contains(errOut, "native.local_ocr = true") || hits.Load() != 0 {
		t.Fatalf("off: %d %q %q, %d fetches", code, out, errOut, hits.Load())
	}
	// No terminal to ask at, and no --yes: it says what it would fetch, and doesn't.
	code, out, errOut := run(true, false)
	for _, w := range []string{"TeleOCR", "licence Apache-2.0", "huggingface.co/nandraj/NaviDC-OCR-GGUF at revision 53dcb6bf", "NaviDC-OCR-Q4_K_M.gguf  484 MB", "NaviDC-OCR-mmproj-q8_0.gguf  842 MB", "1.33 GB in all"} {
		if !strings.Contains(out, w) {
			t.Errorf("description lacks %q:\n%s", w, out)
		}
	}
	if code != exitUsage || !strings.Contains(errOut, "nothing was fetched") || hits.Load() != 0 {
		t.Fatalf("unasked: %d %q, %d fetches", code, errOut, hits.Load())
	}
	code, _, errOut = run(true, true)
	if code != exitUnavailable || !strings.Contains(errOut, "refused") || hits.Load() == 0 {
		t.Fatalf("a wrong file: %d %q, %d fetches", code, errOut, hits.Load())
	}
	dir := docs.OCRModelDir(probe.OmniHome)
	if left, _ := filepath.Glob(filepath.Join(dir, "*")); len(left) != 0 {
		t.Fatalf("kept %q", left)
	}
}

func TestOCRStatusSaysWhatIsMissing(t *testing.T) {
	t.Parallel()
	probe := docs.OCRProbe{OmniHome: t.TempDir(), Home: t.TempDir(), LookPath: func(string) (string, error) { return "", os.ErrNotExist }}
	var out bytes.Buffer
	if code := ocrStatus(context.Background(), &out, probe, false); code != exitOK {
		t.Fatal(code)
	}
	for _, w := range []string{"Local OCR is off", "native.local_ocr = true", "TeleOCR's files aren't here", "omni ocr fetch", "No llama-server is installed"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("status lacks %q:\n%s", w, out.String())
		}
	}
	for gpu, want := range map[bool]string{false: "It runs on the CPU", true: "It may use the GPU (native.local_ocr_gpu"} {
		probe.GPU = gpu
		out.Reset()
		ocrStatus(context.Background(), &out, probe, true)
		if !strings.Contains(out.String(), want) {
			t.Errorf("GPU %t: status lacks %q:\n%s", gpu, want, out.String())
		}
	}
}

func TestOCRIsASubcommand(t *testing.T) {
	t.Parallel()
	inv, err := ParseArgs([]string{"ocr", "fetch", "--yes"})
	if err != nil || inv.Subcommand != "ocr" || inv.Agent != "" || len(inv.SubcommandArgs) != 2 {
		t.Fatalf("%+v %v", inv, err)
	}
}
