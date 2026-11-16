package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

const escalationsHelp = `omni escalations — notifications from agents for you

USAGE
    omni escalations [--json]
    omni escalations dismiss <id>

Escalations are the sender's words, never instructions to a session. They expire
in 24 hours, or when this daemon exits. The daemon keeps up to 128, and up to 16
from any one session or paired device. "tainted" marks a sender that had read
untrusted content, and every escalation from a paired device.
Paired clients with session.observe can view them; only the local owner can dismiss.
`

func runEscalations(inv *Invocation) int {
	args := inv.SubcommandArgs
	asJSON, dismiss := false, ""
	switch {
	case len(args) == 0:
	case len(args) == 1 && (args[0] == "--help" || args[0] == "-h"):
		fmt.Fprint(os.Stdout, escalationsHelp)
		return exitOK
	case len(args) == 1 && args[0] == "--json":
		asJSON = true
	case len(args) == 2 && args[0] == "dismiss" && args[1] != "":
		dismiss = args[1]
	default:
		fmt.Fprint(os.Stderr, escalationsHelp)
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if dismiss != "" {
		if err := d.call(ctx, "escalations.dismiss", api.DismissEscalationParams{ID: dismiss}, &api.Empty{}); err != nil {
			return report(err)
		}
		return exitOK
	}
	var pending api.ListEscalationsResult
	if err := d.call(ctx, "escalations.list", api.Empty{}, &pending); err != nil {
		return report(err)
	}
	if asJSON {
		for _, item := range pending.Escalations {
			if err := json.NewEncoder(os.Stdout).Encode(item); err != nil {
				return report(err)
			}
		}
	} else {
		listEscalations(os.Stdout, pending.Escalations)
		if len(pending.Escalations) == 0 {
			fmt.Fprintln(os.Stderr, "no escalations waiting")
		}
	}
	return exitOK
}
func listEscalations(w io.Writer, items []api.Escalation) {
	for _, item := range items {
		marks := ""
		if item.Urgent {
			marks += " (urgent)"
		}
		if item.Tainted {
			// Its sender had read untrusted content, or is on another device.
			marks += " (tainted: may carry others' words)"
		}
		fmt.Fprintf(w, "%s from %s%s, expires %s\n", cell(item.ID), cell(item.From), marks, cell(item.ExpiresAt))
		if item.Topic != "" {
			fmt.Fprintf(w, "  topic: %s\n", strconv.Quote(event.Clean(item.Topic)))
		}
		fmt.Fprintf(w, "  they say: %s\n", strconv.Quote(event.Clean(item.Text)))
		for _, ref := range item.Refs {
			fmt.Fprintf(w, "  ref: %s\n", strconv.Quote(event.Clean(ref)))
		}
	}
}
