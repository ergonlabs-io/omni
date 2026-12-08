package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const todoHelp = `omni todo — one session's checklist of the steps its model planned

USAGE
    omni todo <session> [--json]

Each step shows where it has got to, the background task it links to and what
the model calls made while it was in progress have cost. A session's list says
when it may have fallen behind.

FLAGS
    --json    print what the daemon sent

A todo list is what a model says it means to do. What is actually running in the
background is omni tasks.
`

func runTodo(inv *Invocation) int {
	var session string
	asJSON := false
	for _, arg := range inv.SubcommandArgs {
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, todoHelp)
			return exitOK
		case arg == "--json":
			asJSON = true
		case strings.HasPrefix(arg, "-"):
			errorf("unknown flag %q\n", arg)
			fmt.Fprint(os.Stderr, todoHelp)
			return exitUsage
		case session != "":
			errorf("todo takes one session, and got %q and %q\n", session, arg)
			fmt.Fprint(os.Stderr, todoHelp)
			return exitUsage
		default:
			session = arg
		}
	}
	if session == "" {
		errorf("todo requires a session\n")
		fmt.Fprint(os.Stderr, todoHelp)
		return exitUsage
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
	var raw json.RawMessage
	if err := d.call(ctx, "session.todo", api.SessionRef{SessionID: id}, &raw); err != nil {
		return report(err)
	}
	if asJSON {
		fmt.Fprintf(os.Stdout, "%s\n", raw)
		return exitOK
	}
	var got api.TodoResult
	if err := json.Unmarshal(raw, &got); err != nil {
		return report(err)
	}
	if len(got.Steps) == 0 {
		fmt.Fprintln(os.Stdout, "no todo list")
		fmt.Fprintln(os.Stderr, "  for its background commands and child sessions: omni tasks")
		return exitOK
	}
	for _, s := range got.Steps {
		note := stepUsage(s.Usage)
		if s.Task != nil {
			note = strings.TrimPrefix(note+", "+string(s.Task.TaskID)+": "+string(s.Task.State), ", ")
		}
		fmt.Fprintln(os.Stdout, stepRow(s.TodoStep, note))
	}
	if used := stepUsage(got.Other); used != "" {
		fmt.Fprintf(os.Stdout, "outside these steps: %s\n", used)
	}
	if got.Stale {
		fmt.Fprintln(os.Stdout, "this list may be out of date: it has work left, and hasn't changed in a while")
	}
	return exitOK
}

// stepRow is one line of a list, cleaned as a log item's text is.
func stepRow(s event.TodoStep, note string) string {
	s.TaskID = ""
	if note != "" {
		s.Text += " (" + note + ")"
	}
	row := event.Item{Body: event.Todo{Steps: []event.TodoStep{s}}}.Text()
	_, row, _ = strings.Cut(row, "\n")
	return strings.TrimSpace(row)
}

func stepUsage(u api.StepUsage) string {
	if u.Calls == 0 {
		return ""
	}
	calls := fmt.Sprintf("%d calls", u.Calls)
	if u.Calls == 1 {
		calls = "1 call"
	}
	if u.CostUSD == nil {
		return calls
	}
	if u.Partial {
		return fmt.Sprintf("%s, at least $%.4f", calls, *u.CostUSD)
	}
	return fmt.Sprintf("%s, $%.4f", calls, *u.CostUSD)
}
