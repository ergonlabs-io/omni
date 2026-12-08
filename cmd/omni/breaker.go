package main

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
)

const breakerHelp = `omni breaker — see and clear the circuit breakers that stopped a session

USAGE
    omni breaker                                   list sessions a breaker stopped
    omni breaker clear <session> --limit <n>       a new limit for the rest of the session
    omni breaker clear <session> --allow <n>       a one-off allowance on top of the limit
        [--cap <cap>]                              which cap, if not the one it tripped on

A breaker stops a session at a limit in omni.conf's [budget], or when an agent sends
the same request over and over. A wrapped agent's model calls are refused with an
error it shows, and omni stops the agent a minute later unless you clear the trip.
A native session stops at its next model call and keeps everything it did.

<n> is in the cap's unit: tokens, dollars, minutes, messages, or repeats.
Channel trips use channel-… IDs from this list. Their message/token allowances last
for the current day; message_loop --allow starts observation again. Channel trips
keep their logs and stay blocked across midnight until a person clears them. For the
loop cap, --allow starts its count again. A new limit or allowance is for that one
session and is gone when it ends; omni.conf is unchanged. Clearing goes on the
session's log, with who cleared it.

Only a person can clear a trip: clear needs a terminal, and agents are kept out of
the directory trips are kept in.
`

func runBreaker(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprint(os.Stdout, breakerHelp)
		return exitOK
	}
	home, err := config.Home()
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	store := breaker.OpenStore(daemon.PathsFor(home).Breakers)
	if len(args) == 0 {
		trips, err := store.Trips()
		if err != nil {
			errorf("%v", err)
			return exitSoftware
		}
		listTrips(os.Stdout, trips)
		return exitOK
	}
	if args[0] != "clear" {
		return usageErr(breakerHelp, "unknown breaker command %q", args[0])
	}
	c, code, ok := parseClear(args[1:])
	if !ok {
		return code
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		errorf("clearing a trip is for a person at a terminal, and stdin isn't one")
		return exitUsage
	}
	if err := clearTrip(store, c, os.Stdout); err != nil {
		var f *failure
		if errors.As(err, &f) {
			return report(err)
		}
		errorf("%v", err)
		return exitSoftware
	}
	return exitOK
}

func listTrips(w io.Writer, trips []breaker.Trip) {
	if len(trips) == 0 {
		fmt.Fprintln(w, "no session is stopped by a breaker")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tKIND\tCAP\tLIMIT\tREACHED\tSINCE")
	for _, t := range trips {
		reached := "unknown"
		if t.Value != nil {
			reached = breaker.Amount(t.Unit, *t.Value)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.Session, t.Kind, t.Cap, breaker.Amount(t.Unit, t.Limit), reached, t.At.Local().Format(time.DateTime))
	}
	tw.Flush()
	fmt.Fprintln(w, "\nclear one with: omni breaker clear <session> --limit <n> or --allow <n>")
}

// parseClear reads clear's arguments into a clearance with no session resolved yet.
func parseClear(args []string) (breaker.Clearance, int, bool) {
	var c breaker.Clearance
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, inline := strings.Cut(arg, "=")
		next := func() (string, bool) {
			if inline {
				return value, true
			}
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch name {
		case "--limit", "--allow":
			v, ok := next()
			if !ok {
				return breaker.Clearance{}, usageErr(breakerHelp, "%s needs a number", name), false
			}
			n, err := strconv.ParseFloat(strings.TrimPrefix(v, "$"), 64)
			if err != nil || n <= 0 || n != n || n > 1e15 {
				return breaker.Clearance{}, usageErr(breakerHelp, "%s %s isn't a number above 0", name, v), false
			}
			if name == "--limit" {
				c.Limit = &n
			} else {
				c.Allow = &n
			}
		case "--cap":
			v, ok := next()
			if !ok || !slices.Contains(breaker.Caps, v) {
				return breaker.Clearance{}, usageErr(breakerHelp, "--cap takes one of %s", strings.Join(breaker.Caps, ", ")), false
			}
			c.Cap = v
		default:
			if strings.HasPrefix(arg, "-") {
				return breaker.Clearance{}, usageErr(breakerHelp, "unknown flag %q", arg), false
			}
			if c.Session != "" {
				return breaker.Clearance{}, usageErr(breakerHelp, "clear takes one session, and got %q and %q", c.Session, arg), false
			}
			c.Session = arg
		}
	}
	switch {
	case c.Session == "":
		return breaker.Clearance{}, usageErr(breakerHelp, "clear requires a session"), false
	case (c.Limit == nil) == (c.Allow == nil):
		return breaker.Clearance{}, usageErr(breakerHelp, "clear takes one of --limit and --allow"), false
	}
	return c, exitOK, true
}

// clearTrip finds the session's trip, by its ID or the start of one, and adds the
// clearance for its breaker to apply.
func clearTrip(store *breaker.Store, c breaker.Clearance, out io.Writer) error {
	trips, err := store.Trips()
	if err != nil {
		return err
	}
	var match []breaker.Trip
	for _, t := range trips {
		if t.Session == c.Session {
			match = []breaker.Trip{t}
			break
		}
		if strings.HasPrefix(t.Session, c.Session) {
			match = append(match, t)
		}
	}
	switch len(match) {
	case 0:
		return &failure{code: exitUsage, msg: fmt.Sprintf("no breaker has stopped %s", c.Session), hints: []string{"omni breaker lists the sessions one has"}}
	case 1:
	default:
		return &failure{code: exitUsage, msg: fmt.Sprintf("%s is the start of %d tripped sessions: give more of it", c.Session, len(match))}
	}
	t := match[0]
	c.Session = t.Session
	if c.Cap == "" {
		c.Cap = t.Cap
	}
	if (c.Cap == breaker.CapLoop || c.Cap == breaker.CapMessageLoop) && c.Limit != nil && *c.Limit < 2 {
		return &failure{code: exitUsage, msg: "the loop cap's limit is a number of identical requests, 2 or more"}
	}
	c.ID, c.At, c.By = rand.Text(), time.Now(), whoAmI()
	if err := store.Clear(c); err != nil {
		return err
	}
	what := ""
	if c.Allow != nil {
		what = "a one-off allowance of " + breaker.Amount(breaker.UnitOf(c.Cap), *c.Allow)
	}
	if c.Limit != nil {
		what = "a new limit of " + breaker.Amount(breaker.UnitOf(c.Cap), *c.Limit)
	}
	fmt.Fprintf(out, "cleared %s for %s with %s\n", c.Cap, c.Session, what)
	if t.Kind == breaker.KindChannel {
		fmt.Fprintln(out, "the next channel delivery applies the clearance, if that leaves it room")
	} else if t.Kind == breaker.KindNative {
		fmt.Fprintln(out, "the session goes on from its next message")
	} else {
		fmt.Fprintln(out, "the agent's next model call goes through, if that leaves it room")
	}
	return nil
}

// whoAmI names the person clearing, for the log.
func whoAmI() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "a person"
}
