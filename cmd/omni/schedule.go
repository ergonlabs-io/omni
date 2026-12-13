package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/schedule"
)

const scheduleHelp = `omni schedule — run a prompt later, once or again and again

USAGE
    omni schedule list [--session <session>] [--json]
    omni schedule create <prompt> --at <time> | --in <duration> | --cron <expression> [flags]
    omni schedule pause <id>
    omni schedule resume <id>
    omni schedule extend <id> --by <duration>
    omni schedule delete <id>

EXAMPLES
    omni schedule create "summarise the open PRs" --cron "0 9 * * 1-5" --session my-session
    omni schedule create "check the deploy" --in 10m --session my-session
    omni schedule create "say what failed" --cron "*/5 * * * *" --session my-session \\
        --check "make test" --wake failure
    omni schedule resume sch_0a1b2c

A schedule fires only while the daemon is running on an awake machine: nothing
runs on a closed laptop. A daemon restart holds every schedule, and a held
schedule runs nothing until a person resumes it. A person resuming one approves
it again, and it then runs once if it missed a time.
Creating and extending are a person's: a session's commands can't. A session
asks for a schedule through its own tools, which ask the person. A session's
commands can resume only a schedule that session wrote and paused itself, and
not while it holds outside content or a schedule's run is going on.
A schedule never runs with more folders than it could reach when last approved.

A recurring schedule ends: after 7 days unless --expires says otherwise. It
pauses itself at a spending limit, or after 3 failures in a row. A prompt can't
be changed once it's set. One a session wrote is always shown as that.

A watch is a recurring schedule with --check, a command that runs at each time in
its session's sandbox: no network, and no model call. The prompt only goes in when
the check finds something, with what it printed. The first check only sets what
the next one compares with. A check that can't run, runs out of time or can't
find its command counts as a failure. A tainted session's watch pauses, and its
check doesn't run again: start a clean session to go on watching.

FLAGS (create)
    --at <time>                    run once, at an RFC 3339 time
    --in <duration>                run once, this far from now, such as 10m
    --cron <expression>            run on five cron fields
    --tz <zone>                    an IANA zone for --cron, this machine's if left out
    --session <session>            run in this native session
    --new                          with --session, run each time in a new session
                                   with its folders and model
    --path <folder>                run in new sessions in this folder's project
    --check <command>              with --cron and --session, only run the prompt
                                   when this command finds something
    --wake <change|exit|success|failure>
                                   what it has to find: its exit code or output
                                   changed (default), its exit code changed, it
                                   exited 0, or it didn't
    --on-missed <run|skip>         whether a missed time runs once, late (default run)
    --expires <duration>           how long a recurring schedule lasts
    --max-tokens-per-firing <n>    what one firing may spend
    --max-tokens <n>               what the schedule may spend in all
    --time-limit <duration>        stop a run that is still going after this long,
                                   one waiting for an approval included (default 1h)

FLAGS (list)
    --session <session>            only those that run in this session
    --json                         print what the daemon sent
`

func runSchedule(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 {
		return scheduleUsage("schedule needs an action")
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprint(os.Stdout, scheduleHelp)
		return exitOK
	case "list":
		return scheduleList(args[1:])
	case "create":
		return scheduleCreate(args[1:])
	case "pause", "resume", "extend":
		return scheduleUpdate(args[0], args[1:])
	case "delete":
		return scheduleDelete(args[1:])
	}
	return scheduleUsage(fmt.Sprintf("no schedule action %q", args[0]))
}

func scheduleUsage(why string) int {
	return usageErr(scheduleHelp, "%s", why)
}

// scheduleFlags reads --flag value pairs. bare is what's left, in order.
func scheduleFlags(args []string, named map[string]*string, on map[string]*bool) (bare []string, problem string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if into := named[arg]; into != nil {
			i++
			if i == len(args) {
				return nil, arg + " needs a value"
			}
			*into = args[i]
			continue
		}
		if into := on[arg]; into != nil {
			*into = true
			continue
		}
		if strings.HasPrefix(arg, "--") {
			return nil, fmt.Sprintf("unknown flag %q", arg)
		}
		bare = append(bare, arg)
	}
	return bare, ""
}

func scheduleConnect() (context.Context, *daemonConn, func(), error) {
	ctx, stop := signalContext()
	d, err := connect(ctx)
	if err != nil {
		stop()
		return nil, nil, nil, err
	}
	return ctx, d, func() {
		d.close()
		stop()
	}, nil
}

func scheduleList(args []string) int {
	var named string
	asJSON := false
	bare, problem := scheduleFlags(args, map[string]*string{"--session": &named}, map[string]*bool{"--json": &asJSON})
	if problem == "" && len(bare) > 0 {
		problem = fmt.Sprintf("unknown schedule list argument %q", bare[0])
	}
	if problem != "" {
		return scheduleUsage(problem)
	}
	ctx, d, done, err := scheduleConnect()
	if err != nil {
		return report(err)
	}
	defer done()
	var params api.ListSchedulesParams
	if named != "" {
		if params.SessionID, err = resolveSession(ctx, d, named); err != nil {
			return report(err)
		}
	}
	var raw json.RawMessage
	if err := d.call(ctx, "schedule.list", params, &raw); err != nil {
		return report(err)
	}
	if asJSON {
		fmt.Fprintf(os.Stdout, "%s\n", raw)
		return exitOK
	}
	var got api.ListSchedulesResult
	if err := json.Unmarshal(raw, &got); err != nil {
		return report(err)
	}
	for _, sch := range got.Schedules {
		fmt.Fprintln(os.Stdout, scheduleRow(sch))
	}
	if len(got.Schedules) == 0 {
		fmt.Fprintln(os.Stderr, "no schedules: add one with omni schedule create (see omni schedule --help)")
	}
	// Plainly, every time: nobody should rely on one over a closed laptop or a restart.
	fmt.Fprintln(os.Stderr, got.Note)
	return exitOK
}

// scheduleRow is one schedule on one line. A client always says when a session wrote a
// prompt, and a prompt is someone's text, so it goes in cleaned and quoted.
func scheduleRow(sch schedule.Schedule) string {
	when := "once"
	if sch.Recurring() {
		when = sch.Cron
		if sch.TimeZone != "" {
			when += " " + sch.TimeZone
		}
		if sch.ExpiresAtMs != 0 {
			when += ", until " + time.UnixMilli(sch.ExpiresAtMs).Format(time.DateTime)
		}
	}
	if sch.NextAtMs != 0 {
		when += ", next " + time.UnixMilli(sch.NextAtMs).Format(time.DateTime)
	}
	spent := fmt.Sprintf("%d tokens spent", sch.Spent.Tokens)
	if sch.Spent.Dollars > 0 {
		spent += fmt.Sprintf(", $%.4f", sch.Spent.Dollars)
	}
	row := fmt.Sprintf("%s\t%s\t%s\t%s\t", sch.ID, sch.State, when, spent)
	if sch.Author.Kind == schedule.AuthorAgent {
		row += "written by session " + string(sch.Author.Session) + ": "
	}
	if sch.Check != "" {
		row += "check " + strconv.Quote(event.Excerpt(event.Clean(sch.Check), 60)) + " waking on " + sch.Wake + ", "
	}
	row += strconv.Quote(event.Excerpt(event.Clean(sch.Prompt), 60))
	if sch.Reason != "" {
		row += "\t(" + event.Clean(sch.Reason) + ")"
	}
	return row
}

func scheduleCreate(args []string) int {
	var p api.CreateScheduleParams
	var named, firing, total string
	bare, problem := scheduleFlags(args, map[string]*string{
		"--at": &p.Spec.At, "--in": &p.Spec.In, "--cron": &p.Spec.Cron, "--tz": &p.Spec.TimeZone,
		"--session": &named, "--path": &p.Path, "--on-missed": &p.Spec.OnMissed, "--expires": &p.Spec.ExpiresIn,
		"--check": &p.Spec.Check, "--wake": &p.Spec.Wake, "--time-limit": &p.Spec.TimeLimit,
		"--max-tokens-per-firing": &firing, "--max-tokens": &total,
	}, map[string]*bool{"--new": &p.NewSession})
	if problem != "" {
		return scheduleUsage(problem)
	}
	if len(bare) != 1 {
		return scheduleUsage("schedule create takes one prompt: quote it")
	}
	p.Spec.Prompt = bare[0]
	for _, limit := range []struct {
		flag, text string
		into       *int64
	}{{"--max-tokens-per-firing", firing, &p.Spec.MaxTokensPerFiring}, {"--max-tokens", total, &p.Spec.MaxTokensTotal}} {
		if limit.text == "" {
			continue
		}
		n, err := strconv.ParseInt(limit.text, 10, 64)
		if err != nil || n <= 0 {
			return scheduleUsage(limit.flag + " needs a number of tokens")
		}
		*limit.into = n
	}
	if named == "" && p.Path == "" {
		dir, err := os.Getwd()
		if err != nil {
			return report(err)
		}
		p.Path = dir
	}
	if p.Path != "" {
		abs, err := filepath.Abs(p.Path)
		if err != nil {
			return report(err)
		}
		p.Path = abs
	}
	ctx, d, done, err := scheduleConnect()
	if err != nil {
		return report(err)
	}
	defer done()
	if named != "" {
		if p.SessionID, err = resolveSession(ctx, d, named); err != nil {
			return report(err)
		}
		p.Path = ""
	}
	p.ClientMsgID = rand.Text()
	var got api.ScheduleResult
	if err := d.call(ctx, "schedule.create", p, &got); err != nil {
		return report(err)
	}
	fmt.Fprintln(os.Stdout, scheduleRow(got.Schedule))
	return exitOK
}

func scheduleUpdate(action string, args []string) int {
	var by string
	flags := map[string]*string{}
	if action == "extend" {
		flags["--by"] = &by
	}
	bare, problem := scheduleFlags(args, flags, nil)
	if problem != "" {
		return scheduleUsage(problem)
	}
	if len(bare) != 1 {
		return scheduleUsage("schedule " + action + " takes one schedule")
	}
	if action == "extend" && by == "" {
		return scheduleUsage("schedule extend needs --by")
	}
	ctx, d, done, err := scheduleConnect()
	if err != nil {
		return report(err)
	}
	defer done()
	var got api.ScheduleResult
	if err := d.call(ctx, "schedule.update", api.UpdateScheduleParams{ScheduleID: bare[0], Action: action, By: by}, &got); err != nil {
		return report(err)
	}
	fmt.Fprintln(os.Stdout, scheduleRow(got.Schedule))
	return exitOK
}

func scheduleDelete(args []string) int {
	bare, problem := scheduleFlags(args, nil, nil)
	if problem != "" {
		return scheduleUsage(problem)
	}
	if len(bare) != 1 {
		return scheduleUsage("schedule delete takes one schedule")
	}
	ctx, d, done, err := scheduleConnect()
	if err != nil {
		return report(err)
	}
	defer done()
	var got api.Empty
	if err := d.call(ctx, "schedule.delete", api.ScheduleRef{ScheduleID: bare[0]}, &got); err != nil {
		return report(err)
	}
	return exitOK
}
