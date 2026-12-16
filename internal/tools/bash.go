package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/sessionbus"
)

const (
	defaultBashTimeout = 2 * time.Minute
	maxBashTimeout     = 10 * time.Minute
	maxBashOutput      = 20_000
	maxWatch           = 1 << 10
)

// Bash is the bash tool. A command runs on pipes with stdin closed, because
// anything that asks a question has nobody to answer it, unless the call asks
// for a terminal. Its process group ends with it. A command that outlasts its
// deadline moves to Processes rather than being killed: the time already
// spent on it isn't thrown away. One that's meant to go on from the start asks to
// run in the background, and has a stdin to write to, and a call with task talks to
// it from then on: the tool list is fixed, so all of this has to live in here.
type Bash struct {
	// Processes owns commands that move to the background. Required.
	Processes *Processes
	// ChildWait is set for a child session, whose result reaches its parent only once
	// its background commands have ended, or after this long, when they are ended
	// unfinished. Its model is told when one starts, so it stops what it doesn't need.
	ChildWait time.Duration
	// OutputDir, if set, keeps the full output of any command that doesn't
	// fit in its result, so the model can go back for what was left out.
	OutputDir string
	// Admit asks for room for a command in the background, and the caller holds done
	// until the command is in the table, so that what it was told still holds. Nil
	// means nothing limits them.
	Admit func(ctx context.Context) (done func(), err error)
	// FullWait is how long a command has to have run to move into a tree with no room.
	// Default defaultBashTimeout.
	FullWait time.Duration
}

// RedactedNote is why a model shouldn't write what it was shown back to a file: a
// pattern takes out code that looks like a secret as readily as the secret.
const RedactedNote = redacted + " stands in for what looked like a secret, so this isn't the exact text"

// childNote is what a child's model has to know of a command in its background: its
// parent hears nothing until the command ends, or until ChildWait has passed and it
// is ended unfinished. A server or a watcher never ends by itself.
func (b *Bash) childNote(id event.TaskID) string {
	if b.ChildWait <= 0 {
		return ""
	}
	return fmt.Sprintf(" Your result reaches your parent only once your background commands have ended, or %s after your turn ends,"+
		" when they are stopped unfinished. Stop any you don't need, such as a server or a watcher, before you finish (task %q, signal \"kill\").",
		b.ChildWait, id)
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
	// Background starts the command as a task and returns its handle. Watch is a
	// pattern for its output, and a match is an event.
	Background bool   `json:"background,omitempty"`
	Watch      string `json:"watch,omitempty"`
	// Task talks to a running task, in place of a command: Watch replaces its
	// pattern, Stdin writes to it and Signal is a signal's name, kill or eof. Offset
	// reads its output, and is where reading starts: a negative one counts from the end.
	Task   event.TaskID `json:"task,omitempty"`
	Stdin  string       `json:"stdin,omitempty"`
	Signal string       `json:"signal,omitempty"`
	Offset *int64       `json:"offset,omitempty"`
	// AskPerson puts a command to the person even where it could run unasked: in a
	// session that has read outside content, a plain command runs with no network and
	// writes only to its own folder, without asking (see the loop's lane). It is
	// left out of the schema, which every request carries: only a step that ran
	// unasked and couldn't do what it needed wants it, and that step's result names it.
	AskPerson bool `json:"ask_person,omitempty"`
}

// bashOutput is what the model gets. A command that is still running has a
// TaskID and no exit status.
type bashOutput struct {
	Output      string       `json:"output"`
	ExitCode    *int         `json:"exitCode,omitempty"`
	Signal      string       `json:"signal,omitempty"`
	TaskID      event.TaskID `json:"taskId,omitempty"`
	WallMs      int64        `json:"wallMs"`
	OutputBytes int64        `json:"outputBytes"` // as redacted, so the size of OutputFile
	OutputFile  string       `json:"outputFile,omitempty"`
	Note        string       `json:"note,omitempty"`
}

// taskOutput is what the model gets for a call with task.
type taskOutput struct {
	TaskID      event.TaskID    `json:"taskId"`
	State       event.TaskState `json:"state,omitempty"`
	ExitCode    *int            `json:"exitCode,omitempty"`
	Signal      string          `json:"signal,omitempty"`
	Output      *string         `json:"output,omitempty"`
	Offset      int64           `json:"offset,omitempty"`
	NextOffset  int64           `json:"nextOffset,omitempty"`
	OutputBytes int64           `json:"outputBytes,omitempty"`
}

func (*Bash) Name() string { return "bash" }

func (*Bash) Render(string) ToolSpec {
	return ToolSpec{
		Name: "bash",
		Description: "Run a command in bash, from the workspace, stdin closed. " +
			"Past its timeout it goes to the background. " +
			"background returns a taskId; its exit or a watch match arrives as a message. task in place of command acts on one. " +
			"Writes only the session's read-write folders, no network: for more, set escalate and justification, which need approval.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{` +
			`"command":{"type":"string"},` +
			`"timeout_ms":{"type":"integer","description":"Default 120000, max 600000"},` +
			`"tty":{"type":"boolean"},` +
			`"background":{"type":"boolean"},` +
			`"watch":{"type":"string","description":"Regex for output lines"},` +
			`"task":{"type":"string"},` +
			`"stdin":{"type":"string"},` +
			`"signal":{"type":"string","description":"TERM, INT..., kill, or eof to close stdin"},` +
			`"offset":{"type":"integer","description":"Read output from here; negative is from the end"},` +
			`"escalate":{"type":"string","enum":["network","full"],"description":"For this command. full adds writes anywhere"},` +
			`"justification":{"type":"string"}` +
			`}}`),
	}
}

// Classify reads the command, and anything it can't read isn't read-only.
// Input that doesn't even parse gets the strictest answer.
func (*Bash) Classify(input json.RawMessage) Effect {
	var in bashInput
	if err := decode(input, &in); err != nil {
		return External
	}
	switch {
	case in.Task != "" && in.Stdin == "" && in.Signal == "":
		return ReadOnly
	case in.Task != "", in.Escalate != EscalateNone:
		return External
	case in.Background:
		// What it does from here on isn't in any call, whatever its text says.
		return max(classifyCommand(in.Command), Mutating)
	}
	return classifyCommand(in.Command)
}

func (b *Bash) Run(ctx context.Context, call Call, env Env) (Result, error) {
	var in bashInput
	err := decode(call.Input, &in)
	if err == nil && in.Task != "" {
		info := CallInfo{Kind: event.ToolKindExecute, Title: title("task " + string(in.Task))}
		return Report(call, env, info, func() (Result, error) {
			// What is sent to a running shell is a command too.
			if in.Stdin != "" {
				if err := MarkCommandDownloads(env, in.Stdin, true); err != nil {
					return TaintFailed(err)
				}
			}
			return thenAskEgress(ctx, call, "", env)(b.talk(ctx, in))
		})
	}
	info := CallInfo{Kind: event.ToolKindExecute, Title: title(in.Command)}
	return reportProcess(call, env, info, func(started func(event.ProcessRef) error) (Result, error) {
		if err != nil {
			return failure("%v", err)
		}
		return thenAskEgress(ctx, call, in.Command, env)(b.run(ctx, call, in, env, started))
	})
}

// thenAskEgress follows a call with the questions its commands, or a background
// one's, left for a person: see askEgress.
func thenAskEgress(ctx context.Context, call Call, command string, env Env) func(Result, error) (Result, error) {
	return func(res Result, err error) (Result, error) {
		if err != nil {
			return res, err
		}
		note, err := askEgress(ctx, call, command, env)
		if err != nil {
			return res, err
		}
		return withNote(res, note)
	}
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
	case in.Stdin != "" || in.Signal != "" || in.Offset != nil:
		return failure("stdin, signal and offset need task")
	case in.Background && in.TimeoutMs != 0:
		return failure("a background command has no timeout")
	case in.Watch != "" && !in.Background:
		return failure("watch needs background or task")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	watch, err := compileWatch(in.Watch)
	if err != nil {
		return failure("%v", err)
	}

	if in.Escalate != EscalateNone && !granted(ctx, call, in.Escalate) {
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
	// What a command with network prints could be anything from anywhere, and so could
	// what it leaves for later, so the session is marked before it starts. That covers a
	// command that fails or times out partway, and its output in the background. With
	// the egress proxy it can reach a registry before taint, and github.com or anything
	// else only once the session is marked for it: see egress.Tainting and askEgress.
	if cmd.Network && !cmd.Proxied {
		if err := MarkTaint(env, TaintNetwork); err != nil {
			if cmd.Cleanup != nil {
				cmd.Cleanup()
			}
			return TaintFailed(err)
		}
	}
	// What it prints of a granted folder is outside content, as read's would be, so the
	// session is marked before it starts, for the same reasons: see MarkCommandReads.
	if err := MarkCommandReads(env, cmd.Reads, in.Command, in.Background); err != nil {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return TaintFailed(err)
	}
	if err := MarkCommandDownloads(env, in.Command, false); err != nil {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return TaintFailed(err)
	}
	if in.Background {
		return b.background(ctx, call, in, cmd, watch, env, report)
	}
	// `omni doc` reaches the session for as long as this call lasts, and no longer:
	// a command that outlives it in the background gets no answer.
	// What `omni doc` shows the model goes with this call's result. Only a model that
	// can be shown images gets a place for them.
	if env.Images != nil {
		env.Shown = &Shown{}
	}
	stopDocs := serveDocuments(ctx, &cmd, env)
	defer stopDocs()
	finished := func(p *process, out *capture, started time.Time, env Env) (Result, error) {
		stopDocs()
		res, err := finished(p, out, started, env)
		if !p.ended() {
			// It couldn't be stopped, and may still be running.
			b.Processes.leftBehind()
		}
		res.Images = append(res.Images, env.Shown.Images()...)
		return res, err
	}
	out := newCapture(maxBashOutput, b.OutputDir)
	out.redact = env.Secrets.output()
	started := time.Now()
	p, err := startProcess(spawn{Command: cmd, TTY: in.TTY, Stdout: out, Left: b.Processes.leftBehind})
	if err != nil {
		out.close()
		return failure("start command: %v", err)
	}
	// A leader that can't be read has already gone, or this platform can't say, and
	// either way there is nothing a later process could safely signal.
	if ref, err := p.identify(); err == nil {
		if err := report(ref); err != nil {
			b.stop(p, out)
			return Result{}, err
		}
	}

	deadline := time.NewTimer(foregroundTimeout(in.TimeoutMs))
	defer deadline.Stop()
wait:
	for {
		select {
		case <-p.done:
			break wait
		case <-ctx.Done():
			b.stop(p, out)
			res, err := finished(p, out, started, env)
			if err != nil {
				return res, err
			}
			return res, ctx.Err()
		case <-deadline.C:
		}
		if p.ended() {
			break
		}
		if cmd.Unasked {
			// A step nobody was asked about ends at its deadline: it doesn't go on
			// beside the steps a person says yes to.
			b.stop(p, out)
			return finished(p, out, started, env)
		}
		admitted, later := b.moving(ctx, started)
		if later > 0 {
			deadline.Reset(later)
			continue
		}
		defer admitted()
		id := event.TaskID(taskPrefix + call.ID)
		tk, adoptErr := b.Processes.open(id, nil, env.Secrets)
		if adoptErr == nil {
			// Read after a command moves, it has no stdin: it ran with none.
			if adoptErr = b.Processes.adopt(tk, p, out, nil, env.Sink); adoptErr == nil {
				if cmd.Background != nil {
					cmd.Background()
				}
				return b.moved(id, started)
			}
			tk.log.discard()
		}
		b.stop(p, out)
		res, err := finished(p, out, started, env)
		if err != nil {
			return res, err
		}
		return annotate(res, fmt.Sprintf("hit its deadline and was killed: %v", adoptErr))
	}
	out.close()
	return finished(p, out, started, env)
}

// admit asks for room for a command in the background.
func (b *Bash) admit(ctx context.Context) (func(), error) {
	if b.Admit == nil {
		return func() {}, nil
	}
	return b.Admit(ctx)
}

// moving decides on a command that has reached its deadline. It is already running, so
// a tree with no room doesn't stop it: killing it would throw away what it has done
// and start no fewer commands, and it counts from here, so that nothing new starts
// until the tree is back under its limit. All a full tree does is hold it to the time
// any command gets, or a short timeout_ms would be a way round the limit. later says
// how much longer that is.
func (b *Bash) moving(ctx context.Context, started time.Time) (done func(), later time.Duration) {
	done, err := b.admit(ctx)
	if err == nil {
		return done, 0
	}
	wait := b.FullWait
	if wait == 0 {
		wait = defaultBashTimeout
	}
	return func() {}, wait - time.Since(started)
}

// stop ends a foreground command before its time, and its output there.
func (b *Bash) stop(p *process, out *capture) {
	p.stop(b.Processes.grace())
	out.cutOff()
	out.close()
}

// background starts a command that's meant to go on after the call. Its log is ready
// before it starts, so nothing it says is missed, and there's no capture: output
// reaches the model from the log or not at all.
func (b *Bash) background(ctx context.Context, call Call, in bashInput, cmd Command, watch *regexp.Regexp, env Env, report func(event.ProcessRef) error) (Result, error) {
	id := event.TaskID(taskPrefix + call.ID)
	fail := func(format string, args ...any) (Result, error) {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return failure(format, args...)
	}
	admitted, err := b.admit(ctx)
	if err != nil {
		res, failed := fail("the command did not run: %v", err)
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return res, failed
	}
	defer admitted()
	tk, err := b.Processes.open(id, watch, env.Secrets)
	if err != nil {
		return fail("start command: %v", err)
	}
	s := spawn{Command: cmd, TTY: in.TTY, Stdout: tk.log, Left: b.Processes.leftBehind}
	var stdin io.WriteCloser
	// An approval covers the command it was shown. Whatever could be typed into an
	// escalated shell afterwards is something nobody approved, so one gets no stdin.
	if in.Escalate == EscalateNone && !in.TTY {
		r, w, err := os.Pipe()
		if err != nil {
			tk.log.discard()
			return fail("start command: %v", err)
		}
		defer r.Close()
		s.Stdin, stdin = r, w
	}
	p, err := startProcess(s)
	if err != nil {
		if stdin != nil {
			stdin.Close()
		}
		tk.log.discard()
		return failure("start command: %v", err)
	}
	if in.Escalate == EscalateNone && in.TTY {
		stdin = terminalInput{p.stream}
	}
	stop := func() {
		p.stop(b.Processes.grace())
		if stdin != nil {
			stdin.Close()
		}
		tk.log.discard()
	}
	if ref, err := p.identify(); err == nil {
		if err := report(ref); err != nil {
			stop()
			return Result{}, err
		}
	}
	if err := b.Processes.adopt(tk, p, nil, stdin, env.Sink); err != nil {
		stop()
		return failure("start command: %v", err)
	}
	if cmd.Background != nil {
		cmd.Background()
	}
	note := "started in the background as task " + string(id) + ". Its end arrives as a message once your turn ends; " +
		"to wait for it now, call bash with task and timeout_ms instead of sleeping."
	if stdin == nil {
		note += " It has no stdin, because it runs with escalated access."
	}
	note += b.childNote(id)
	return success(bashOutput{TaskID: id, Note: note})
}

// terminalInput is what a program in a terminal reads, where the end of input is a
// character, because the terminal itself goes on.
type terminalInput struct{ *os.File }

func (t terminalInput) Close() error {
	_, err := t.File.Write([]byte{4})
	return err
}

// talk acts on a running task, and reads its output if the call asks or that's all
// the call does.
func (b *Bash) talk(ctx context.Context, in bashInput) (Result, error) {
	switch {
	case b.Processes == nil:
		return Result{}, errors.New("tools: bash: no process table")
	case in.Command != "" || in.Background || in.TTY || in.Escalate != EscalateNone:
		return failure("a call with task takes no command, background, tty or escalate")
	case in.TimeoutMs < 0:
		return failure("timeout_ms can't be negative")
	case in.TimeoutMs > 0 && (in.Stdin != "" || in.Signal != ""):
		// Writing and signalling aren't reads, so a message sent now couldn't cut the wait.
		return failure("timeout_ms waits for a task to end and goes without stdin and signal: send first, then wait")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	out := taskOutput{TaskID: in.Task}
	if in.Watch != "" {
		watch, err := compileWatch(in.Watch)
		if err != nil {
			return failure("%v", err)
		}
		if err := b.Processes.Watch(in.Task, watch); err != nil {
			return taskFailure(in.Task, err)
		}
	}
	if in.Stdin != "" {
		if err := b.Processes.Write(in.Task, "", in.Stdin); err != nil {
			return taskFailure(in.Task, err)
		}
	}
	var killed *TaskStatus
	switch signal := strings.ToLower(in.Signal); signal {
	case "":
	case "kill", "sigkill":
		status, err := b.Processes.Kill(in.Task, true)
		if err != nil {
			return taskFailure(in.Task, err)
		}
		killed = &status
	case "eof":
		if err := b.Processes.CloseStdin(in.Task); err != nil {
			return taskFailure(in.Task, err)
		}
	default:
		if err := b.Processes.Signal(in.Task, signal); err != nil {
			return taskFailure(in.Task, err)
		}
	}
	// timeout_ms is how long to wait for the task to end, so that a model that needs
	// the result in this turn doesn't have to sleep and look again.
	if in.TimeoutMs > 0 {
		if err := b.Processes.Wait(ctx, in.Task, foregroundTimeout(in.TimeoutMs)); err != nil {
			if ctx.Err() != nil {
				return Result{}, ctx.Err()
			}
			return taskFailure(in.Task, err)
		}
	}
	if in.Offset != nil || in.TimeoutMs > 0 || (in.Stdin == "" && in.Signal == "" && in.Watch == "") {
		var offset int64
		switch {
		case in.Offset != nil:
			offset = *in.Offset
		case in.TimeoutMs > 0:
			offset = -maxBashOutput // after a wait it's the end that says how it went
		}
		chunk, err := b.Processes.Read(in.Task, offset, maxBashOutput)
		if err != nil {
			return taskFailure(in.Task, err)
		}
		out.Output, out.Offset, out.NextOffset, out.OutputBytes = &chunk.Text, chunk.Offset, chunk.Next, chunk.End
	}
	status, ok := b.Processes.Status(in.Task)
	if killed != nil {
		status, ok = *killed, true
	}
	if ok {
		out.State, out.ExitCode, out.Signal = status.State, status.ExitCode, status.Signal
	}
	return success(out)
}

func taskFailure(id event.TaskID, err error) (Result, error) {
	switch {
	case errors.Is(err, ErrNoTask):
		return failure("there is no task %s", id)
	case errors.Is(err, ErrTaskEnded):
		return failure("task %s has ended", id)
	case errors.Is(err, ErrNoStdin):
		return failure("task %s has no stdin", id)
	case errors.Is(err, ErrStdinStuck):
		return failure("task %s isn't reading its stdin", id)
	}
	return failure("task %s: %v", id, err)
}

func compileWatch(pattern string) (*regexp.Regexp, error) {
	if pattern == "" {
		return nil, nil
	}
	if len(pattern) > maxWatch {
		return nil, fmt.Errorf("watch is over %d bytes", maxWatch)
	}
	watch, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("watch: %v", err)
	}
	return watch, nil
}

// EscalationReach says what a level opens on this machine, for a command in sb.
func EscalationReach(esc Escalation, sb Sandbox) string {
	// With no sandbox of omni's, nothing below holds, whichever level was asked for.
	if SandboxOff(sb) && (esc == EscalateNetwork || esc == EscalateFull) {
		return externalReach
	}
	busOpen := runtime.GOOS == "linux" && sessionbus.Find(os.Getenv, os.Getuid()).Unhidden
	// Only a sandbox that says so shuts omni's own ports: Seatbelt does, and nothing
	// else, a session omni doesn't sandbox among them.
	shut := false
	if x, ok := sb.(interface{ ShutsOwnPorts() bool }); ok {
		shut = x.ShutsOwnPorts()
	}
	return escalationReach(runtime.GOOS, esc, busOpen, shut)
}

// SandboxOff says commands in sb run with no sandbox of omni's, so that nothing a
// person is told may say one holds them.
func SandboxOff(sb Sandbox) bool {
	x, ok := sb.(interface{ External() bool })
	return ok && x.External()
}

// externalReach is what a command reaches under sandbox.external.
const externalReach = "no limits from omni: its sandbox is turned off on this machine (sandbox.external), so the command " +
	"can reach and change whatever the machine lets it, and nothing omni protects stays closed."

// fullFloor is what full access leaves of the floor. The locks in a folder, git
// hooks among them, go only in the folders the session can write: full opens the
// rest of the machine with none, so the person approving is told.
const fullFloor = "Protected paths such as SSH keys, omni's own data and your shell startup files stay closed. " +
	"Git hooks and folders such as .vscode and .claude are protected only in this session's folders, " +
	"so the command can change them in other projects."

// egressReach is what network is short of full: see sandbox.Egress.
const egressReach = "network for this command, through omni's egress proxy, with the same folders: the package registries " +
	"while the session isn't tainted, and github.com, which taints the session, and any other host only once a person opens it. "

// escalationReach says what a level opens on goos. It is what an approver reads,
// so it has to be what the sandbox does there. Linux binds / under full, which
// brings every Unix socket on the machine with it but the session bus, which the
// sandbox covers, since the keychain answers there. busOpen says the bus has an
// address no mount can cover. macOS keeps every socket shut. Full has no egress
// proxy, so it reaches what this computer does: its own services on loopback, the
// local network, and a cloud machine's metadata address. portsShut says omni's own
// ports, the model proxy's among them, are shut to it, which Seatbelt does (see
// ownports) as the command starts: a server or a background command that runs on
// can reach one omni starts later. On Linux nothing a command runs under can tell one
// port from another, so they stay open.
func escalationReach(goos string, esc Escalation, busOpen, portsShut bool) string {
	const floor = "Protected paths stay closed."
	network := "network to anything this computer can reach, including services running on it " +
		"(such as omni's model proxy, databases and dev servers), your local network and cloud metadata addresses, "
	if portsShut {
		network = "network to anything this computer can reach, including services running on it " +
			"(such as databases and dev servers), your local network and cloud metadata addresses, " +
			"but not omni's own services that are running when it starts, such as its model proxy, "
	}
	switch {
	case esc == EscalateNetwork && goos == "linux":
		return egressReach + "Unix sockets outside the session's folders stay closed. " + floor
	case esc == EscalateNetwork:
		return egressReach + "Unix sockets stay closed. " + floor
	case esc == EscalateFull && goos == "linux" && busOpen:
		return network + "write access to the whole machine, and every Unix socket, " +
			"such as docker.sock, which can mean root, and the session bus, " +
			"which can read the keychain and MCP sign-ins. " + fullFloor
	case esc == EscalateFull && goos == "linux":
		return network + "write access to the whole machine, and every Unix socket, " +
			"such as docker.sock, which can mean root. The session bus, where the keychain answers, " +
			"stays closed. " + fullFloor
	case esc == EscalateFull:
		return network + "and write access to the whole machine. Unix sockets stay closed. " + fullFloor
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
	if !verdict.Decision.Asks() {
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
		Title:      EscalationTitle(in.Escalate, env.Sandbox),
		ReasonCode: event.ReasonSandboxEscalation,
		// Only this field carries the model's words. The rest is checked above or
		// fixed here, and in.Escalate is the value run hands the sandbox.
		Justification: in.Justification,
		Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	if verdict.Decision == policy.Person {
		req.ReasonCode = event.ReasonPersonOnly
	}
	decision, err := Ask(ctx, event.ItemID(call.ID+"-approval"), req, env)
	if err != nil {
		return Result{}, false, err
	}
	if decision.Decision != event.AllowOnce {
		res, err := failure("%s access was not approved, so the command did not run.%s", in.Escalate, decision.Said())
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
	if p.leftRunning {
		res.Note = strings.TrimPrefix(res.Note+"; a process the command started could not be stopped and may still be running", "; ")
	}
	if p.escaped {
		res.Note = strings.TrimPrefix(res.Note+"; a process that left the command's process group kept its output open and may still be running", "; ")
	}
	if snap.changed {
		res.Note = strings.TrimPrefix(res.Note+"; "+RedactedNote, "; ")
	}
	if notice := p.noticed(); notice != "" {
		res.Note = strings.TrimPrefix(res.Note+"; "+notice, "; ")
	}
	p.tellPerson(env.Sink)
	failed := !end.Finished || end.Signal != "" || end.Code != 0 || p.refused()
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

// moved reports a command that outlived its deadline and keeps running. Its output
// is the task's now, so this is the log's copy, with whatever that redacted.
func (b *Bash) moved(id event.TaskID, started time.Time) (Result, error) {
	wall := time.Since(started)
	chunk, err := b.Processes.Read(id, -maxBashOutput, maxBashOutput)
	if err != nil {
		return Result{}, err
	}
	note := fmt.Sprintf("still running after %s: moved to the background as task %s, and not killed. "+
		"This is the end of its output so far. It has no stdin. To wait for it, call bash with task and timeout_ms.", wall.Round(time.Millisecond), id) + b.childNote(id)
	return success(bashOutput{
		Output:      chunk.Text,
		TaskID:      id,
		WallMs:      wall.Milliseconds(),
		OutputBytes: chunk.End,
		Note:        note,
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
