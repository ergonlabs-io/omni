package tools

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	// maxServiceStderr is how much of what a service says on stderr is kept. It is
	// only there to say why the service failed.
	maxServiceStderr = 4 << 10
	// serviceExitWait is how long a service gets to leave by itself once its stdin
	// has closed, which is all a well-behaved one needs.
	serviceExitWait = time.Second
)

// Service is a confined process that a tool talks to over its stdin and stdout,
// and that outlives any one call. It goes through the same sandbox as a command,
// and nothing else can start one.
type Service struct {
	p      *process
	stdin  *os.File
	stdout *io.PipeReader
	stderr *lastBytes
}

// StartService starts cmd under the session's sandbox. Whatever access it was given
// lasts as long as it does. What the sandbox couldn't take back after it reaches the
// person through env.Sink.
func StartService(env Env, cmd Command) (*Service, error) {
	want := cmd.Escalation
	cmd, err := confine(env, cmd)
	if err != nil {
		return nil, fmt.Errorf("sandbox refused the command: %w", err)
	}
	// What was approved is what runs, or nothing does.
	if cmd.Escalation != want {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return nil, fmt.Errorf("sandbox would run this with %q access, not the %q that was approved", cmd.Escalation, want)
	}
	stdin, write, err := os.Pipe()
	if err != nil {
		if cmd.Cleanup != nil {
			cmd.Cleanup()
		}
		return nil, err
	}
	defer stdin.Close()
	read, stdout := io.Pipe()
	stderr := &lastBytes{}
	p, err := startProcess(spawn{Command: cmd, Stdin: stdin, Stdout: stdout, Stderr: stderr})
	if err != nil {
		write.Close()
		return nil, err
	}
	go func() {
		<-p.done
		stdout.Close()
		// What the sandbox couldn't take back once the service ended is the
		// person's to hear, as for a command.
		p.tellPerson(env.Sink)
	}()
	return &Service{p: p, stdin: write, stdout: read, stderr: stderr}, nil
}

// Process says how to find the service again if whoever started it dies, which is
// what StopOrphan needs to end it then.
func (s *Service) Process() (event.ProcessRef, error) { return s.p.identify() }

// Write sends to the service's stdin.
func (s *Service) Write(b []byte) (int, error) { return s.stdin.Write(b) }

// Read takes from its stdout, and returns io.EOF once it has gone.
func (s *Service) Read(b []byte) (int, error) { return s.stdout.Read(b) }

// CloseStdin closes its stdin, which is how a service is asked to go.
func (s *Service) CloseStdin() error { return s.stdin.Close() }

// Ended reports whether it has gone.
func (s *Service) Ended() bool { return s.p.ended() }

// Done is closed once the service's process has ended, however that came about.
func (s *Service) Done() <-chan struct{} { return s.p.done }

// Stderr is the end of what it said on stderr. It is the service's own text, so
// it's only fit for showing.
func (s *Service) Stderr() string { return s.stderr.String() }

// Stop closes its stdin, which is how a service is asked to go, and then ends it
// the way a command is ended. Reading stops too, so that nothing waits on a service
// whose output outlived it.
func (s *Service) Stop(grace time.Duration) {
	_ = s.stdin.Close()
	if !s.p.waitDone(serviceExitWait) {
		s.p.stop(grace)
	}
	_ = s.stdout.Close()
}

// lastBytes keeps the end of what is written to it.
type lastBytes struct {
	mu  sync.Mutex
	buf []byte
}

func (l *lastBytes) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	if len(l.buf) > maxServiceStderr {
		l.buf = l.buf[len(l.buf)-maxServiceStderr:]
	}
	return len(p), nil
}

func (l *lastBytes) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return skipRune(string(l.buf))
}
