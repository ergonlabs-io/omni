package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ergonlabs-io/omni/internal/address"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const attachHelp = `omni attach — follow a session read-only, or a background task and talk to it

USAGE
    omni attach <session> [--from <seq> | --tail] [--json]
    omni attach <task> [--tail] [--read-only] [--json]

<session> is an ID, an unambiguous start of one, a name or an address. attach
shows the session from its beginning, then follows it until it ends. ctrl-C
leaves, and the session carries on.

FLAGS
    --from <seq>   start at this entry
    --tail         skip the history, and show only what comes next
    --read-only    send a task nothing
    --json         one log entry per line, as the daemon sent it
` + attachTaskHelp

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

// uploadFiles gives the daemon a copy of each file, and returns the parts that refer
// to them. It reads them itself, because the daemon must never be handed a path: all
// it knows of a file is its bytes and its last name.
func uploadFiles(ctx context.Context, d *daemonConn, session event.SessionID, model string, paths []string) ([]event.Part, error) {
	parts := make([]event.Part, 0, len(paths))
	for _, path := range paths {
		a, err := uploadFile(ctx, d, session, model, path)
		if err != nil {
			var refused *api.Error
			if errors.As(err, &refused) {
				err = &failure{code: exitUnavailable, msg: fmt.Sprintf("%s: %s", filepath.Base(path), refused.Message)}
			}
			return nil, err
		}
		parts = append(parts, event.Part{Type: event.PartArtifact, Artifact: &event.Artifact{ID: a.ID}})
	}
	return parts, nil
}

func uploadFile(ctx context.Context, d *daemonConn, session event.SessionID, model, path string) (event.Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return event.Artifact{}, &failure{code: exitUsage, msg: err.Error()}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return event.Artifact{}, &failure{code: exitUsage, msg: err.Error()}
	}
	if !info.Mode().IsRegular() {
		return event.Artifact{}, &failure{code: exitUsage, msg: path + " isn't a file"}
	}
	var started api.ArtifactBeginResult
	err = d.call(ctx, "artifact.begin", api.ArtifactBeginParams{
		ClientMsgID: rand.Text(),
		Name:        filepath.Base(path),
		Size:        info.Size(),
		SessionID:   session,
		Model:       model,
	}, &started)
	if err != nil {
		return event.Artifact{}, err
	}
	sum := sha256.New()
	chunk := make([]byte, started.MaxChunkBytes)
	offset := int64(0)
	for {
		n, err := io.ReadFull(f, chunk)
		if n > 0 {
			sum.Write(chunk[:n])
			var wrote api.ArtifactWriteResult
			params := api.ArtifactWriteParams{ID: started.ID, Offset: offset, Data: chunk[:n]}
			if err := d.call(ctx, "artifact.write", params, &wrote); err != nil {
				return event.Artifact{}, err
			}
			offset = wrote.Next
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return event.Artifact{}, &failure{code: exitUsage, msg: err.Error()}
		}
	}
	var done api.ArtifactFinishResult
	params := api.ArtifactFinishParams{ID: started.ID, SHA256: hex.EncodeToString(sum.Sum(nil))}
	if err := d.call(ctx, "artifact.finish", params, &done); err != nil {
		return event.Artifact{}, err
	}
	return done.Artifact, nil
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
