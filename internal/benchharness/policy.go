package benchharness

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// Visibility says whether a task's repository is public. A hosted free model's
// provider may train on what it is sent, so it only ever sees public tasks.
type Visibility string

const (
	VisibilityPublic  Visibility = "public"
	VisibilityPrivate Visibility = "private"
)

// ParseVisibility reads task.toml's visibility. Nothing written means private:
// the stricter reading, so a task has to be marked public to go to a hosted free
// model.
func ParseVisibility(s string) (Visibility, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return VisibilityPrivate, nil
	case "public":
		return VisibilityPublic, nil
	case "private":
		return VisibilityPrivate, nil
	}
	return "", fmt.Errorf("benchharness: visibility %q: want public or private", s)
}

// ModelClass is where a model runs and who pays for it.
type ModelClass string

const (
	// ClassLocal runs on this machine and costs nothing. It is free, and nothing
	// leaves the machine, so any task may go to it.
	ClassLocal ModelClass = "local"
	// ClassHostedFree is a hosted model with no charge. It is free, and sees
	// what it is sent, so it gets public tasks only.
	ClassHostedFree ModelClass = "hosted-free"
	// ClassPaid costs money per token. It needs a milestone and a budget cap.
	ClassPaid ModelClass = "paid"
)

// ParseModelClass reads --model-class. Empty is decided by [ClassifyModel].
func ParseModelClass(s string) (ModelClass, error) {
	switch c := ModelClass(strings.ToLower(strings.TrimSpace(s))); c {
	case ClassLocal, ClassHostedFree, ClassPaid:
		return c, nil
	}
	return "", fmt.Errorf("benchharness: model class %q: want %s, %s or %s", s, ClassLocal, ClassHostedFree, ClassPaid)
}

// ClassifyModel gives the class of a model. One that wasn't marked is local on a
// loopback URL and otherwise paid, because a model has to be marked to count as
// free. A model marked local has to be on loopback too: otherwise a hosted model
// could be called local to get past the public-only rule for hosted free ones.
func ClassifyModel(marked ModelClass, modelURL string) (ModelClass, error) {
	loop := false
	if u, err := url.Parse(modelURL); err == nil {
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() || u.Hostname() == "localhost" {
			loop = true
		}
	}
	switch {
	case marked == ClassLocal && !loop:
		return "", fmt.Errorf("benchharness: model class local needs a loopback model URL, and %q isn't one. A model on another host is hosted: mark it hosted-free or paid", modelURL)
	case marked != "":
		return marked, nil
	case loop:
		return ClassLocal, nil
	}
	return ClassPaid, nil
}

// Free is true for a model that costs nothing to call.
func (c ModelClass) Free() bool { return c == ClassLocal || c == ClassHostedFree }

// HostedFree is the flag a hosted free model carries.
func (c ModelClass) HostedFree() bool { return c == ClassHostedFree }

// Defaults for what one call may carry. They bound a worst case, and the gate
// holds a run to MaxCallsPerRun.
const (
	DefaultMaxCallsPerRun = 200
	DefaultMaxInput       = 200_000
	DefaultMaxOutput      = 32_000
)

// RunPolicy is what a campaign may do before it starts: which model, on which tasks,
// and what a person has allowed it to spend.
type RunPolicy struct {
	Model string
	Class ModelClass
	// Milestone names the decision that a paid run serves. Paid runs need one.
	Milestone string
	// CapUSD is the budget a person set. Zero means none was set.
	CapUSD    float64
	Tasks     []*Task
	Harnesses []Harness
	N         int
	// MaxCallsPerRun, MaxInput and MaxOutput bound one run and one call. Zero
	// takes the default.
	MaxCallsPerRun int
	// MaxCallsTotal is the campaign-wide call cap the gate holds, zero for none. A
	// lower one than the per-run limits add up to lowers the worst case.
	MaxCallsTotal int
	MaxInput      int64
	MaxOutput     int64
	// SpendHeld says the gate holds the campaign's own spend to CapUSD (see
	// [CallBudget.HoldSpend]). Then the cap, not calls times the dearest call, is
	// the worst case, and only one call has to fit under it.
	SpendHeld bool
}

// Limits is the most a campaign can do, as checked before it starts.
type Limits struct {
	// Runs counts planned runs of harnesses that call a model.
	Runs int
	// Attempts counts those runs with every retry the runner allows.
	Attempts int
	// MaxCalls is Attempts times the per-run call limit, or the campaign-wide cap
	// if that is less.
	MaxCalls int
	// WorstPerCallUSD is the dearest a call can be at the token limits, with no
	// cache hit and the dearest cache write. Nil means the model has no price.
	WorstPerCallUSD *float64
	// WorstCaseUSD is MaxCalls times that, or the cap if the gate holds spend to it
	// and that is less. Zero for a free model, nil if unknown.
	WorstCaseUSD *float64
	// UnheldUSD is MaxCalls times the dearest call, what the campaign could cost if
	// nothing but the call limits held it. Set for a paid model only.
	UnheldUSD *float64
}

// CallLimitEnforced says whether the gate holds each run to MaxCallsPerRun. A paid
// model always is. A free one is only when a limit was asked for, because a limit
// that cuts a long local run short would change what is being measured.
func (p RunPolicy) CallLimitEnforced() bool { return !p.Class.Free() || p.MaxCallsPerRun > 0 }

func (p RunPolicy) withDefaults() RunPolicy {
	if p.MaxCallsPerRun <= 0 {
		p.MaxCallsPerRun = DefaultMaxCallsPerRun
	}
	if p.MaxInput <= 0 {
		p.MaxInput = DefaultMaxInput
	}
	if p.MaxOutput <= 0 {
		p.MaxOutput = DefaultMaxOutput
	}
	return p
}

// Check refuses a campaign that policy doesn't allow, and otherwise says the most
// it can do. It makes no call and reads no key.
//
// The rules, all of which err toward refusing:
//   - a hosted free model never sees a task that isn't marked public;
//   - a model that isn't free runs only for a milestone, under a budget cap a
//     person set, and only if its worst case fits under that cap: calls times the
//     dearest call, or, when the gate holds the campaign's spend to the cap, the
//     cap itself, so long as one call at the token limits fits under it;
//   - a paid model with no price in the table has no worst case, so it is refused.
func (p RunPolicy) Check(prices *ledger.PriceTable, at time.Time) (Limits, error) {
	p = p.withDefaults()
	var l Limits
	if p.Model == "" {
		return l, errors.New("benchharness: no model named")
	}
	if p.N <= 0 || len(p.Tasks) == 0 {
		return l, errors.New("benchharness: nothing to run")
	}
	if _, err := ParseModelClass(string(p.Class)); err != nil {
		return l, err
	}
	if p.Class.HostedFree() {
		for _, t := range p.Tasks {
			if t.Visibility != VisibilityPublic {
				return l, fmt.Errorf("benchharness: task %s is %s, and hosted free model %s gets public tasks only: "+
					"its provider may keep what it is sent. Use a local model, or mark the task's repository public "+
					"in task.toml only if it is", t.ID, orPrivate(t.Visibility), p.Model)
			}
		}
	}
	modelRuns := 0
	for _, h := range p.Harnesses {
		if h.UsesModel() {
			modelRuns += len(p.Tasks) * p.N
		}
	}
	l.Runs = modelRuns
	l.Attempts = modelRuns * maxAttempts
	l.MaxCalls = l.Attempts * p.MaxCallsPerRun
	if p.MaxCallsTotal > 0 {
		l.MaxCalls = min(l.MaxCalls, p.MaxCallsTotal)
	}

	if p.Class.Free() {
		zero := 0.0
		l.WorstPerCallUSD, l.WorstCaseUSD = &zero, &zero
		return l, nil
	}
	if p.Milestone == "" {
		return l, fmt.Errorf("benchharness: %s is not marked free, and routine runs use free models only. "+
			"A paid run needs --milestone, naming what it is for, and --budget-usd, a cap a person sets", p.Model)
	}
	if p.CapUSD <= 0 {
		return l, fmt.Errorf("benchharness: paid run for %q has no budget cap. Set --budget-usd to what a person has approved", p.Milestone)
	}
	per := worstPerCall(prices, p.Model, at, p.MaxInput, p.MaxOutput)
	if per == nil {
		return l, fmt.Errorf("benchharness: %s has no price in the table (version %s), so its worst case can't be bounded", p.Model, prices.Version)
	}
	worst := *per * float64(l.MaxCalls)
	unheld := worst
	l.WorstPerCallUSD, l.WorstCaseUSD, l.UnheldUSD = per, &worst, &unheld
	if p.SpendHeld {
		if *per > p.CapUSD {
			return l, fmt.Errorf("benchharness: one call at the token limits can cost $%.4f, over the $%.2f cap. "+
				"Lower --max-input or --max-output, or ask for a larger cap", *per, p.CapUSD)
		}
		worst = min(worst, p.CapUSD)
		return l, nil
	}
	if worst > p.CapUSD {
		return l, fmt.Errorf("benchharness: worst case $%.2f is over the $%.2f cap (%d calls at up to $%.4f each). "+
			"Lower --max-calls, --max-input or --max-output, run fewer tasks or replicates, or ask for a larger cap",
			worst, p.CapUSD, l.MaxCalls, *per)
	}
	return l, nil
}

func orPrivate(v Visibility) Visibility {
	if v == "" {
		return VisibilityPrivate
	}
	return v
}

// worstPerCall prices one call at the token limits two ways, all as fresh input
// and all as the longest cache write, and keeps the dearer.
func worstPerCall(prices *ledger.PriceTable, model string, at time.Time, in, out int64) *float64 {
	fresh := ledger.Row{Model: model, Time: at, Tokens: ledger.Tokens{Uncached: &in, Output: &out}}
	zero := int64(0)
	written := ledger.Row{Model: model, Time: at, Tokens: ledger.Tokens{Uncached: &zero, CacheWrite: &in, CacheWrite1h: &in, Output: &out}}
	var worst *float64
	for _, row := range []ledger.Row{fresh, written} {
		c := prices.Cost(row)
		if c.Effective == nil {
			continue
		}
		for _, v := range []*float64{c.Effective, c.List} {
			if v != nil && (worst == nil || *v > *worst) {
				w := *v
				worst = &w
			}
		}
	}
	return worst
}

// Describe is what is printed before a campaign starts.
func (l Limits) Describe(p RunPolicy) string {
	enforced := p.CallLimitEnforced()
	p = p.withDefaults()
	var b strings.Builder
	fmt.Fprintf(&b, "model %s (%s), %d tasks x %d harnesses x %d replicates\n", p.Model, p.Class, len(p.Tasks), len(p.Harnesses), p.N)
	fmt.Fprintf(&b, "  runs that call a model: %d, up to %d attempts with retries\n", l.Runs, l.Attempts)
	if enforced {
		fmt.Fprintf(&b, "  maximum model calls: %d (%d per run, held by the gate)\n", l.MaxCalls, p.MaxCallsPerRun)
	} else {
		fmt.Fprintf(&b, "  maximum model calls: %d if each run makes %d (the default; not held by the gate for a free model, so runs may make more)\n", l.MaxCalls, p.MaxCallsPerRun)
	}
	if p.MaxCallsTotal > 0 {
		fmt.Fprintf(&b, "  campaign call cap: %d calls in all, held by the gate (calls already in a resumed journal count); past it no run starts\n", p.MaxCallsTotal)
	}
	switch {
	case l.WorstCaseUSD == nil:
		b.WriteString("  worst-case spend: unknown\n")
	case p.Class.Free():
		b.WriteString("  worst-case spend: $0.00 (free model)\n")
	case p.SpendHeld:
		fmt.Fprintf(&b, "  worst-case spend: $%.2f, the cap, held by the gate from what the campaign's calls cost (milestone %q). "+
			"Without it, %d calls at up to $%.4f each (%d input and %d output tokens, no cache hit) could cost $%.2f\n",
			*l.WorstCaseUSD, p.Milestone, l.MaxCalls, *l.WorstPerCallUSD, p.MaxInput, p.MaxOutput, *l.UnheldUSD)
	default:
		fmt.Fprintf(&b, "  worst-case spend: $%.2f (at most $%.4f a call: %d input and %d output tokens, no cache hit); cap $%.2f, milestone %q\n",
			*l.WorstCaseUSD, *l.WorstPerCallUSD, p.MaxInput, p.MaxOutput, p.CapUSD, p.Milestone)
	}
	return b.String()
}
