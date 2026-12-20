package tools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// stragglerGrace is how long processes left behind by a finished command
	// get to exit after SIGTERM.
	stragglerGrace = time.Second
	// settleWait is how long a finished command's group gets to empty by itself.
	settleWait = 100 * time.Millisecond
	// killWait bounds the wait after SIGKILL. A process stuck in the kernel
	// can't be helped, and must not hang the call.
	killWait = 2 * time.Second
	// drainWait bounds waiting for output once the process group is gone. A
	// daemon that left the group can hold the pipe open forever.
	drainWait = time.Second
	// markQuiet sweeps in a row have to find nothing carrying a command's mark, and
	// be whole, before it is taken as all gone. With markGap between them that is
	// a stretch of time as well as a count.
	markQuiet = 3
	markGap   = 10 * time.Millisecond
	// drainLimit bounds how much is read once the group is gone: more than a pipe
	// holds, so more than that is being written by something still running.
	drainLimit = 4 << 20
)

// sweepMarks is sweepMarked, and markGiveUp how long endMarked keeps at it. Tests
// replace them.
var (
	sweepMarks = sweepMarked
	markGiveUp = killWait
)

// drainStuck bounds one write of output once the group is gone: a service's output
// goes to whoever reads the service, who may have stopped. A test lowers it.
var drainStuck = 10 * time.Second

// spawn says how to start a process. Stdout gets stdout and stderr merged,
// unless Stderr is set. A TTY merges them regardless. Stdin is what it reads, and
// without one it reads nothing.
type spawn struct {
	Command
	TTY    bool
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// Left is told when something the command started outlived it: a process that
	// couldn't be stopped, or one that left its group and kept its output open.
	Left func()
}

// process is a running command in its own session, so it and everything it
// starts can be signalled as one group. Its lifetime isn't tied to the call
// that started it: the owner stops it, or it ends by itself.
type process struct {
	tty     bool   // stream is a pty's master
	ttyPath string // the pty's device, when a profile names it: see Command.TTY
	cmd     *exec.Cmd
	pgid    int
	wrapped bool
	mark    string // see Command.Mark
	stream  *os.File
	cleanup func()
	notice  func() string
	alert   func() string
	alerted atomic.Bool
	refuse  func() bool
	left    func()
	output  meteredReader // the pump's reads of stream
	drained chan struct{}
	done    chan struct{} // closed when the group is gone and output is read
	stopped atomic.Bool

	// Set before done closes.
	state      *os.ProcessState
	stragglers bool
	escaped    bool // something outside the group still holds the output open
	// leftRunning: something carrying the command's mark couldn't be ended.
	leftRunning bool
}

func startProcess(s spawn) (*process, error) {
	defer func() {
		for _, f := range s.ExtraFiles {
			f.Close()
		}
	}()
	if len(s.Argv) == 0 {
		return nil, errors.New("empty command")
	}
	cmd := exec.Command(s.Argv[0], s.Argv[1:]...)
	cmd.Env, cmd.Dir, cmd.ExtraFiles = s.Env, s.Dir, s.ExtraFiles
	// Bounds the one stream Wait itself reads: a Stderr that isn't a file.
	cmd.WaitDelay = drainWait

	var stream *os.File
	var err error
	if s.TTY {
		stream, err = startTTY(cmd, s.terminal)
	} else {
		cmd.Stdin = s.Stdin
		stream, err = startPiped(cmd, s.Stderr)
	}
	if err != nil {
		if s.Cleanup != nil {
			s.Cleanup()
		}
		return nil, err
	}
	p := &process{
		tty:     s.TTY,
		ttyPath: s.terminal.name(),
		cmd:     cmd,
		pgid:    cmd.Process.Pid,
		wrapped: s.Wrapped,
		mark:    s.Mark,
		stream:  stream,
		cleanup: s.Cleanup,
		notice:  s.Notice,
		alert:   s.Alert,
		refuse:  s.Refused,
		left:    s.Left,
		drained: make(chan struct{}),
		done:    make(chan struct{}),
	}
	p.output.r = stream
	go p.pump(s.Stdout)
	go p.reap()
	return p, nil
}

// startPiped starts cmd with the read end of its output pipe returned. A nil
// Stdin is opened by os/exec as /dev/null: a command that reads it gets EOF
// rather than hanging.
func startPiped(cmd *exec.Cmd, stderr io.Writer) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer w.Close()
	cmd.Stdout, cmd.Stderr = w, w
	if stderr != nil {
		cmd.Stderr = stderr
	}
	if err := setSession(cmd); err != nil {
		r.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		r.Close()
		return nil, err
	}
	return r, nil
}

// noticed is what the sandbox said once the command ended. Ask only once done
// has closed, since the cleanup that decides it runs before then.
func (p *process) noticed() string {
	if p.notice == nil {
		return ""
	}
	return p.notice()
}

// leftRunningText says a process carrying the command's mark could not be ended.
const leftRunningText = "A process the command started could not be stopped when it ended, and may still be running with what the command was allowed."

// NoticeSandboxLeftover is a Notice's Code for what a command left that the
// sandbox couldn't take back, and the person has to.
const NoticeSandboxLeftover = "sandbox_leftover"

// tellPerson puts what the sandbox couldn't take back on the session's log, once,
// for the person. Ask only once done has closed, as for noticed.
func (p *process) tellPerson(sink event.Sink) {
	if sink == nil || p.alerted.Swap(true) {
		return
	}
	var parts []string
	if p.alert != nil {
		if text := p.alert(); text != "" {
			parts = append(parts, text)
		}
	}
	if p.leftRunning {
		parts = append(parts, leftRunningText)
	}
	if len(parts) == 0 {
		return
	}
	text := strings.Join(parts, " ")
	_ = sink.Emit(event.Item{
		ID:      event.ItemID(fmt.Sprintf("sandbox:%d-%d", p.pgid, time.Now().UnixNano())),
		Version: event.Version,
		Body:    event.Notice{Level: "warn", Code: NoticeSandboxLeftover, Text: text},
	})
}

// refused says the sandbox took back something the command made. Ask only once
// done has closed, as for noticed.
func (p *process) refused() bool {
	return p.refuse != nil && p.refuse()
}

func (p *process) pump(out io.Writer) {
	defer close(p.drained)
	// A PTY reports a closed far end as an error, so any end is the end.
	_, _ = io.Copy(out, &p.output)
}

// meteredReader keeps count of what has been read and of how long reads waited, for
// telling a pipe with nothing in it from a reader that is slow to empty it.
type meteredReader struct {
	r      io.Reader
	mu     sync.Mutex
	since  time.Time // when the read in progress began, or zero
	waited time.Duration
	n      int64
}

func (m *meteredReader) Read(b []byte) (int, error) {
	m.mu.Lock()
	m.since = time.Now()
	m.mu.Unlock()
	n, err := m.r.Read(b)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waited += time.Since(m.since)
	m.since = time.Time{}
	m.n += int64(n)
	return n, err
}

// soFar is the time spent in reads, the one in progress included, the bytes read, and
// whether a read is in progress: otherwise what was read is being written.
func (m *meteredReader) soFar() (waited time.Duration, n int64, reading bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	waited = m.waited
	if reading = !m.since.IsZero(); reading {
		waited += time.Since(m.since)
	}
	return waited, m.n, reading
}

// drain lets the pump finish once the group is gone. What the command wrote is in the
// pipe by then, and reading it takes as long as it takes: only time spent in a read,
// waiting for more, counts towards drainWait. That, or more than a pipe could have
// held, means something outside the group still holds the output open. A write that
// doesn't end within drainStuck is given up on.
func (p *process) drain() {
	waitedBefore, readBefore, _ := p.output.soFar()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	last, moved := readBefore, time.Now()
	for {
		select {
		case <-p.drained:
			return
		case <-tick.C:
		}
		waited, read, reading := p.output.soFar()
		if waited-waitedBefore >= drainWait || read-readBefore > drainLimit {
			p.escaped = true
			return
		}
		if reading || read != last {
			last, moved = read, time.Now()
		} else if time.Since(moved) >= drainStuck {
			return
		}
	}
}

func (p *process) reap() {
	defer close(p.done)
	if p.cleanup != nil {
		defer p.cleanup()
	}
	_ = p.cmd.Wait()
	p.state = p.cmd.ProcessState

	// The shell is gone, but what it left in the group isn't owned by anyone
	// now. A command that wants to outlive its call has to say so. A sandbox
	// wrapper's helpers take a moment to go, and don't count.
	if !p.groupGone(settleWait) {
		p.stragglers = !p.stopped.Load()
		_ = signalGroup(p.pgid, syscall.SIGTERM)
		if !p.groupGone(stragglerGrace) {
			_ = signalGroup(p.pgid, syscall.SIGKILL)
			p.groupGone(killWait)
		}
	}
	// What left the group, by whatever way, still carries the command's mark, and
	// what the command was allowed ends with it. The group's end is what this waits
	// for: what is still in it was handled above.
	found, gone := endMarked(p.mark)
	if found && !p.stopped.Load() {
		p.stragglers = true
	}
	p.leftRunning = !gone // never so when nothing was found: see endMarked

	p.drain()
	if p.tty && (p.leftRunning || p.escaped || p.ttyPath != "" && !terminalFree(p.ttyPath)) {
		// Something may still hold the terminal, or open it again: the profile it
		// runs under names that device. Closed, its name could go to a person's next
		// terminal, which that something could then write to, so it is kept until
		// nothing can (holdTerminal).
		holdTerminal(p.stream, p.ttyPath, p.mark)
	} else {
		p.stream.Close()
	}
	if (p.leftRunning || p.escaped) && p.left != nil {
		p.left()
	}
}

// terminalFree says no process's sandbox lets it write to the terminal at path:
// markQuiet whole answers in a row that find none, as endMarked asks of a mark.
func terminalFree(path string) bool {
	for i := range markQuiet {
		if i > 0 {
			time.Sleep(markGap) // sleep: what was unsure a moment ago has settled
		}
		if seen, whole := terminalHolders(path); seen > 0 || !whole {
			return false
		}
	}
	return true
}

func (p *process) groupGone(wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for groupAlive(p.pgid) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// signal sends sig to everything in the group but a sandbox's wrapper, which would
// die of a signal it doesn't handle and take the sandbox with it, whatever the command
// meant to do about the signal.
func (p *process) signal(sig syscall.Signal) error {
	if !p.wrapped {
		return signalGroup(p.pgid, sig)
	}
	_, err := p.signalInside(sig)
	return err
}

// signalInside signals the group but the wrapper, and says whether that reached the
// command. The wrapper's own child only waits for the command, which is below it.
func (p *process) signalInside(sig syscall.Signal) (bool, error) {
	table, err := processTable()
	if err != nil {
		return false, err
	}
	var reached bool
	for _, m := range table {
		if m.group == p.pgid && m.pid != p.pgid {
			_ = signalProcess(m.pid, sig)
			reached = reached || m.parent != p.pgid
		}
	}
	return reached, nil
}

// terminate asks the group to end. With a wrapper that means leaving it out, so the
// command has the time it's meant to. A command that hasn't started has nothing to
// finish, and the wrapper's end is the only quick way to stop one from starting.
func (p *process) terminate() {
	if p.wrapped {
		if reached, err := p.signalInside(syscall.SIGTERM); reached && err == nil {
			return
		}
	}
	_ = signalGroup(p.pgid, syscall.SIGTERM)
}

// stop ends the whole group: SIGTERM, then SIGKILL once grace has passed. SIGKILL
// is the one that reaches a wrapper, and whatever is under it goes down with that. It
// returns when the process is done, or when waiting longer can't help. Whatever has
// left the group goes the same way, as far as it can be found: see escapees.
func (p *process) stop(grace time.Duration) {
	if p.ended() {
		return
	}
	p.stopped.Store(true)
	deadline := time.Now().Add(grace)
	// Before the signal, because the group's end is the end of what ties them to it.
	left := escapees(p.pgid)
	signalEach(left, syscall.SIGTERM)
	p.terminate()
	if !p.waitDone(grace) {
		// A handler has had all this time to start something new.
		left = append(left, escapees(p.pgid)...)
		_ = signalGroup(p.pgid, syscall.SIGKILL)
		p.waitDone(killWait + stragglerGrace + drainWait)
	}
	for anyAlive(left) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	signalEach(left, syscall.SIGKILL)
}

// identify is Identify for the process's group, with its mark, so that whoever
// stops it after a crash finds what left the group too.
func (p *process) identify() (event.ProcessRef, error) {
	ref, err := Identify(p.pgid)
	ref.Mark = p.mark
	return ref, err
}

// endMarked ends every process carrying mark, as each is found: see sweepMarked. It
// takes them all as gone only after markQuiet sweeps in a row find none and are
// whole, since one that forks and exits as fast as it can may slip one sweep. It
// says whether there was anything, and whether all of it has gone; it stops trying
// after markGiveUp. What carries the mark left the command's group on purpose, so it
// gets no SIGTERM to finish with: what the command was allowed ends with the command.
//
// When nothing carrying the mark was ever found it says all has gone, even if no
// sweep was whole by then: a sweep that isn't whole only might have missed one, and
// with nothing seen there is nothing to tell anyone is running.
func endMarked(mark string) (found, gone bool) {
	if mark == "" {
		return false, true
	}
	deadline := time.Now().Add(markGiveUp)
	quiet := 0
	for {
		seen, whole := sweepMarks(mark)
		found = found || seen > 0
		if seen == 0 && whole {
			if quiet++; quiet >= markQuiet {
				return found, true
			}
		} else {
			quiet = 0
		}
		if time.Now().After(deadline) {
			return found, !found
		}
		time.Sleep(markGap)
	}
}

// proc is a line of the system's process table.
type proc struct {
	pid, parent, group int
}

// escapees finds what started in a group and has since left it, as a process that
// calls setsid does, which puts it out of reach of a signal to the group. Its
// parent is all that still ties it to the command. So this can't find one whose
// parent has exited by now, as a daemon's has: nothing on the system says where
// that came from. finished reports such a process if it kept the command's output.
func escapees(pgid int) []event.ProcessRef {
	table, err := processTable()
	if err != nil {
		return nil
	}
	children := map[int][]proc{}
	var walk []proc
	for _, p := range table {
		children[p.parent] = append(children[p.parent], p)
		if p.group == pgid {
			walk = append(walk, p)
		}
	}
	var left []event.ProcessRef
	for len(walk) > 0 {
		p := walk[0]
		walk = walk[1:]
		if p.group != pgid {
			if ref, err := Identify(p.pid); err == nil {
				left = append(left, ref)
			}
		}
		for _, child := range children[p.pid] {
			// One still in the group is in the walk already.
			if child.group != pgid {
				walk = append(walk, child)
			}
		}
	}
	return left
}

// sameProcess reports whether a process is still the one it was: its number could
// have gone to something of the user's.
func sameProcess(ref event.ProcessRef) bool {
	if !thisBootsRef(ref) {
		return false
	}
	start, err := processStart(ref.PGID)
	return err == nil && start == ref.Start
}

func signalEach(refs []event.ProcessRef, sig syscall.Signal) {
	for _, ref := range refs {
		if sameProcess(ref) {
			_ = signalProcess(ref.PGID, sig)
		}
	}
}

func anyAlive(refs []event.ProcessRef) bool {
	return slices.ContainsFunc(refs, sameProcess)
}

func (p *process) ended() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *process) waitDone(wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-p.done:
		return true
	case <-timer.C:
		return false
	}
}

// exit is how a process ended.
type exit struct {
	Finished bool // false if it could not be stopped in time
	Code     int  // valid if Signal is empty
	Signal   string
}

// exit reads the outcome. It is only meaningful once done has closed.
func (p *process) exit() exit {
	if !p.ended() || p.state == nil {
		return exit{}
	}
	return exit{Finished: true, Code: p.state.ExitCode(), Signal: exitSignal(p.state)}
}
