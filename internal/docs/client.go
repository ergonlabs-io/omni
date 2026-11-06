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
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

//go:embed engine.mjs
var engineScript []byte

// scriptName is engine.mjs in a staged engine. It sits beside node_modules so
// Node resolves the pinned packages; this binary is what pins it.
const scriptName = "omni-engine.mjs"

const (
	// DefaultTimeout is how long a call can take. DOC-01's slowest render took
	// 2.5 s; a call is one document, opened once.
	DefaultTimeout = 2 * time.Minute
	// DefaultMaxRSS is how much resident memory a call's processes can hold
	// together. DOC-01's engines peaked at about 550 MB on a 12-page render.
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

	// engine replaces the staged Node and script, for tests: it gets the staged
	// directory (empty with none) and the call's, and returns argv and env.
	engine func(staged, call string) ([]string, []string)
}

// Client runs document calls for one session.
type Client struct {
	opts Options

	mu     sync.Mutex
	staged string // the checked copy of the engine, once staged
	stage  string // the directory holding it, removed by Close
	closed bool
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
	return &Client{opts: opts}
}

// Close removes the staged engine. Calls after it fail.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.stage == "" {
		return nil
	}
	err := os.RemoveAll(c.stage)
	c.stage, c.staged = "", ""
	return err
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
	call, err := os.MkdirTemp("", "omni-doc-")
	if err != nil {
		return nil, errorf(Unavailable, "The document worker couldn't make a directory for this call.")
	}
	res, err := c.run(ctx, req, format, staged, call)
	if err != nil {
		os.RemoveAll(call)
		return nil, err
	}
	return res, nil
}

func (c *Client) validate(req Request) (Format, error) {
	format, ok := FormatOf(req.Input)
	switch {
	case !filepath.IsAbs(req.Input):
		return "", errorf(Invalid, "A document is named by its absolute path.")
	case !ok:
		return "", errorf(Invalid, "%s isn't a Word, Excel or PowerPoint document (.docx, .xlsx, .pptx, or their macro-enabled forms).", filepath.Base(req.Input))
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

// stageEngine copies the engine where the sandbox lets a call run it, checking
// every byte, once for the Client's life. It goes in omni's home, on the floor,
// so no command of the session's can change it, and the sandbox gives the worker
// it to read and run only.
func (c *Client) stageEngine() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return "", errorf(Unavailable, "The document worker has stopped.")
	}
	if c.staged != "" || c.opts.engine != nil && c.opts.Engine.Root == "" {
		return c.staged, nil
	}
	if !nodebundle.ValidHash(c.opts.Engine.Manifest) || c.opts.Engine.Root == "" {
		return "", errorf(Unavailable, "The document engine isn't installed.")
	}
	if err := c.opts.Engine.Verify(); err != nil {
		if errors.Is(err, documentengine.ErrNotInstalled) {
			return "", errorf(Unavailable, "The document engine isn't installed.")
		}
		return "", errorf(Unavailable, "The document engine isn't the one this build of omni pins, so it won't run.")
	}
	parent := filepath.Join(c.opts.OmniHome, "run")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", errorf(Unavailable, "The document engine couldn't be staged.")
	}
	dir, err := os.MkdirTemp(parent, "docs-")
	if err != nil {
		return "", errorf(Unavailable, "The document engine couldn't be staged.")
	}
	eng, err := c.opts.Engine.Stage(filepath.Join(dir, "engine"))
	if err != nil {
		os.RemoveAll(dir)
		return "", errorf(Unavailable, "The document engine isn't the one this build of omni pins, so it won't run.")
	}
	if err := os.WriteFile(filepath.Join(eng.Dir, scriptName), engineScript, 0o400); err != nil {
		os.RemoveAll(dir)
		return "", errorf(Unavailable, "The document engine couldn't be staged.")
	}
	c.stage, c.staged = dir, eng.Dir
	return c.staged, nil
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
func (c *Client) run(ctx context.Context, req Request, format Format, staged, call string) (*Result, error) {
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
	policy := sandbox.Policy{Folders: folders}
	if staged != "" {
		policy.Programs = []string{staged}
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
	j := job{Request: req, Format: format, Dir: call, Engine: argv, Env: env}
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
	reply, peak, err := c.exec(ctx, cmd, body)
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
func (c *Client) exec(ctx context.Context, cmd tools.Command, body []byte) (*reply, int64, error) {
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
	done := make(chan error, 1)
	go func() { done <- p.Wait() }()
	kill := func() {
		syscall.Kill(-pgid, syscall.SIGKILL)
		<-done
	}
	timer := time.NewTimer(c.opts.Timeout)
	defer timer.Stop()
	tick := time.NewTicker(sample)
	defer tick.Stop()
	var peak int64
	for {
		select {
		case err := <-done:
			// Anything the worker left behind in its group goes with it.
			syscall.Kill(-pgid, syscall.SIGKILL)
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
			return nil, peak, errorf(Limit, "The document took longer than %s, so it was stopped.", c.opts.Timeout)
		case <-tick.C:
			rss := groupRSS(pgid)
			peak = max(peak, rss)
			if rss > c.opts.MaxRSS {
				kill()
				return nil, peak, errorf(Limit, "The document needed more than %d MiB of memory, so it was stopped.", c.opts.MaxRSS>>20)
			}
		}
	}
}
