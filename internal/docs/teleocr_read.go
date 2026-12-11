package docs

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// TeleOCR reads a page in two steps, as its own client does and as it was
// measured. One prompt for a whole page loses most of it: the model starts
// writing layout part way through.
//
//  1. The page, resized to 1036×1036, is asked for its layout: one block a
//     line, as <box:x1 y1 x2 y2 …><label:L><angle>, on a 0–1000 grid.
//  2. Each block is cropped from the page as drawn and read on its own; a
//     table as OTSL, which omni turns into rows. Pictures, lists and equations
//     are skipped, as its client skips them.
//
// The page and its crops are the PNG the document worker drew with PDFium,
// resized and cropped here in Go.

const (
	layoutPrompt = "\nAnalyze the image layout."
	textPrompt   = "\nPlease output the text content from the image."
	tablePrompt  = "\nThis is the image of a table. Please output the table in OTSL format."
	layoutSide   = 1036
	// minCrop is the smallest side the vision encoder takes.
	minCrop = 28
	// maxBlocks bounds how many blocks of a page are read.
	maxBlocks = 200
	// maxAnswer bounds one answer from the server.
	maxAnswer = 1 << 20
)

// skipLabels are the blocks TeleOCR's client doesn't read as text.
var skipLabels = map[string]bool{"image": true, "list": true, "equation_block": true}

// teleOCR is the model running in its server.
type teleOCR struct{ r *llamaRunner }

func (t teleOCR) Name() string { return t.r.cfg.Model.Name }

// Read reads one page. It waits for any other page the server is reading.
func (t teleOCR) Read(ctx context.Context, _ tools.Env, picture []byte) (string, error) {
	page, err := png.Decode(bytes.NewReader(picture))
	if err != nil {
		return "", fmt.Errorf("the page's picture couldn't be read: %w", err)
	}
	r := t.r
	r.mu.Lock()
	defer r.mu.Unlock()
	defer r.used()
	ctx, cancel := context.WithTimeout(ctx, ocrPageTimeout)
	defer cancel()
	p, err := r.started(ctx)
	if err != nil {
		return "", err
	}
	text, err := readTwoStep(ctx, p, toRGBA(page))
	if errors.Is(err, context.DeadlineExceeded) {
		return "", fmt.Errorf("it took longer than %s on one page", ocrPageTimeout)
	}
	return text, err
}

func readTwoStep(ctx context.Context, p *llamaProc, page *image.RGBA) (string, error) {
	layout, err := ask(ctx, p, resize(page, layoutSide, layoutSide), layoutPrompt, 0.05, 4096)
	if err != nil {
		return "", err
	}
	var parts []string
	for i, b := range parseLayout(layout) {
		if i == maxBlocks {
			break
		}
		if skipLabels[b.label] {
			continue
		}
		crop := cropBlock(page, b)
		if crop == nil {
			continue
		}
		prompt, freq := textPrompt, 0.05
		if b.label == "table" {
			prompt, freq = tablePrompt, 0.005
		}
		text, err := ask(ctx, p, crop, prompt, freq, 2048)
		if err != nil {
			return "", err
		}
		if b.label == "table" {
			text = otslRows(text)
		}
		if t := strings.TrimSpace(text); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "\n"), nil
}

// block is one block of a page's layout, on the 0–1000 grid.
type block struct {
	label  string
	xs, ys []int
}

var boxLine = regexp.MustCompile(`^<box:([\d\s]+)><label:(\w+)><([^>]+)>$`)

// parseLayout reads the blocks of the model's layout, in its order, dropping
// any line that isn't one.
func parseLayout(s string) []block {
	var out []block
	for _, line := range strings.Split(s, "\n") {
		m := boxLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		var nums []int
		for _, f := range strings.Fields(m[1]) {
			n, err := strconv.Atoi(f)
			if err != nil || n < 0 || n > 1000 {
				nums = nil
				break
			}
			nums = append(nums, n)
		}
		if len(nums) < 4 || len(nums)%2 != 0 {
			continue
		}
		b := block{label: strings.ToLower(m[2])}
		for i := 0; i < len(nums); i += 2 {
			b.xs, b.ys = append(b.xs, nums[i]), append(b.ys, nums[i+1])
		}
		out = append(out, b)
	}
	return out
}

// cropBlock is a block cut from the page as drawn, at least minCrop on a
// side, or nil if it is too small to hold anything.
func cropBlock(page *image.RGBA, b block) *image.RGBA {
	w, h := page.Bounds().Dx(), page.Bounds().Dy()
	x1, x2 := max(0, minOf(b.xs)*w/1000), min(w, maxOf(b.xs)*w/1000+1)
	y1, y2 := max(0, minOf(b.ys)*h/1000), min(h, maxOf(b.ys)*h/1000+1)
	if x2-x1 < 4 || y2-y1 < 4 {
		return nil
	}
	crop := image.NewRGBA(image.Rect(0, 0, x2-x1, y2-y1))
	draw.Draw(crop, crop.Bounds(), page, page.Bounds().Min.Add(image.Pt(x1, y1)), draw.Src)
	if s := min(x2-x1, y2-y1); s < minCrop {
		f := float64(minCrop) / float64(s)
		crop = resize(crop, int(float64(x2-x1)*f)+1, int(float64(y2-y1)*f)+1)
	}
	return crop
}

func minOf(v []int) int {
	m := v[0]
	for _, x := range v {
		m = min(m, x)
	}
	return m
}

func maxOf(v []int) int {
	m := v[0]
	for _, x := range v {
		m = max(m, x)
	}
	return m
}

// ask sends one picture and a prompt, with TeleOCR's own sampling, and says
// what the model answered.
func ask(ctx context.Context, p *llamaProc, img *image.RGBA, prompt string, freq float64, maxTokens int) (string, error) {
	var pic bytes.Buffer
	if err := png.Encode(&pic, img); err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(pic.Bytes())}},
			map[string]any{"type": "text", "text": prompt},
		}}},
		"temperature": 0, "top_p": 0.01, "presence_penalty": 1.0, "frequency_penalty": freq, "max_tokens": maxTokens,
	})
	if err != nil {
		return "", err
	}
	data, err := p.post(ctx, "/v1/chat/completions", body, maxAnswer)
	if err != nil {
		return "", err
	}
	var reply struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &reply); err != nil || len(reply.Choices) == 0 {
		return "", errors.New("the OCR model's server gave an answer omni couldn't read")
	}
	return reply.Choices[0].Message.Content, nil
}

// otslRows turns a table in OTSL into rows of cells, one row a line. A cell a
// merge covers is left empty. Anything that isn't OTSL is kept as it is.
func otslRows(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimPrefix(s, "<otsl>"), "</otsl>")
	if !strings.Contains(s, "cel>") {
		return s
	}
	var rows []string
	for _, row := range strings.Split(s, "<nl>") {
		var cells []string
		rest := row
		for {
			i := strings.Index(rest, "<")
			if i < 0 {
				break
			}
			j := strings.Index(rest[i:], ">")
			if j < 0 {
				break
			}
			tag := rest[i+1 : i+j]
			rest = rest[i+j+1:]
			next := strings.Index(rest, "<")
			text := rest
			if next >= 0 {
				text = rest[:next]
			}
			switch tag {
			case "fcel", "ched", "rhed", "srow":
				cells = append(cells, strings.TrimSpace(text))
			case "ecel", "lcel", "ucel", "xcel":
				cells = append(cells, "")
			}
		}
		if len(cells) > 0 {
			rows = append(rows, "| "+strings.Join(cells, " | ")+" |")
		}
	}
	return strings.Join(rows, "\n")
}

func toRGBA(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok && r.Bounds().Min == (image.Point{}) {
		return r
	}
	b := img.Bounds()
	r := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(r, r.Bounds(), img, b.Min, draw.Src)
	return r
}

// resize is a picture at w×h, with the bicubic filter TeleOCR's client used
// (a = −0.5, widened when shrinking), one axis at a time.
func resize(src *image.RGBA, w, h int) *image.RGBA {
	return resizeAxis(resizeAxis(src, w, true), h, false)
}

func cubic(x float64) float64 {
	const a = -0.5
	x = math.Abs(x)
	switch {
	case x < 1:
		return ((a+2)*x-(a+3))*x*x + 1
	case x < 2:
		return (((x-5)*x+8)*x - 4) * a
	}
	return 0
}

func resizeAxis(src *image.RGBA, n int, horizontal bool) *image.RGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	in, w, h := sw, n, sh
	if !horizontal {
		in, w, h = sh, sw, n
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	scale := float64(in) / float64(n)
	support := 2.0 * max(1, scale)
	stretch := max(1, scale)
	for o := range n {
		center := (float64(o) + 0.5) * scale
		lo, hi := max(0, int(center-support+0.5)), min(in, int(center+support+0.5))
		ws := make([]float64, hi-lo)
		var sum float64
		for i := lo; i < hi; i++ {
			ws[i-lo] = cubic((float64(i) - center + 0.5) / stretch)
			sum += ws[i-lo]
		}
		for k := range ws {
			if sum != 0 {
				ws[k] /= sum
			}
		}
		lines := sh
		if !horizontal {
			lines = sw
		}
		for line := range lines {
			var acc [4]float64
			for i := lo; i < hi; i++ {
				x, y := i, line
				if !horizontal {
					x, y = line, i
				}
				off := src.PixOffset(x, y)
				for c := range 4 {
					acc[c] += ws[i-lo] * float64(src.Pix[off+c])
				}
			}
			x, y := o, line
			if !horizontal {
				x, y = line, o
			}
			off := dst.PixOffset(x, y)
			for c := range 4 {
				dst.Pix[off+c] = uint8(min(255, max(0, math.Round(acc[c]))))
			}
		}
	}
	return dst
}

// OCRProbe is where DetectOCR looks. Zero fields mean the system's.
type OCRProbe struct {
	// Home is the person's home directory, and OmniHome omni's.
	Home, OmniHome string
	// LookPath finds a command.
	LookPath func(string) (string, error)
	// MaxMemory caps the model's memory. Zero means DefaultOCRMemory.
	MaxMemory int64
	// GPU lets the model use the GPU, when the person turned on
	// native.local_ocr_gpu. Off, it runs on the CPU.
	GPU bool
	// Reserve sets the model's memory aside from the daemon's document budget
	// (Stage.ReserveMemory) for as long as it is loaded. Nil sets none.
	Reserve func(ctx context.Context, n int64) (func(), error)
	// Idle is how long the model stays loaded unused. Zero means a minute.
	Idle time.Duration
	// Args and Env are more for the server, for a test's fake.
	Args, Env []string
	// Helpers is where the server's process is written down while it runs (see
	// tools.Helpers). Nil writes it nowhere.
	Helpers *tools.Helpers
}

// ServerName is the program DetectOCR looks for: llama.cpp's server, which a
// person installs, built so that it loads TeleOCR.
const ServerName = "llama-server"

func (p OCRProbe) filled() OCRProbe {
	if p.LookPath == nil {
		p.LookPath = exec.LookPath
	}
	if p.Home == "" {
		p.Home, _ = os.UserHomeDir()
	}
	if p.OmniHome == "" && p.Home != "" {
		p.OmniHome = filepath.Join(p.Home, ".omni")
	}
	return p
}

// FindServer finds the llama-server to run TeleOCR with: one beside the
// model's files, which a person puts there for a build of their own, or else
// the one on PATH.
func (p OCRProbe) FindServer() (string, error) {
	p = p.filled()
	candidates := []string{filepath.Join(OCRModelDir(p.OmniHome), ServerName)}
	if bin, err := p.LookPath(ServerName); err == nil {
		candidates = append(candidates, bin)
	}
	for _, c := range candidates {
		resolved, err := filepath.EvalSymlinks(c)
		if err != nil {
			continue
		}
		if abs, err := filepath.Abs(resolved); err == nil {
			resolved = abs
		}
		if fi, err := os.Stat(resolved); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("no %s is installed: install llama.cpp, built so that it loads TeleOCR, or put a link to its %s at %s", ServerName, ServerName, candidates[0])
}

// DetectOCR finds TeleOCR ready to run: a llama-server the person installed,
// and the model's files as omni fetched and checked them. With none it says
// why, in a phrase. A server that tried and couldn't load the model doesn't
// count until it is rebuilt: the load is the probe, made by ProbeOCR or by the
// first page read.
func DetectOCR(p OCRProbe) (LocalOCR, string) {
	r, why := p.runner()
	if r == nil {
		return nil, why
	}
	if bad := r.problem(); bad != "" {
		return nil, bad
	}
	return teleOCR{r: r}, ""
}

func (p OCRProbe) runner() (*llamaRunner, string) {
	p = p.filled()
	if p.OmniHome == "" {
		return nil, "omni can't find its home directory"
	}
	dir := OCRModelDir(p.OmniHome)
	if missing := TeleOCR.Missing(dir); len(missing) > 0 {
		return nil, fmt.Sprintf("%s's files aren't here, or haven't been checked: the person runs omni ocr fetch, which says what it downloads and asks first", TeleOCR.Name)
	}
	bin, err := p.FindServer()
	if err != nil {
		return nil, err.Error()
	}
	return runnerFor(llamaConfig{Bin: bin, ModelDir: dir, Model: TeleOCR, Home: p.Home, OmniHome: p.OmniHome, MaxMemory: p.MaxMemory, GPU: p.GPU, Reserve: p.Reserve, Idle: p.Idle, Args: p.Args, Env: p.Env, Helpers: p.Helpers}), ""
}

// ProbeOCR loads TeleOCR in its server, as reading a page would, and says
// plainly why it can't. It is unloaded again once idle.
func ProbeOCR(ctx context.Context, p OCRProbe) error {
	r, why := p.runner()
	if r == nil {
		return errors.New(why)
	}
	return r.probe(ctx)
}

// StopOCR unloads TeleOCR now, if it is loaded.
func StopOCR(p OCRProbe) {
	if r, _ := p.runner(); r != nil {
		r.stop()
	}
}
