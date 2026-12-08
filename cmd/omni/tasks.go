package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// taskPoll is how often attach looks for more output from a process. The daemon has
// no way to push it, so this is the delay on seeing a line.
const taskPoll = 200 * time.Millisecond

const tasksHelp = `omni tasks — what is running in the background

USAGE
    omni tasks [--session <session>] [--state <state>] [--json]

Lists what sessions have going in the background: commands they started with
background: true, and child sessions they started with background: true. Without
--state it lists what hasn't finished.

<session> is an ID, an unambiguous start of one, a name or an address. It limits the
list to that session's own tasks and children, not those of its children.

Each row's TASK is what omni attach takes. A command's task is its call ID. A
child's is its session ID, so omni chat takes it too. COST is for children, from
the ledger: a command makes no model calls. "at least" means some of the calls
couldn't be priced.

FLAGS
    --session <session>  only this session's tasks
    --state <state>      only tasks in this state, finished or not
    --json               one task per line: the daemon's task, plus wake and costUsd for a child

The steps a model has planned for itself, whether or not anything runs for them,
are omni todo <session>.
`

const attachTaskHelp = `
TASKS
    omni attach <task> follows a background command's output, and sends your lines
    to its stdin. A background child session shows its conversation, and your lines
    go to it as messages from you. omni tasks lists what there is.

    A command that was escalated takes no stdin: nobody approved what you'd type.
    --tail starts at the end of the output. --read-only sends nothing. ctrl-C
    leaves and the task carries on. --json prints a command's output as
    {"offset":n,"data":"..."} lines.
`

// taskLine is one row of omni tasks --json.
type taskLine struct {
	event.Task
	// Wake is what of a child's starts a turn in its parent. A command has none.
	Wake    string   `json:"wake,omitempty"`
	CostUSD *float64 `json:"costUsd,omitempty"`
	Partial bool     `json:"partial,omitempty"`
	Calls   int      `json:"calls,omitempty"`
	Name    string   `json:"name,omitempty"`
}

func runTasks(inv *Invocation) int {
	var named, state string
	asJSON := false
	args := inv.SubcommandArgs
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, tasksHelp)
			return exitOK
		case arg == "--json":
			asJSON = true
		case arg == "--session" || arg == "--state":
			i++
			if i == len(args) {
				errorf("%s needs a value\n", arg)
				fmt.Fprint(os.Stderr, tasksHelp)
				return exitUsage
			}
			if arg == "--session" {
				named = args[i]
			} else {
				state = args[i]
			}
		case strings.HasPrefix(arg, "--session="):
			named = strings.TrimPrefix(arg, "--session=")
		case strings.HasPrefix(arg, "--state="):
			state = strings.TrimPrefix(arg, "--state=")
		default:
			errorf("unknown tasks argument %q\n", arg)
			fmt.Fprint(os.Stderr, tasksHelp)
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
	lines, err := collectTasks(ctx, d, session, state)
	if err != nil {
		return report(err)
	}
	if asJSON {
		for _, l := range lines {
			b, err := json.Marshal(l)
			if err != nil {
				return report(err)
			}
			fmt.Fprintf(os.Stdout, "%s\n", b)
		}
		return exitOK
	}
	if len(lines) == 0 {
		fmt.Fprintln(os.Stderr, "no tasks: they are the background commands and child sessions a native session starts")
		return exitOK
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TASK\tKIND\tSTATE\tSESSION\tCOST\tDETAIL")
	for _, l := range lines {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", cell(string(l.TaskID)), cell(l.TaskKind), cell(string(l.State)),
			cell(string(l.SessionID)), cell(taskCost(l)), cell(taskDetail(l)))
	}
	w.Flush()
	return exitOK
}

// collectTasks gathers the commands the daemon lists as tasks and the background
// children it doesn't. A child isn't a task item on its parent's log, so it comes
// from the session list, where its link to its parent says it was started to run
// in the background.
func collectTasks(ctx context.Context, d *daemonConn, session event.SessionID, state string) ([]taskLine, error) {
	var procs api.ListTasksResult
	if err := d.call(ctx, "task.list", api.ListTasksParams{SessionID: session, State: state}, &procs); err != nil {
		return nil, err
	}
	lines := make([]taskLine, 0, len(procs.Tasks))
	for _, t := range procs.Tasks {
		lines = append(lines, taskLine{Task: t})
	}
	raw, err := listSessions(ctx, d)
	if err != nil {
		return nil, err
	}
	sessions, err := decodeSessions(raw)
	if err != nil {
		return nil, err
	}
	for _, s := range sessions {
		if s.Parent == nil || s.Parent.Wake == "" || (session != "" && s.Parent.Session != session) {
			continue
		}
		if s.State != state && (state != "" || s.State == api.StateEnded) {
			continue
		}
		l := taskLine{
			Task: event.Task{TaskID: event.TaskID(s.ID), TaskKind: "session", State: event.TaskState(s.State), SessionID: s.Parent.Session},
			Wake: s.Parent.Wake, Name: s.Name,
		}
		var got api.TodoResult
		if err := d.call(ctx, "session.todo", api.SessionRef{SessionID: s.ID}, &got); err != nil {
			return nil, err
		}
		l.Calls, l.CostUSD, l.Partial = sumUsage(got)
		lines = append(lines, l)
	}
	return lines, nil
}

// sumUsage adds up what a session's steps and the rest of it cost.
func sumUsage(t api.TodoResult) (calls int, cost *float64, partial bool) {
	var total float64
	priced := false
	add := func(u api.StepUsage) {
		calls += u.Calls
		partial = partial || u.Partial || (u.Calls > 0 && u.CostUSD == nil)
		if u.CostUSD != nil {
			total += *u.CostUSD
			priced = true
		}
	}
	for _, s := range t.Steps {
		add(s.Usage)
	}
	add(t.Other)
	if priced {
		cost = &total
	}
	return calls, cost, partial
}

func taskCost(l taskLine) string {
	if l.TaskKind != "session" {
		return ""
	}
	return stepUsage(api.StepUsage{Calls: l.Calls, CostUSD: l.CostUSD, Partial: l.Partial})
}

func taskDetail(l taskLine) string {
	switch {
	case l.Wake != "":
		d := "wakes its parent on " + l.Wake
		if l.Name != "" {
			d = l.Name + ", " + d
		}
		return d
	case l.ExitCode != nil:
		return fmt.Sprintf("exit %d", *l.ExitCode)
	case l.Signal != "":
		return "signal " + l.Signal
	}
	return ""
}

// attachTarget is what attach was pointed at.
type attachTarget struct {
	session event.SessionID // set for a session, including a background child
	child   bool            // a background child that is still going, which a person can join
	task    event.Task      // set for a command
}

// findAttachTarget works out whether arg names a session or a command. A session
// wins: it is what attach has always taken, and a task's ID is a call ID, which
// nothing else is likely to start with.
func findAttachTarget(ctx context.Context, d *daemonConn, arg string) (attachTarget, error) {
	id, err := resolveSession(ctx, d, arg)
	if err == nil {
		var got api.SessionResult
		if err := d.call(ctx, "session.get", api.SessionRef{SessionID: id}, &got); err != nil {
			return attachTarget{}, err
		}
		return attachTarget{session: id, child: got.Session.Parent != nil && got.Session.Parent.Wake != "" && got.Session.State != api.StateEnded}, nil
	}
	var f *failure
	if !errors.As(err, &f) || !strings.HasPrefix(f.msg, "no session ") {
		return attachTarget{}, err
	}
	var got api.TaskResult
	taskErr := d.call(ctx, "task.get", api.TaskRef{TaskID: event.TaskID(arg)}, &got)
	if taskErr == nil {
		return attachTarget{task: got.Task}, nil
	}
	var refused *api.Error
	if errors.As(taskErr, &refused) && refused.Data.Code == api.CodeNotFound {
		f.hints = append(f.hints, "or a task: omni tasks lists those")
		return attachTarget{}, f
	}
	return attachTarget{}, taskErr
}

// attachProcess follows a command's output, and sends it the lines typed. It reads by
// polling, because the daemon has no notification for output.
func attachProcess(ctx context.Context, d *daemonConn, t event.Task, a *followArgs) int {
	offset := int64(0)
	if a.from == nil {
		// Reading one byte back from the end says where the end is.
		var end api.ReadOutputResult
		if err := d.call(ctx, "task.readOutput", api.ReadOutputParams{TaskID: t.TaskID, Offset: -1, Limit: 1}, &end); err != nil {
			return leave(err)
		}
		offset = end.NextOffset
	}
	// nil blocks for ever, which is what a read-only attach wants of its input.
	var input <-chan string
	if !a.readOnly {
		input = rawLines(os.Stdin)
	}
	tick := time.NewTicker(taskPoll)
	defer tick.Stop()
	for {
		// Typing comes first, so that a command that never stops printing can be
		// answered.
		select {
		case line, ok := <-input:
			if !ok {
				input = nil
			} else if !sendLine(ctx, d, t.TaskID, line) {
				input = nil
			}
		default:
		}
		var got api.ReadOutputResult
		if err := d.call(ctx, "task.readOutput", api.ReadOutputParams{TaskID: t.TaskID, Offset: offset}, &got); err != nil {
			return leave(err)
		}
		if got.Data != "" {
			if err := showOutput(a, offset, got.Data); err != nil {
				return report(err)
			}
			offset = got.NextOffset
			continue
		}
		var now api.TaskResult
		if err := d.call(ctx, "task.get", api.TaskRef{TaskID: t.TaskID}, &now); err != nil {
			return leave(err)
		}
		if event.TaskFinished(now.Task.State) {
			fmt.Fprintf(os.Stderr, "task %s %s\n", cell(string(t.TaskID)), cell(finishedAs(now.Task)))
			return exitOK
		}
		select {
		case <-ctx.Done():
			return exitOK
		case <-tick.C:
		case line, ok := <-input:
			if !ok {
				input = nil
				continue
			}
			if !sendLine(ctx, d, t.TaskID, line) {
				input = nil
			}
		}
	}
}

// sendLine gives a command a line. False means stop sending: the daemon refused, and
// it would refuse the next too, so that is said once.
func sendLine(ctx context.Context, d *daemonConn, id event.TaskID, line string) bool {
	err := d.call(ctx, "task.writeStdin", api.WriteStdinParams{TaskID: id, ClientMsgID: rand.Text(), Data: line}, nil)
	var refused *api.Error
	switch {
	case err == nil:
		return true
	case ctx.Err() != nil:
		return false
	case errors.As(err, &refused):
		errorf("task %s takes no input: %s\n", cell(string(id)), refused.Message)
	default:
		errorf("task %s: %v\n", cell(string(id)), err)
	}
	return false
}

func finishedAs(t event.Task) string {
	switch {
	case t.ExitCode != nil:
		return fmt.Sprintf("%s: exit %d", t.State, *t.ExitCode)
	case t.Signal != "":
		return fmt.Sprintf("%s: signal %s", t.State, t.Signal)
	}
	return string(t.State)
}

// showOutput prints a piece of output, which was redacted by the daemon before it
// was kept. The text is the command's, so it is shown as it is: this is the
// command's stdout, not omni's.
func showOutput(a *followArgs, offset int64, data string) error {
	if a.json {
		b, err := json.Marshal(struct {
			Offset int64  `json:"offset"`
			Data   string `json:"data"`
		}{offset, data})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(a.out, "%s\n", b)
		return err
	}
	_, err := io.WriteString(a.out, data)
	return err
}

// rawLines delivers stdin a line at a time, newline kept, blank lines too: an empty
// line is a keypress to a program that is waiting for one.
func rawLines(r io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return lines
}
