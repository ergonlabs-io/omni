//go:build linux || darwin

package docwire_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// A session can stop with a call's descriptor still queued, never served. Call
// holds its own copy of that descriptor's end, so nothing else would end the read:
// the call has to see the shared socket go and say the session has gone.
func TestACallTheSessionNeverServesEndsGone(t *testing.T) {
	child, conn, err := docwire.Pair()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	t.Setenv(docwire.DocFD, strconv.Itoa(int(child.Fd())))
	got := make(chan error, 1)
	go func() {
		_, err := docwire.Call(docwire.CLIRequest{Verb: "read", Files: []string{"x"}})
		got <- err
	}()
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	queued := func() bool {
		n := 0
		_ = raw.Control(func(fd uintptr) { n, _ = unix.IoctlGetInt(int(fd), fionread) })
		return n > 0
	}
	for deadline := time.Now().Add(10 * time.Second); !queued(); {
		if time.Now().After(deadline) {
			t.Fatal("the call's descriptor never arrived")
		}
		// sleep: poll interval of a deadline-bounded poll; nothing says a datagram has arrived
		time.Sleep(5 * time.Millisecond)
	}
	conn.Close()
	select {
	case err := <-got:
		if !errors.Is(err, docwire.ErrGone) {
			t.Fatalf("got %v, want ErrGone", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a call the session never served is still waiting")
	}
}
