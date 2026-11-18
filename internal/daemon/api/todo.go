package api

import (
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// sessionTodo says how a session's todo list stands. A snapshot already has the list
// and its tasks, and this adds the ledger's side, which takes reading the whole log.
func (c *call) sessionTodo(p SessionRef) (TodoResult, error) {
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return TodoResult{}, err
	}
	entries, err := c.history(meta)
	if err != nil {
		return TodoResult{}, err
	}
	out := todoResult(entries)
	if c.c.scoped() {
		// A step's words are the session's, and go out as its log's do: with secrets and
		// the org's [redact] paths taken out.
		p, err := c.s.orgRedaction()
		if err != nil {
			return TodoResult{}, fail(rpcServerError, CodeNotPermitted, "%s", orgUnreadable(err))
		}
		take := orgRedactor(p, c.s.knownSecrets())
		for i := range out.Steps {
			out.Steps[i].Text, _ = take(out.Steps[i].Text)
		}
	}
	return out, nil
}

func todoResult(entries []event.Entry) TodoResult {
	f := foldOf(entries)
	costs := ledger.DefaultPrices().Steps(ledger.FromLog(entries))
	out := TodoResult{Steps: []TodoRow{}, Stale: f.stale}
	listed := map[string]bool{}
	if f.todo != nil {
		for _, s := range f.todo.Steps {
			step := TodoRow{TodoStep: s}
			i := slices.IndexFunc(f.tasks, func(t event.Task) bool { return t.TaskID == s.TaskID })
			if i >= 0 {
				step.Task = &f.tasks[i]
			}
			// A step listed twice is one step to the ledger, so only the first says.
			if !listed[s.Text] {
				listed[s.Text] = true
				step.Usage = stepUsage(costs, func(c ledger.StepCost) bool { return c.Step == s.Text })
			}
			out.Steps = append(out.Steps, step)
		}
	}
	out.Other = stepUsage(costs, func(c ledger.StepCost) bool { return !listed[c.Step] })
	return out
}

// stepUsage adds up the costs that match.
func stepUsage(costs []ledger.StepCost, match func(ledger.StepCost) bool) StepUsage {
	var u StepUsage
	var total float64
	priced := 0
	for _, c := range costs {
		if !match(c) {
			continue
		}
		u.Calls += c.Calls
		total += c.Effective
		priced += c.Priced
		u.Partial = u.Partial || !c.Exact()
	}
	if priced > 0 {
		u.CostUSD = &total
	}
	return u
}
