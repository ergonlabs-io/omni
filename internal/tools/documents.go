package tools

import (
	"context"
	"os"
	"strconv"

	"github.com/ergonlabs-io/omni/internal/docs/docwire"
)

// serveDocuments gives a confined command one end of a socket that `omni doc`
// inside it calls the session through, and serves the calls that come until the
// returned func is called. With no Documents, or no socket to be had, the command
// runs without one, and `omni doc` in it says it needs a session.
func serveDocuments(ctx context.Context, cmd *Command, env Env) (stop func()) {
	if env.Documents == nil {
		return func() {}
	}
	child, conn, err := docwire.Pair()
	if err != nil {
		return func() {}
	}
	// Descriptors are numbered from 3 in the order of ExtraFiles, and the sandbox
	// may have put its own first.
	cmd.ExtraFiles = append(cmd.ExtraFiles, child)
	cmd.Env = append(cmd.Env, docwire.DocFD+"="+strconv.Itoa(2+len(cmd.ExtraFiles)))
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		docwire.Accept(ctx, conn, func(ctx context.Context, f *os.File) {
			env.Documents.Serve(ctx, f, env)
		})
	}()
	return func() {
		cancel()
		<-done
	}
}
