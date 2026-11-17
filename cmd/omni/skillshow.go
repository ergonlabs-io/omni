package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// fullLines is text shown whole, one sanitised line per line: nothing is cut, and
// nothing in it can steer the terminal.
func fullLines(s string) []string {
	lines := strings.Split(event.Clean(s), "\n")
	for i, l := range lines {
		lines[i] = strings.ReplaceAll(l, "\t", "    ")
	}
	return lines
}

// fromPageFull is page-derived text shown whole, quoted so it reads as the page's.
func fromPageFull(s string) string {
	return strconv.Quote(strings.Join(fullLines(s), "\n")) + " (text from the page)"
}

// pageJSON is a plan part shown whole as the JSON the plan hash covers, quoted as
// page text: a recording's locators, labels and constants come from the page.
func pageJSON(v any) string {
	b, _ := json.Marshal(v)
	return fromPageFull(string(b))
}

// printPlan shows the whole plan the shown hash covers: its sites, inputs, identity
// checks, every step with its class, its invariants and notes.
func printPlan(out io.Writer, md string, p *skillrun.Plan) {
	fmt.Fprintln(out, "SKILL.md:")
	for _, l := range fullLines(md) {
		fmt.Fprintln(out, "  "+l)
	}
	if p == nil {
		return
	}
	fmt.Fprintf(out, "Plan schema %d; sites:", p.IRSchema)
	for _, o := range p.Origins {
		fmt.Fprint(out, " "+strings.Join(fullLines(o), " "))
	}
	fmt.Fprintln(out)
	if len(p.Params) > 0 {
		fmt.Fprintln(out, "Inputs:")
		keys := make([]string, 0, len(p.Params))
		for k := range p.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			x := p.Params[k]
			how := "asked at each run"
			switch {
			case x.Value != "":
				how = "the constant " + fromPageFull(x.Value)
			case x.Derive != "":
				how = "derived: " + strings.Join(fullLines(x.Derive+" "+x.TZ), " ")
			}
			fmt.Fprintf(out, "  %s (%s): %s\n", strings.Join(fullLines(k), " "), strings.Join(fullLines(x.Type), " "), how)
		}
	}
	if id := p.Identity; id != nil {
		if id.Period != nil {
			fmt.Fprintln(out, "Period check: "+pageJSON(id.Period))
		}
		if id.Currency != nil {
			fmt.Fprintln(out, "Currency check: "+pageJSON(id.Currency))
		}
		if len(id.Bootstrap) > 0 {
			fmt.Fprintln(out, "Steps before the account check: "+strings.Join(fullLines(strings.Join(id.Bootstrap, ", ")), " "))
		}
	}
	fmt.Fprintf(out, "Steps (%d):\n", len(p.Steps))
	for _, st := range p.Steps {
		detail := st
		detail.StepID, detail.Op, detail.Class = "", "", ""
		fmt.Fprintf(out, "  %s %s, class %s: %s\n", strings.Join(fullLines(st.StepID), " "), strings.Join(fullLines(st.Op), " "), strings.Join(fullLines(st.Class), " "), pageJSON(detail))
	}
	for _, inv := range p.Invariants {
		fmt.Fprintln(out, "Invariant: "+pageJSON(inv))
	}
	for _, n := range p.Notes {
		fmt.Fprintf(out, "Note on %s by %s: %s\n", strings.Join(fullLines(n.StepID), " "), strings.Join(fullLines(n.By), " "), strconv.Quote(strings.Join(fullLines(n.Text), "\n")))
	}
}

// printOutputs shows every output of a run whole, rows included.
func printOutputs(out io.Writer, outputs map[string]*skillrun.Output) {
	names := make([]string, 0, len(outputs))
	for k := range outputs {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		o := outputs[k]
		if o == nil {
			continue
		}
		fmt.Fprintln(out, fromPageFull(o.String()))
		for i, row := range o.Rows {
			fmt.Fprintf(out, "  row %d: %s\n", i+1, pageJSON(row))
		}
	}
}

// skillBusy is a skill another run, generation or change holds for now.
func skillBusy(err error) bool {
	var refused *api.Error
	return errors.As(err, &refused) && refused.Data.Code == api.CodeSkillBusy
}

// busyWait bounds how long a call waits out a busy skill before giving up.
var busyWait = 2 * time.Minute

// whileBusy calls do again while the skill is busy, up to busyWait.
func whileBusy(ctx context.Context, do func() error) error {
	deadline := time.Now().Add(busyWait)
	for {
		err := do()
		if !skillBusy(err) || !time.Now().Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
