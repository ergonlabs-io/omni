package tools

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// slowWriter takes a good part of drainWait over each write, as redacting and
// logging output can on a loaded machine.
// The buffer is a field, so that io.Copy has no ReadFrom to go around Write with.
type slowWriter struct{ buf bytes.Buffer }

func (w *slowWriter) Write(b []byte) (int, error) {
	// sleep: the reader being slow is what this is about.
	time.Sleep(drainWait * 3 / 4)
	return w.buf.Write(b)
}

// A command's output is all read, however long reading it takes: it is already
// written, and its end is what says how the command went.
func TestASlowReaderGetsTheWholeOutput(t *testing.T) {
	var out slowWriter
	p, err := startProcess(spawn{
		Command: Command{Argv: []string{"/bin/sh", "-c", "head -c 40000 /dev/zero; printf END"}, Env: os.Environ()},
		Stdout:  &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	<-p.done
	if p.escaped {
		t.Fatal("the output was cut off")
	}
	if got := out.buf.String(); !strings.HasSuffix(got, "END") || len(got) != 40003 {
		t.Errorf("read %d bytes of 40003", len(got))
	}
}

// A reader that has stopped, as a service's may, doesn't keep a finished command
// from being done.
func TestAReaderThatStopsDoesNotHoldTheProcess(t *testing.T) {
	was := drainStuck
	drainStuck = 100 * time.Millisecond
	t.Cleanup(func() { drainStuck = was })
	unread, out := io.Pipe()
	p, err := startProcess(spawn{
		Command: Command{Argv: []string{"/bin/sh", "-c", "echo hello"}, Env: os.Environ()},
		Stdout:  out,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Closing the pipe ends the write the pump is left in.
	defer unread.Close()
	select {
	case <-p.done:
	case <-time.After(time.Minute):
		t.Fatal("a command whose output nobody reads is never done")
	}
	if p.escaped {
		t.Error("told that something else holds the output open")
	}
}
