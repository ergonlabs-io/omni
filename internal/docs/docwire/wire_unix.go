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
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, fmt.Errorf("make a socket: %w", err)
	}
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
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
	if err := WriteFrame(mine, req); err != nil {
		return nil, fmt.Errorf("%w: write: %v", ErrGone, err)
	}
	var reply CLIReply
	if err := ReadFrame(mine, &reply); err != nil {
		return nil, fmt.Errorf("%w: read: %v", ErrGone, err)
	}
	return &reply, nil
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
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, nil, err
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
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
	stop := context.AfterFunc(ctx, func() { conn.Close() })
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
	conn.Close()
	for ; calls > 0; calls-- {
		<-done
	}
}
