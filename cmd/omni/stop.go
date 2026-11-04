package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const stopHelp = `omni stop — stop what a session is doing, without asking its model

USAGE
    omni stop <session>

stop ends the turn the session is in, and the turns of the sessions it started,
at once: a step in the middle of running is cut off, and a question waiting for
an answer is answered no. Then it stops the project's browser: every page stops
loading, and no step that was judged before the stop can be taken after it.

The model is not asked and has no say: nothing it or a page writes can stop the
stop. The session stays, and you can talk to it again. Anything can stop a
session, as anything can say no.

omni activity shows what the session's browser steps did, afterwards.
`

func runStop(inv *Invocation) int {
	session, code, ok := oneSession(inv.SubcommandArgs, "stop", stopHelp, nil)
	if !ok {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, session)
	if err != nil {
		return report(err)
	}
	var got api.StopResult
	if err := d.call(ctx, "session.stop", api.StopParams{SessionID: id, ClientMsgID: rand.Text()}, &got); err != nil {
		return report(err)
	}
	fmt.Fprint(os.Stdout, stopReport(got))
	return exitOK
}

// stopReport says what a stop reached, in plain words.
func stopReport(r api.StopResult) string {
	var b strings.Builder
	switch n := len(r.Interrupted); n {
	case 0:
		b.WriteString("the session had already ended, so there was no turn to stop\n")
	case 1:
		fmt.Fprintf(&b, "stopped %s\n", r.Interrupted[0])
	default:
		fmt.Fprintf(&b, "stopped %s, and %d sessions it started\n", r.Interrupted[0], n-1)
	}
	switch r.Browser {
	case api.StopBrowserStopped:
		b.WriteString("the browser stopped loading, and no step judged before now will be taken\n")
	case api.StopBrowserNotRunning:
		b.WriteString("the browser wasn't running\n")
	}
	return b.String()
}

const activityHelp = `omni activity — what a session's browser steps did, in plain words

USAGE
    omni activity <session> [--json]

Each line is one step the session, or a session it started, took or didn't take
in a browser: where, what it brought about, whether you were asked, and how it
ended. omni words every line from what it knows of the step, never from the page
or the model.

FLAGS
    --json    one entry per line, as the log has it
`

func runActivity(inv *Invocation) int {
	asJSON := false
	session, code, ok := oneSession(inv.SubcommandArgs, "activity", activityHelp, map[string]*bool{"--json": &asJSON})
	if !ok {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, session)
	if err != nil {
		return report(err)
	}
	entries, err := activity(ctx, d, id)
	if err != nil {
		return report(err)
	}
	return printActivity(os.Stdout, id, entries, asJSON, time.Local)
}

// oneSession reads the arguments of a command that takes one session and the flags
// given. ok false means the command should return code.
func oneSession(args []string, name, help string, flags map[string]*bool) (string, int, bool) {
	usage := func(format string, a ...any) (string, int, bool) {
		errorf(format+"\n", a...)
		fmt.Fprint(os.Stderr, help)
		return "", exitUsage, false
	}
	var session string
	for _, arg := range args {
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, help)
			return "", exitOK, false
		case flags[arg] != nil:
			*flags[arg] = true
		case strings.HasPrefix(arg, "-"):
			return usage("unknown flag %q", arg)
		case session != "":
			return usage("%s takes one session, and got %q and %q", name, session, arg)
		default:
			session = arg
		}
	}
	if session == "" {
		return usage("%s requires a session", name)
	}
	return session, exitOK, true
}

// activity is every browser step of a session and of the sessions below it, and
// every stop a person made of them, oldest first.
func activity(ctx context.Context, d *daemonConn, root event.SessionID) ([]event.Entry, error) {
	var out []event.Entry
	seen := map[event.SessionID]bool{}
	queue := []event.SessionID{root}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		for from := uint64(0); ; {
			var page api.ReadResult
			if err := d.call(ctx, "session.read", api.ReadParams{SessionID: id, From: from}, &page); err != nil {
				return nil, err
			}
			for _, e := range page.Entries {
				if shownActivity(e) {
					out = append(out, e)
				}
			}
			if len(page.Entries) == 0 || page.Next <= from {
				break
			}
			from = page.Next
		}
		for cursor := ""; ; {
			var page api.ListSessionsResult
			if err := d.call(ctx, "session.list", api.ListSessionsParams{Parent: id, Cursor: cursor}, &page); err != nil {
				return nil, err
			}
			for _, s := range page.Sessions {
				queue = append(queue, s.ID)
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
	}
	slices.SortStableFunc(out, func(a, b event.Entry) int { return int(a.EmittedAtMs - b.EmittedAtMs) })
	return out, nil
}

func shownActivity(e event.Entry) bool {
	switch b := e.Item.Body.(type) {
	case event.Activity:
		return true
	case event.Notice:
		return b.Code == api.NoticeInterrupt && b.Text == api.StopText
	}
	return false
}

// printActivity is the log, a line for each entry: when, which session if it isn't
// the one asked about, and what happened.
func printActivity(w io.Writer, root event.SessionID, entries []event.Entry, asJSON bool, loc *time.Location) int {
	if len(entries) == 0 && !asJSON {
		fmt.Fprintln(os.Stderr, "no browser activity")
		return exitOK
	}
	for _, e := range entries {
		if asJSON {
			line, err := json.Marshal(e)
			if err != nil {
				return report(err)
			}
			fmt.Fprintf(w, "%s\n", line)
			continue
		}
		var text string
		switch b := e.Item.Body.(type) {
		case event.Activity:
			text = b.Text
		case event.Notice:
			text = "You stopped it."
		}
		at := time.UnixMilli(e.EmittedAtMs).In(loc).Format("2006-01-02 15:04:05")
		where := ""
		if e.SessionID != root {
			where = " (in " + cell(string(e.SessionID)) + ")"
		}
		fmt.Fprintf(w, "%s%s  %s\n", at, where, event.Excerpt(text, 400))
	}
	return exitOK
}
