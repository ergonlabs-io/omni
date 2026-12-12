package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const revertHelp = `omni revert — undo what a native session did to your files

USAGE
    omni revert <session> [--to <turn>] [--dry-run] [--force] [--json]
    omni revert <session> --list [--json]

With no --to this undoes the session's latest turn, and running it again undoes
the one before. --to goes back to how things were after that turn: a number from
1, or 0 for before the session changed anything. It also takes a turn's ID, or a
checkpoint from --list, which is how to undo a revert.

A file the turn made goes to your Trash, not away for good.

Only what the session changed goes back. A file something else changed since
stays as it is, and revert says so. If both changed a file, revert stops before
touching anything and lists those files. --force goes ahead, and first keeps a
copy of what it overwrites, which revert then says how to get back.

Secrets such as .env, anything your .gitignore names, node_modules and files over
16 MiB are never copied into a checkpoint, so they can't be put back. If one
changed, revert says so. Checkpoints cover the session's main folder, and are
removed with the session or 30 days after it last changed anything.

A revert waits for nothing: stop a running turn or command first. The session is
told what changed.

FLAGS
    --to <turn>   where to go back to
    --dry-run     say what would happen, and change nothing
    --force       overwrite conflicts, keeping a copy first
    --list        show the session's checkpoints
    --json        print what the daemon sent

EXIT STATUS
    0 it went back, 1 it stopped at conflicts, or changed less than it should have
`

// exitRefused is a revert that stopped at conflicts: it worked, and nothing happened.
const exitRefused = 1

type revertArgs struct {
	session             string
	to                  string
	dryRun, force, list bool
	json                bool
}

func parseRevert(args []string) (*revertArgs, int) {
	a := &revertArgs{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Print(revertHelp)
			return nil, exitOK
		case arg == "--dry-run":
			a.dryRun = true
		case arg == "--force":
			a.force = true
		case arg == "--list":
			a.list = true
		case arg == "--json":
			a.json = true
		case arg == "--to":
			if i++; i == len(args) {
				errorf("--to takes a turn")
				return nil, exitUsage
			}
			a.to = args[i]
		case strings.HasPrefix(arg, "--to="):
			a.to = strings.TrimPrefix(arg, "--to=")
		case strings.HasPrefix(arg, "-"):
			return nil, usageErr(revertHelp, "unknown flag %q", arg)
		case a.session != "":
			errorf("revert takes one session")
			return nil, exitUsage
		default:
			a.session = arg
		}
	}
	if a.session == "" {
		return nil, usageErr(revertHelp, "revert needs a session")
	}
	if a.list && (a.to != "" || a.dryRun || a.force) {
		errorf("--list changes nothing, so it takes no other flags but --json")
		return nil, exitUsage
	}
	return a, exitOK
}

// target reads --to. A checkpoint has a shape of its own, and a number is a turn.
func (a *revertArgs) target(p *api.RevertParams) {
	switch n, err := strconv.Atoi(a.to); {
	case a.to == "":
	case err == nil:
		p.AfterTurn = &n
	case strings.HasPrefix(a.to, "cp"):
		p.Checkpoint = a.to
	default:
		p.TurnID = event.TurnID(a.to)
	}
}

func runRevert(inv *Invocation) int {
	a, code := parseRevert(inv.SubcommandArgs)
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	id, err := resolveSession(ctx, d, a.session)
	if err != nil {
		return report(err)
	}
	if a.list {
		return listCheckpoints(ctx, d, id, a.json)
	}
	var unique [16]byte
	if _, err := rand.Read(unique[:]); err != nil {
		return report(err)
	}
	p := api.RevertParams{SessionID: id, ClientMsgID: hex.EncodeToString(unique[:]), Force: a.force, DryRun: a.dryRun}
	a.target(&p)
	var out checkpoint.Outcome
	if err := d.call(ctx, "session.revert", p, &out); err != nil {
		var refused *api.Error
		if errors.As(err, &refused) && refused.Data.Code == api.CodeSessionBusy {
			return report(&failure{code: exitUnavailable, msg: refused.Message})
		}
		return report(err)
	}
	if a.json {
		if code := printJSON(out); code != exitOK {
			return code
		}
		return revertExit(out, a)
	}
	printOutcome(os.Stdout, id, out, a)
	return revertExit(out, a)
}

func revertExit(o checkpoint.Outcome, a *revertArgs) int {
	if len(o.Conflicts) > 0 && !a.force {
		return exitRefused
	}
	if !o.Reverted && !a.dryRun && (len(o.Conflicts) > 0 || o.Undo != "") {
		return exitRefused
	}
	return exitOK
}

func printOutcome(w *os.File, id event.SessionID, o checkpoint.Outcome, a *revertArgs) {
	list := func(what string, paths []string) {
		if len(paths) > 0 {
			fmt.Fprintf(w, "%s:\n", what)
			for _, p := range paths {
				fmt.Fprintf(w, "    %s\n", cell(p))
			}
		}
	}
	would := a.dryRun
	switch {
	case len(o.Conflicts) > 0 && !o.Reverted && !would && !a.force:
		fmt.Fprintln(w, "Nothing was changed: going back would overwrite work that isn't this session's.")
	case len(o.Conflicts) > 0 && !o.Reverted && a.force:
		fmt.Fprintln(w, "Nothing was changed: these can't be overwritten, even with --force.")
	case len(o.Restored)+len(o.Removed) == 0 && len(o.Conflicts) == 0:
		fmt.Fprintf(w, "Nothing to do: the session's changes are already undone, as of %s.\n", o.To)
	case would:
		fmt.Fprintf(w, "This would go back to %s.\n", o.To)
	default:
		fmt.Fprintf(w, "Went back to %s.\n", o.To)
	}
	if len(o.Conflicts) > 0 {
		fmt.Fprintln(w, "Conflicts:")
		for _, c := range o.Conflicts {
			fmt.Fprintf(w, "    %s: %s\n", cell(c.Path), cell(c.Why))
		}
	}
	verb := map[bool][2]string{false: {"Restored", "Removed"}, true: {"Would restore", "Would remove"}}[would]
	list(verb[0], o.Restored)
	list(verb[1], o.Removed)
	list(map[bool]string{false: "Of those, moved to your Trash rather than deleted", true: "Of those, would go to your Trash rather than be deleted"}[would], o.Trashed)
	list("Left alone, since something else changed them", o.Kept)
	list("Changed, and not put back, since checkpoints never hold them", o.NotKept)
	if o.Reverted && !o.Repeat && o.Undo != "" {
		fmt.Fprintf(w, "To undo this: omni revert %s --to %s\n", id, o.Undo)
	}
	if !o.Reverted && len(o.Conflicts) > 0 && !a.force {
		fmt.Fprintln(w, "To go ahead anyway, keeping a copy of what's overwritten, add --force.")
	}
}

func listCheckpoints(ctx context.Context, d *daemonConn, id event.SessionID, asJSON bool) int {
	var out api.CheckpointsResult
	if err := d.call(ctx, "session.checkpoints", api.SessionRef{SessionID: id}, &out); err != nil {
		return report(err)
	}
	if asJSON {
		return printJSON(out)
	}
	if len(out.Checkpoints) == 0 {
		fmt.Println("This session hasn't changed anything yet.")
		return exitOK
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "CHECKPOINT\tTURN\tWHAT\tWHEN")
	for _, c := range out.Checkpoints {
		turn := "-"
		if c.Turn > 0 {
			turn = strconv.Itoa(c.Turn)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", cell(c.ID), turn, checkpointWhat(c.Kind), time.UnixMilli(c.AtMs).Format(time.DateTime))
	}
	if err := w.Flush(); err != nil {
		return report(err)
	}
	return exitOK
}

func checkpointWhat(k checkpoint.Kind) string {
	switch k {
	case checkpoint.KindBase:
		return "where the session started"
	case checkpoint.KindCall:
		return "a tool call"
	case checkpoint.KindOutside:
		return "something else changed files"
	case checkpoint.KindRevert:
		return "a revert"
	}
	return string(k)
}
