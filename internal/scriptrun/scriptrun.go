// Package scriptrun runs a model's JavaScript in a process of its own, for omni's
// script tool, mcp_script, which reaches every MCP server.
//
// The script runs on omni's pinned Node, under Node's permission model and omni's
// sandbox, with no network, no files of the person's, no secret and no pipe. What it
// can name is a set of objects the caller describes, and every method call on one is
// a step: a request on the runner's stdout that the caller's step function takes, as
// a call of the tool it names would be taken. Nothing the runner says is believed but
// as a request. This package is the process, the protocol, the clock, the memory and
// the output; what a step is, and whether it may happen, is the caller's.
//
// A runner is fresh for each script, and ends with it. Nothing carries over from one
// call to the next but what the model returns, so a session's log is all a replay
// needs: see the tools' write-up for why the runner isn't kept alive.
package scriptrun

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/procmem"
	"github.com/ergonlabs-io/omni/internal/scratch"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

const (
	// DefaultTimeout is a script's wall clock unless it asks for less, and MaxTimeout
	// the most it can ask for. Time spent waiting on a person doesn't count.
	DefaultTimeout = 30 * time.Second
	MaxTimeout     = 120 * time.Second
	// MaxCode bounds what the model can send.
	MaxCode = 64 << 10
	// MaxSteps bounds the steps one script takes.
	MaxSteps = 50
	// MaxOutput is the most of console output and return value that comes back,
	// under the 20,000 bytes a result is clipped at.
	MaxOutput = 16000
	// MaxArgs bounds one step's arguments.
	MaxArgs = 8 << 10
	// DefaultMaxRSS is the most memory the runner's process group may hold: a 64 MiB
	// heap and what Node needs around it. It is set aside from Runner.Reserve's
	// budget before the runner starts.
	DefaultMaxRSS int64 = 256 << 20

	// maxLine bounds one line from the runner, which is the model's to write.
	maxLine = 1 << 20
	// heap is the runner's V8 heap, in MiB.
	heap = 64
	// sample is how often the process group's memory is looked at.
	sample = 250 * time.Millisecond
)

//go:embed runner.js
var source []byte

// Source is the runner, as it is embedded.
func Source() []byte { return slices.Clone(source) }

// Runner is how scripts are run. Nil is a tool off, which is the default.
type Runner struct {
	// Command is the confined command that runs runner, a file with the runner's
	// source, and a cleanup for once it has ended. The command reads a job on stdin
	// and speaks the runner's protocol on stdout.
	Command func(runner string) (tools.Command, func(), error)
	// Timeout is a script's default wall clock. Zero is DefaultTimeout.
	Timeout time.Duration
	// Reserve sets memory aside from a budget other workers share, such as the
	// document stage's (docs.Stage.ReserveMemory), and returns what gives it back.
	// The runner's cap is reserved before it starts and given back when it has gone.
	// Nil reserves nothing.
	Reserve func(ctx context.Context, n int64) (func(), error)
	// MaxRSS caps the runner's process group. Zero is DefaultMaxRSS.
	MaxRSS int64
	// Memory measures a process group, including compressed pages on macOS.
	// Nil uses procmem.GroupMemory. Tests replace it.
	Memory func(pgid int) (int64, error)
	// Helpers is where the runner's process is written down while it runs, so that a
	// daemon that starts after this one died stops it. Nil writes it nowhere.
	Helpers *tools.Helpers
}

// NodeRunner runs scripts on node, which should be the pinned Node runtime, under
// Node's permission model and omni's sandbox: bare, with no folders and no network,
// able to read the runner and node itself. readPaths is anything else node needs to
// start, such as the libraries of a Node that isn't the pinned one, for tests.
//
// The pinned Node the daemon staged is in omni's home, on the sandbox's floor, which
// a program is let read and run from only as one of the policy's Programs, never to
// write: the staged runtime's root is that, as the document worker's engine is.
func NodeRunner(node, home, omniHome string, readPaths ...string) *Runner {
	var policy sandbox.Policy
	if omniHome != "" && strings.HasPrefix(filepath.Clean(node), filepath.Clean(omniHome)+string(filepath.Separator)) {
		policy.Programs = []string{filepath.Dir(filepath.Dir(node))}
	}
	return &Runner{Command: func(runner string) (tools.Command, func(), error) {
		dir := filepath.Dir(runner)
		sb, err := sandbox.New(sandbox.Options{
			Policy:    func() (sandbox.Policy, error) { return policy, nil },
			Home:      home,
			OmniHome:  omniHome,
			Scratch:   dir,
			ReadPaths: append([]string{node}, readPaths...),
			Bare:      true,
		})
		if err != nil {
			return tools.Command{}, nil, err
		}
		cmd, err := sb.Confine(tools.Command{Argv: NodeArgv(node, runner), Env: []string{"HOME=" + filepath.Join(dir, "home"), "TMPDIR=" + filepath.Join(dir, "tmp")}, Dir: dir})
		if err != nil {
			sb.Close()
			return tools.Command{}, nil, err
		}
		return cmd, func() {
			if cmd.Cleanup != nil {
				cmd.Cleanup()
			}
			sb.Close()
		}, nil
	}}
}

// NodeArgv is how node runs the runner: reading it and nothing else, with no code
// made from strings anywhere, and a small heap.
func NodeArgv(node, runner string) []string {
	if real, err := filepath.EvalSymlinks(runner); err == nil {
		runner = real
	}
	return []string{
		node,
		"--permission",
		"--allow-fs-read=" + runner,
		"--disallow-code-generation-from-strings",
		fmt.Sprintf("--max-old-space-size=%d", heap),
		"--stack-size=984",
		runner,
	}
}

// Limit is a script's wall clock: the runner's default, or what the script asked
// for, up to MaxTimeout.
func (r *Runner) Limit(askedMS int) time.Duration {
	if askedMS > 0 {
		return min(time.Duration(askedMS)*time.Millisecond, MaxTimeout)
	}
	if r.Timeout > 0 {
		return r.Timeout
	}
	return DefaultTimeout
}

// Method is a fixed method of an object: its positional arguments' names, and the
// names it takes from an options object after them. The step's arguments are an
// object of those.
type Method struct {
	Params []string `json:"params,omitempty"`
	Opts   []string `json:"opts,omitempty"`
}

// Object is one of the script's globals. An open object takes any method name, each
// a step of that name with one object for its arguments, and $tools() and
// $describe(name), for an MCP server, whose tools only the step function knows.
type Object struct {
	Name    string            `json:"name"`
	Server  string            `json:"server,omitempty"`
	Open    bool              `json:"open,omitempty"`
	Methods map[string]Method `json:"methods,omitempty"`
}

// API is what the script can name.
type API struct {
	Objects []Object
	// Refusal is what a refused step throws, by name, and Aliases are other names
	// for the same class. Empty is StepRefusal.
	Refusal string
	Aliases []string
	// Servers gives the script listServers(), a step with no object and the op
	// $servers, and serverNamed(name), the object whose Server is name. An open
	// object's answers, and these, are given parsed when they are JSON.
	Servers bool
}

// Step is what a script asked for. Nothing in it is trusted: Args is a JSON object
// no bigger than MaxArgs, and that is all that has been checked.
type Step struct {
	N      int // its number in the script, from 1
	Object string
	Op     string
	Args   json.RawMessage
}

// Reply is how a step went. Text is what the script gets, or Refusal is what it
// throws. Labels say where Text came from, which the answer as a whole carries:
// a script can mix any value with any other, so a label can't stay on one.
type Reply struct {
	Text    string
	Refusal string
	Labels  []string
}

// Hold stops the script's clock until the func it returns is called: for a step
// waiting on a person, as the clock is a budget for computing, not for thinking.
type Hold func() (release func())

// Job is one script.
type Job struct {
	Code  string
	Limit time.Duration
	API   API
	// Do takes a step. It runs one at a time, in the order the script asks, even
	// under Promise.all.
	Do func(ctx context.Context, step Step, hold Hold) Reply
}

// Refused is a script that can't run, for a reason the model should hear.
type Refused struct{ Reason string }

func (r *Refused) Error() string { return r.Reason }

// Outcome is what a script said, held to MaxOutput as it came.
type Outcome struct {
	logs   strings.Builder
	cut    int
	value  *string
	err    string
	line   int
	Steps  int
	labels []string
}

// Explain adds words of the caller's to the script's error, if it has one that
// matches: say, what a name it couldn't find should have been.
func (o *Outcome) Explain(match func(err string) string) {
	if o.err == "" {
		return
	}
	if more := match(o.err); more != "" {
		o.err += "\n" + more
	}
}

// Failed reports whether the script ended in an error, or was stopped.
func (o *Outcome) Failed() bool { return o.err != "" }

// Labels are where everything the script's steps answered came from, each once, in
// the order they first came.
func (o *Outcome) Labels() []string { return slices.Clone(o.labels) }

func (o *Outcome) label(labels []string) {
	for _, l := range labels {
		if !slices.Contains(o.labels, l) {
			o.labels = append(o.labels, l)
		}
	}
}

func (o *Outcome) log(text string) {
	if o.logs.Len()+len(text)+1 > MaxOutput {
		o.cut += len(text) + 1
		return
	}
	o.logs.WriteString(text)
	o.logs.WriteByte('\n')
}

// Text is the script's answer under header, which is omni's words about it.
func (o *Outcome) Text(header string) string {
	var b strings.Builder
	b.WriteString(header)
	if !strings.HasSuffix(header, "\n") {
		b.WriteByte('\n')
	}
	cut := o.cut
	if o.logs.Len() > 0 || o.cut > 0 {
		b.WriteString("--- console ---\n")
		b.WriteString(o.logs.String())
	}
	if o.value != nil {
		v := *o.value
		room := max(0, MaxOutput-o.logs.Len())
		if len(v) > room {
			cut += len(v) - room
			v = strings.ToValidUTF8(v[:room], "")
		}
		b.WriteString("--- returned ---\n")
		b.WriteString(v)
		b.WriteByte('\n')
	}
	if cut > 0 {
		fmt.Fprintf(&b, "[cut: %d more bytes not shown. Return less, or log less.]\n", cut)
	}
	if o.err == "" && o.value == nil && o.logs.Len() == 0 && o.cut == 0 {
		b.WriteString("The script returned nothing and printed nothing. Return a value, or console.log what you want to see.\n")
	}
	if o.err != "" {
		if o.line > 0 {
			fmt.Fprintf(&b, "--- error, at line %d ---\n", o.line)
		} else {
			b.WriteString("--- error ---\n")
		}
		b.WriteString(o.err)
		b.WriteByte('\n')
	}
	return b.String()
}

// msg is a line from the runner, and nothing in it is trusted.
type msg struct {
	T     string  `json:"t"`
	ID    int     `json:"id"`
	Obj   string  `json:"obj"`
	Op    string  `json:"op"`
	Args  string  `json:"args"`
	Text  string  `json:"text"`
	Value *string `json:"value"`
	Error *string `json:"error"`
	Line  int     `json:"line"`
}

// Run runs a script to its end, its deadline, or its memory cap, and says what came
// of it. An error is the call breaking down; a *Refused is one that couldn't start,
// for the model to hear.
func (r *Runner) Run(ctx context.Context, job Job) (*Outcome, error) {
	if strings.TrimSpace(job.Code) == "" {
		return nil, &Refused{"there is no code to run"}
	}
	if len(job.Code) > MaxCode {
		return nil, &Refused{fmt.Sprintf("the script is %d bytes, and a script can be at most %d", len(job.Code), MaxCode)}
	}
	if job.Limit <= 0 {
		job.Limit = r.Limit(0)
	}
	dir, err := scratch.MkdirTemp(scratch.Script)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	// Node's permission model holds a path as the system resolves it.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	}
	runner := filepath.Join(dir, "runner.js")
	if err := os.WriteFile(runner, source, 0o400); err != nil {
		return nil, err
	}
	confined, cleanup, err := r.Command(runner)
	if err != nil {
		if errors.Is(err, sandbox.ErrUnavailable) {
			return nil, &Refused{"this machine can't run a script in a sandbox"}
		}
		return nil, &Refused{fmt.Sprintf("the script's runner couldn't start: %v", err)}
	}
	defer cleanup()
	maxRSS := r.MaxRSS
	if maxRSS <= 0 {
		maxRSS = DefaultMaxRSS
	}
	if r.Reserve != nil {
		release, err := r.Reserve(ctx, maxRSS)
		if err != nil {
			for _, f := range confined.ExtraFiles {
				f.Close()
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &Refused{fmt.Sprintf("the script's runner couldn't have its %d MiB of memory: %v", maxRSS>>20, err)}
		}
		defer release()
	}
	memory := r.Memory
	if memory == nil {
		memory = memoryOf
	}
	out := &Outcome{}
	stopped, err := run(ctx, confined, job, maxRSS, memory, r.Helpers, out)
	if err != nil {
		return nil, err
	}
	switch stopped {
	case stopTimeout:
		out.err, out.line = fmt.Sprintf("The script ran past %s, so it was stopped. What it printed before then is above.", job.Limit), 0
	case stopVanished:
		out.err, out.line = "The script's runner stopped without finishing: it may have run out of memory.", 0
	case stopMemory:
		out.err, out.line = fmt.Sprintf("The script's runner needed more than %d MiB of memory, so it was stopped. Keep less in variables.", maxRSS>>20), 0
	case stopTooLong:
		out.err, out.line = fmt.Sprintf("The script printed or returned more than %d MiB at once, so it was stopped. Print less at a time.", maxLine>>20), 0
	}
	return out, nil
}

// memoryOf keeps the default reader testable without requiring memory pressure.
var memoryOf = procmem.GroupMemory

type stopReason int

const (
	stopDone stopReason = iota
	stopTimeout
	stopVanished
	stopMemory
	stopTooLong
)

// clock is a deadline that can be held.
type clock struct {
	mu      sync.Mutex
	left    time.Duration
	since   time.Time
	held    int
	timer   *time.Timer
	expired chan struct{}
	once    sync.Once
}

func newClock(limit time.Duration) *clock {
	c := &clock{left: limit, expired: make(chan struct{})}
	c.since = time.Now()
	c.timer = time.AfterFunc(limit, c.expire)
	return c
}

func (c *clock) expire() { c.once.Do(func() { close(c.expired) }) }

func (c *clock) hold() func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held++
	if c.held == 1 && c.timer != nil {
		if c.timer.Stop() {
			c.left -= time.Since(c.since)
		}
		c.timer = nil
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.held--
			if c.held == 0 {
				c.since = time.Now()
				c.timer = time.AfterFunc(max(c.left, 0), c.expire)
			}
		})
	}
}

func (c *clock) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
	}
}

// run starts the runner, gives it the code, answers its steps, and kills it, and
// everything it started, at the deadline or the memory cap.
func run(ctx context.Context, confined tools.Command, job Job, maxRSS int64, memory func(int) (int64, error), helpers *tools.Helpers, out *Outcome) (stopReason, error) {
	cmd := exec.Command(confined.Argv[0], confined.Argv[1:]...)
	cmd.Env, cmd.Dir, cmd.ExtraFiles = confined.Env, confined.Dir, confined.ExtraFiles
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		for _, f := range confined.ExtraFiles {
			f.Close()
		}
		return 0, &Refused{fmt.Sprintf("the script's runner couldn't start: %v", err)}
	}
	for _, f := range confined.ExtraFiles {
		f.Close()
	}
	pgid := cmd.Process.Pid
	forget := helpers.Record("script runner", pgid)
	var once sync.Once
	kill := func() {
		once.Do(func() {
			procmem.Kill(pgid)
			_ = cmd.Process.Kill()
		})
	}
	defer func() {
		kill()
		_ = cmd.Wait()
		forget()
	}()

	api := job.API
	refusal := api.Refusal
	if refusal == "" {
		refusal = "StepRefusal"
	}
	objects := api.Objects
	if objects == nil {
		objects = []Object{}
	}
	payload, err := json.Marshal(map[string]any{
		"code": job.Code, "timeout_ms": job.Limit.Milliseconds(),
		"refusal": refusal, "aliases": api.Aliases, "objects": objects, "servers": api.Servers,
	})
	if err != nil {
		return 0, err
	}
	if _, err := stdin.Write(append(payload, '\n')); err != nil {
		return stopVanished, nil
	}

	lines := make(chan msg)
	ended := make(chan struct{})
	// tooLong is set before ended closes when what ended it was a line over maxLine.
	var tooLong atomic.Bool
	go func() {
		defer close(ended)
		r := bufio.NewReaderSize(stdout, 64<<10)
		for {
			line, err := readLine(r)
			if errors.Is(err, errLineTooLong) {
				tooLong.Store(true)
			}
			if err != nil {
				return
			}
			var m msg
			if json.Unmarshal(line, &m) != nil {
				return // a runner that doesn't speak the protocol has nothing more to say
			}
			select {
			case lines <- m:
			case <-ctx.Done():
				return
			}
		}
	}()

	clock := newClock(job.Limit)
	defer clock.stop()
	failedReads := 0
	tick := time.NewTicker(sample)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			kill()
			return 0, ctx.Err()
		case <-clock.expired:
			kill()
			return stopTimeout, nil
		case <-ended:
			if tooLong.Load() {
				kill()
				return stopTooLong, nil
			}
			return stopVanished, nil
		case <-tick.C:
			held, err := memory(pgid)
			if err != nil {
				failedReads++
				if failedReads >= procmem.MaxReadFailures {
					kill()
					return 0, fmt.Errorf("the script's runner memory could not be measured after %d consecutive attempts, so it was stopped: %w", failedReads, err)
				}
				continue
			}
			failedReads = 0
			if held > maxRSS {
				kill()
				return stopMemory, nil
			}
		case m := <-lines:
			switch m.T {
			case "log":
				out.log(m.Text)
			case "done":
				if m.Value != nil {
					out.value = m.Value
				}
				if m.Error != nil {
					out.err, out.line = cut(*m.Error, 2000), m.Line
				}
				return stopDone, nil
			case "call":
				reply := answer(ctx, job, m, clock, out)
				// A step that ran past the deadline has its answer dropped.
				select {
				case <-clock.expired:
					kill()
					return stopTimeout, nil
				default:
				}
				data, _ := json.Marshal(reply)
				if _, err := io.WriteString(stdin, string(data)+"\n"); err != nil {
					return stopVanished, nil
				}
			}
		}
	}
}

// answer takes one step the runner asked for.
func answer(ctx context.Context, job Job, m msg, c *clock, out *Outcome) map[string]any {
	reply := map[string]any{"id": m.ID}
	out.Steps++
	if out.Steps > MaxSteps {
		reply["error"] = fmt.Sprintf("A script can take at most %d steps.", MaxSteps)
		return reply
	}
	args := json.RawMessage(m.Args)
	var check map[string]json.RawMessage
	if len(args) > MaxArgs || json.Unmarshal(args, &check) != nil || check == nil {
		reply["error"] = "A step's arguments must be a small object."
		return reply
	}
	got := job.Do(ctx, Step{N: out.Steps, Object: m.Obj, Op: m.Op, Args: args}, c.hold)
	out.label(got.Labels)
	if got.Refusal != "" {
		reply["error"] = got.Refusal
	} else {
		reply["value"] = got.Text
	}
	return reply
}

var errLineTooLong = errors.New("line too long")

// readLine is one line, refusing one longer than maxLine.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, more, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, part...)
		if len(line) > maxLine {
			return nil, errLineTooLong
		}
		if !more {
			return line, nil
		}
	}
}

// cut shortens text to n bytes at most, on a rune boundary.
func cut(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return strings.ToValidUTF8(text[:n], "") + "…"
}
