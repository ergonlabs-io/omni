package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
)

const inboxHelp = `omni inbox — list the messages sessions haven't read yet

USAGE
    omni inbox [--session <session>] [--json]

Sessions send each other messages. One that is busy, or isn't running, reads them
later, and until then they show here. Each says who it's for and who sent it, which
omni vouches for. Words after "they say" are the sender's. They prove nothing.

A message to a session that has ended isn't listed, as nothing will read it.

This looks through the log of every open session, which --session saves.

FLAGS
    --session <session>  only this session: an ID, the start of one, a name or an address
    --json               one message per line, as the daemon sent it
`

func runInbox(inv *Invocation) int {
	var named string
	asJSON := false
	args := inv.SubcommandArgs
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--help", "-h":
			fmt.Fprint(os.Stdout, inboxHelp)
			return exitOK
		case "--json":
			asJSON = true
		case "--session":
			i++
			if i == len(args) {
				errorf("--session needs a session\n")
				fmt.Fprint(os.Stderr, inboxHelp)
				return exitUsage
			}
			named = args[i]
		default:
			errorf("unknown inbox argument %q\n", args[i])
			fmt.Fprint(os.Stderr, inboxHelp)
			return exitUsage
		}
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()

	var session event.SessionID
	if named != "" {
		if session, err = resolveSession(ctx, d, named); err != nil {
			return report(err)
		}
	}
	var pending api.ListInboxResult
	if err := d.call(ctx, "inbox.list", api.ListInboxParams{SessionID: session}, &pending); err != nil {
		return report(err)
	}
	if asJSON {
		for _, m := range pending.Messages {
			line, err := json.Marshal(m)
			if err != nil {
				return report(err)
			}
			fmt.Fprintf(os.Stdout, "%s\n", line)
		}
		return exitOK
	}
	// What a person is waited on for is the other half of this list. Saying nothing
	// is waiting while something is would be worse than not looking.
	var approvals api.ListApprovalsResult
	if err := d.call(ctx, "approval.list", api.ListApprovalsParams{SessionID: session}, &approvals); err != nil {
		return report(err)
	}
	listMessages(os.Stdout, pending.Messages)
	switch n := len(approvals.Approvals); {
	case n > 0:
		fmt.Fprintf(os.Stderr, "approvals waiting: %d, which omni approve lists\n", n)
	case len(pending.Messages) == 0:
		fmt.Fprintln(os.Stderr, "nothing is waiting")
	}
	return exitOK
}

// listMessages shows what's waiting. The first line of each is the daemon's, and the
// sender's words go in quotes on a line of their own, so that they can't read as
// anything else, however many lines they run to.
func listMessages(w io.Writer, pending []api.PendingMessage) {
	for _, m := range pending {
		facts := []string{cell(m.Type)}
		if m.Urgent {
			facts = append(facts, "urgent")
		}
		if m.Tainted {
			facts = append(facts, "the sender is tainted")
		}
		fmt.Fprintf(w, "session %s has a message from %s %s (%s)\n", cell(string(m.SessionID)), sender(m.Authority), cell(m.From), strings.Join(facts, ", "))
		fmt.Fprintf(w, "  they say: %s\n", strconv.Quote(event.Clean(m.Text)))
	}
}

// sender says how a message's sender is related to the session it's for.
func sender(authority string) string {
	switch authority {
	case inbox.AuthorityParent:
		return "its parent"
	case inbox.AuthorityChild:
		return "its child"
	}
	return "session"
}
