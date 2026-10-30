package tools

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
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
	// drainWait bounds reading output once the process group is gone. A
	// daemon that left the group can hold the pipe open forever.
	drainWait = time.Second
)

// spawn says how to start a process. Stdout gets stdout and stderr merged,
// unless Stderr is set. A TTY merges them regardless.
type spawn struct {
	Command
	TTY    bool
	Stdout io.Writer
	Stderr io.Writer
}

// process is a running command in its own session, so it and everything it
// starts can be signalled as one group. Its lifetime isn't tied to the call
// that started it: the owner stops it, or it ends by itself.
type process struct {
	cmd     *exec.Cmd
	pgid    int
	stream  *os.File
	cleanup func()
	drained chan struct{}
	done    chan struct{} // closed when the group is gone and output is read
	stopped atomic.Bool

	// Set before done closes.
	state      *os.ProcessState
	stragglers bool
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
		stream, err = startTTY(cmd)
	} else {
		stream, err = startPiped(cmd, s.Stderr)
	}
	if err != nil {
		if s.Cleanup != nil {
			s.Cleanup()
		}
		return nil, err
	}
	p := &process{
		cmd:     cmd,
		pgid:    cmd.Process.Pid,
		stream:  stream,
		cleanup: s.Cleanup,
		drained: make(chan struct{}),
		done:    make(chan struct{}),
	}
	go p.pump(s.Stdout)
	go p.reap()
	return p, nil
}

// startPiped starts cmd with the read end of its output pipe returned. Stdin
// stays nil, which os/exec opens as /dev/null: a command that reads it gets
// EOF rather than hanging.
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

func (p *process) pump(out io.Writer) {
	defer close(p.drained)
	// A PTY reports a closed far end as an error, so any end is the end.
	_, _ = io.Copy(out, p.stream)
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

	select {
	case <-p.drained:
	case <-time.After(drainWait):
	}
	p.stream.Close()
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

// stop ends the whole group: SIGTERM, then SIGKILL once grace has passed. It
// returns when the process is done, or when waiting longer can't help.
func (p *process) stop(grace time.Duration) {
	if p.ended() {
		return
	}
	p.stopped.Store(true)
	_ = signalGroup(p.pgid, syscall.SIGTERM)
	if p.waitDone(grace) {
		return
	}
	_ = signalGroup(p.pgid, syscall.SIGKILL)
	p.waitDone(killWait + stragglerGrace + drainWait)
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
