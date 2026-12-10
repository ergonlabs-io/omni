// Package headless runs Claude Code or Codex with no terminal, for a session a client
// started. It speaks each agent's own headless protocol, stream-json for Claude Code
// and app-server for Codex, to the official binary, which runs as it is, on the
// person's own login. Nothing here signs in, reads a credential or changes a request:
// the agent's traffic goes through the launch process's proxy as a terminal session's
// does.
//
// The session's log is both ends of the line. What a client asks for, a message, an
// interrupt, a cancel or an answer to an approval, is an item on the log, and Run
// follows the log for them. What the agent does goes on the log as items: messages,
// tool calls, approvals it asks for, and the notices that start and end each turn.
// The launch process stays the session's single writer: Run appends through the
// same host the daemon reaches.
package headless

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Notice codes this package writes, besides the loop's turn notices.
const (
	// NoticeSignedOut is a turn the agent failed because its login is gone or has
	// expired. Its text gives the command to run in a terminal.
	NoticeSignedOut = "agent_signed_out"
	// NoticeAgentExited is the agent's process ending, which ends the session's run.
	NoticeAgentExited = "agent_exited"
	// NoticeAgentError is something the agent said went wrong outside a turn.
	NoticeAgentError = "agent_error"
)

// stopGrace is how long the agent has to exit once its input is closed, before it
// is sent SIGTERM, and then as long again before SIGKILL.
const stopGrace = 5 * time.Second

// maxLine is the longest line read from an agent. A tool result can be large.
const maxLine = 64 << 20

// Spec is one agent to run.
type Spec struct {
	// Path is the agent's binary, found the way a terminal launch finds it.
	Path string
	// Args are all of the agent's arguments, including those that make it headless.
	Args []string
	// Env is the whole environment, the proxy's steering included.
	Env []string
	// Dir is where the agent runs.
	Dir string
	// Log is the session's, through its host. Run appends to it and follows it.
	Log sessionlog.Log
	// Label is what the agent is called in a notice: "Claude Code", "Codex".
	Label string
	// Login is the command a person runs in a terminal to sign the agent in.
	Login string
	// Version is omni's, for the agent's handshake where it has one.
	Version string
	// Ready is called once, when the agent is running and the log is followed, so
	// whatever started this can say the session is there.
	Ready func()
}

// Kind picks a protocol.
type Kind string

const (
	Claude Kind = "claude"
	Codex  Kind = "codex"
)

// Args are what make an agent headless, ahead of omni's own for the launch: before
// them for Codex, whose app-server is a subcommand that the -c settings go in front
// of, and after for Claude Code.
func Args(kind Kind, launch []string) ([]string, error) {
	switch kind {
	case Claude:
		return append(append([]string{}, launch...),
			"--print",
			"--input-format=stream-json",
			"--output-format=stream-json",
			"--verbose",
			// The agent's own permission prompts come here rather than going to a
			// terminal there isn't one of, and Run asks the client.
			"--permission-prompt-tool=stdio",
		), nil
	case Codex:
		return append(codexSettings(launch), "app-server"), nil
	}
	return nil, fmt.Errorf("no headless mode for %q", kind)
}

// protocol is one agent's side of the conversation.
type protocol interface {
	// begin is called once the process runs. It may call r.ready.
	begin(r *runner) error
	// send starts a turn with a person's message.
	send(r *runner, text string) error
	// interrupt asks the agent to stop the turn it is on.
	interrupt(r *runner) error
	// line is one line the agent printed.
	line(r *runner, data []byte)
}

// Run runs the agent until the session is cancelled, ctx is done or the agent
// exits. A cancelled session or ctx is not an error.
func Run(ctx context.Context, kind Kind, spec Spec) error {
	var p protocol
	switch kind {
	case Claude:
		p = &claude{}
	case Codex:
		p = &codex{pending: map[int64]func(json.RawMessage, *rpcError){}}
	default:
		return fmt.Errorf("no headless mode for %q", kind)
	}
	r := &runner{spec: spec, p: p, approvals: map[event.ApprovalID]func(bool){}}
	return r.run(ctx)
}

// runner is what the protocols have in common: the process, the log and the turns.
// Everything but the readers runs on one goroutine, so none of it is locked.
type runner struct {
	spec Spec
	p    protocol

	stdin io.WriteCloser
	// outbox is what is waiting to go to stdin. A goroutine writes it, so that a
	// message larger than the pipe, sent while the agent is busy printing, can't stop
	// the event loop draining the agent's output.
	outbox *outbox
	stderr *tail

	ctx   context.Context
	up    bool // the agent can take a turn
	said  bool // Ready has been called
	queue []string

	started     bool // a turn has been started
	turn        event.TurnID
	interrupted bool
	// approvals are the agent's open questions, by the ID they have on the log.
	approvals map[event.ApprovalID]func(allow bool)
}

func (r *runner) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.ctx = ctx

	// Followed first, so nothing a client sends once Ready is called is missed. A
	// log this process just made holds nothing a client sent before.
	sub, err := r.spec.Log.Subscribe(ctx, r.spec.Log.Head()+1)
	if err != nil {
		return fmt.Errorf("following the session's log: %w", err)
	}

	cmd := exec.Command(r.spec.Path, r.spec.Args...)
	cmd.Env, cmd.Dir = r.spec.Env, r.spec.Dir
	// A group of its own, so that stopping it stops what it started as well.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	r.stderr = &tail{}
	cmd.Stderr = r.stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", r.spec.Label, err)
	}
	r.stdin = stdin
	r.outbox = newOutbox()
	go r.outbox.flush(stdin)

	lines := make(chan []byte, 64)
	readDone := make(chan error, 1)
	// The reader gets the channel, not the variable: the loop below rebinds ctx.
	cancelled := ctx.Done()
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64<<10), maxLine)
		for sc.Scan() {
			line := bytes.Clone(sc.Bytes())
			select {
			case lines <- line:
			case <-cancelled:
				readDone <- nil
				return
			}
		}
		readDone <- sc.Err()
	}()
	exited := make(chan error, 1)

	// The agent is stopped however this ends: its input closes, which ends both
	// agents' headless modes, and then it is told, and then made.
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		// What is queued gets a moment to go first. An agent that isn't reading
		// doesn't hold this up for long: closing the pipe frees the write.
		r.outbox.close(outboxDrain)
		_ = stdin.Close()
		go func() {
			select {
			case <-exited:
				return
			case <-time.After(stopGrace):
			}
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(stopGrace):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		}()
	}

	if err := r.p.begin(r); err != nil {
		stop()
		// The reader may be waiting to hand over a line nobody will take now.
		cancel()
		<-readDone
		_ = cmd.Wait()
		// So stop's goroutine ends, and doesn't signal a pid that has been reaped.
		close(exited)
		stopLeft(cmd.Process.Pid)
		return err
	}

	var result error
	runCtx := ctx
	follow := sub.Entries()
	writeFailed := r.outbox.failed
loop:
	for {
		select {
		case line := <-lines:
			r.p.line(r, line)
		case err := <-readDone:
			// The agent closed its output, which it does as it exits. What it
			// printed last is still in lines.
			for len(lines) > 0 {
				r.p.line(r, <-lines)
			}
			asked := stopped
			stop()
			werr := cmd.Wait()
			close(exited)
			stopLeft(cmd.Process.Pid)
			if !asked {
				// An agent that goes with a turn open, before it has taken one, or
				// with a failure status didn't finish what it was asked: the run
				// fails, so a command that runs it doesn't exit as if it had.
				gone := r.turn != "" || !r.started || err != nil || werr != nil
				text := r.exited(errors.Join(err, werr))
				if gone && result == nil {
					result = errors.New(text)
				}
			}
			break loop
		case <-writeFailed:
			// What was queued for the agent didn't go, and the turn it was for will
			// never get an answer.
			writeFailed = nil
			if r.turn != "" {
				r.failTurn(fmt.Sprintf("%s didn't take the message: %v", r.spec.Label, r.outbox.failure()))
			}
		case e, ok := <-follow:
			if !ok {
				// A log that ended because ctx did is a stop, not a failure, even once
				// the loop has rebound ctx.
				if sub.Err() != nil && runCtx.Err() == nil {
					result = fmt.Errorf("following the session's log: %w", sub.Err())
				}
				follow = nil
				stop()
				continue
			}
			if r.entry(e) {
				r.endTurn(true, "the session was cancelled")
				stop()
			}
		case <-ctx.Done():
			r.endTurn(true, "the session's launch process is stopping")
			stop()
			// Drained by the readDone case.
			ctx = context.Background()
		}
	}
	return result
}

// stopLeft stops what an agent that has gone left running in its group, however it
// went: told first, then made, as the agent itself is. A group's ID isn't given to
// another process while anything is left in it, so this reaches only what the agent
// started.
func stopLeft(group int) {
	if syscall.Kill(-group, syscall.SIGTERM) != nil {
		return // nothing left
	}
	for deadline := time.Now().Add(stopGrace); time.Now().Before(deadline); {
		if syscall.Kill(-group, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
}

// entry acts on one item from the log, and says whether the session was cancelled.
func (r *runner) entry(e event.Entry) bool {
	switch b := e.Item.Body.(type) {
	case event.UserMessage:
		if text := plain(b.Content); text != "" {
			r.queue = append(r.queue, text)
			r.next()
		}
	case event.ApprovalDecision:
		if answer, ok := r.approvals[b.ApprovalID]; ok {
			delete(r.approvals, b.ApprovalID)
			answer(b.Decision == event.AllowOnce || b.Decision == event.AllowAlways)
		}
	case event.Notice:
		switch b.Code {
		case loop.NoticeInterrupt:
			if r.turn != "" && !r.interrupted {
				r.interrupted = true
				if err := r.p.interrupt(r); err != nil {
					r.notice("warn", NoticeAgentError, fmt.Sprintf("%s couldn't be interrupted: %v", r.spec.Label, err))
				}
			}
		case loop.NoticeCancelled:
			return true
		}
	}
	return false
}

// next starts a turn with the next message, if the agent is free for one.
func (r *runner) next() {
	if !r.up || r.turn != "" || len(r.queue) == 0 {
		return
	}
	text := r.queue[0]
	r.queue = r.queue[1:]
	r.started = true
	r.turn = event.TurnID("turn_" + randomHex())
	r.interrupted = false
	r.add(event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	if err := r.p.send(r, text); err != nil {
		r.failTurn(fmt.Sprintf("%s didn't take the message: %v", r.spec.Label, err))
	}
}

// ready says the agent can take turns, and tells whoever started this the first time.
func (r *runner) ready() {
	r.up = true
	if !r.said {
		r.said = true
		if r.spec.Ready != nil {
			r.spec.Ready()
		}
	}
	r.next()
}

// completeTurn ends the turn the agent says is over. A turn a person interrupted ends
// as interrupted, whatever the agent calls it.
func (r *runner) completeTurn() {
	if r.turn == "" {
		return
	}
	if r.interrupted {
		r.endTurn(true, "turn interrupted")
		return
	}
	r.add(event.Notice{Level: "info", Code: loop.NoticeTurnCompleted, Text: "turn completed"})
	r.closeTurn()
}

// failTurn ends a turn the agent failed. One that failed for its login says what to
// run, as agent.status would.
func (r *runner) failTurn(why string) {
	if r.turn == "" {
		r.notice("error", NoticeAgentError, why)
		return
	}
	if r.interrupted {
		r.endTurn(true, "turn interrupted")
		return
	}
	if signedOut(why) {
		r.add(event.Notice{Level: "error", Code: NoticeSignedOut, Text: r.signInText()})
	}
	r.add(event.Notice{Level: "error", Code: loop.NoticeTurnFailed, Text: excerpt(why)})
	r.closeTurn()
}

// endTurn ends the turn there is, if any, as interrupted.
func (r *runner) endTurn(interrupted bool, text string) {
	if r.turn == "" || !interrupted {
		return
	}
	r.add(event.Notice{Level: "info", Code: loop.NoticeTurnInterrupted, Text: text})
	r.closeTurn()
}

func (r *runner) closeTurn() {
	r.turn, r.interrupted = "", false
	// The agent won't ask about a turn that's over. The log's fold expires them.
	clear(r.approvals)
	r.next()
}

// exited says the agent has gone, and why if it wasn't asked to.
func (r *runner) exited(err error) string {
	text := r.spec.Label + " exited"
	if err != nil {
		text += ": " + err.Error()
	}
	if last := r.stderr.last(); last != "" {
		text += ": " + last
	}
	if r.turn != "" {
		r.failTurn(text)
	}
	if signedOut(text) && !r.said {
		r.notice("error", NoticeSignedOut, r.signInText())
	}
	r.notice("warn", NoticeAgentExited, excerpt(text))
	return text
}

func (r *runner) signInText() string {
	return fmt.Sprintf("%s isn't signed in, or its login has expired. Run %s in a terminal, then send the message again.", r.spec.Label, r.spec.Login)
}

// ask puts one of the agent's permission prompts on the log, for a client to answer.
func (r *runner) ask(id event.ApprovalID, req event.ApprovalRequest, answer func(allow bool)) {
	req.ApprovalID = id
	req.Options = []event.ApprovalOption{event.AllowOnce, event.RejectOnce}
	r.approvals[id] = answer
	r.addID(event.ItemID("ask:"+string(id)), req)
}

// write sends the agent one line of JSON. It fails once the agent's input has.
func (r *runner) write(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return r.outbox.put(append(data, '\n'))
}

// outboxDrain is how long stop waits for what is queued to go to the agent.
const outboxDrain = 500 * time.Millisecond

// outbox is lines for the agent's stdin, in order and without a bound: the event loop
// must never wait for the agent to read.
type outbox struct {
	mu     sync.Mutex
	lines  [][]byte
	err    error         // the first write that failed
	failed chan struct{} // closed when err is set
	wake   chan struct{}
	closed chan struct{}
	done   chan struct{} // closed when flush has ended
	once   sync.Once
}

func newOutbox() *outbox {
	return &outbox{wake: make(chan struct{}, 1), closed: make(chan struct{}), done: make(chan struct{}), failed: make(chan struct{})}
}

// put queues a line. It returns the error of an earlier write that failed, which is
// the agent's input being gone, so that a turn which can't be delivered says so.
func (o *outbox) put(line []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return o.err
	}
	o.lines = append(o.lines, line)
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return nil
}

// close ends the outbox once what is queued has gone, or wait has passed.
func (o *outbox) close(wait time.Duration) {
	o.once.Do(func() { close(o.closed) })
	select {
	case <-o.done:
	case <-time.After(wait):
	}
}

func (o *outbox) failure() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

func (o *outbox) take() [][]byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	batch := o.lines
	o.lines = nil
	return batch
}

// flush writes the lines until the outbox is closed and empty or a write fails. A
// failed write is the agent having gone, which the reader sees as its output closing.
func (o *outbox) flush(w io.Writer) {
	defer close(o.done)
	write := func(batch [][]byte) bool {
		for _, l := range batch {
			if _, err := w.Write(l); err != nil {
				o.mu.Lock()
				o.err = err
				o.lines = nil
				close(o.failed)
				o.mu.Unlock()
				return false
			}
		}
		return true
	}
	for {
		batch := o.take()
		if !write(batch) {
			return
		}
		if len(batch) > 0 {
			continue
		}
		select {
		case <-o.wake:
		case <-o.closed:
			write(o.take())
			return
		}
	}
}

func (r *runner) notice(level, code, text string) {
	r.add(event.Notice{Level: level, Code: code, Text: text})
}

func (r *runner) add(body event.Body) {
	r.addID(event.ItemID("itm_"+randomHex()), body)
}

// addID appends an item, in the turn there is. An item that can't be written is lost,
// and so is the next: the host's log is on this machine, so one that can't be written
// to isn't coming back.
func (r *runner) addID(id event.ItemID, body event.Body) {
	item := event.Item{ID: id, Version: event.Version, Body: body, TurnID: r.turn}
	if _, err := r.spec.Log.Append(context.WithoutCancel(r.ctx), 0, item); err != nil && r.ctx.Err() == nil {
		fmt.Fprintf(r.stderr, "omni: session log: %v\n", err)
	}
}

// plain is what a message says, as one text. A file's part is the daemon's note on
// where its copy is, which is what the agent can use.
func plain(parts []event.Part) string {
	var out []string
	for _, p := range parts {
		if p.Type == event.PartText && p.Text != "" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n\n")
}

// signedOutRe is what the agents say when a request fails for a login. They say it
// in their own words, which change, so this only decides whether to add the command.
var signedOutRe = regexp.MustCompile(`(?i)\b(401|unauthori[sz]ed|not logged in|log ?in again|please run /login|/login|invalid api key|oauth token|token (has )?expired|authentication|not signed in|sign in again)\b`)

func signedOut(text string) bool { return signedOutRe.MatchString(text) }

func excerpt(s string) string { return event.Excerpt(s, 2000) }

func randomHex() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// tail keeps the end of what the agent wrote to stderr, for when it fails.
type tail struct {
	mu sync.Mutex
	b  []byte
}

const tailLimit = 4 << 10

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - tailLimit; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

// last is the last line that says anything.
func (t *tail) last() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(t.b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
