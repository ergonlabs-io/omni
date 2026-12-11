package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/procmem"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// TeleOCR runs in a llama-server the person installed, started when a page
// needs reading and stopped after a minute with nothing to read. It runs as
// it was measured: one request at a time, a 4096-token context and no prompt
// cache, which otherwise took its memory from under 2 GB to 12.7 GB.
//
// The server runs in a sandbox of its own, built as a session's are but bare:
// it can read the system, its own program's directory and the model's files,
// write a scratch directory, and make one Unix socket there, which the daemon
// talks to it on. It has no network and reaches nothing of any session's: the
// page comes to it in the request. Its process group's memory is watched, and
// past the cap it is killed, and the pages it didn't read go to the session's
// model as images.
//
// Sandboxed, it has no GPU unless the person turned on native.local_ocr_gpu:
// macOS's sandbox opens no Metal device, so it runs on half the cores. With it,
// its sandbox lets it reach the GPU's driver and Apple's shader compiler,
// and the model and its picture reader go on the GPU.

const (
	// ocrIdle is how long the server stays loaded with nothing to read.
	ocrIdle = time.Minute
	// ocrLoadTimeout bounds loading the model.
	ocrLoadTimeout = 3 * time.Minute
	// ocrPageTimeout bounds reading one page, which took about 66 s on a
	// laptop's CPU.
	ocrPageTimeout = 6 * time.Minute
	// DefaultOCRMemory is the most memory the server's processes may hold, on
	// the CPU or the GPU, including compressed pages on macOS. It measured 2.64 GB
	// peak on CPU and 1.93 GB on Metal, against a budget of about 2.5 GB. It is the
	// one number to reserve against a wider budget.
	DefaultOCRMemory int64 = 2816 << 20
	// ocrSample is how often the server's memory is looked at.
	ocrSample = 200 * time.Millisecond
	// ocrSocket is the server's socket, in its scratch.
	ocrSocket = "ocr.sock"
)

// OCRDown says the local OCR model couldn't read a page and won't read any
// more until something changes: it couldn't load, or was killed. Pages it
// didn't read go to the session's model as images.
type OCRDown struct{ Reason string }

func (e *OCRDown) Error() string { return e.Reason }

// llamaConfig is how one llama-server is run.
type llamaConfig struct {
	// Bin is the llama-server program, links resolved.
	Bin string
	// ModelDir holds the model's files.
	ModelDir string
	Model    OCRModel
	// Home and OmniHome are the person's and omni's, which the sandbox hides.
	Home, OmniHome string
	// MaxMemory caps the server's memory. Zero means DefaultOCRMemory.
	MaxMemory int64
	// GPU lets it use the GPU (native.local_ocr_gpu).
	GPU bool
	// Reserve sets the server's memory aside from a wider budget before it
	// starts, and returns what gives it back once it has gone. Nil sets none.
	Reserve func(ctx context.Context, n int64) (func(), error)
	// Idle is how long it stays loaded unused. Zero means ocrIdle.
	Idle time.Duration
	// Args are more arguments, for a test's fake server.
	Args []string
	// Env is more environment, for a test's fake server.
	Env []string
	// Helpers is where the server's process is written down while it runs, so that
	// a daemon that starts after this one died stops it. Nil writes it nowhere.
	Helpers *tools.Helpers
}

// llamaRunner runs one model's server, shared by every session on the machine
// so that only one is ever loaded, and reading one page at a time.
type llamaRunner struct {
	cfg llamaConfig

	mu      sync.Mutex // held for a whole page
	proc    *llamaProc
	timer   *time.Timer
	lastUse time.Time
	// bad says why this program can't load the model, for as long as the
	// program is the one it was when it failed.
	bad    string
	badFor string
}

var (
	runnersMu sync.Mutex
	runners   = map[string]*llamaRunner{}
)

// runnerFor is the one runner for a program and a model directory.
func runnerFor(cfg llamaConfig) *llamaRunner {
	key := strings.Join(append([]string{cfg.Bin, cfg.ModelDir, cfg.Home, cfg.OmniHome}, cfg.Args...), "\x00")
	runnersMu.Lock()
	defer runnersMu.Unlock()
	if r := runners[key]; r != nil {
		r.mu.Lock()
		// One started with the GPU, or without, goes once the setting changes.
		if r.proc != nil && r.cfg.GPU != cfg.GPU {
			r.proc.kill("")
			r.proc = nil
		}
		r.cfg = cfg
		r.mu.Unlock()
		return r
	}
	r := &llamaRunner{cfg: cfg}
	runners[key] = r
	return r
}

// stamp names a program as it is now, so that one rebuilt is tried again.
func stamp(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d/%d", fi.Size(), fi.ModTime().UnixNano())
}

// loadStamp names how the model was loaded: by which program, and on the GPU
// or not, so that turning the GPU off tries again what failed with it on.
func (c llamaConfig) loadStamp() string {
	return fmt.Sprintf("%s/gpu=%t", stamp(c.Bin), c.GPU)
}

// problem says why the model can't run here, as last found, or "".
func (r *llamaRunner) problem() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bad != "" && r.badFor == r.cfg.loadStamp() {
		return r.bad
	}
	return ""
}

// probe loads the model, as reading a page would, and says why it can't.
func (r *llamaRunner) probe(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.started(ctx)
	r.used()
	return err
}

// stop unloads the model now.
func (r *llamaRunner) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.proc != nil {
		r.proc.kill("")
		r.proc = nil
	}
}

// used starts the idle clock. Called with mu held.
func (r *llamaRunner) used() {
	r.lastUse = time.Now()
	idle := r.cfg.Idle
	if idle <= 0 {
		idle = ocrIdle
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	r.timer = time.AfterFunc(idle, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.proc != nil && time.Since(r.lastUse) >= idle {
			r.proc.kill("")
			r.proc = nil
		}
	})
}

// started is the running server, started if it isn't. Called with mu held.
func (r *llamaRunner) started(ctx context.Context) (*llamaProc, error) {
	if r.proc != nil {
		select {
		case <-r.proc.done:
			r.proc = nil
		default:
			return r.proc, nil
		}
	}
	if r.bad != "" && r.badFor == r.cfg.loadStamp() {
		return nil, &OCRDown{Reason: r.bad}
	}
	release := func() {}
	if r.cfg.Reserve != nil {
		// Waits while document calls hold the budget: a Limit error past that
		// isn't the model's fault, so it isn't remembered against it.
		var err error
		if release, err = r.cfg.Reserve(ctx, r.cfg.memory()); err != nil {
			return nil, err
		}
	}
	p, err := startLlama(r.cfg, release)
	if err != nil {
		return nil, &OCRDown{Reason: err.Error()}
	}
	if err := p.ready(ctx); err != nil {
		p.kill("")
		var down *OCRDown
		if errors.As(err, &down) {
			r.bad, r.badFor = down.Reason, r.cfg.loadStamp()
		}
		return nil, err
	}
	r.proc = p
	return p, nil
}

// llamaProc is one running llama-server.
type llamaProc struct {
	bin    string
	sock   string
	client *http.Client
	pgid   int
	done   chan struct{} // closed once it has exited
	stderr *tailBuffer
	// why says what killed it, once done is closed: "" for an exit of its own.
	mu      sync.Mutex
	why     string
	cleanup func()
}

// memory is the most memory the server may hold.
func (c llamaConfig) memory() int64 {
	if c.MaxMemory > 0 {
		return c.MaxMemory
	}
	return DefaultOCRMemory
}

// startLlama starts the server in its sandbox. release is called once, when
// the server has gone or couldn't start.
func startLlama(cfg llamaConfig, release func()) (*llamaProc, error) {
	ok := false
	defer func() {
		if !ok {
			release()
		}
	}()
	// A Unix socket's path has to be short, and TMPDIR's can be long.
	base := os.TempDir()
	if len(base) > 60 {
		base = "/tmp"
	}
	scratch, err := os.MkdirTemp(base, "omni-ocr-")
	if err != nil {
		return nil, fmt.Errorf("omni couldn't make a place to run %s", cfg.Model.Name)
	}
	if c, err := filepath.EvalSymlinks(scratch); err == nil {
		scratch = c
	}
	for _, d := range []string{"home", "tmp"} {
		os.MkdirAll(filepath.Join(scratch, d), 0o700)
	}
	sock := filepath.Join(scratch, ocrSocket)
	cleanup := func() { os.RemoveAll(scratch) }
	binDir := filepath.Dir(cfg.Bin)
	sb, err := sandbox.New(sandbox.Options{
		Policy: func() (sandbox.Policy, error) {
			return sandbox.Policy{Programs: []string{cfg.ModelDir}, Listen: sock, GPU: cfg.GPU}, nil
		},
		Home: cfg.Home, OmniHome: cfg.OmniHome, Scratch: scratch, Bare: true,
		// A build keeps its libraries beside the program or in ../lib.
		ReadPaths: []string{binDir, filepath.Join(filepath.Dir(binDir), "lib")},
	})
	if err != nil {
		cleanup()
		if errors.Is(err, sandbox.ErrUnavailable) {
			return nil, fmt.Errorf("this machine can't run %s in a sandbox", cfg.Model.Name)
		}
		return nil, fmt.Errorf("the sandbox for %s couldn't be set up", cfg.Model.Name)
	}
	threads := max(1, runtime.NumCPU()/2)
	argv := []string{cfg.Bin,
		"-m", filepath.Join(cfg.ModelDir, cfg.Model.Files[0].Name),
		"--mmproj", filepath.Join(cfg.ModelDir, cfg.Model.Files[1].Name),
		"--host", sock, "-np", "1", "-c", "4096", "--cache-ram", "0", "--no-webui",
		"-t", fmt.Sprint(threads),
	}
	if cfg.GPU {
		// Every layer, and the picture reader, on the GPU.
		argv = append(argv, "-ngl", "999")
	} else {
		// No device at all: a build with Metal starts it even with no layers on
		// it, and in the sandbox it can't, so the model wouldn't load.
		argv = append(argv, "--device", "none", "-ngl", "0", "--no-mmproj-offload")
	}
	argv = append(argv, cfg.Args...)
	env := append([]string{"HOME=" + filepath.Join(scratch, "home"), "TMPDIR=" + filepath.Join(scratch, "tmp")}, cfg.Env...)
	cmd, err := sb.Confine(tools.Command{Argv: argv, Env: env, Dir: scratch})
	if err != nil {
		sb.Close()
		cleanup()
		return nil, fmt.Errorf("the sandbox refused to start %s's server", cfg.Model.Name)
	}
	var once sync.Once
	all := func() {
		once.Do(func() {
			if cmd.Cleanup != nil {
				cmd.Cleanup()
			}
			sb.Close()
			cleanup()
			release()
		})
	}
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	tail := &tailBuffer{max: 64 << 10}
	c.Stdout, c.Stderr = tail, tail
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.WaitDelay = grace
	err = c.Start()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	ok = true // all releases it from here
	if err != nil {
		all()
		return nil, fmt.Errorf("%s's server couldn't start", cfg.Model.Name)
	}
	p := &llamaProc{bin: cfg.Bin, sock: sock, pgid: c.Process.Pid, done: make(chan struct{}), stderr: tail, cleanup: all}
	forget := cfg.Helpers.Record("OCR model's server", p.pgid)
	p.client = &http.Client{Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		DisableKeepAlives: true,
	}}
	maxMem := cfg.memory()
	exited := make(chan struct{})
	go func() {
		c.Wait()
		close(exited)
	}()
	go func() {
		failedReads := 0
		tick := time.NewTicker(ocrSample)
		defer tick.Stop()
		for {
			select {
			case <-exited:
				// Anything it left behind in its group goes with it.
				procmem.Kill(p.pgid)
				forget()
				all()
				close(p.done)
				return
			case <-tick.C:
				held, err := memoryOf(p.pgid)
				if err != nil {
					failedReads++
					if failedReads >= procmem.MaxReadFailures {
						p.kill(fmt.Sprintf("%s's memory could not be measured after %d consecutive attempts, so it was stopped: %v", cfg.Model.Name, failedReads, err))
					}
					continue
				}
				failedReads = 0
				if held > maxMem {
					p.kill(fmt.Sprintf("%s needed more than %d MiB of memory, the most it may have, so it was stopped", cfg.Model.Name, maxMem>>20))
				}
			}
		}
	}()
	return p, nil
}

// kill stops the server's process group, saying why.
func (p *llamaProc) kill(why string) {
	p.mu.Lock()
	if p.why == "" {
		p.why = why
	}
	p.mu.Unlock()
	procmem.Kill(p.pgid)
}

// died says whether a request failed because the server stopped: its
// connection can drop a moment before its exit is seen.
func (p *llamaProc) died() bool {
	select {
	case <-p.done:
		return true
	case <-time.After(2 * time.Second):
		return false
	}
}

// gone says why the server isn't running, once it has stopped.
func (p *llamaProc) gone() error {
	p.mu.Lock()
	why := p.why
	p.mu.Unlock()
	if why == "" {
		why = "the OCR model's server stopped while reading" + p.lastWords()
	}
	return &OCRDown{Reason: why}
}

// lastWords is the last line the server printed, for a reason.
func (p *llamaProc) lastWords() string {
	lines := strings.Split(strings.TrimSpace(p.stderr.String()), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last == "" {
		return ""
	}
	return ": " + oneLine(last, 200)
}

// ready waits for the model to load. A program that exits first can't load it.
func (p *llamaProc) ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, ocrLoadTimeout)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			p.mu.Lock()
			why := p.why
			p.mu.Unlock()
			if why != "" {
				return &OCRDown{Reason: why}
			}
			return &OCRDown{Reason: loadFailure(p.bin, p.stderr.String())}
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return &OCRDown{Reason: fmt.Sprintf("the llama-server at %s took longer than %s to load TeleOCR", p.bin, ocrLoadTimeout)}
			}
			return ctx.Err()
		case <-tick.C:
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://ocr/health", nil)
			if resp, err := p.client.Do(req); err == nil {
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
	}
}

// PatchNote says what a llama.cpp build needs to load TeleOCR today.
const PatchNote = "Stock llama.cpp can't load TeleOCR yet: it needs four changes to src/models/qwen2vl.cpp, listed in the PATCHES.md of huggingface.co/nandraj/NaviDC-OCR-GGUF (the Q and attention-output widths from n_head × head_dim, and the optional QK-norm before RoPE), and a rebuild."

// loadFailure says plainly why a llama-server couldn't load the model.
func loadFailure(bin, out string) string {
	for _, sign := range []string{"wrong shape", "check_tensor_dims", "unknown model architecture", "attn_q_norm", "failed to load model"} {
		if strings.Contains(out, sign) {
			return fmt.Sprintf("the llama-server at %s can't load TeleOCR. %s", bin, PatchNote)
		}
	}
	for _, sign := range []string{"unknown argument", "invalid argument", "error: unrecognized"} {
		if strings.Contains(out, sign) {
			return fmt.Sprintf("the llama-server at %s is too old for how omni runs it (it doesn't take --cache-ram or a socket for --host): use a llama.cpp build from November 2026 or later", bin)
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return fmt.Sprintf("the llama-server at %s stopped while loading TeleOCR: %s", bin, oneLine(strings.TrimSpace(lines[len(lines)-1]), 200))
}

// tailBuffer keeps the last of what a program printed.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// post sends a request to the server and reads its answer, which is cut at
// limit bytes.
func (p *llamaProc) post(ctx context.Context, path string, body []byte, limit int64) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ocr"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		if p.died() {
			return nil, p.gone()
		}
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		if p.died() {
			return nil, p.gone()
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the OCR model's server answered %s", resp.Status)
	}
	return data, nil
}
