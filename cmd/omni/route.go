package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/eval"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
)

const routeHelp = `omni eval route — run fresh child sessions on another model, on an eval's evidence

USAGE
    omni eval route add <report.json> --arm <name>
    omni eval route list [--json]
    omni eval route remove <receipt>

A route sends a child that a session starts with nothing but its task, and that
would run on the session's own model, to another model instead. Nothing else is
ever routed: a session keeps its model for its whole life, and a forked child, a
wake and a compaction carry the session's context, so they stay on its model too.
A model the spawn call names, or native.subagent_model, is never overridden.

A route needs a receipt: the report omni eval fork --baseline --json wrote, run
from turn 0 of a session (a fresh start), with the arm that ran the other model.
add refuses a report whose arm did worse than the baseline on any pair more often
than better, has under 5 pairs, a baseline that never succeeded, any run without a
price, or whose paired cost interval doesn't lie wholly below zero. A receipt
counts for 30 days and only with the price table it was made with: each child
checks its route again, and one that has gone stale leaves the child on its
parent's model and says why on the parent's log.

omni report shows each routed child's realised saving: its calls priced on the
model it ran on and on its parent's, for the same tokens.

    add <report.json> --arm <name>   add a route from the report's recorded model
                                     to the arm's, replacing one from that model
    list [--json]                    the routes, each with its receipt, and whether
                                     it would be used now
    remove <receipt>                 remove the route whose receipt ID starts so

Routes are kept in routing/routes.json in omni's home, which no session can reach.
`

// runRoute is omni eval route.
func runRoute(args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprint(os.Stdout, routeHelp)
		if len(args) == 0 {
			return exitUsage
		}
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		return report(err)
	}
	if err := routeCommand(os.Stdout, routing.Path(home), args, time.Now(), ledger.DefaultPrices()); err != nil {
		return report(err)
	}
	return exitOK
}

// routeCommand runs one route subcommand against the routes file at path.
func routeCommand(out io.Writer, path string, args []string, now time.Time, prices *ledger.PriceTable) error {
	usage := func(format string, a ...any) error {
		return &failure{code: exitUsage, msg: fmt.Sprintf(format, a...), hints: []string{"omni eval route --help says how"}}
	}
	pol := routing.DefaultPolicy(prices.Version)
	table, err := routing.Load(path)
	if err != nil {
		return &failure{code: exitConfig, msg: err.Error()}
	}
	switch args[0] {
	case "add":
		var file, arm string
		for i := 1; i < len(args); i++ {
			switch {
			case args[i] == "--arm" && i+1 < len(args):
				arm = args[i+1]
				i++
			case file == "" && len(args[i]) > 0 && args[i][0] != '-':
				file = args[i]
			default:
				return usage("route add: unexpected %q", args[i])
			}
		}
		if file == "" || arm == "" {
			return usage("route add needs a report file and --arm")
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return &failure{code: exitNoInput, msg: err.Error()}
		}
		var r eval.Report
		if err := json.Unmarshal(raw, &r); err != nil || r.SchemaVersion == 0 {
			return &failure{code: exitNoInput, msg: fmt.Sprintf("%s isn't a report omni eval fork --json wrote", file)}
		}
		rc, err := routing.FromReport(&r, arm, raw, now)
		if err != nil {
			return &failure{code: exitUsage, msg: err.Error()}
		}
		p := routing.Proposal{Segment: routing.SegmentChild, From: rc.Baseline, To: rc.Candidate, Receipt: &rc}
		if err := table.Add(p, pol, now); err != nil {
			var refused *routing.Refusal
			if errors.As(err, &refused) {
				return &failure{code: exitConfig, msg: "route refused (" + refused.Reason + "): " + refused.Text}
			}
			return err
		}
		if err := table.Save(path); err != nil {
			return err
		}
		fmt.Fprintf(out, "Fresh children of sessions on %s now run on %s.\n%s\n", p.From, p.To, rc.Summary())
		return nil
	case "list":
		asJSON := len(args) == 2 && args[1] == "--json"
		if len(args) > 1 && !asJSON {
			return usage("route list: unexpected %q", args[1])
		}
		type listed struct {
			routing.Proposal
			Usable  bool   `json:"usable"`
			Refused string `json:"refused,omitempty"`
		}
		all := []listed{}
		for _, p := range table.Proposals {
			l := listed{Proposal: p, Usable: true}
			if err := p.Check(pol, now); err != nil {
				l.Usable, l.Refused = false, err.Error()
			}
			all = append(all, l)
		}
		if asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{"schema_version": 1, "routes": all})
		}
		if len(all) == 0 {
			fmt.Fprintln(out, "No routes: every child runs on its parent's model, or the one its call or config names.")
			return nil
		}
		for _, l := range all {
			state := "in use"
			if !l.Usable {
				state = "not used: " + l.Refused
			}
			fmt.Fprintf(out, "%s children: %s -> %s (%s)\n  %s\n", l.Segment, l.From, l.To, state, l.Receipt.Summary())
		}
		return nil
	case "remove":
		if len(args) != 2 {
			return usage("route remove takes one receipt ID")
		}
		p, err := table.Remove(args[1])
		if err != nil {
			return &failure{code: exitUsage, msg: err.Error()}
		}
		if err := table.Save(path); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed the route from %s to %s.\n", p.From, p.To)
		return nil
	}
	return usage("no route command %q", args[0])
}
