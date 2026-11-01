package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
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
	// Escalate asks to widen the sandbox for this one command, which needs
	// approval. Justification is what the approver reads.
	Escalate      Escalation `json:"escalate,omitempty"`
	Justification string     `json:"justification,omitempty"`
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
			"One still running at the timeout moves to the background. " +
			"It can write only the session's read-write folders, and has no network: for more, set escalate and justification, which ask for approval.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"command":{"type":"string"},` +
			`"timeout_ms":{"type":"integer","description":"Default 120000, max 600000"},` +
			`"tty":{"type":"boolean","description":"Run in a terminal"},` +
			`"escalate":{"type":"string","enum":["network","full"],"description":` + strconv.Quote("Ask for more access for this command. "+
			"network: "+escalationReach(runtime.GOOS, EscalateNetwork)+" "+
			"full: "+escalationReach(runtime.GOOS, EscalateFull)) + `},` +
			`"justification":{"type":"string","description":"Required with escalate"}` +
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
	if in.Escalate != EscalateNone {
		return External
	}
	return classifyCommand(in.Command)
}

func (b *Bash) Run(ctx context.Context, call Call, env Env) (Result, error) {
	var in bashInput
	err := decode(call.Input, &in)
	info := CallInfo{Kind: event.ToolKindExecute, Title: title(in.Command)}
	return reportProcess(call, env, info, func(started func(event.ProcessRef) error) (Result, error) {
		if err != nil {
			return failure("%v", err)
		}
		return b.run(ctx, call, in, env, started)
	})
}

func (b *Bash) run(ctx context.Context, call Call, in bashInput, env Env, report func(event.ProcessRef) error) (Result, error) {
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

	if in.Escalate != EscalateNone {
		if res, ok, err := approveEscalation(ctx, call, in, env); !ok {
			return res, err
		}
	}
	cmd, err := confine(env, Command{
		Argv:       []string{shell(), "-c", in.Command},
		Env:        commandEnv(in.TTY),
		Dir:        env.Workspace,
		Escalation: in.Escalate,
	})
	if err != nil {
		return failure("sandbox refused the command: %v", err)
	}
	// What was approved is what runs, or nothing does.
	if cmd.Escalation != in.Escalate {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return failure("sandbox would run this with %q access, not the %q that was approved, so the command did not run", cmd.Escalation, in.Escalate)
	}
	out := newCapture(maxBashOutput, b.OutputDir)
	started := time.Now()
	p, err := startProcess(spawn{Command: cmd, TTY: in.TTY, Stdout: out})
	if err != nil {
		out.close()
		return failure("start command: %v", err)
	}
	// A leader that can't be read has already gone, or this platform can't say, and
	// either way there is nothing a later process could safely signal.
	if ref, err := Identify(p.pgid); err == nil {
		if err := report(ref); err != nil {
			p.stop(b.Processes.grace())
			out.close()
			return Result{}, err
		}
	}

	deadline := time.NewTimer(foregroundTimeout(in.TimeoutMs))
	defer deadline.Stop()
	select {
	case <-p.done:
	case <-ctx.Done():
		p.stop(b.Processes.grace())
		out.close()
		res, err := finished(p, out, started, env)
		if err != nil {
			return res, err
		}
		return res, ctx.Err()
	case <-deadline.C:
		if p.ended() {
			break
		}
		id := event.TaskID(taskPrefix + call.ID)
		adoptErr := b.Processes.adopt(id, p, out, env.Sink)
		if adoptErr == nil {
			return moved(id, out, started)
		}
		p.stop(b.Processes.grace())
		out.close()
		res, err := finished(p, out, started, env)
		if err != nil {
			return res, err
		}
		return annotate(res, fmt.Sprintf("hit its deadline and was killed: %v", adoptErr))
	}
	out.close()
	return finished(p, out, started, env)
}

// EscalationReach says what a level opens on this machine.
func EscalationReach(esc Escalation) string { return escalationReach(runtime.GOOS, esc) }

// escalationReach says what a level opens on goos. It is what an approver reads,
// so it has to be what the sandbox does there. Linux binds / under full, which
// brings every Unix socket on the machine with it. macOS keeps them shut.
func escalationReach(goos string, esc Escalation) string {
	const floor = "Protected paths stay closed."
	switch {
	case esc == EscalateNetwork:
		return "network for this command, with the same folders. Unix sockets stay closed. " + floor
	case esc == EscalateFull && goos == "linux":
		return "network, write access to the whole machine, and every Unix socket, " +
			"such as docker.sock, which can mean root. " + floor
	case esc == EscalateFull:
		return "network and write access to the whole machine. Unix sockets stay closed. " + floor
	}
	return ""
}

// approveEscalation asks the session's gate to let one command out of its usual
// bounds, with the question on the log. It reports whether the command may go
// ahead; if not, the result says why.
func approveEscalation(ctx context.Context, call Call, in bashInput, env Env) (Result, bool, error) {
	if in.Escalate != EscalateNetwork && in.Escalate != EscalateFull {
		res, err := failure("escalate must be network or full")
		return res, false, err
	}
	if strings.TrimSpace(in.Justification) == "" {
		res, err := failure("escalate needs a justification")
		return res, false, err
	}
	subject := event.Subject{Type: policy.SubjectTool, Tool: "bash", Command: in.Command, Escalation: in.Escalate}
	// A rule can refuse this but never grant it, so past here somebody is asked.
	verdict, err := env.Check(ctx, policy.Query{Subject: subject})
	if err != nil {
		return Result{}, false, err
	}
	if verdict.Decision != policy.Ask {
		res, err := failure("local policy does not allow %s access (%s), so the command did not run", in.Escalate, verdict.Source)
		return res, false, err
	}
	if env.Gate == nil {
		res, err := failure("this session has nobody to approve an escalation, so the command did not run")
		return res, false, err
	}
	req := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + call.ID),
		ToolCallID: call.ID,
		Subject:    subject,
		Title:      fmt.Sprintf("Run with %s access: %s", in.Escalate, escalationReach(runtime.GOOS, in.Escalate)),
		ReasonCode: event.ReasonSandboxEscalation,
		// Only this field carries the model's words. The rest is checked above or
		// fixed here, and in.Escalate is the value run hands the sandbox.
		Justification: in.Justification,
		Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	decision, err := Ask(ctx, event.ItemID(call.ID+"-approval"), req, env)
	if err != nil {
		return Result{}, false, err
	}
	if decision.Decision != event.AllowOnce {
		res, err := failure("%s access was not approved, so the command did not run", in.Escalate)
		return res, false, err
	}
	return Result{}, true, nil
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
func finished(p *process, out *capture, started time.Time, env Env) (Result, error) {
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
	if p.escaped {
		res.Note = strings.TrimPrefix(res.Note+"; a process that left the command's process group kept its output open and may still be running", "; ")
	}
	failed := !end.Finished || end.Signal != "" || end.Code != 0
	if (failed || gitLeftFiles(snap.text)) && env.Sandbox != nil {
		if hint := env.Sandbox.Explain(snap.text); hint != "" {
			res.Note = strings.TrimPrefix(res.Note+"; "+hint, "; ")
		}
	}
	result, err := success(res)
	result.IsError = failed
	return result, err
}

// gitLeftFiles says git carried on past a file it couldn't write. It says so and
// exits 0, so nothing else would explain why the file is as it was.
func gitLeftFiles(output string) bool {
	return strings.Contains(output, "unable to unlink old") || strings.Contains(output, "unable to create file")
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

// confine applies the session's sandbox. This is the only way a tool gets a
// command it can start.
func confine(env Env, cmd Command) (Command, error) {
	if env.Sandbox == nil {
		return Command{}, errNoSandbox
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
