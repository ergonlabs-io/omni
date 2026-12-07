package benchharness

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/eval"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// EstimateInput is a small dry run, and the campaign to project it onto.
type EstimateInput struct {
	// Dry is the dry run's journal, from [ReadJournal].
	Dry []*RunResult
	// Model is the model whose list prices the usage is read at. It need not be
	// the model the dry run used: a dry run on a local model prices what a paid
	// one would charge for the same tokens, with the caveats Notes carries.
	Model string
	// Tasks and N are the full campaign's size. Harnesses are its harness names;
	// each needs dry-run usage, or its cost would be a guess.
	Tasks     int
	N         int
	Harnesses []string
	Prices    *ledger.PriceTable
	At        time.Time
}

// Range is a figure with the spread it was seen to have.
type Range struct {
	Low, Expected, High float64
	// Ceiling is the dearest case the dry run supports: every run costing what the
	// dearest task did.
	Ceiling float64
}

// HarnessEstimate is one harness's share of a campaign.
type HarnessEstimate struct {
	Harness  string
	DryRuns  int
	DryTasks int
	Runs     int // planned
	CallsRun float64
	PerRun   Range
	Campaign Range
}

// Estimate is the projected cost of a campaign.
type Estimate struct {
	Model       string
	PriceTable  string
	Tasks, N    int
	Harnesses   []HarnessEstimate
	Total       Range
	MeanCalls   float64
	DryTasks    int
	Notes       []string
	IntervalSet bool
}

// minDryTasks is how few tasks a spread can be read from at all.
const minDryTasks = 2

// BuildEstimate projects a campaign's cost from a dry run. It makes no call and
// reads no key: it only multiplies recorded token counts by the price table.
//
// For each harness it prices every dry run at the model's list rates, averages
// the runs of each task, and treats the tasks as the sample. The range is a 95%
// t interval over those task means, as the eval report uses, and the ceiling is
// every run costing as much as the dearest task did. Five tasks give a wide
// interval, and the notes say so.
func BuildEstimate(in EstimateInput) (*Estimate, error) {
	if in.Prices == nil {
		in.Prices = ledger.DefaultPrices()
	}
	if in.Model == "" || in.Tasks <= 0 || in.N <= 0 || len(in.Harnesses) == 0 {
		return nil, errors.New("benchharness: an estimate needs a model, task count, replicates and harnesses")
	}
	if !in.Prices.Priced(in.Model, in.At) {
		return nil, fmt.Errorf("benchharness: %s has no price in the table (version %s), so no cost can be projected", in.Model, in.Prices.Version)
	}
	runs := Latest(in.Dry)
	e := &Estimate{Model: in.Model, PriceTable: in.Prices.Version, Tasks: in.Tasks, N: in.N}
	dryTasks := map[string]bool{}
	for _, name := range in.Harnesses {
		perTask := map[string][]float64{}
		var calls []float64
		for _, r := range runs {
			if r.Harness != name || r.Usage.Calls == 0 {
				continue
			}
			cost, ok := repriced(in.Prices, in.Model, in.At, r.Usage)
			if !ok {
				e.Notes = append(e.Notes, fmt.Sprintf("%s on %s has no token counts the table can price, so it is left out.", name, r.Task))
				continue
			}
			perTask[r.Task] = append(perTask[r.Task], cost)
			calls = append(calls, float64(r.Usage.Calls))
			dryTasks[r.Task] = true
		}
		if len(perTask) == 0 {
			return nil, fmt.Errorf("benchharness: the dry run has no priced runs of %s, so its cost can't be projected", name)
		}
		var taskMeans []float64
		var runCount int
		for _, task := range sortedKeys(perTask) {
			m, _ := meanSD(perTask[task])
			taskMeans = append(taskMeans, m)
			runCount += len(perTask[task])
		}
		mean, _ := meanSD(taskMeans)
		callMean, _ := meanSD(calls)
		iv := eval.PairedT(taskMeans)
		low, high := mean, mean
		if iv.Defined && len(taskMeans) >= minDryTasks {
			low, high = max(0, iv.Lo), iv.Hi
			e.IntervalSet = true
		}
		peak := slices.Max(taskMeans)
		planned := in.Tasks * in.N
		h := HarnessEstimate{Harness: name, DryRuns: runCount, DryTasks: len(taskMeans), Runs: planned, CallsRun: callMean,
			PerRun:   Range{Low: low, Expected: mean, High: high, Ceiling: peak},
			Campaign: Range{Low: low * float64(planned), Expected: mean * float64(planned), High: high * float64(planned), Ceiling: peak * float64(planned)}}
		e.Harnesses = append(e.Harnesses, h)
		e.Total.Low += h.Campaign.Low
		e.Total.Expected += h.Campaign.Expected
		e.Total.High += h.Campaign.High
		e.Total.Ceiling += h.Campaign.Ceiling
		e.MeanCalls += callMean * float64(planned)
	}
	e.DryTasks = len(dryTasks)
	e.Notes = append(e.Notes, estimateNotes(in, e)...)
	return e, nil
}

// repriced prices a dry run's tokens at another model's rates. Each call is taken
// as the run's average call, so the table picks its prompt-size tier from a call's
// size and not from the whole run's.
func repriced(prices *ledger.PriceTable, model string, at time.Time, u Usage) (float64, bool) {
	if u.Calls == 0 || u.Tokens == (ledger.Tokens{}) {
		return 0, false
	}
	per := func(n *int64) *int64 {
		if n == nil {
			return nil
		}
		v := *n / int64(u.Calls)
		return &v
	}
	t := u.Tokens
	row := ledger.Row{Model: model, Time: at, Tokens: ledger.Tokens{
		Uncached: per(t.Uncached), CacheWrite: per(t.CacheWrite), CacheRead: per(t.CacheRead), Output: per(t.Output)}}
	c := prices.Cost(row)
	if c.Effective == nil {
		return 0, false
	}
	return *c.Effective * float64(u.Calls), true
}

func estimateNotes(in EstimateInput, e *Estimate) []string {
	notes := []string{
		fmt.Sprintf("Priced at %s's list rates (price table %s), not what anyone is billed. No call was made to produce this.", in.Model, e.PriceTable),
		fmt.Sprintf("The range is a 95%% t interval over the mean cost of %d dry-run tasks. Few tasks make it wide, and it assumes task costs are roughly normal, which this few can't confirm. The ceiling is every run costing what the dearest dry-run task did.", e.DryTasks),
		"Tokens are those the dry run's model counted. If it was a different model, its tokenizer, verbosity and cache behaviour differ from the priced model's, and the projection inherits that gap.",
		fmt.Sprintf("Tasks in the full campaign may be longer or harder than the %d seen. A cost per run measured on 5 tasks says little about 30, so treat the ceiling, not the expectation, as what to approve.", e.DryTasks),
		fmt.Sprintf("Runs the runner breaks are retried up to %d times and each attempt spends tokens. A journal that kept only each run.s last attempt undercounts that.", maxAttempts),
	}
	if e.DryTasks < 5 {
		notes = append(notes, fmt.Sprintf("The dry run covers %d tasks, fewer than the 5 a dry run should, so the interval is less reliable still.", e.DryTasks))
	}
	if !e.IntervalSet {
		notes = append(notes, "Fewer than 2 tasks gave no spread to read, so low, expected and high are the same number. That is not certainty.")
	}
	return notes
}

// Text renders the estimate for a terminal.
func (e *Estimate) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Cost projection for %d tasks x %d replicates on %s\n\n", e.Tasks, e.N, e.Model)
	fmt.Fprintf(&b, "%-16s %8s %12s %26s %26s\n", "harness", "dry runs", "calls/run", "per run (low, exp, high)", "campaign (low, exp, high)")
	for _, h := range e.Harnesses {
		fmt.Fprintf(&b, "%-16s %8d %12.1f %26s %26s\n", h.Harness, h.DryRuns, h.CallsRun,
			fmt.Sprintf("$%.3f $%.3f $%.3f", h.PerRun.Low, h.PerRun.Expected, h.PerRun.High),
			fmt.Sprintf("$%.2f $%.2f $%.2f", h.Campaign.Low, h.Campaign.Expected, h.Campaign.High))
	}
	fmt.Fprintf(&b, "\nTotal: $%.2f expected, $%.2f to $%.2f (95%%), ceiling $%.2f; about %.0f model calls\n\n",
		e.Total.Expected, e.Total.Low, e.Total.High, e.Total.Ceiling, e.MeanCalls)
	for _, n := range e.Notes {
		fmt.Fprintf(&b, "- %s\n", n)
	}
	return b.String()
}
