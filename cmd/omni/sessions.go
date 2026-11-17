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
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/suggest"
)

// deleteWait is how long delete waits for a session it stopped to let go.
const deleteWait = 5 * time.Second

const sessionsHelp = `omni sessions — list the daemon's sessions

USAGE
    omni sessions [--device <device>] [--json]
    omni sessions rename <session> <name>
    omni sessions compact <session>
    omni sessions delete <session> --yes
    omni sessions gc [--older-than <days>] [--yes]
    omni sessions scrub <session> --yes < secret
    omni sessions kill-writer <session> [--yes]
    omni sessions request <session> <exchange>

FLAGS
    --device  list a paired device's sessions instead: those it shares with
              this one (your devices, or this one by name), through the relay
    --json    one session per line, as the daemon sent it
    --yes     delete it; without this, delete only says what it would remove.
              For kill-writer, skip the question

The list comes from the daemon, which is started if it isn't running. A
recording from before the session log isn't a session and doesn't show.

WATCHING shows who follows a session through sharing now: named clients
(client:NAME) and paired devices (device:NAME). Your own clients on this device
aren't listed. A paired device listed with --device sees only what is shared
with it, and is never told who else is watching. A note on stderr names any
sharing entry of these sessions that reaches nobody now, and why.

A session's name is unique on this device. After a rename the old name and the
old address still reach it, and neither can go to another session.

compact asks a native session to replace what it has so far with a summary, for
example before a new piece of work. A session in the middle of something does it
at its next step, and this waits for that. It costs a model call, unless there is
nothing to compact. ctrl-C leaves, and the session still does it. A wrapped agent
compacts for itself, so compact refuses those.

delete stops a native session, then removes its log and those of the sessions
below it, for good. It refuses while a wrapped agent is running one or a client
is following one. Their addresses answer "gone" from then on, and their names
can't be used again.

The daemon removes the sessions nothing has written to for longer than
sessions.retention_days in omni.conf, 90 by default, on its own, every hour; 0
turns that off. gc does the same now, or sooner with --older-than. scrub removes a secret
from everything omni keeps of one session. Run either with --help for more.

A session whose writer has stopped answering shows its PID under STUCK, and its
state is unknown. Nothing ends it for you: it may be in a debugger or a suspended
job. kill-writer ends it, after asking, with SIGTERM and then SIGKILL. The agent
in that terminal dies with it, and loses whatever it had not saved. It only
works on the PID the session shows now, so it can't land on a process that took
the number since.

request prints one request of a recorded session exactly as it was sent, to
stdout. Run it with --help for more.
`

const attachHelp = `omni attach — follow a session, read-only

USAGE
    omni attach <session> [--from <seq> | --tail] [--json]
    omni attach <task> [--tail] [--read-only] [--json]

<session> is an ID, an unambiguous start of one, a name or an address. For a
session on a paired device, use <device>/<session> or
<device>/<project>/<session>, where <device> is your name for it; that device
must allow attach (omni peers allow). attach shows the
session from its beginning, then follows it until it ends. ctrl-C leaves, and
the session carries on.

FLAGS
    --from <seq>   start at this entry
    --tail         skip the history, and show only what comes next
    --read-only    send a task nothing
    --json         one log entry per line, as the daemon sent it
` + attachTaskHelp

const chatHelp = `omni chat — talk to a session, one line at a time

USAGE
    omni chat <session> [--from <seq> | --tail] [--attach <file>]... [--json]
    omni chat --new [--model <model>] [--attach <file>]... [--json]

<session> is an ID, an unambiguous start of one, a name or an address. For a
session on a paired device, use <device>/<session> or
<device>/<project>/<session>, where <device> is your name for it; that device
must allow chat (omni peers allow). chat shows what
attach shows, and sends each line of stdin to the session. Your own message
comes back in the session like everything else.

--new starts a native session in the current directory, which runs in the
daemon. Its model comes from --model, then the project, then native.model in
omni.conf. Without one, or a key for it, the session says what's missing.

--attach gives the session its own read-only copy of a file, which goes with the
first line you send, or by itself if stdin ends first. The session gets the copy
and not the folder it came from, and counts as having taken in outside content.
Text and code files work on a native session. The daemon refuses anything else,
and says why.

Leave with ctrl-C, and the session carries on. At the end of stdin, or ctrl-D,
chat leaves once a native session has replied, or says it can't, and exits 69
if so. A wrapped session is left at once.

FLAGS
    --new            start a native session
    --model <model>  the model to start it with
    --attach <file>  attach a file; repeat for more
    --from <seq>     start at this entry
    --tail           skip the history, and show only what comes next
    --json           one log entry per line, as the daemon sent it
`

func runSessions(inv *Invocation) int {
	if len(inv.SubcommandArgs) > 0 {
		switch inv.SubcommandArgs[0] {
		case "rename":
			return runRename(inv.SubcommandArgs[1:])
		case "compact":
			return runCompact(inv.SubcommandArgs[1:])
		case "delete":
			return runDelete(inv.SubcommandArgs[1:])
		case "gc":
			return runGC(inv.SubcommandArgs[1:])
		case "scrub":
			return runScrub(inv.SubcommandArgs[1:])
		case "kill-writer":
			return runKillWriter(inv.SubcommandArgs[1:])
		case "request":
			return runSessionRequest(inv.SubcommandArgs[1:])
		}
	}
	asJSON := false
	device := ""
	for i := 0; i < len(inv.SubcommandArgs); i++ {
		switch arg := inv.SubcommandArgs[i]; arg {
		case "--json":
			asJSON = true
		case "--device":
			if i+1 >= len(inv.SubcommandArgs) || inv.SubcommandArgs[i+1] == "" {
				errorf("--device takes the paired device's name\n")
				fmt.Fprint(os.Stderr, sessionsHelp)
				return exitUsage
			}
			i++
			device = inv.SubcommandArgs[i]
		case "--help", "-h":
			fmt.Fprint(os.Stdout, sessionsHelp)
			return exitOK
		default:
			errorf("unknown sessions argument %q\n", arg)
			fmt.Fprint(os.Stderr, sessionsHelp)
			return exitUsage
		}
	}

	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	if device != "" {
		if err := d.toDevice(ctx, device); err != nil {
			return report(err)
		}
	}
	defer d.close()

	raw, notes, err := listSessionsNoted(ctx, d)
	if err != nil {
		return report(err)
	}
	if asJSON {
		for _, s := range raw {
			fmt.Fprintf(os.Stdout, "%s\n", s)
		}
		return exitOK
	}
	sessions, err := decodeSessions(raw)
	if err != nil {
		return report(err)
	}
	if len(sessions) == 0 {
		fmt.Fprintln(os.Stderr, "no sessions yet")
		return exitOK
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATE\tKIND\tMODEL\tSEQ\tCREATED\tNAME\tADDRESS\tTAINTED\tSTUCK\tWATCHING")
	for _, s := range sessions {
		created := time.UnixMilli(s.CreatedAtMs).Format("2006-01-02 15:04")
		tainted := ""
		if s.Tainted {
			tainted = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n", cell(string(s.ID)), cell(s.State), cell(string(s.Kind)),
			cell(s.Model), s.LastSeq, created, cell(s.Name), cell(s.Address), tainted, stuckCell(s.StuckWriter), watchingCell(s.Watchers))
	}
	w.Flush()
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, sharingNoteLine(n))
	}
	return exitOK
}

// sharingNoteLine says, for a person, that a sharing entry reaches nobody and why.
func sharingNoteLine(n api.SharingNote) string {
	where := "project " + cell(string(n.ProjectID))
	if n.SessionID != "" {
		where = "session " + cell(string(n.SessionID))
	}
	why := n.Problem
	switch n.Problem {
	case "unkeyed":
		why = "it was written without a device key; take it out and add it again"
	case "stale":
		why = "its device is no longer paired under that name; take it out and add it again"
	case "not_yours":
		why = "its device isn't marked as yours (omni peers mine)"
	case "revoked":
		why = "it was revoked, or its pairing ran out"
	}
	return fmt.Sprintf("note: %s shares with %s, which reaches nobody: %s", where, cell(n.Audience), why)
}

// watchingCell says who follows a session through sharing, as kind:name.
func watchingCell(watchers []api.Watcher) string {
	names := make([]string, 0, len(watchers))
	for _, w := range watchers {
		names = append(names, w.Kind+":"+w.Name)
	}
	if len(names) == 0 {
		return ""
	}
	return cell(strings.Join(names, ","))
}

// stuckCell says whether a session's writer has stopped answering, and who it is.
func stuckCell(w *api.StuckWriter) string {
	switch {
	case w == nil:
		return ""
	case w.PID == 0:
		return "pid unknown"
	}
	return "pid " + strconv.Itoa(w.PID)
}

// cell makes text from a session fit in one cell of a table.
func cell(s string) string {
	s = strings.Join(strings.Fields(event.Clean(s)), " ")
	if s == "" {
		return "-"
	}
	return s
}

// listSessions returns every session as the daemon sent it, so --json loses
// nothing this build doesn't know about.
func listSessions(ctx context.Context, d *daemonConn) ([]json.RawMessage, error) {
	all, _, err := listSessionsNoted(ctx, d)
	return all, err
}

// listSessionsNoted is listSessions with the daemon's notes on sharing entries that
// reach nobody.
func listSessionsNoted(ctx context.Context, d *daemonConn) ([]json.RawMessage, []api.SharingNote, error) {
	var all []json.RawMessage
	var notes []api.SharingNote
	cursor := ""
	for {
		var page struct {
			Sessions     []json.RawMessage `json:"sessions"`
			NextCursor   string            `json:"nextCursor"`
			SharingNotes []api.SharingNote `json:"sharingNotes"`
		}
		if err := d.call(ctx, "session.list", api.ListSessionsParams{Cursor: cursor}, &page); err != nil {
			return nil, nil, err
		}
		all = append(all, page.Sessions...)
		for _, n := range page.SharingNotes {
			if !slices.Contains(notes, n) {
				notes = append(notes, n)
			}
		}
		if page.NextCursor == "" {
			return all, notes, nil
		}
		cursor = page.NextCursor
	}
}

func decodeSessions(raw []json.RawMessage) ([]api.Session, error) {
	sessions := make([]api.Session, len(raw))
	for i, r := range raw {
		if err := json.Unmarshal(r, &sessions[i]); err != nil {
			return nil, &failure{code: exitSoftware, msg: fmt.Sprintf("malformed session from the daemon: %v", err)}
		}
	}
	return sessions, nil
}

func runRename(args []string) int {
	if len(args) != 2 {
		errorf("rename takes a session and its new name\n")
		fmt.Fprint(os.Stderr, sessionsHelp)
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, args[0])
	if err != nil {
		return report(err)
	}
	var got api.SessionResult
	if err := d.call(ctx, "session.rename", api.RenameSessionParams{SessionID: id, Name: args[1]}, &got); err != nil {
		return report(err)
	}
	fmt.Fprintln(os.Stdout, cell(got.Session.Address))
	return exitOK
}

func runCompact(args []string) int {
	if len(args) != 1 {
		errorf("compact takes one session\n")
		fmt.Fprint(os.Stderr, sessionsHelp)
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, args[0])
	if err != nil {
		return report(err)
	}
	var got api.CompactResult
	if err := d.call(ctx, "session.compact", api.CompactParams{SessionID: id, ClientMsgID: rand.Text()}, &got); err != nil {
		return report(err)
	}
	if !got.Compacted {
		fmt.Fprintln(os.Stdout, "nothing to compact")
		return exitOK
	}
	fmt.Fprintf(os.Stdout, "compacted from %d to about %d tokens\n", got.TokensBefore, got.TokensAfter)
	return exitOK
}

func runDelete(args []string) int {
	yes := false
	var named []string
	for _, arg := range args {
		if arg == "--yes" {
			yes = true
		} else {
			named = append(named, arg)
		}
	}
	if len(named) != 1 {
		errorf("delete takes one session\n")
		fmt.Fprint(os.Stderr, sessionsHelp)
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, named[0])
	if err != nil {
		return report(err)
	}
	if !yes {
		errorf("this would delete session %s and any sessions below it, for good: add --yes to do it\n", cell(string(id)))
		return exitUsage
	}
	if err := deleteSession(ctx, d, id); err != nil {
		return report(err)
	}
	return exitOK
}

// confirmKill stands in for a person in tests.
var confirmKill = askOnTerminal

func runKillWriter(args []string) int {
	yes := false
	var named []string
	for _, arg := range args {
		if arg == "--yes" {
			yes = true
		} else {
			named = append(named, arg)
		}
	}
	if len(named) != 1 {
		errorf("kill-writer takes one session\n")
		fmt.Fprint(os.Stderr, sessionsHelp)
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, named[0])
	if err != nil {
		return report(err)
	}
	if err := killWriter(ctx, d, id, yes); err != nil {
		return report(err)
	}
	return exitOK
}

// killWriter ends the stuck writer of a session, after asking. The outcome goes
// to stdout.
func killWriter(ctx context.Context, d *daemonConn, id event.SessionID, yes bool) error {
	var got api.SessionResult
	if err := d.call(ctx, "session.get", api.SessionRef{SessionID: id}, &got); err != nil {
		return err
	}
	stuck := got.Session.StuckWriter
	switch {
	case stuck == nil:
		return &failure{code: exitUnavailable, msg: fmt.Sprintf("the writer of session %s isn't stuck", cell(string(id))),
			hints: []string{"nothing was ended", "omni sessions shows a stuck writer's PID under STUCK"}}
	case stuck.PID == 0:
		return &failure{code: exitUnavailable, msg: fmt.Sprintf("the writer of session %s is stuck, but it didn't say which process it is", cell(string(id))),
			hints: []string{"nothing was ended, as there is no PID to name", "find the process that holds the session and end it yourself"}}
	}
	if !yes {
		question := fmt.Sprintf("End pid %d, the stuck writer of session %s? The agent in that terminal dies with it. [y/N] ", stuck.PID, cell(string(id)))
		if !confirmKill(question) {
			return &failure{code: exitUsage, msg: "nothing was ended", hints: []string{"answer y to end it, or add --yes to skip the question"}}
		}
	}
	var res api.KillWriterResult
	err := d.call(ctx, "session.killWriter", api.KillWriterParams{SessionID: id, PID: stuck.PID}, &res)
	var refused *api.Error
	if errors.As(err, &refused) {
		switch refused.Data.Code {
		case api.CodeWriterNotStuck:
			return &failure{code: exitUnavailable, msg: refused.Message, hints: []string{
				"nothing was ended: the writer is not stuck, or is not the one that was shown",
				"omni sessions shows where it stands now"}}
		case api.CodeSessionBusy:
			return &failure{code: exitUnavailable, msg: refused.Message, hints: []string{
				"the process was sent SIGKILL and is still there, in a wait the kernel won't interrupt",
				"the session stays held until that ends; try again then"}}
		}
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "ended pid %d with %s\n", stuck.PID, cell(res.Signal))
	return nil
}

// deleteSession stops a native session first, because a run stays open for a while
// after its last turn, and an open session can't be deleted. Stopping one takes a
// moment. A wrapped session is left alone: stopping an agent isn't for this to do.
func deleteSession(ctx context.Context, d *daemonConn, id event.SessionID) error {
	var got api.SessionResult
	if err := d.call(ctx, "session.get", api.SessionRef{SessionID: id}, &got); err != nil {
		return err
	}
	if got.Session.Kind == "native" && got.Session.State != api.StateEnded {
		cancel := api.CancelParams{SessionID: id, ClientMsgID: rand.Text()}
		if err := d.call(ctx, "session.cancel", cancel, nil); err != nil {
			return err
		}
	}
	wait := time.After(deleteWait)
	for {
		err := d.call(ctx, "session.delete", api.SessionRef{SessionID: id}, nil)
		var refused *api.Error
		if err == nil || !errors.As(err, &refused) || refused.Data.Code != api.CodeSessionBusy {
			return err
		}
		select {
		case <-wait:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// resolveSession finds what the user meant by arg: an ID, a name, an address, or the
// start of an ID.
func resolveSession(ctx context.Context, d *daemonConn, arg string) (event.SessionID, error) {
	var got api.SessionResult
	err := d.call(ctx, "session.get", api.SessionRef{SessionID: event.SessionID(arg)}, &got)
	if err == nil {
		return got.Session.ID, nil
	}
	var refused *api.Error
	if !errors.As(err, &refused) || (refused.Data.Code != api.CodeNotFound && refused.Data.Code != api.CodeInvalidParams) {
		return "", err
	}

	raw, err := listSessions(ctx, d)
	if err != nil {
		return "", err
	}
	sessions, err := decodeSessions(raw)
	if err != nil {
		return "", err
	}
	var named, started []api.Session
	var names []string
	for _, s := range sessions {
		if s.Name == arg {
			named = append(named, s)
		}
		if strings.HasPrefix(string(s.ID), arg) {
			started = append(started, s)
		}
		if s.Name != "" {
			names = append(names, s.Name)
		}
	}
	matches := named
	if len(matches) == 0 {
		matches = started
	}
	switch len(matches) {
	case 1:
		return matches[0].ID, nil
	case 0:
		// What the list can't show: an address, a name it used to have, or one gone.
		var found api.SessionResult
		err := d.call(ctx, "session.resolve", api.ResolveAddressParams{Address: arg}, &found)
		if err == nil {
			return found.Session.ID, nil
		}
		if errors.As(err, &refused) && refused.Data.Code == api.CodeGone {
			return "", &failure{code: exitUsage, msg: fmt.Sprintf("session %q is gone: it was deleted", arg)}
		}
		var hints []string
		if near := suggest.Near(arg, names); len(near) > 0 {
			hints = append(hints, "did you mean: "+strings.Join(near, ", "))
		}
		hints = append(hints, "omni sessions lists the sessions there are")
		return "", &failure{code: exitUsage, msg: fmt.Sprintf("no session %q", arg), hints: hints}
	default:
		hints := []string{"it could be any of these, so give more of the ID:"}
		for _, s := range matches {
			hints = append(hints, fmt.Sprintf("  %s  %s", cell(string(s.ID)), cell(s.Name)))
		}
		return "", &failure{code: exitUsage, msg: fmt.Sprintf("session %q is ambiguous", arg), hints: hints}
	}
}

// followArgs is the command line attach and chat share.
type followArgs struct {
	session string
	from    *uint64 // nil skips history
	json    bool
	out     io.Writer
	create  bool   // start a native session rather than name one
	model   string // what to start it with
	attach  []string
	files   []event.Part // attach, uploaded
	// readOnly says attach to a task sends it nothing.
	readOnly bool
}

// parseFollow reads the arguments of attach or chat. A nil result means it has
// dealt with them, and the command should return the code.
func parseFollow(verb, help string, args []string) (*followArgs, int) {
	usage := func(format string, a ...any) (*followArgs, int) {
		errorf(format+"\n", a...)
		fmt.Fprint(os.Stderr, help)
		return nil, exitUsage
	}
	zero := uint64(0)
	a := &followArgs{from: &zero, out: os.Stdout}
	tail, from := false, false
	setFrom := func(v string) bool {
		seq, err := strconv.ParseUint(v, 10, 64)
		a.from, from = &seq, true
		return err == nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, help)
			return nil, exitOK
		case arg == "--json":
			a.json = true
		case verb == "attach" && arg == "--read-only":
			a.readOnly = true
		case verb == "chat" && arg == "--new":
			a.create = true
		case verb == "chat" && arg == "--model":
			i++
			if i == len(args) {
				return usage("flag --model requires a value")
			}
			a.model = args[i]
		case verb == "chat" && strings.HasPrefix(arg, "--model="):
			a.model = strings.TrimPrefix(arg, "--model=")
		case verb == "chat" && arg == "--attach":
			i++
			if i == len(args) {
				return usage("flag --attach requires a file")
			}
			a.attach = append(a.attach, args[i])
		case verb == "chat" && strings.HasPrefix(arg, "--attach="):
			a.attach = append(a.attach, strings.TrimPrefix(arg, "--attach="))
		case arg == "--tail":
			tail = true
		case arg == "--from":
			i++
			if i == len(args) {
				return usage("flag --from requires a value")
			}
			if !setFrom(args[i]) {
				return usage("--from needs an entry's seq, not %q", args[i])
			}
		case strings.HasPrefix(arg, "--from="):
			if v := strings.TrimPrefix(arg, "--from="); !setFrom(v) {
				return usage("--from needs an entry's seq, not %q", v)
			}
		case strings.HasPrefix(arg, "-"):
			return usage("unknown %s argument %q", verb, arg)
		case a.session != "":
			return usage("%s takes one session, and got %q and %q", verb, a.session, arg)
		default:
			a.session = arg
		}
	}
	switch {
	case a.create && a.session != "":
		return usage("--new starts a session, and got %q too", a.session)
	case a.create && (tail || from):
		return usage("a new session has no history to start from")
	case a.model != "" && !a.create:
		return usage("--model goes with --new: an existing session keeps its model")
	case a.create:
		return a, exitOK
	case a.session == "" && verb == "chat":
		return usage("chat requires a session, or --new to start one")
	case a.session == "":
		return usage("%s requires a session", verb)
	}
	if tail && from {
		return usage("--tail and --from each say where to start; give one")
	}
	if tail {
		a.from = nil
	}
	return a, exitOK
}

// busyHint explains the one refusal a follower can do something about.
func busyHint(err error) error {
	var refused *api.Error
	if errors.As(err, &refused) && refused.Data.Code == api.CodeSessionBusy {
		return &failure{code: exitUnavailable, msg: refused.Message, hints: []string{
			"another process has this session, and the daemon can't reach it",
			"run this again once the agent has exited",
		}}
	}
	return err
}

// startFollowing connects and works out which session is meant.
func startFollowing(ctx context.Context, verb string, a *followArgs) (*daemonConn, *follower, error) {
	d, err := connectFor(ctx, &a.session)
	if err != nil {
		return nil, nil, err
	}
	// Files go first, so that one the daemon refuses leaves no session behind.
	var id event.SessionID
	if a.create {
		if a.files, err = uploadFiles(ctx, d, "", a.model, a.attach); err == nil {
			id, err = newSession(ctx, d, a.model)
		}
	} else if id, err = resolveSession(ctx, d, a.session); err == nil {
		a.files, err = uploadFiles(ctx, d, id, "", a.attach)
	}
	if err != nil {
		d.close()
		return nil, nil, err
	}
	return d, newFollower(d, id, verb, *a), nil
}

// newSession starts a native session here. Its ID goes to stderr, as stdout is the
// session, and it is how to get back to it.
func newSession(ctx context.Context, d *daemonConn, model string) (event.SessionID, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", &failure{code: exitSoftware, msg: fmt.Sprintf("can't tell where this is: %v", err)}
	}
	var got api.SessionResult
	err = d.call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: rand.Text(), Path: dir, Model: model}, &got)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(os.Stderr, "session %s, model %s\n", cell(string(got.Session.ID)), cell(got.Session.Model))
	return got.Session.ID, nil
}

func runAttach(inv *Invocation) int {
	a, code := parseFollow("attach", attachHelp, inv.SubcommandArgs)
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	target, err := lookUp(ctx, a)
	if err != nil {
		return leave(err)
	}
	switch {
	case target.session == "":
		arg := a.session
		d, err := connectFor(ctx, &arg)
		if err != nil {
			return leave(err)
		}
		defer d.close()
		return attachProcess(ctx, d, target.task, a)
	case target.child && !a.readOnly && !a.json:
		// A background child is one a person is meant to be able to join.
		if ad, err := address.Parse(a.session); err != nil || ad.Device == "" {
			a.session = string(target.session)
		}
		return converse(ctx, "attach", a)
	}
	d, f, err := startFollowing(ctx, "attach", a)
	if err != nil {
		return leave(err)
	}
	defer d.close()
	if err := f.run(ctx); err != nil {
		return leave(busyHint(err))
	}
	if f.ended {
		fmt.Fprintln(os.Stderr, "session ended")
	}
	return exitOK
}

// lookUp says what attach was given.
func lookUp(ctx context.Context, a *followArgs) (attachTarget, error) {
	// A copy: the address a person wrote stays what names the device, for the
	// connections that follow.
	arg := a.session
	d, err := connectFor(ctx, &arg)
	if err != nil {
		return attachTarget{}, err
	}
	defer d.close()
	return findAttachTarget(ctx, d, arg)
}

// leave turns how a command ended into an exit code. A cancelled context is the
// user leaving, which isn't a failure.
func leave(err error) int {
	if err == nil || errors.Is(err, context.Canceled) {
		return exitOK
	}
	return report(err)
}

func runChat(inv *Invocation) int {
	a, code := parseFollow("chat", chatHelp, inv.SubcommandArgs)
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	return converse(ctx, "chat", a)
}

// converse shows a session and sends it each line of stdin.
func converse(ctx context.Context, verb string, a *followArgs) int {
	d, f, err := startFollowing(ctx, verb, a)
	if err != nil {
		return leave(err)
	}
	defer d.close()

	following := make(chan error, 1)
	go func() { following <- f.run(ctx) }()
	select {
	case err := <-following:
		return endChat(f, err, exitOK)
	case <-f.ready:
	}
	exit := exitOK
	last := f.head
	sent := false
	files := a.files
	submit := func(content []event.Part) {
		var r api.SubmitResult
		err := d.call(ctx, "session.submit", api.SubmitParams{
			SessionID:   f.id,
			ClientMsgID: rand.Text(),
			Input:       api.Input{Content: content},
		}, &r)
		switch {
		case err == nil:
			last = max(last, r.Seq)
			sent = true
			files = nil
		case ctx.Err() == nil:
			exit = report(err)
		}
	}
	lines := readLines(os.Stdin)
	for {
		select {
		case err := <-following:
			return endChat(f, err, exit)
		case line, ok := <-lines:
			if !ok {
				if len(files) > 0 {
					submit(files)
				}
				lines = nil
				f.leaveAfter(last, sent)
				continue
			}
			submit(slices.Concat([]event.Part{{Type: event.PartText, Text: line}}, files))
		}
	}
}

func endChat(f *follower, err error, exit int) int {
	if err != nil {
		if code := leave(busyHint(err)); code != exitOK {
			return code
		}
		return exit
	}
	if f.ended {
		return report(&failure{code: exitUnavailable, msg: fmt.Sprintf("session %s has ended", f.id), hints: []string{
			"an ended session can't take input",
			fmt.Sprintf("its history is still there: omni attach %s", f.id),
		}})
	}
	if f.refused.Load() {
		return report(&failure{code: exitUnavailable, msg: fmt.Sprintf("session %s can't run", f.id), hints: []string{
			"its last notice says why, and what you sent is still waiting",
			fmt.Sprintf("once that's fixed: omni %s %s", f.verb, f.id),
		}})
	}
	return exit
}

// readLines delivers stdin line by line, skipping blank ones, and closes at the
// end of it. A line has no length limit, because a paste has none.
func readLines(r io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		br := bufio.NewReader(r)
		for {
			line, err := br.ReadString('\n')
			if line = strings.TrimRight(line, "\r\n"); strings.TrimSpace(line) != "" {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return lines
}
