// Package keyhelper runs a backend's api_key_helper, the command a person names in
// omni.conf to print a short-lived key.
//
// Where it runs: in the daemon's own process tree, as the user running the daemon,
// outside any sandbox, with the daemon's environment, in /, and in a process group of
// its own. Nothing about a session or a repository goes into it. It is only ever named
// in omni.conf, and config refuses it from everywhere else.
//
// What happens to what it prints: the daemon holds one key in memory and puts it in a
// request's credential header. It isn't logged, written to disk, put in an environment
// or handed to a session, a tool or a child process. The one exception is Options.Seen,
// which the daemon's redactor listens on, so that the key can be taken out of what
// sessions read. Standard error isn't read, and no error here repeats anything the
// command printed, so the worst a failing helper can do is say that it failed.
//
// When it runs: only when a request needs a key, never to answer a status question,
// and at most one at a time for a backend. A key is used for Fresh. After that the
// next request still goes out with it and starts a new run behind it, so a slow helper
// holds up nobody who has a key. A server's 401 drops the key, and only then does a
// request wait: for at most Timeout, or for as long as its session cares to.
package keyhelper

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// Timeout is how long one run gets, with its output.
	Timeout = 30 * time.Second
	// Fresh is how long a key is used before a new one is asked for.
	Fresh = 5 * time.Minute
	// FailureHold is how long a failed run stands. Without it each request of every
	// session would start another.
	FailureHold = 10 * time.Second
	// MaxOutput bounds what is kept of a run's output. The longest tokens are a few
	// kilobytes.
	MaxOutput = 64 << 10

	// pipeWait is how long a stopped helper has to let go of its output.
	pipeWait = time.Second
)

// Options configures a Set. A zero duration takes the constant above, and only tests
// set them: these aren't config keys, because they don't vary by person or machine.
type Options struct {
	// Logf hears every failed run, including one nobody was waiting for.
	Logf func(format string, args ...any)
	// Seen hears every key a run prints, before anything can use it. It must keep the
	// key to compare against and do nothing else with it.
	Seen                 func(key string)
	Timeout, Fresh, Hold time.Duration
	// Now is the clock that dates a key and a failure. Only tests set it.
	Now func() time.Time
}

// Set is a daemon's helpers, one per backend.
type Set struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc
	runs   sync.WaitGroup
	begun  atomic.Int64 // runs begun, for Begun

	mu      sync.Mutex
	closed  bool
	helpers map[string]*Helper
}

// New makes an empty Set.
func New(o Options) *Set {
	o.Timeout = cmp.Or(o.Timeout, Timeout)
	o.Fresh = cmp.Or(o.Fresh, Fresh)
	o.Hold = cmp.Or(o.Hold, FailureHold)
	if o.Now == nil {
		o.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Set{opts: o, ctx: ctx, cancel: cancel, helpers: map[string]*Helper{}}
}

// Close stops any run and waits for it to be gone. No run starts after it.
func (s *Set) Close() {
	s.cancel()
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.runs.Wait()
}

// Begun is how many runs have begun. It is a test hook, for a test that checks that
// no helper was run; nothing else reads it.
func (s *Set) Begun() int { return int(s.begun.Load()) }

// begin counts a run in, unless the Set has closed.
func (s *Set) begin() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.runs.Add(1)
		s.begun.Add(1)
	}
	return !s.closed
}

// For returns a backend's helper. Config is read for each run of a session, so a
// command that has changed starts again, with nothing kept of the last one's key.
func (s *Set) For(backend string, command []string) *Helper {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.helpers[backend]
	if h == nil || !slices.Equal(h.command, command) {
		h = &Helper{set: s, backend: backend, command: slices.Clone(command)}
		s.helpers[backend] = h
	}
	return h
}

// Forget drops what a backend's helper holds, for a backend that has moved: a key it
// printed was for where the backend was. A nil Set has nothing to forget.
func (s *Set) Forget(backend string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.helpers, backend)
}

// Helper is one backend's command and the key it last printed.
type Helper struct {
	set     *Set
	backend string
	command []string

	mu       sync.Mutex
	key      string
	got      time.Time     // when key came
	refused  string        // the last key a server refused
	failed   error         // why the last run gave no key
	failedAt time.Time     // when it did
	running  chan struct{} // closed when the current run ends, nil if there's none
}

// Key implements provider.KeySource. A key may be past Fresh: that one is good until
// a server says not.
func (h *Helper) Key(ctx context.Context) (string, error) {
	for {
		h.mu.Lock()
		if h.key != "" {
			key := h.key
			if h.set.opts.Now().Sub(h.got) >= h.set.opts.Fresh && !h.holding() {
				h.start()
			}
			h.mu.Unlock()
			return key, nil
		}
		if h.holding() {
			err := h.failed
			h.mu.Unlock()
			return "", err
		}
		done := h.start()
		h.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// Reject implements provider.KeySource. Requests can be refused together, and by then
// one of them may have got a new key, which stays.
func (h *Helper) Reject(key string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refused = key
	if h.key == key {
		h.key = ""
	}
}

// holding says a failure is recent enough to stand. h.mu is held.
func (h *Helper) holding() bool {
	return h.failed != nil && h.set.opts.Now().Sub(h.failedAt) < h.set.opts.Hold
}

// start begins a run unless one is going, and says when that one ends. The run isn't
// tied to any request: whoever gives up on it, the next one wants the key. h.mu is held.
func (h *Helper) start() <-chan struct{} {
	if h.running != nil {
		return h.running
	}
	done := make(chan struct{})
	if !h.set.begin() {
		h.fail(errors.New("isn't run by a daemon that is stopping"))
		close(done)
		return done
	}
	h.running = done
	go func() {
		defer h.set.runs.Done()
		key, err := h.run()
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case err != nil:
			h.fail(err)
		case key == h.refused:
			// Once: a 401 can be the server's mistake, so this isn't for ever.
			h.refused = ""
			h.fail(errors.New("printed the key the server just refused"))
		default:
			if h.set.opts.Seen != nil {
				h.set.opts.Seen(key)
			}
			h.key, h.got, h.failed = key, h.set.opts.Now(), nil
		}
		h.running = nil
		close(done)
	}()
	return done
}

// fail records why there's no new key. A key still held stays in use. h.mu is held.
func (h *Helper) fail(err error) {
	h.failed = fmt.Errorf("backend %s: api_key_helper %w", h.backend, err)
	h.failedAt = h.set.opts.Now()
	if h.set.opts.Logf != nil {
		h.set.opts.Logf("%v", h.failed)
	}
}

// run runs the command once. Every error it returns is written here: nothing the
// command printed, and no argument, goes into one.
func (h *Helper) run() (string, error) {
	if err := checkProgram(h.command[0]); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(h.set.ctx, h.set.opts.Timeout)
	defer cancel()
	out := &capped{limit: MaxOutput, full: cancel}
	cmd := exec.CommandContext(ctx, h.command[0], h.command[1:]...)
	cmd.Dir = "/" // the daemon can have been started in any repository
	cmd.Stdout = out
	// Stdin and Stderr stay nil, which is /dev/null.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = pipeWait // for something it left holding the pipe

	err := cmd.Run()
	if err != nil {
		killGroup(cmd) // what it started goes with it
	}
	switch {
	case errors.Is(err, exec.ErrWaitDelay):
		return "", errors.New("left something running that holds its output")
	case out.over:
		return "", fmt.Errorf("printed more than %d bytes, and was stopped", MaxOutput)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("gave no key within %s, and was stopped", h.set.opts.Timeout)
	case h.set.ctx.Err() != nil:
		return "", errors.New("was stopped with the daemon")
	case err != nil:
		return "", failure(cmd, err)
	}
	return oneKey(out.buf.Bytes())
}

// checkProgram refuses a program someone else could have rewritten, since it runs as
// this user with nothing around it.
func checkProgram(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("can't be run: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("can't be run: %s isn't a file", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("can't be run: others can write to %s", path)
	}
	return nil
}

// failure says how a run ended, from the process's status alone.
func failure(cmd *exec.Cmd, err error) error {
	if state := cmd.ProcessState; state != nil {
		return fmt.Errorf("failed: %s", state)
	}
	return fmt.Errorf("can't be run: %w", err) // it didn't start, so it printed nothing
}

// killGroup stops the helper and whatever it started.
func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// oneKey reads a key out of what a run printed. A line ending is allowed, and
// anything else that couldn't go in a header is a sign this isn't a key.
func oneKey(out []byte) (string, error) {
	out = bytes.TrimRight(out, "\r\n")
	if len(out) == 0 {
		return "", errors.New("printed nothing")
	}
	for _, c := range out {
		if c <= ' ' || c >= 0x7f {
			return "", errors.New("printed something other than one key")
		}
	}
	return string(out), nil
}

// capped keeps what fits, and says so as soon as something doesn't.
type capped struct {
	buf   bytes.Buffer
	limit int
	full  func()
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	if c.over || c.buf.Len()+len(p) > c.limit {
		c.over = true
		c.buf.Reset()
		c.full()
		return len(p), nil
	}
	return c.buf.Write(p)
}
