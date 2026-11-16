package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const gcHelp = `omni sessions gc — remove what's past retention

USAGE
    omni sessions gc [--older-than <days>] [--yes] [--json]

Removes every session that nothing has written to for longer than
sessions.retention_days in omni.conf (90 by default), with the sessions below
it, then the checkpoint stores as old, then stored content no session refers to
any more. Without --yes it only says what it would remove.

The daemon does the same on its own when it starts and every hour, so this is
for removing sooner, with --older-than, or for seeing what will go. With
sessions.retention_days at 0 the daemon removes nothing, and gc needs
--older-than.

A tree of sessions goes whole or not at all. One is kept, and says why, if
anything in it is running, followed, waiting for an answer, or was left by a
writer that stopped without ending it, which recovery may still need.

FLAGS
    --older-than <days>   use this in place of sessions.retention_days
    --yes                 remove it; without this, only list it
    --json                print the daemon's answer as it sent it
`

const scrubHelp = `omni sessions scrub — remove a secret from a session

USAGE
    omni sessions scrub <session> --yes < secret.txt

Reads the secret from stdin, or asks for it without echo at a terminal, and
removes it from everything omni keeps of the session. Each log entry that holds
it keeps its place and a hash of what it was, and loses its content. Recorded
requests and responses that hold it, task output and attachments go. The
session's checkpoints go whole, so revert has nothing left to go back to.
Files that hold it and can't go without breaking the session are named.

A native session is stopped first. It refuses while a wrapped agent is running
the session or a client is following it. Copies outside omni, such as the
agent's own transcripts or the model provider's, are out of its reach.
`

func runGC(args []string) int {
	yes, asJSON := false, false
	days := 0
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--yes":
			yes = true
		case "--json":
			asJSON = true
		case "--older-than":
			if i+1 == len(args) {
				errorf("--older-than takes a number of days\n")
				return exitUsage
			}
			i++
			n, err := strconv.Atoi(strings.TrimSuffix(args[i], "d"))
			if err != nil || n < 1 {
				errorf("--older-than takes a number of days, 1 or more\n")
				return exitUsage
			}
			days = n
		case "--help", "-h":
			fmt.Fprint(os.Stdout, gcHelp)
			return exitOK
		default:
			errorf("unknown gc argument %q\n", args[i])
			fmt.Fprint(os.Stderr, gcHelp)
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
	var raw json.RawMessage
	if err := d.call(ctx, "sessions.gc", api.GCParams{OlderThanDays: days, DryRun: !yes}, &raw); err != nil {
		return report(err)
	}
	if asJSON {
		fmt.Fprintf(os.Stdout, "%s\n", raw)
		return exitOK
	}
	var got api.GCResult
	if err := json.Unmarshal(raw, &got); err != nil {
		return report(err)
	}
	cutoff := time.UnixMilli(got.CutoffMs).Format("2006-01-02 15:04")
	verb := "removed"
	if !yes {
		verb = "would remove"
	}
	for _, id := range got.Removed {
		fmt.Fprintf(os.Stdout, "%s %s\n", verb, cell(string(id)))
	}
	for _, s := range got.Skipped {
		fmt.Fprintf(os.Stdout, "kept %s: %s\n", cell(string(s.SessionID)), cell(s.Reason))
	}
	fmt.Fprintf(os.Stderr, "%s %d session tree(s) untouched since %s", verb, len(got.Removed), cutoff)
	if yes {
		fmt.Fprintf(os.Stderr, ", %d checkpoint store(s), %d stored blob(s), and %d browser capture(s) past their retention", got.Checkpoints, got.Blobs, got.Captures)
	} else if len(got.Removed) > 0 {
		fmt.Fprint(os.Stderr, ": add --yes to remove them")
	}
	fmt.Fprintln(os.Stderr)
	return exitOK
}

func runScrub(args []string) int {
	yes := false
	var named []string
	for _, arg := range args {
		switch arg {
		case "--yes":
			yes = true
		case "--help", "-h":
			fmt.Fprint(os.Stdout, scrubHelp)
			return exitOK
		default:
			named = append(named, arg)
		}
	}
	if len(named) != 1 {
		errorf("scrub takes one session, and reads the secret from stdin\n")
		fmt.Fprint(os.Stderr, scrubHelp)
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
		errorf("this would remove a secret from session %s for good, its checkpoints included: add --yes to do it\n", cell(string(id)))
		return exitUsage
	}
	secret, err := secretFromInput()
	if err != nil {
		errorf("the secret can't be read: %v\n", err)
		return exitUnavailable
	}
	secret = strings.TrimRight(secret, "\r\n")
	if strings.TrimSpace(secret) == "" {
		errorf("no secret was given\n")
		return exitUsage
	}
	var got api.ScrubResult
	err = whenFree(ctx, d, id, func() error {
		p := api.ScrubParams{SessionID: id, Secret: secret}
		err := d.call(ctx, "session.scrub", p, &got)
		var refused *api.Error
		if !errors.As(err, &refused) || refused.Data.Code != api.CodeNotPermitted {
			return err
		}
		var auth api.AuthenticateResult
		if err = d.call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
			return err
		}
		p.Token = auth.Token
		var prep api.SkillScrubPrep
		if err = d.call(ctx, "skill.scrub.prepare", p, &prep); err != nil {
			return err
		}
		for _, v := range prep.Versions {
			fmt.Fprintf(os.Stderr, "Tombstoning recorded skill %s %s, plan hash %s.\n", clean(v.Name), clean(v.Ref), clean(v.PlanHash))
		}
		p.SkillHash = prep.Hash
		return d.call(ctx, "session.scrub", p, &got)
	})
	if err != nil {
		return report(err)
	}
	found := len(got.Tombstoned)+len(got.NoRoom)+len(got.Removed)+len(got.StillHeld)+got.Blobs > 0
	if !found {
		fmt.Fprintln(os.Stderr, "the session holds nothing of it: nothing changed")
		return exitOK
	}
	fmt.Fprintf(os.Stdout, "removed from %d log entr%s; each keeps its place and a hash of what it was\n", len(got.Tombstoned), plural(len(got.Tombstoned), "y", "ies"))
	for _, f := range got.Removed {
		fmt.Fprintf(os.Stdout, "deleted %s\n", cell(f))
	}
	if got.Blobs > 0 {
		fmt.Fprintf(os.Stdout, "dropped %d stored blob(s)\n", got.Blobs)
	}
	if got.CheckpointsRemoved {
		fmt.Fprintln(os.Stdout, "removed the session's checkpoints: revert has nothing left to go back to")
	}
	code := exitOK
	for _, seq := range got.NoRoom {
		errorf("entry %d holds it and is too small to tombstone: it's in the entry's ID or envelope\n", seq)
		code = exitRefused
	}
	for _, f := range got.StillHeld {
		errorf("%s still holds it, and omni can't delete that without breaking the session\n", cell(f))
		code = exitRefused
	}
	return code
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func secretFromInput() (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Secret to remove: ")
		data, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(data), err
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	return string(data), err
}

// whenFree stops a native session if it's running, as delete does, then runs do until
// the daemon has let go of the session or deleteWait runs out.
func whenFree(ctx context.Context, d *daemonConn, id event.SessionID, do func() error) error {
	var got api.SessionResult
	if err := d.call(ctx, "session.get", api.SessionRef{SessionID: id}, &got); err != nil {
		return err
	}
	if got.Session.Kind == "native" && got.Session.State != api.StateEnded && got.Session.State != api.StateIdle {
		cancel := api.CancelParams{SessionID: id, ClientMsgID: rand.Text()}
		if err := d.call(ctx, "session.cancel", cancel, nil); err != nil {
			return err
		}
	}
	wait := time.After(deleteWait)
	for {
		err := do()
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
