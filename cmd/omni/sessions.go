package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/suggest"
)

// deleteWait is how long delete waits for a session it stopped to let go.
const deleteWait = 5 * time.Second

const sessionsHelp = `omni session — list the daemon's sessions, and manage them

USAGE
    omni session [--json]
    omni session search <words> [--json] [--limit <n>]
    omni session rename <session> <name>
    omni session compact <session>
    omni session delete <session> --yes
    omni session gc [--older-than <days>] [--yes]
    omni session scrub <session> --yes < secret
    omni session kill-writer <session> [--yes]
    omni session request <session> <exchange>

FLAGS
    --json    one object, {"schema_version":1,"sessions":[...]}, each session
              as the daemon's session.list sends it
    --yes     delete it; without this, delete only says what it would remove.
              For kill-writer, skip the question

The list comes from the daemon, which is started if it isn't running. A
recording from before the session log isn't a session and doesn't show.

search finds the sessions where every one of the words was said or done: in a
message, a command and what it printed, a change to a file, or the session's
name. A word matches inside a longer one, in any case. The newest match comes
first, with the line that holds it. It reads the logs as they are, so it finds
only what you could read by opening the session: a secret omni hid stays hidden.

WATCHING shows the named clients that follow a session through sharing now
(client:NAME). Your own clients aren't listed. A note on stderr names any
sharing entry of these sessions that reaches nobody now, and why.

A session's name is unique on this machine. After a rename the old name and the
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

// sessionsDocument is what omni session --json prints.
type sessionsDocument struct {
	SchemaVersion int               `json:"schema_version"`
	Sessions      []json.RawMessage `json:"sessions"`
}

func runSessions(inv *Invocation) int {
	if len(inv.SubcommandArgs) > 0 {
		switch inv.SubcommandArgs[0] {
		case "search":
			return runSearch(inv.SubcommandArgs[1:])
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
				return usageErr(sessionsHelp, "--device takes the paired device's name")
			}
			i++
			device = inv.SubcommandArgs[i]
		case "--help", "-h":
			fmt.Fprint(os.Stdout, sessionsHelp)
			return exitOK
		default:
			return usageErr(sessionsHelp, "unknown session argument %q", arg)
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
		return printJSON(sessionsDocument{SchemaVersion: 1, Sessions: append([]json.RawMessage{}, raw...)})
	}
	sessions, err := decodeSessions(raw)
	if err != nil {
		return report(err)
	}
	if len(sessions) == 0 {
		fmt.Fprintln(os.Stderr, "no sessions yet")
		hint("start one with: omni claude, omni codex, or omni chat --new")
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
		return usageErr(sessionsHelp, "rename takes a session and its new name")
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
		return usageErr(sessionsHelp, "compact takes one session")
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
		return usageErr(sessionsHelp, "delete takes one session")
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
		errorf("this would delete session %s and any sessions below it, for good: add --yes to do it", cell(string(id)))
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
		return usageErr(sessionsHelp, "kill-writer takes one session")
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
			hints: []string{"nothing was ended", "omni session shows a stuck writer's PID under STUCK"}}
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
				"omni session shows where it stands now"}}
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
	if !errors.As(err, &refused) {
		return "", err
	}
	// A paired device is told "not permitted", not "not found", of anything that
	// isn't a session shared with it, a name or an address included. So those are
	// looked up too, and the refusal stands if nothing is found.
	var denied error
	switch refused.Data.Code {
	case api.CodeNotFound, api.CodeInvalidParams:
	case api.CodeNotPermitted:
		denied = err
	default:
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
		if denied != nil {
			return "", denied
		}
		if errors.As(err, &refused) && refused.Data.Code == api.CodeGone {
			return "", &failure{code: exitUsage, msg: fmt.Sprintf("session %q is gone: it was deleted", arg)}
		}
		var hints []string
		if near := suggest.Near(arg, names); len(near) > 0 {
			hints = append(hints, "did you mean: "+strings.Join(near, ", "))
		}
		hints = append(hints, "omni session lists the sessions there are")
		return "", &failure{code: exitUsage, msg: fmt.Sprintf("no session %q", arg), hints: hints}
	default:
		hints := []string{"it could be any of these, so give more of the ID:"}
		for _, s := range matches {
			hints = append(hints, fmt.Sprintf("  %s  %s", cell(string(s.ID)), cell(s.Name)))
		}
		return "", &failure{code: exitUsage, msg: fmt.Sprintf("session %q is ambiguous", arg), hints: hints}
	}
}
