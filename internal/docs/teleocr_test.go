package docs_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The fake llama-server is this test binary, run as the server is: in its
// sandbox, on its socket, with the flags omni gives the real one. No model is
// downloaded or run: the model's files are sparse files of the pinned sizes.

const fakeLlamaFlag = "--fake-llama"

func fakeLlamaMode(args []string) (string, bool) {
	i := slices.Index(args, fakeLlamaFlag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

// fakeLayout is the layout the fake gives every page: a small title, a text
// block, a table, a picture, a block too small to read and a line that isn't
// a block.
const fakeLayout = "<box:0 0 20 20><label:title><0>\n" +
	"<box:100 100 900 100 900 300 100 300><label:text><0>\n" +
	"<box:100 400 900 600><label:table><0>\n" +
	"<box:0 700 500 900><label:image><0>\n" +
	"<box:10 950 11 951><label:text><0>\n" +
	"not a block\n"

func fakeLlama(mode string, args []string) int {
	flag := func(name string) string {
		if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	for name, want := range map[string]string{"--cache-ram": "0", "-c": "4096", "-np": "1"} {
		if flag(name) != want {
			fmt.Fprintf(os.Stderr, "fake: %s is %q, not %q\n", name, flag(name), want)
			return 2
		}
	}
	for _, f := range []string{flag("-m"), flag("--mmproj")} {
		fh, err := os.Open(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake: can't read the model:", err)
			return 3
		}
		fh.Close()
	}
	// On the CPU nothing goes on the GPU, the picture reader included; on the
	// GPU everything does.
	gpu := flag("-ngl") == "999"
	switch {
	case flag("-ngl") == "0" && flag("--device") == "none" && slices.Contains(args, "--no-mmproj-offload"):
	case gpu && flag("--device") == "" && !slices.Contains(args, "--no-mmproj-offload"):
	default:
		fmt.Fprintf(os.Stderr, "fake: -ngl %q with %v\n", flag("-ngl"), args)
		return 2
	}
	if mode == "cpuonly" && gpu {
		fmt.Fprintln(os.Stderr, "ggml_metal_init: error: failed to create command queue")
		return 1
	}
	if mode == "badload" {
		fmt.Fprintln(os.Stderr, "llama_model_load: error loading model: check_tensor_dims: tensor 'blk.0.attn_q.weight' has wrong shape; expected  1024,  1024, got  1024,  2048,     1,     1")
		return 1
	}
	sock := flag("--host")
	os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake: listen:", err)
		return 4
	}
	start := time.Now()
	var hog [][]byte
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if time.Since(start) < 200*time.Millisecond {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if mode == "hog" {
			for range 40 {
				b := make([]byte, 10<<20)
				for i := 0; i < len(b); i += 4096 {
					b[i] = 1
				}
				hog = append(hog, b)
			}
			// sleep: the fake server holds the request for the whole test, with 400 MB resident, as the point of the hog
			time.Sleep(30 * time.Second)
		}
		var req struct {
			Messages []struct {
				Content []struct {
					Type     string `json:"type"`
					Text     string `json:"text"`
					ImageURL struct {
						URL string `json:"url"`
					} `json:"image_url"`
				} `json:"content"`
			} `json:"messages"`
			Temperature      float64 `json:"temperature"`
			TopP             float64 `json:"top_p"`
			PresencePenalty  float64 `json:"presence_penalty"`
			FrequencyPenalty float64 `json:"frequency_penalty"`
		}
		bad := func(why string) { http.Error(w, why, http.StatusBadRequest) }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 1 || len(req.Messages[0].Content) != 2 {
			bad("request")
			return
		}
		c := req.Messages[0].Content
		data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(c[0].ImageURL.URL, "data:image/png;base64,"))
		if err != nil {
			bad("image")
			return
		}
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			bad("png")
			return
		}
		freq := 0.05
		if strings.Contains(c[1].Text, "table") {
			freq = 0.005
		}
		if req.Temperature != 0 || req.TopP != 0.01 || req.PresencePenalty != 1.0 || req.FrequencyPenalty != freq {
			bad("sampling")
			return
		}
		size := img.Bounds().Size()
		var answer string
		switch c[1].Text {
		case "\nAnalyze the image layout.":
			if size.X != 1036 || size.Y != 1036 {
				bad("layout picture is not 1036 square")
				return
			}
			answer = fakeLayout
		case "\nPlease output the text content from the image.":
			answer = fmt.Sprintf("TEXT %dx%d", size.X, size.Y)
		case "\nThis is the image of a table. Please output the table in OTSL format.":
			answer = "<otsl><fcel>A<fcel>B<nl><fcel>1<ecel><nl></otsl>"
		default:
			bad("prompt")
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": answer}}}})
	})
	http.Serve(l, mux)
	return 0
}

// ocrHome is a home and an omni home with TeleOCR's files, as sparse files,
// checked, and the fake server linked beside them.
func ocrHome(t *testing.T, mode string) docs.OCRProbe {
	t.Helper()
	home := t.TempDir()
	// A Unix socket's path has to be short: the server's is under TMPDIR, and
	// this keeps omni's home short too.
	omniHome, err := os.MkdirTemp("", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(omniHome) })
	dir := docs.OCRModelDir(omniHome)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range docs.TeleOCR.Files {
		fh, err := os.Create(filepath.Join(dir, f.Name))
		if err != nil {
			t.Fatal(err)
		}
		if err := fh.Truncate(f.Size); err != nil {
			t.Fatal(err)
		}
		fh.Close()
	}
	docs.StampOCRFiles(t, dir)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(dir, docs.ServerName)); err != nil {
		t.Fatal(err)
	}
	p := docs.OCRProbe{
		Home: home, OmniHome: omniHome, Idle: 400 * time.Millisecond, Args: []string{fakeLlamaFlag, mode},
		LookPath: func(string) (string, error) { return "", errors.New("not on PATH") },
	}
	t.Cleanup(func() { docs.StopOCR(p) })
	return p
}

// pagePNG is a page's picture, as the worker draws one.
func pagePNG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{255, 255, 255, 255})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "page-0001.png")
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func needOCRSandbox(t *testing.T, err error) {
	t.Helper()
	var down *docs.OCRDown
	if errors.As(err, &down) && strings.Contains(down.Reason, "can't run TeleOCR in a sandbox") {
		t.Skip(down.Reason)
	}
}

// TeleOCR reads a page in two steps: the layout from the page at 1036×1036,
// then each block cropped from the page as drawn, a table as OTSL, with the
// model's own sampling; pictures, and blocks too small to hold anything, are
// skipped. The server comes up for a page and goes once idle.
func TestTeleOCRReadsInTwoSteps(t *testing.T) {
	p := ocrHome(t, "ok")
	ocr, why := docs.DetectOCR(p)
	if ocr == nil {
		t.Fatalf("not found: %s", why)
	}
	if ocr.Name() != "TeleOCR" {
		t.Fatalf("name %q", ocr.Name())
	}
	pic := pagePNG(t, 400, 600)
	text, err := ocr.Read(context.Background(), tools.Env{}, pic)
	needOCRSandbox(t, err)
	if err != nil {
		t.Fatal(err)
	}
	// The title, 9×13 on the page, is enlarged to the 28 the encoder takes.
	want := "TEXT 29x41\nTEXT 321x121\n| A | B |\n| 1 |  |"
	if text != want {
		t.Fatalf("read %q, want %q", text, want)
	}
	if !docs.OCRLoaded(p) {
		t.Fatal("unloaded straight after a page")
	}
	deadline := time.Now().Add(10 * time.Second)
	for docs.OCRLoaded(p) && time.Now().Before(deadline) {
		// sleep: poll interval of a deadline-bounded poll for the idle unload; no event announces it
		time.Sleep(50 * time.Millisecond)
	}
	if docs.OCRLoaded(p) {
		t.Fatal("still loaded when idle")
	}
	// Loaded again for the next page.
	if text, err := ocr.Read(context.Background(), tools.Env{}, pic); err != nil || text != want {
		t.Fatalf("after unloading: %q %v", text, err)
	}
}

// A llama-server that can't load the model, as stock llama.cpp can't load
// TeleOCR today, is found out by loading it, and said plainly. Until it is
// rebuilt it isn't tried again.
func TestTeleOCRThatCantLoadSaysWhy(t *testing.T) {
	p := ocrHome(t, "badload")
	if ocr, why := docs.DetectOCR(p); ocr == nil {
		t.Fatalf("not found before the probe: %s", why)
	}
	err := docs.ProbeOCR(context.Background(), p)
	needOCRSandbox(t, err)
	var down *docs.OCRDown
	if !errors.As(err, &down) || !strings.Contains(down.Reason, "can't load TeleOCR") || !strings.Contains(down.Reason, "src/models/qwen2vl.cpp") {
		t.Fatalf("probe %v", err)
	}
	ocr, why := docs.DetectOCR(p)
	if ocr != nil || why != down.Reason {
		t.Fatalf("found after a failed load: %v %q", ocr, why)
	}
}

// With the GPU let in, the model goes on it. A server that can't load it so
// is said plainly, and isn't held against it on the CPU: turning the GPU off
// tries again, and a server started either way goes once the setting changes.
func TestTeleOCROnTheGPUOnlyWhenLetIn(t *testing.T) {
	p := ocrHome(t, "ok")
	p.GPU = true
	ocr, why := docs.DetectOCR(p)
	if ocr == nil {
		t.Fatal(why)
	}
	pic := pagePNG(t, 400, 600)
	_, err := ocr.Read(context.Background(), tools.Env{}, pic)
	needOCRSandbox(t, err)
	if err != nil {
		t.Fatal(err)
	}
	if !docs.OCRLoaded(p) {
		t.Fatal("not loaded")
	}
	p.GPU = false
	if docs.OCRLoaded(p) {
		t.Fatal("the GPU's server kept after the GPU was turned off")
	}
	if ocr, why = docs.DetectOCR(p); ocr == nil {
		t.Fatal(why)
	}
	if _, err := ocr.Read(context.Background(), tools.Env{}, pic); err != nil {
		t.Fatal(err)
	}

	p = ocrHome(t, "cpuonly")
	p.GPU = true
	err = docs.ProbeOCR(context.Background(), p)
	var down *docs.OCRDown
	if !errors.As(err, &down) || !strings.Contains(down.Reason, "failed to create command queue") {
		t.Fatalf("probe on the GPU: %v", err)
	}
	if ocr, _ := docs.DetectOCR(p); ocr != nil {
		t.Fatal("found on the GPU after a failed load")
	}
	p.GPU = false
	ocr, why = docs.DetectOCR(p)
	if ocr == nil {
		t.Fatalf("a failed load on the GPU held against the CPU: %s", why)
	}
	if _, err := ocr.Read(context.Background(), tools.Env{}, pic); err != nil {
		t.Fatal(err)
	}
}

// The server's memory comes out of the daemon's document budget: it waits while
// document calls hold it, and gives it back when it unloads, idle or killed.
func TestTeleOCRReservesItsMemoryFirst(t *testing.T) {
	const memory = 150 << 20
	stage := docs.NewStage(documentengine.Bundle{}, t.TempDir())
	docs.SetMemoryBudget(stage, memory)
	free := func() bool {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		release, err := stage.ReserveMemory(ctx, memory)
		if err != nil {
			return false
		}
		release()
		return true
	}
	held, err := stage.ReserveMemory(context.Background(), memory)
	if err != nil {
		t.Fatal(err)
	}

	p := ocrHome(t, "ok")
	p.MaxMemory, p.Reserve = memory, stage.ReserveMemory
	ocr, why := docs.DetectOCR(p)
	if ocr == nil {
		t.Fatal(why)
	}
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := ocr.Read(context.Background(), tools.Env{}, pagePNG(t, 400, 600))
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("read while the budget was held: %q %v", r.text, r.err)
	case <-time.After(time.Second):
	}
	// (Asking whether it is loaded would wait on the page, which holds the
	// runner while it waits for memory.)
	held()
	r := <-done
	needOCRSandbox(t, r.err)
	if r.err != nil || !strings.Contains(r.text, "TEXT") {
		t.Fatalf("after the budget was given back: %q %v", r.text, r.err)
	}
	if !docs.OCRLoaded(p) {
		t.Fatal("not loaded")
	}
	deadline := time.Now().Add(10 * time.Second)
	for docs.OCRLoaded(p) && time.Now().Before(deadline) {
		// sleep: poll interval of a deadline-bounded poll for the idle unload; no event announces it
		time.Sleep(50 * time.Millisecond)
	}
	if !free() {
		t.Fatal("still held once unloaded")
	}

	// Killed past its cap, it gives its share back too.
	p = ocrHome(t, "hog")
	p.MaxMemory, p.Reserve = memory, stage.ReserveMemory
	if ocr, why = docs.DetectOCR(p); ocr == nil {
		t.Fatal(why)
	}
	var down *docs.OCRDown
	if _, err := ocr.Read(context.Background(), tools.Env{}, pagePNG(t, 100, 100)); !errors.As(err, &down) {
		t.Fatalf("read %v", err)
	}
	if !free() {
		t.Fatal("still held once killed")
	}
	// And one that can't load gives it back at once.
	p = ocrHome(t, "badload")
	p.MaxMemory, p.Reserve = memory, stage.ReserveMemory
	if err := docs.ProbeOCR(context.Background(), p); !errors.As(err, &down) {
		t.Fatalf("probe %v", err)
	}
	if !free() {
		t.Fatal("still held after a failed load")
	}
}

// Past its memory cap the server is killed, and says so: the pages it didn't
// read go on to the session's model.
func TestTeleOCRPastItsMemoryIsKilled(t *testing.T) {
	p := ocrHome(t, "hog")
	p.MaxMemory = 150 << 20
	ocr, why := docs.DetectOCR(p)
	if ocr == nil {
		t.Fatal(why)
	}
	start := time.Now()
	_, err := ocr.Read(context.Background(), tools.Env{}, pagePNG(t, 100, 100))
	needOCRSandbox(t, err)
	var down *docs.OCRDown
	if !errors.As(err, &down) || !strings.Contains(down.Reason, "needed more than 150 MiB of memory") {
		t.Fatalf("read %v", err)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("took %s to stop", time.Since(start))
	}
	if docs.OCRLoaded(p) {
		t.Fatal("still loaded")
	}
}

// TeleOCR counts as there only with its files, as fetched and checked, and a
// llama-server; each lack is said in words the agent can pass on.
func TestDetectOCRNeedsFilesAndServer(t *testing.T) {
	p := ocrHome(t, "ok")
	dir := docs.OCRModelDir(p.OmniHome)
	os.Remove(filepath.Join(dir, docs.ServerName))
	if ocr, why := docs.DetectOCR(p); ocr != nil || !strings.Contains(why, "no llama-server is installed") {
		t.Fatalf("with no server: %v %q", ocr, why)
	}
	exe, _ := os.Executable()
	p.LookPath = func(name string) (string, error) {
		if name == docs.ServerName {
			return exe, nil
		}
		return "", errors.New("no")
	}
	if ocr, why := docs.DetectOCR(p); ocr == nil {
		t.Fatalf("on PATH: %q", why)
	}
	// A file changed since it was checked isn't the one pinned, as far as omni knows.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, docs.TeleOCR.Files[1].Name), later, later); err != nil {
		t.Fatal(err)
	}
	if ocr, why := docs.DetectOCR(p); ocr != nil || !strings.Contains(why, "omni ocr fetch") {
		t.Fatalf("with a changed file: %v %q", ocr, why)
	}
	if got := docs.TeleOCR.Missing(dir); !slices.Equal(got, []string{docs.TeleOCR.Files[1].Name}) {
		t.Fatalf("missing %q", got)
	}
}

// TeleOCR's pins are the ones its figures were measured with.
func TestTeleOCRIsPinned(t *testing.T) {
	m := docs.TeleOCR
	if m.Licence != "Apache-2.0" || m.Size() != 1_326_410_912 || len(m.Revision) != 40 {
		t.Fatalf("%+v", m)
	}
	d := m.Describe("/x")
	for _, w := range []string{"TeleOCR", "Apache-2.0", "huggingface.co/nandraj/NaviDC-OCR-GGUF at revision 53dcb6bf", "484 MB", "842 MB", "1.33 GB in all"} {
		if !strings.Contains(d, w) {
			t.Errorf("description lacks %q:\n%s", w, d)
		}
	}
	if u := m.URL("https://huggingface.co", m.Files[0]); u != "https://huggingface.co/nandraj/NaviDC-OCR-GGUF/resolve/53dcb6bfd439ccd0f552e6667592f0653270f9c4/NaviDC-OCR-Q4_K_M.gguf" {
		t.Fatal(u)
	}
}

// Fetching keeps a file only if its hash is the one pinned, keeps one already
// there that is, and never leaves a part of one.
func TestFetchKeepsOnlyThePinnedFiles(t *testing.T) {
	good := map[string][]byte{"weights.gguf": []byte("weights"), "proj.gguf": []byte("projector")}
	pin := func(name string, data []byte) docs.ModelFile {
		sum := sha256.Sum256(data)
		return docs.ModelFile{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	}
	model := docs.OCRModel{Name: "Fake", Licence: "Apache-2.0", Repo: "someone/fake", Revision: strings.Repeat("ab", 20),
		Files: []docs.ModelFile{pin("weights.gguf", good["weights.gguf"]), pin("proj.gguf", good["proj.gguf"])}}
	serve := map[string][]byte{"weights.gguf": good["weights.gguf"], "proj.gguf": []byte("projectoR")}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		name := filepath.Base(r.URL.Path)
		if !strings.HasPrefix(r.URL.Path, "/someone/fake/resolve/"+model.Revision+"/") {
			http.NotFound(w, r)
			return
		}
		w.Write(serve[name])
	}))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "m")
	o := docs.FetchOptions{BaseURL: srv.URL, Client: srv.Client()}

	err := model.Fetch(context.Background(), dir, o)
	if !errors.Is(err, docs.ErrHashMismatch) || !strings.Contains(err.Error(), "proj.gguf") {
		t.Fatalf("a file that isn't the one pinned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "proj.gguf")); err == nil {
		t.Fatal("kept a file that isn't the one pinned")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.part")); len(left) != 0 {
		t.Fatalf("left %q", left)
	}
	if got := model.Missing(dir); len(got) != 2 {
		t.Fatalf("missing %q after a failed fetch", got)
	}

	serve["proj.gguf"] = append(good["proj.gguf"], "and more"...)
	if err := model.Fetch(context.Background(), dir, o); err == nil || !strings.Contains(err.Error(), "not the 9 pinned") {
		t.Fatalf("a file too long: %v", err)
	}

	serve["proj.gguf"] = good["proj.gguf"]
	hits.Store(0)
	if err := model.Fetch(context.Background(), dir, o); err != nil {
		t.Fatal(err)
	}
	// The weights were already there, and are the ones pinned.
	if hits.Load() != 1 {
		t.Fatalf("%d fetches", hits.Load())
	}
	if got := model.Missing(dir); len(got) != 0 {
		t.Fatalf("missing %q", got)
	}
	// One a person changes is fetched again.
	os.WriteFile(filepath.Join(dir, "weights.gguf"), []byte("WEIGHTS"), 0o600)
	hits.Store(0)
	if err := model.Fetch(context.Background(), dir, o); err != nil || hits.Load() != 1 {
		t.Fatalf("%v, %d fetches", err, hits.Load())
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "weights.gguf")); string(data) != "weights" {
		t.Fatalf("weights %q", data)
	}
}

func TestTeleOCRParts(t *testing.T) {
	if got := docs.LayoutLabels(fakeLayout + "<box:1 2 3><label:text><0>\n<box:1 2 3 4000><label:text><0>\n"); !slices.Equal(got, []string{"title", "text", "table", "image", "text"}) {
		t.Fatalf("labels %q", got)
	}
	for in, want := range map[string]string{
		"<otsl><fcel>Name<fcel>Total<nl><fcel>Ann<fcel>3<nl><ecel><lcel><nl></otsl>": "| Name | Total |\n| Ann | 3 |\n|  |  |",
		"<ched>Year<ched>Sales<nl><fcel>2026<fcel>12<nl>":                            "| Year | Sales |\n| 2026 | 12 |",
		"Just words": "Just words",
	} {
		if got := docs.OTSLRows(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	src := image.NewRGBA(image.Rect(0, 0, 300, 50))
	for i := range src.Pix {
		src.Pix[i] = 180
	}
	for _, size := range [][2]int{{1036, 1036}, {10, 10}, {29, 41}} {
		out := docs.Resize(src, size[0], size[1])
		if out.Bounds().Dx() != size[0] || out.Bounds().Dy() != size[1] {
			t.Fatalf("resized to %v", out.Bounds())
		}
		for i, v := range out.Pix {
			if v != 180 {
				t.Fatalf("%v: pixel byte %d is %d: a flat picture didn't stay flat", size, i, v)
			}
		}
	}
	if got := docs.LoadFailure("/x/llama-server", "loading\nerror: unknown argument: --cache-ram\n"); !strings.Contains(got, "too old") {
		t.Error(got)
	}
	if got := docs.LoadFailure("/x/llama-server", "loading\nout of cheese\n"); !strings.HasSuffix(got, "stopped while loading TeleOCR: out of cheese") {
		t.Error(got)
	}
}
