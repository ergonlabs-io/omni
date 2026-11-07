package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const unlockHelp = `omni unlock — give a session the password of a PDF it can't open

USAGE
    omni unlock <session>

When a session reads a PDF that needs a password, omni asks you for it, never the
model. unlock lists the PDFs <session> is waiting on and asks for each one's
password at this terminal, without showing what you type. It never takes a password
as an argument, which other programs can see, or from a pipe. An empty line skips
a file.

omni's document worker tries the password. If it opens the file, the daemon keeps
it in memory for that session, until the daemon stops, and the session's next read
of the file opens it. It never reaches the session's log, a recording, the model or
a paired phone. A wrong one says so, and you can type it again.

<session> is an ID, an unambiguous start of one, or a name.
`

// unlockTries is how many passwords unlock takes for one file before it moves on.
const unlockTries = 3

func runUnlock(inv *Invocation) int {
	var name string
	for _, arg := range inv.SubcommandArgs {
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, unlockHelp)
			return exitOK
		case strings.HasPrefix(arg, "-"):
			// Not quoted: what was typed here could be a password in the wrong place.
			return usageError(unlockHelp, "unknown unlock argument")
		case name != "":
			return usageError(unlockHelp, "unlock takes one session, and never a password: it asks for that")
		default:
			name = arg
		}
	}
	if name == "" {
		return usageError(unlockHelp, "which session? omni sessions lists them")
	}
	t := &stdTerm{}
	if !t.IsTerminal() {
		errorf("omni unlock reads a password at a terminal, so it isn't shown or kept in your shell's history, and stdin isn't one. Run it in a terminal, or give the password in the app.\n")
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, name)
	if err != nil {
		return report(err)
	}
	return unlockCommand{d: d, t: t, out: os.Stdout, errOut: os.Stderr}.run(ctx, id)
}

type unlockCommand struct {
	d      keyCaller
	t      keyTerm
	out    io.Writer
	errOut io.Writer
}

func (u unlockCommand) run(ctx context.Context, id event.SessionID) int {
	var got api.DocumentAsksResult
	if err := u.d.call(ctx, "document.passwordAsks", api.SessionRef{SessionID: id}, &got); err != nil {
		return keyCommand{errOut: u.errOut}.fail(err)
	}
	if len(got.Asks) == 0 {
		fmt.Fprintf(u.out, "Session %s isn't waiting on a password.\n", id)
		return exitOK
	}
	opened := 0
	for _, ask := range got.Asks {
		ok, code := u.one(ctx, id, ask)
		if code != exitOK {
			return code
		}
		if ok {
			opened++
		}
	}
	if opened > 0 {
		fmt.Fprintln(u.out, "Tell the session to read it again.")
	}
	return exitOK
}

// one asks for one file's password until it opens the file, the person gives an
// empty line, or the tries run out. Only the daemon's sentences are printed, and none
// holds what was typed.
func (u unlockCommand) one(ctx context.Context, id event.SessionID, ask event.DocumentAsk) (bool, int) {
	for range unlockTries {
		pw, err := u.t.Secret(fmt.Sprintf("Password for %s (empty to skip): ", cell(ask.Path)))
		if err != nil {
			errorf("couldn't read the password: %v\n", err)
			return false, exitUnavailable
		}
		if pw == "" {
			fmt.Fprintf(u.out, "Skipped %s.\n", cell(ask.Path))
			return false, exitOK
		}
		err = u.d.call(ctx, "document.password", api.DocumentPasswordParams{SessionID: id, Hash: ask.Hash, Password: pw}, nil)
		var refused *api.Error
		switch {
		case err == nil:
			fmt.Fprintf(u.out, "omni can open %s now.\n", cell(ask.Path))
			return true, exitOK
		case errors.As(err, &refused) && refused.Data.Code == api.CodeWrongPassword:
			fmt.Fprintf(u.errOut, "%s\n", cell(refused.Message))
		default:
			return false, keyCommand{errOut: u.errOut}.fail(err)
		}
	}
	fmt.Fprintf(u.out, "Left %s for now: run omni unlock again to try once more.\n", cell(ask.Path))
	return false, exitOK
}
