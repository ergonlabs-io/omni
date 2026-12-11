package docs

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/procmem"
	"github.com/ergonlabs-io/omni/internal/scratch"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

//go:embed engine.mjs
var engineScript []byte

// scriptName is engine.mjs in a staged engine. It sits beside node_modules so
// Node resolves the pinned packages; this binary is what pins it.
const scriptName = "omni-engine.mjs"

const (
	// DefaultTimeout is how long a call can take. The slowest render measured took
	// 2.5 s; a call is one document, opened once.
	DefaultTimeout = 2 * time.Minute
	// DefaultMaxRSS is how much memory a call's processes can hold together,
	// including compressed pages and GPU allocations on macOS. The engines peaked
	// at about 550 MB on a 12-page render.
	DefaultMaxRSS int64 = 1536 << 20
	// DefaultHeapMiB is Node's own limit on its JavaScript heap, under MaxRSS so
	// that Node stops itself first, with an error omni can name.
	DefaultHeapMiB = 1024
	// maxPages bounds a render.
	maxPages = 100
	// sample is how often the call's memory is looked at.
	sample = 100 * time.Millisecond
	// grace is how long the worker gets to exit after its answer.
	grace = 5 * time.Second
)

// Options configure a Client.
type Options struct {
	// Engine is the installed document engine. It is staged, every byte checked
	// against its manifest, the first time a call needs it.
	Engine documentengine.Bundle
	// Home and OmniHome are the user's home and omni's, for the sandbox's floor.
	Home, OmniHome string
	// Folders are the session's folders, asked at every call. The worker can read
	// them and write none of them.
	Folders func() []event.Folder
	// Self is omni's binary, which runs as the worker. Empty is this process's.
	Self string
	// Timeout, MaxRSS and HeapMiB are the per-call limits. Zero is the default.
	Timeout time.Duration
	MaxRSS  int64
	HeapMiB int
	// PDFMemoryMiB caps the PDF engine's WebAssembly memory. The worker holds
	// about twice it, so zero is half of MaxRSS, and at most 512 MiB.
	PDFMemoryMiB int
	// Passwords are the PDF passwords the session's person gave, and where it
	// records a PDF that needs one. Nil is none, and nowhere to ask.
	Passwords *Passwords
	// OCR is how to run the OCR engine a person installed, tesseract, that a
	// cross-check reads renders with: its program, from FindTesseract. Empty
	// is none, and PDFs aren't compared with how they are drawn.
	OCR []string

	// Helpers is where each worker's process is written down while it runs, so
	// that a daemon that starts after this one died stops it. Nil writes it nowhere.
	Helpers *tools.Helpers

	// Stage is the staged engine to use, shared with the other clients given it,
	// and closed by whoever made it. Nil is a copy of this client's own, made on
	// the first call that needs it and removed by Close.
	Stage *Stage

	// engine replaces the staged Node and script, for tests: it gets the staged
	// directory (empty with none) and the call's, and returns argv and env.
	engine func(staged, call string) ([]string, []string)
}

// Client runs document calls for one session.
type Client struct {
	opts Options

	stage *Stage
	owned bool // the stage is this client's own, and Close removes it
}

// New returns a Client. Nothing runs and nothing is staged yet.
func New(opts Options) *Client {
	if opts.Timeout == 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.MaxRSS == 0 {
		opts.MaxRSS = DefaultMaxRSS
	}
	if opts.HeapMiB == 0 {
		opts.HeapMiB = DefaultHeapMiB
	}
	if opts.PDFMemoryMiB == 0 {
		opts.PDFMemoryMiB = int(min(DefaultPDFMemoryMiB, opts.MaxRSS>>21))
	}
	c := &Client{opts: opts, stage: opts.Stage}
	if c.stage == nil {
		c.stage, c.owned = NewStage(opts.Engine, opts.OmniHome), true
	}
	return c
}

// Close removes the staged engine, if this client made it. Calls after it fail.
func (c *Client) Close() error {
	if !c.owned {
		return nil
	}
	return c.stage.Close()
}

// RemoveOutput removes what a call left: its directory, outputs included.
func (r *Result) RemoveOutput() error {
	if r == nil || r.Dir == "" {
		return nil
	}
	return os.RemoveAll(r.Dir)
}

// Do runs one call. The Result's files are the caller's, until RemoveOutput. An
// error is an *Error, with omni's sentence, or the context's.
func (c *Client) Do(ctx context.Context, req Request) (*Result, error) {
	format, err := c.validate(req)
	if err != nil {
		return nil, err
	}
	if format == PDF {
		return c.doPDF(ctx, req)
	}
	var staged string
	if req.Op != OpInventory && req.Op != OpView && (req.Op != OpDiff || format == Word) {
		if staged, err = c.stageEngine(); err != nil {
			// Inspect, check and diff still read the document without an engine,
			// and say what they could not check or locate.
			if (req.Op != OpInspect && req.Op != OpCheck && req.Op != OpDiff) || !IsKind(err, Unavailable) {
				return nil, err
			}
			staged = ""
		}
	}
	call, err := scratch.MkdirTemp(scratch.Doc)
	if err != nil {
		return nil, errorf(Unavailable, "The document worker couldn't make a directory for this call.")
	}
	res, err := c.run(ctx, req, format, staged, call, nil)
	if err != nil {
		os.RemoveAll(call)
		return nil, err
	}
	return res, nil
}

func (c *Client) validate(req Request) (Format, error) {
	format, ok := FormatOf(req.Input)
	if !ok && isPDF(req.Input) {
		format, ok = PDF, true
	}
	switch {
	case !filepath.IsAbs(req.Input):
		return "", errorf(Invalid, "A document is named by its absolute path.")
	case !ok:
		return "", errorf(Invalid, "%s isn't a Word, Excel or PowerPoint document (.docx, .xlsx, .pptx, or their macro-enabled forms), or a PDF.", filepath.Base(req.Input))
	case format == PDF:
		return format, validatePDF(req)
	case req.Engine != BetterOffice && req.Engine != DocxCore:
		return "", errorf(Invalid, "There is no document engine called %q.", req.Engine)
	case req.Engine == DocxCore && (format != Word || req.Op == OpRender || req.Op == OpRecalculate):
		return "", errorf(Invalid, "docx-core reads, edits and saves Word documents only.")
	case req.Op == OpRecalculate && format != Excel:
		return "", errorf(Invalid, "Only a workbook can be recalculated.")
	case req.Op == OpEdit && len(req.Edits) == 0:
		return "", errorf(Invalid, "An edit needs at least one change.")
	case req.Op == OpEdit && req.Hash == "":
		return "", errorf(Invalid, "An edit names the hash of the view it was made from. Read the document first, then make the edit with that view's hash.")
	case req.Before != "" && req.Op != OpCheck && req.Op != OpDiff:
		return "", errorf(Invalid, "Only a check or diff compares a document with an earlier one.")
	case req.Before != "" && !filepath.IsAbs(req.Before):
		return "", errorf(Invalid, "A document is named by its absolute path.")
	case req.Op == OpDiff && req.Before != "" && func() bool { f, ok := FormatOf(req.Before); return !ok || f != format }():
		return "", errorf(Invalid, "A document diff compares the same Office format.")
	case req.Op == OpDiff && (req.MaxDiffBytes < 0 || req.MaxDiffBytes > MaxSemanticDiffBytes):
		return "", errorf(Invalid, "A document diff is bounded to %d bytes.", MaxSemanticDiffBytes)
	case req.DiffDeleted && (req.Op != OpDiff || req.Before == ""):
		return "", errorf(Invalid, "A deleted document diff needs its earlier snapshot.")
	case req.Offset < 0:
		return "", errorf(Invalid, "A view's offset is 0 or more.")
	case req.MaxPages < 0 || req.MaxPages > maxPages:
		return "", errorf(Invalid, "A render can draw at most %d pages.", maxPages)
	}
	switch req.Op {
	case OpInventory, OpView, OpRead, OpEdit, OpRender, OpRecalculate, OpSave, OpInspect, OpCheck, OpDiff:
	default:
		return "", errorf(Invalid, "A document call can't %q.", req.Op)
	}
	return format, nil
}

// stageEngine is the checked copy of the engine, where the sandbox lets a call
// run it: made on first use, once for the Stage's life. It goes in omni's home,
// on the floor, so no command of the session's can change it, and the sandbox
// gives the worker it to read and run only.
func (c *Client) stageEngine() (string, error) {
	if c.opts.engine != nil && c.opts.Engine.Root == "" && c.stage.closed() {
		return "", errorf(Unavailable, "The document worker has stopped.")
	}
	if c.opts.engine != nil && c.opts.Engine.Root == "" {
		return "", nil
	}
	return c.stage.Dir()
}

// engineArgv is how the worker runs the staged engine: the pinned Node, under
// its own permission model, reading the engine and the call's directory and
// writing only the call's output.
func (c *Client) engineArgv(staged, call string) ([]string, []string) {
	if c.opts.engine != nil {
		return c.opts.engine(staged, call)
	}
	if staged == "" {
		return nil, nil
	}
	argv := []string{
		filepath.Join(staged, filepath.FromSlash(documentengine.NodePath)),
		"--permission",
		"--allow-fs-read=" + staged,
		"--allow-fs-read=" + call,
		"--allow-fs-write=" + filepath.Join(call, outDir),
		"--allow-addons", // the canvas the renderers draw with
		"--max-old-space-size=" + strconv.Itoa(c.opts.HeapMiB),
		"--disallow-code-generation-from-strings",
		"--no-experimental-fetch",
		filepath.Join(staged, scriptName),
	}
	env := []string{"HOME=" + filepath.Join(call, "home"), "TMPDIR=" + filepath.Join(call, "tmp"), "LANG=C.UTF-8", "TZ=UTC"}
	return argv, env
}

// run is one call in a sandbox of its own: the session's folders to read, the
// staged engine to read and run, the call's directory to write, and no network.
func (c *Client) run(ctx context.Context, req Request, format Format, staged, call string, pdf *pdfJob) (*Result, error) {
	call, err := filepath.EvalSymlinks(call)
	if err != nil {
		return nil, errorf(Unavailable, "The document worker couldn't make a directory for this call.")
	}
	var folders []event.Folder
	if c.opts.Folders != nil {
		for _, f := range c.opts.Folders() {
			if f.Access == event.AccessName {
				continue
			}
			folders = append(folders, event.Folder{Path: f.Path, Access: event.AccessRO})
		}
	}
	if req.Op == OpCheck {
		// The copies the daemon made for a check, to read and no more: what the
		// turn left, and what was there before it.
		folders = append(folders, event.Folder{Path: filepath.Dir(req.Input), Access: event.AccessRO})
		if req.Before != "" {
			folders = append(folders, event.Folder{Path: filepath.Dir(req.Before), Access: event.AccessRO})
		}
	}
	for _, g := range req.Grant {
		folders = append(folders, event.Folder{Path: g, Access: event.AccessRO})
	}
	policy := sandbox.Policy{Folders: folders}
	if staged != "" {
		policy.Programs = []string{staged}
	}
	if pdf != nil && pdf.Cache != "" && !pdf.Prime {
		// The compiled engine, to read and run, never to write: what the worker
		// runs is what the daemon's priming call made.
		policy.Programs = append(policy.Programs, pdf.Cache)
	}
	sb, err := sandbox.New(sandbox.Options{
		Policy:   func() (sandbox.Policy, error) { return policy, nil },
		Home:     c.opts.Home,
		OmniHome: c.opts.OmniHome,
		Scratch:  call,
		Bare:     true,
	})
	if err != nil {
		if errors.Is(err, sandbox.ErrUnavailable) {
			return nil, &Error{Kind: Unavailable, Sentence: "Documents can't be opened here: this machine can't run the document worker in a sandbox."}
		}
		return nil, errorf(Unavailable, "Documents can't be opened here: the document worker's sandbox couldn't be set up.")
	}
	defer sb.Close()
	self := c.opts.Self
	if self == "" {
		if self, err = os.Executable(); err != nil {
			return nil, errorf(Unavailable, "The document worker couldn't find omni's own program.")
		}
	}
	argv, env := c.engineArgv(staged, call)
	j := job{Request: req, Format: format, Dir: call, Engine: argv, Env: env, PDF: pdf}
	body, err := json.Marshal(j)
	if err != nil {
		return nil, errorf(Failed, "The document worker failed.")
	}
	cmd, err := sb.Confine(tools.Command{Argv: []string{self, Arg}, Env: []string{"HOME=" + filepath.Join(call, "home"), "TMPDIR=" + filepath.Join(call, "tmp")}, Dir: call})
	if err != nil {
		return nil, errorf(Unavailable, "The document worker's sandbox refused to start it.")
	}
	if cmd.Cleanup != nil {
		defer cmd.Cleanup()
	}
	limits := c.limits()
	if pdf != nil && pdf.Prime {
		limits = primeLimits(limits)
	}
	// The call's cap comes out of the memory every document call shares, and
	// goes back when its worker has gone, so the calls of every session
	// together stay under the budget however many are made at once.
	release, err := c.stage.memory().reserve(ctx, limits.maxRSS)
	if err != nil {
		return nil, err
	}
	defer release()
	reply, peak, err := c.exec(ctx, cmd, body, limits)
	if err != nil {
		return nil, err
	}
	if reply.Error != nil {
		return nil, reply.Error
	}
	if reply.Result == nil {
		return nil, errorf(Failed, "The document worker gave no answer.")
	}
	res := reply.Result
	res.Dir, res.PeakRSS = call, peak
	if res.Saved != "" && filepath.Dir(res.Saved) != filepath.Join(call, outDir) {
		return nil, errorf(Failed, "The document worker named an output outside its directory.")
	}
	return res, nil
}

// exec starts the confined worker in a process group of its own, gives it the
// job, and watches its time and the group's memory until it answers.
func (c *Client) exec(ctx context.Context, cmd tools.Command, body []byte, lim limits) (*reply, int64, error) {
	p := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	p.Env, p.Dir, p.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	p.Stdin = bytes.NewReader(body)
	var stdout, stderr capped
	stdout.max, stderr.max = maxReply, maxStderr
	p.Stdout, p.Stderr = &stdout, &stderr
	p.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.WaitDelay = grace
	err := p.Start()
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	if err != nil {
		return nil, 0, errorf(Unavailable, "The document worker couldn't start.")
	}
	pgid := p.Process.Pid
	forget := c.opts.Helpers.Record("document worker", pgid)
	done := make(chan error, 1)
	go func() {
		err := p.Wait()
		// Anything the worker left behind in its group goes with it, before its
		// record does.
		procmem.Kill(pgid)
		forget()
		done <- err
	}()
	kill := func() {
		procmem.Kill(pgid)
		<-done
	}
	timer := time.NewTimer(lim.timeout)
	defer timer.Stop()
	tick := time.NewTicker(sample)
	defer tick.Stop()
	var peak int64
	failedReads := 0
	for {
		select {
		case err := <-done:
			var r reply
			if line := lastLine(stdout.Bytes()); len(line) == 0 || json.Unmarshal(line, &r) != nil {
				if err != nil {
					return nil, peak, errorf(Failed, "The document worker stopped without an answer.")
				}
				return nil, peak, errorf(Failed, "The document worker gave an answer omni couldn't read.")
			}
			return &r, peak, nil
		case <-ctx.Done():
			kill()
			return nil, peak, ctx.Err()
		case <-timer.C:
			kill()
			return nil, peak, errorf(Limit, "The document took longer than %s, so it was stopped.", lim.timeout)
		case <-tick.C:
			// Not the resident set alone: macOS compresses memory under pressure,
			// and compressed pages leave the resident set, so a worker could hold
			// far past its cap and read under it. The footprint keeps them.
			rss, err := memoryOf(pgid)
			if err != nil {
				failedReads++
				if failedReads >= procmem.MaxReadFailures {
					kill()
					return nil, peak, errorf(Failed, "The document worker's memory could not be measured after %d consecutive attempts, so it was stopped: %v", failedReads, err)
				}
				continue
			}
			failedReads = 0
			peak = max(peak, rss)
			if rss > lim.maxRSS {
				kill()
				return nil, peak, errorf(Limit, "The document needed more than %d MiB of memory, so it was stopped.", lim.maxRSS>>20)
			}
		}
	}
}
