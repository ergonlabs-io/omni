package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	defaultBashTimeout = 2 * time.Minute
	maxBashTimeout     = 10 * time.Minute
	maxBashOutput      = 20_000
)

// Bash is the bash tool. A command runs on pipes with stdin closed, because
// anything that asks a question has nobody to answer it, unless the call asks
// for a terminal. Its process group ends with it. A command that outlasts its
// deadline moves to Processes rather than being killed: the time already
// spent on it isn't thrown away.
type Bash struct {
	// Processes owns commands that move to the background. Required.
	Processes *Processes
	// OutputDir, if set, keeps the full output of any command that doesn't
	// fit in its result, so the model can go back for what was left out.
	OutputDir string
}

var _ Tool = (*Bash)(nil)

type bashInput struct {
	Command   string `json:"command"`
	TimeoutMs int64  `json:"timeout_ms,omitempty"`
	TTY       bool   `json:"tty,omitempty"`
}

// bashOutput is what the model gets. A command that is still running has a
// TaskID and no exit status.
type bashOutput struct {
	Output      string       `json:"output"`
	ExitCode    *int         `json:"exitCode,omitempty"`
	Signal      string       `json:"signal,omitempty"`
	TaskID      event.TaskID `json:"taskId,omitempty"`
	WallMs      int64        `json:"wallMs"`
	OutputBytes int64        `json:"outputBytes"`
	OutputFile  string       `json:"outputFile,omitempty"`
	Note        string       `json:"note,omitempty"`
}

func (*Bash) Name() string { return "bash" }

func (*Bash) Render(string) ToolSpec {
	return ToolSpec{
		Name: "bash",
		Description: "Run a command in bash, from the workspace, with stdin closed. Long output keeps its start and end. " +
			"A command still running at the timeout keeps running in the background.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"command":{"type":"string"},` +
			`"timeout_ms":{"type":"integer","description":"Wait this long before moving to the background. Default 120000, max 600000"},` +
			`"tty":{"type":"boolean","description":"Run in a terminal, for programs that need one"}` +
			`},"required":["command"],"additionalProperties":false}`),
	}
}

// Classify reads the command, and anything it can't read isn't read-only.
// Input that doesn't even parse gets the strictest answer.
func (*Bash) Classify(input json.RawMessage) Effect {
	var in bashInput
	if err := decode(input, &in); err != nil {
		return External
	}
	return classifyCommand(in.Command)
}

func (b *Bash) Run(ctx context.Context, call Call, env Env) (Result, error) {
	var in bashInput
	err := decode(call.Input, &in)
	info := CallInfo{Kind: event.ToolKindExecute, Title: title(in.Command)}
	return Report(call, env, info, func() (Result, error) {
		if err != nil {
			return failure("%v", err)
		}
		return b.run(ctx, call, in, env)
	})
}

func (b *Bash) run(ctx context.Context, call Call, in bashInput, env Env) (Result, error) {
	switch {
	case b.Processes == nil:
		return Result{}, errors.New("tools: bash: no process table")
	case env.Workspace == "":
		return Result{}, errors.New("tools: bash: no workspace")
	case in.Command == "":
		return failure("command is required")
	case in.TimeoutMs < 0:
		return failure("timeout_ms can't be negative")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	cmd, err := confine(env, Command{
		Argv: []string{shell(), "-c", in.Command},
		Env:  commandEnv(in.TTY),
		Dir:  env.Workspace,
	})
	if err != nil {
		return failure("sandbox refused the command: %v", err)
	}
	out := newCapture(maxBashOutput, b.OutputDir)
	started := time.Now()
	p, err := startProcess(spawn{Command: cmd, TTY: in.TTY, Stdout: out})
	if err != nil {
		out.close()
		return failure("start command: %v", err)
	}

	deadline := time.NewTimer(foregroundTimeout(in.TimeoutMs))
	defer deadline.Stop()
	select {
	case <-p.done:
	case <-ctx.Done():
		p.stop(b.Processes.grace())
		out.close()
		res, err := finished(p, out, started)
		if err != nil {
			return res, err
		}
		return res, ctx.Err()
	case <-deadline.C:
		if p.ended() {
			break
		}
		id := event.TaskID("bash-" + call.ID)
		adoptErr := b.Processes.adopt(id, p, out, env.Sink)
		if adoptErr == nil {
			return moved(id, out, started)
		}
		p.stop(b.Processes.grace())
		out.close()
		res, err := finished(p, out, started)
		if err != nil {
			return res, err
		}
		return annotate(res, fmt.Sprintf("hit its deadline and was killed: %v", adoptErr))
	}
	out.close()
	return finished(p, out, started)
}

func foregroundTimeout(ms int64) time.Duration {
	if ms == 0 {
		return defaultBashTimeout
	}
	if ms >= int64(maxBashTimeout/time.Millisecond) {
		return maxBashTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

// finished reports a command that has ended.
func finished(p *process, out *capture, started time.Time) (Result, error) {
	snap := out.snapshot()
	res := bashOutput{
		Output:      snap.text,
		WallMs:      time.Since(started).Milliseconds(),
		OutputBytes: snap.total,
		OutputFile:  snap.file,
	}
	end := p.exit()
	switch {
	case !end.Finished:
		res.Note = "the command could not be stopped and may still be running"
	case end.Signal != "":
		res.Signal = end.Signal
	default:
		res.ExitCode = &end.Code
	}
	if end.Finished && p.stragglers {
		res.Note = "the command left processes running, and they were stopped when it ended"
	}
	result, err := success(res)
	result.IsError = !end.Finished || end.Signal != "" || end.Code != 0
	return result, err
}

// moved reports a command that outlived its deadline and keeps running.
func moved(id event.TaskID, out *capture, started time.Time) (Result, error) {
	snap := out.snapshot()
	wall := time.Since(started)
	return success(bashOutput{
		Output:      snap.text,
		TaskID:      id,
		WallMs:      wall.Milliseconds(),
		OutputBytes: snap.total,
		OutputFile:  snap.file,
		Note: fmt.Sprintf("still running after %s: moved to the background as task %s, and not killed. "+
			"This is its output so far.", wall.Round(time.Millisecond), id),
	})
}

func annotate(res Result, note string) (Result, error) {
	var out bashOutput
	if err := json.Unmarshal(res.Output, &out); err != nil {
		return res, err
	}
	out.Note = note
	updated, err := success(out)
	updated.IsError = true
	return updated, err
}

// confine applies the session's sandbox, if it has one. This is the only way
// a tool gets a command it can start.
func confine(env Env, cmd Command) (Command, error) {
	if env.Sandbox == nil {
		return cmd, nil
	}
	return env.Sandbox.Confine(cmd)
}

// commandEnv is the caller's environment made safe for a command nobody is
// watching: nothing that opens a pager or an editor, or asks for a password,
// or colours its output. Later entries win.
func commandEnv(tty bool) []string {
	term := "dumb"
	if tty {
		term = "xterm-256color"
	}
	return append(os.Environ(),
		"TERM="+term,
		"NO_COLOR=1",
		"COLORTERM=",
		"PAGER=cat",
		"MANPAGER=cat",
		"GIT_PAGER=cat",
		"GH_PAGER=cat",
		"EDITOR=true",
		"VISUAL=true",
		"GIT_EDITOR=true",
		"GIT_TERMINAL_PROMPT=0",
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
	)
}

func shell() string {
	if path, err := exec.LookPath("bash"); err == nil {
		return path
	}
	return "/bin/sh"
}
