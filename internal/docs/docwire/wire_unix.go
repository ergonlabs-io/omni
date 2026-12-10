//go:build unix

package docwire

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
)

// Call sends one request from inside a command, over the descriptor DocFD names,
// and returns the daemon's reply. An error means no reply came.
func Call(req CLIRequest) (*CLIReply, error) {
	v := os.Getenv(DocFD)
	if v == "" {
		return nil, ErrNoSession
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 3 {
		return nil, ErrNoSession
	}
	start := time.Now()
	// The daemon gets the other end of a pair of this call's own.
	pair, err := socketpair(syscall.SOCK_STREAM)
	if err != nil {
		return nil, fmt.Errorf("make a socket: %w", err)
	}
	mine := os.NewFile(uintptr(pair[0]), "omni-doc-call")
	defer mine.Close()
	theirs := pair[1]
	// The shared descriptor is used as it is, never wrapped in a file that would
	// close it when collected: other calls in this process may still need it.
	//
	// Our copy of the end we pass stays open until the call is over: macOS can
	// lose a descriptor in flight when its sender closes it at once.
	// A datagram socket that is full says so rather than waiting, so a call made
	// while many others are waiting tries again for a while.
	defer syscall.Close(theirs)
	for wait := time.Millisecond; ; wait = min(2*wait, 100*time.Millisecond) {
		err = syscall.Sendmsg(n, []byte{0}, syscall.UnixRights(theirs), nil, 0)
		if (!errors.Is(err, syscall.ENOBUFS) && !errors.Is(err, syscall.EAGAIN)) || time.Since(start) > sendFor {
			break
		}
		time.Sleep(wait)
	}
	if err != nil {
		if errors.Is(err, syscall.EBADF) || errors.Is(err, syscall.ENOTSOCK) {
			return nil, ErrNoSession
		}
		return nil, fmt.Errorf("%w: %v", ErrGone, err)
	}
	// Our copy of the end we passed keeps this call's pair open, so a session that
	// stops without serving it would leave the read below waiting for good: its
	// shared socket can go with the descriptor still queued in it. While the call
	// waits, the shared socket is looked at, and once it is gone the read is ended.
	stop := watchShared(n, pair[0])
	defer stop()
	if err := WriteFrame(mine, req); err != nil {
		return nil, fmt.Errorf("%w: write: %v", ErrGone, err)
	}
	var reply CLIReply
	if err := ReadFrame(mine, &reply); err != nil {
		return nil, fmt.Errorf("%w: read: %v", ErrGone, err)
	}
	return &reply, nil
}

// probeEvery is how often a waiting call looks at the shared socket.
var probeEvery = 250 * time.Millisecond

// watchShared looks at the shared socket n until stop is called, and shuts down
// mine, which ends a read on it, once nothing is at the other end of n. A
// datagram with no descriptor is what it sends, which Accept passes over. stop
// returns once the watch has, so mine can then be closed.
func watchShared(n, mine int) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(probeEvery)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			if sharedAlive(n) {
				continue
			}
			_ = syscall.Shutdown(mine, syscall.SHUT_RDWR)
			return
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

// sharedAlive says whether anything is at the other end of the shared socket. A
// full socket is alive: it is only slow.
func sharedAlive(n int) bool {
	err := syscall.Sendmsg(n, []byte{0}, nil, nil, syscall.MSG_DONTWAIT)
	return err == nil || errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.EINTR)
}

// socketpair makes a pair whose ends no program started meanwhile inherits: one
// that did would hold a call's end open, and a read on the other would never end.
func socketpair(typ int) ([2]int, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, typ, 0)
	if err != nil {
		return fds, err
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	return fds, nil
}

// sendFor is how long a call keeps trying a full socket.
const sendFor = 10 * time.Second

var (
	// ErrNoSession is a command that no session's bash tool started.
	ErrNoSession = errors.New("no session")
	// ErrGone is a session that stopped answering: the command outlived its call.
	ErrGone = errors.New("session gone")
)

// Pair is the two ends a command's documents go over: Child is inherited by
// the command, Accept is served by the daemon.
//
// The shared pair is datagrams, so each call's descriptor comes in a message of
// its own: a stream can run two calls' bytes together, and on macOS what comes
// with the second is lost.
func Pair() (child *os.File, accept *net.UnixConn, err error) {
	fds, err := socketpair(syscall.SOCK_DGRAM)
	if err != nil {
		return nil, nil, err
	}
	child = os.NewFile(uintptr(fds[1]), "omni-doc")
	f := os.NewFile(uintptr(fds[0]), "omni-doc-daemon")
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		child.Close()
		return nil, nil, err
	}
	return child, c.(*net.UnixConn), nil
}

// Accept serves the calls that arrive on a command's shared socket, each with
// serve in a goroutine of its own, until ctx ends. It closes conn and waits for
// the calls it started.
func Accept(ctx context.Context, conn *net.UnixConn, serve func(context.Context, *os.File)) {
	ctx, cancel := context.WithCancel(ctx)
	// The end of ctx wakes the read with a deadline rather than closing conn: a
	// close begun elsewhere can still be under way when the one below returns, and
	// a call sent meanwhile would land in a socket about to go.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Unix(1, 0)) })
	defer stop()
	done := make(chan struct{})
	calls := 0
	// Each descriptor is one call. A message should bring one; one that brings
	// more is served as that many.
	buf := make([]byte, 64)
	oob := make([]byte, syscall.CmsgSpace(64*4))
	for {
		_, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
		if err != nil {
			break
		}
		msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			continue
		}
		for _, m := range msgs {
			fds, err := syscall.ParseUnixRights(&m)
			if err != nil {
				continue
			}
			for _, fd := range fds {
				syscall.CloseOnExec(fd)
				f := os.NewFile(uintptr(fd), "omni-doc-call")
				calls++
				go func() {
					defer func() { done <- struct{}{} }()
					defer f.Close()
					serve(ctx, f)
				}()
			}
		}
	}
	cancel()
	stop()
	conn.Close()
	for ; calls > 0; calls-- {
		<-done
	}
}
