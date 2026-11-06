//go:build unix

package docwire_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// Calls made at once over one shared descriptor each get their own answer.
func TestCallsAtOnceEachGetTheirOwnReply(t *testing.T) {
	child, conn, err := docwire.Pair()
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	t.Setenv(docwire.DocFD, strconv.Itoa(int(child.Fd())))
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		docwire.Accept(ctx, conn, func(_ context.Context, f *os.File) {
			var req docwire.CLIRequest
			if err := docwire.ReadFrame(f, &req); err != nil {
				return
			}
			docwire.WriteFrame(f, docwire.CLIReply{Stdout: req.Verb + " " + req.Files[0]})
		})
	}()
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("f%d.docx", i)
			reply, err := docwire.Call(docwire.CLIRequest{Verb: "read", Files: []string{name}})
			if err != nil {
				errs <- fmt.Errorf("%s: %w", name, err)
				return
			}
			if reply.Stdout != "read "+name {
				errs <- fmt.Errorf("%s got %q", name, reply.Stdout)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	cancel()
	<-served
	// Once the session stops serving, a call says so instead of hanging.
	if _, err := docwire.Call(docwire.CLIRequest{Verb: "read", Files: []string{"x"}}); err == nil {
		t.Fatal("a call was answered after the session stopped")
	}
}

func TestCallWithNoSessionSaysSo(t *testing.T) {
	t.Setenv(docwire.DocFD, "")
	if _, err := docwire.Call(docwire.CLIRequest{Verb: "read"}); err != docwire.ErrNoSession {
		t.Fatalf("got %v", err)
	}
	f, err := os.CreateTemp(t.TempDir(), "plain")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	t.Setenv(docwire.DocFD, strconv.Itoa(int(f.Fd())))
	if _, err := docwire.Call(docwire.CLIRequest{Verb: "read"}); err != docwire.ErrNoSession {
		t.Fatalf("a plain file at the descriptor: got %v", err)
	}
}
