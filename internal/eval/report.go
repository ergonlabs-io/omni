package eval

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

// SchemaVersion is the version of the JSON report. New optional fields may be added
// without changing it.
const SchemaVersion = 1

// Report is what an experiment found.
type Report struct {
	SchemaVersion int      `json:"schema_version"`
	Source        Source   `json:"source"`
	RunsPerArm    int      `json:"runs_per_arm"`
	Checks        []string `json:"checks"`
	PriceVersion  string   `json:"price_version"`
	// Level is the confidence level of every interval.
	Level       float64      `json:"level"`
	Arms        []ArmReport  `json:"arms"`
	Comparisons []Comparison `json:"comparisons"`
	// Limits says what this sample size can and cannot show. It is always there.
	Limits   []string `json:"limits"`
	Warnings []string `json:"warnings"`
	Runs     []Run    `json:"runs"`
}

// Rate is a proportion with its Wilson interval.
type Rate struct {
	K    int     `json:"k"`
	N    int     `json:"n"`
	Rate float64 `json:"rate"`
	Lo   float64 `json:"lo"`
	Hi   float64 `json:"hi"`
}

func rate(k, n int) Rate {
	lo, hi := Wilson(k, n)
	r := Rate{K: k, N: n, Lo: lo, Hi: hi}
	if n > 0 {
		r.Rate = float64(k) / float64(n)
	}
	return r
}

// CheckCount is how a check came out over an arm's runs.
type CheckCount struct {
	Check   string `json:"check"`
	Pass    int    `json:"pass"`
	Fail    int    `json:"fail"`
	Unknown int    `json:"unknown"`
}

// ArmReport is one arm over all its runs.
type ArmReport struct {
	Name     string  `json:"name"`
	Variant  Variant `json:"variant"`
	Baseline bool    `json:"baseline"`
	// Runs were tried, and Observed made it far enough to be read; the rest could not
	// be started and are in Runs with their error.
	Runs     int            `json:"runs"`
	Observed int            `json:"observed"`
	Success  Rate           `json:"success"`
	Endings  map[Ending]int `json:"endings"`
	Checks   []CheckCount   `json:"checks"`
	// The means are over observed runs. CostUSD is over the runs that could be priced,
	// CostRuns of them.
	CostUSD      *float64 `json:"cost_usd"`
	CostRuns     int      `json:"cost_runs"`
	CostComplete bool     `json:"cost_complete"`
	Tokens       float64  `json:"tokens"`
	OutputTokens float64  `json:"output_tokens"`
	ModelCalls   float64  `json:"model_calls"`
	ToolCalls    float64  `json:"tool_calls"`
	WallSeconds  float64  `json:"wall_seconds"`
	Sessions     []string `json:"sessions"`
}

// SuccessDelta compares success pair by pair.
type SuccessDelta struct {
	Baseline Rate `json:"baseline"`
	Arm      Rate `json:"arm"`
	// BetterOnly counts pairs only the variant succeeded in, WorseOnly pairs only the
	// baseline did. The rest are the same, and say nothing about a difference.
	BetterOnly int `json:"better_only"`
	WorseOnly  int `json:"worse_only"`
	// P is the exact two-sided sign test on those pairs.
	P float64 `json:"p"`
}

// Comparison is one variant against the baseline, over the pairs both made.
type Comparison struct {
	Arm   string `json:"arm"`
	Pairs int    `json:"pairs"`
	// Dropped is how many pairs lost a run that couldn't be made.
	Dropped int          `json:"dropped"`
	Success SuccessDelta `json:"success"`
	// Deltas are the variant less the baseline, each a paired t interval. CostPairs is
	// how many pairs had a price on both sides.
	CostPairs    int      `json:"cost_pairs"`
	CostUSD      Interval `json:"cost_usd"`
	Tokens       Interval `json:"tokens"`
	OutputTokens Interval `json:"output_tokens"`
	ModelCalls   Interval `json:"model_calls"`
	ToolCalls    Interval `json:"tool_calls"`
	WallSeconds  Interval `json:"wall_seconds"`
	// Readings say in words what each interval does and doesn't show.
	Readings []string `json:"readings"`
}

func buildReport(p Plan, runs []Run) *Report {
	r := &Report{SchemaVersion: SchemaVersion, Source: p.Source, RunsPerArm: p.Runs, PriceVersion: p.Prices.Version,
		Level: Level, Arms: []ArmReport{}, Comparisons: []Comparison{}, Warnings: []string{}, Runs: runs}
	for _, c := range p.Checks {
		r.Checks = append(r.Checks, c.Name())
	}
	byArm := map[string][]Run{}
	for _, run := range runs {
		byArm[run.Arm] = append(byArm[run.Arm], run)
	}
	for _, arm := range p.Arms() {
		sort.Slice(byArm[arm.Name], func(i, j int) bool { return byArm[arm.Name][i].Index < byArm[arm.Name][j].Index })
		r.Arms = append(r.Arms, armReport(arm, byArm[arm.Name], p.Checks))
	}
	if p.Baseline {
		for _, arm := range p.Variants {
			r.Comparisons = append(r.Comparisons, compare(arm.Name, byArm[BaselineName], byArm[arm.Name]))
		}
	}
	for _, a := range r.Arms {
		if a.Observed < a.Runs {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %d of %d runs could not be made and are left out; the first error is in runs", a.Name, a.Runs-a.Observed, a.Runs))
		}
		if a.Observed > 0 && a.CostRuns < a.Observed {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %d of %d runs have no price for their model, so cost is over the rest or not shown", a.Name, a.Observed-a.CostRuns, a.Observed))
		}
		if a.Observed > 0 && a.Endings[Unfinished] > 0 {
			r.Warnings = append(r.Warnings, fmt.Sprintf("%s: %d runs did not finish before the time limit, or waited on an approval nobody gave", a.Name, a.Endings[Unfinished]))
		}
	}
	r.Limits = limits(p, r)
	return r
}

func armReport(arm Variant, runs []Run, checks []Check) ArmReport {
	a := ArmReport{Name: arm.Name, Variant: arm, Baseline: arm.Name == BaselineName, Runs: len(runs),
		Endings: map[Ending]int{}, Checks: []CheckCount{}, CostComplete: true, Sessions: []string{}}
	for _, c := range checks {
		a.Checks = append(a.Checks, CheckCount{Check: c.Name()})
	}
	var cost, tokens, out, calls, tools, wall []float64
	for _, run := range runs {
		if run.Session != "" {
			a.Sessions = append(a.Sessions, run.Session)
		}
		o := run.Obs
		if o == nil {
			continue
		}
		a.Observed++
		a.Endings[o.Ending]++
		if o.Success {
			a.Success.K++
		}
		for i, v := range o.Checks {
			if i >= len(a.Checks) {
				break
			}
			switch v.Status {
			case Pass:
				a.Checks[i].Pass++
			case Fail:
				a.Checks[i].Fail++
			default:
				a.Checks[i].Unknown++
			}
		}
		if o.CostUSD != nil {
			cost = append(cost, *o.CostUSD)
		}
		if !o.CostComplete {
			a.CostComplete = false
		}
		tokens = append(tokens, float64(o.Tokens.Total()))
		out = append(out, float64(o.Tokens.Output))
		calls = append(calls, float64(o.ModelCalls))
		tools = append(tools, float64(o.ToolCalls))
		wall = append(wall, float64(o.WallMs)/1000)
	}
	a.Success = rate(a.Success.K, a.Observed)
	a.CostRuns = len(cost)
	if len(cost) > 0 {
		m := mean(cost)
		a.CostUSD = &m
	}
	a.Tokens, a.OutputTokens, a.ModelCalls, a.ToolCalls, a.WallSeconds = mean(tokens), mean(out), mean(calls), mean(tools), mean(wall)
	return a
}

// compare pairs run i of the baseline with run i of the arm, over the pairs where
// both were made.
func compare(name string, base, arm []Run) Comparison {
	c := Comparison{Arm: name}
	byIndex := func(runs []Run) map[int]*Observation {
		m := map[int]*Observation{}
		for _, r := range runs {
			m[r.Index] = r.Obs
		}
		return m
	}
	b, a := byIndex(base), byIndex(arm)
	var cost, tokens, out, calls, tools, wall []float64
	var bk, ak int
	for i := 0; i < max(len(base), len(arm)); i++ {
		bo, ao := b[i], a[i]
		if bo == nil || ao == nil {
			c.Dropped++
			continue
		}
		c.Pairs++
		switch {
		case ao.Success && !bo.Success:
			c.Success.BetterOnly++
		case bo.Success && !ao.Success:
			c.Success.WorseOnly++
		}
		if bo.Success {
			bk++
		}
		if ao.Success {
			ak++
		}
		if bo.CostUSD != nil && ao.CostUSD != nil {
			cost = append(cost, *ao.CostUSD-*bo.CostUSD)
		}
		tokens = append(tokens, float64(ao.Tokens.Total()-bo.Tokens.Total()))
		out = append(out, float64(ao.Tokens.Output-bo.Tokens.Output))
		calls = append(calls, float64(ao.ModelCalls-bo.ModelCalls))
		tools = append(tools, float64(ao.ToolCalls-bo.ToolCalls))
		wall = append(wall, float64(ao.WallMs-bo.WallMs)/1000)
	}
	c.Success.Baseline, c.Success.Arm = rate(bk, c.Pairs), rate(ak, c.Pairs)
	c.Success.P = SignTest(c.Success.BetterOnly, c.Success.WorseOnly)
	c.CostPairs = len(cost)
	c.CostUSD, c.Tokens, c.OutputTokens = PairedT(cost), PairedT(tokens), PairedT(out)
	c.ModelCalls, c.ToolCalls, c.WallSeconds = PairedT(calls), PairedT(tools), PairedT(wall)
	c.Readings = readings(c, base)
	return c
}

// read says what an interval shows, in words that don't claim more.
func read(what string, i Interval, format func(float64) string) string {
	switch {
	case !i.Defined:
		return fmt.Sprintf("%s: %d pairs is too few for an interval (mean difference %s).", what, i.N, format(i.Mean))
	case i.SD == 0:
		return fmt.Sprintf("%s: every pair differed by exactly %s. No spread was seen, which with %d runs is as likely to mean the runs were alike as that the difference is certain.", what, format(i.Mean), i.N)
	case i.Excludes(0):
		dir := "higher"
		if i.Mean < 0 {
			dir = "lower"
		}
		return fmt.Sprintf("%s: %s (95%% interval %s to %s): %s for this variant on these pairs. The interval is wide: the size of the difference is much less certain than its direction.", what, format(i.Mean), format(i.Lo), format(i.Hi), dir)
	}
	return fmt.Sprintf("%s: %s (95%% interval %s to %s): consistent with no difference. That is the data failing to tell them apart, not evidence that there is none: at this spread %d pairs could reliably detect only about %s.", what, format(i.Mean), format(i.Lo), format(i.Hi), i.N, format(i.Detectable))
}

func readings(c Comparison, base []Run) []string {
	var out []string
	switch {
	case c.Pairs == 0:
		return []string{"no pair has both runs, so nothing can be compared"}
	case c.Success.BetterOnly+c.Success.WorseOnly == 0:
		out = append(out, fmt.Sprintf("success: baseline and variant agreed on all %d pairs (%d of %d succeeded each way). Nothing differs to test.", c.Pairs, c.Success.Arm.K, c.Pairs))
	default:
		out = append(out, fmt.Sprintf("success: variant %d of %d, baseline %d of %d; the variant alone succeeded in %d pairs and the baseline alone in %d (sign test p=%.3f).", c.Success.Arm.K, c.Pairs, c.Success.Baseline.K, c.Pairs, c.Success.BetterOnly, c.Success.WorseOnly, c.Success.P))
	}
	usd := func(v float64) string { return signed(v, "$%.4f") }
	out = append(out,
		read("cost", c.CostUSD, usd),
		read("tokens", c.Tokens, func(v float64) string { return signed(v, "%.0f") }),
		read("model calls", c.ModelCalls, func(v float64) string { return signed(v, "%.1f") }),
		read("wall time", c.WallSeconds, func(v float64) string { return signed(v, "%.2fs") }),
	)
	return out
}

func signed(v float64, format string) string {
	s := fmt.Sprintf(format, math.Abs(v))
	if v < 0 {
		return "-" + s
	}
	return "+" + s
}

// limits says what the sample size can and cannot show. It is written for the
// numbers of this experiment, and never left out.
func limits(p Plan, r *Report) []string {
	n := p.Runs
	var out []string
	lo, hi := Wilson(0, n)
	_ = lo
	out = append(out, fmt.Sprintf("Each arm has %d runs. That is a small sample: only large differences can show up in it, and a result that looks like no difference is the most likely outcome of a real but modest one.", n))
	out = append(out, fmt.Sprintf("A success rate from %d runs is rough. Even %d of %d has a 95%% interval from %.0f%% to 100%%, and 0 of %d from 0%% to %.0f%%.", n, n, n, 100*wilsonLo(n), n, 100*hi))
	if p.Baseline && len(p.Variants) > 0 {
		need := 0
		for k := 1; k <= n; k++ {
			if SignTest(k, 0) < 0.05 {
				need = k
				break
			}
		}
		if need == 0 {
			out = append(out, fmt.Sprintf("With %d pairs, even if the variant succeeded in every pair where they differed, a sign test could not reach p<0.05. Success can't be separated at this size.", n))
		} else {
			out = append(out, fmt.Sprintf("With %d pairs, success only separates at p<0.05 if at least %d pairs differ and all go one way.", n, need))
		}
		out = append(out, "Cost, token, call and time differences are paired t intervals: they assume the paired differences are roughly normal, which five or ten of them can't confirm. Runs of a model vary, so a single unlucky run can move a mean a long way.")
		for _, c := range r.Comparisons {
			if c.CostUSD.Defined && c.CostUSD.Detectable > 0 {
				ref := ""
				for _, a := range r.Arms {
					if a.Baseline && a.CostUSD != nil && *a.CostUSD > 0 {
						ref = fmt.Sprintf(", or %.0f%% of the baseline's mean cost", 100*c.CostUSD.Detectable / *a.CostUSD)
					}
				}
				out = append(out, fmt.Sprintf("%s: at the cost spread seen, %d pairs would find a true cost difference of about $%.4f%s, 80%% of the time. Anything smaller is invisible at this size.", c.Arm, c.CostUSD.N, c.CostUSD.Detectable, ref))
			}
		}
		if len(p.Variants) > 1 {
			out = append(out, fmt.Sprintf("There are %d variants, each with its own 95%% intervals. Looking at all of them makes it likelier that one looks different by chance.", len(p.Variants)))
		}
	} else {
		out = append(out, "No baseline was run, so nothing is compared: each arm's numbers stand alone, and a difference between two arms could be run-to-run noise. Add --baseline to pair them.")
	}
	out = append(out, fmt.Sprintf("Every run starts from one recorded point (turn %d of session %s) with one prompt, so the result speaks for this task from here and not for the model in general.", p.Source.Turn, p.Source.Session))
	out = append(out, "Costs are the ledger's list prices for the models used (price table "+r.PriceVersion+"), not what anyone was billed.")
	return out
}

func wilsonLo(n int) float64 { lo, _ := Wilson(n, n); return lo }

// WriteText prints the report for a person.
func (r *Report) WriteText(w io.Writer) {
	fmt.Fprintf(w, "Experiment on session %s, forked after turn %d (log seq %d)\n", r.Source.Session, r.Source.Turn, r.Source.Seq)
	if r.Source.Model != "" {
		fmt.Fprintf(w, "Recorded model: %s\n", r.Source.Model)
	}
	fmt.Fprintf(w, "Prompt: %s\n", event.Excerpt(r.Source.Prompt, 100))
	fmt.Fprintf(w, "%d runs per arm; checks: %s; all intervals %.0f%%\n\n", r.RunsPerArm, strings.Join(r.Checks, ", "), 100*r.Level)

	fmt.Fprintf(w, "%-28s %-12s %-22s %-10s %8s %8s %7s %7s\n", "ARM", "RUNS", "SUCCESS (Wilson)", "COST", "TOKENS", "CALLS", "TOOLS", "WALL")
	for _, a := range r.Arms {
		cost := "unpriced"
		if a.CostUSD != nil {
			cost = fmt.Sprintf("$%.4f", *a.CostUSD)
			if !a.CostComplete || a.CostRuns < a.Observed {
				cost += "+"
			}
		}
		fmt.Fprintf(w, "%-28s %-12s %-22s %-10s %8.0f %8.1f %7.1f %6.1fs\n", cut(a.Name, 28),
			fmt.Sprintf("%d of %d", a.Observed, a.Runs),
			fmt.Sprintf("%d/%d  %.0f%% (%.0f-%.0f%%)", a.Success.K, a.Success.N, 100*a.Success.Rate, 100*a.Success.Lo, 100*a.Success.Hi),
			cost, a.Tokens, a.ModelCalls, a.ToolCalls, a.WallSeconds)
	}
	fmt.Fprintln(w, "\nHow the runs ended:")
	for _, a := range r.Arms {
		var parts []string
		for _, e := range []Ending{Finished, GaveUp, HitLimit, Failed, Interrupted, Unfinished} {
			if n := a.Endings[e]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", e, n))
			}
		}
		for _, c := range a.Checks {
			parts = append(parts, fmt.Sprintf("%s: pass %d fail %d unknown %d", c.Check, c.Pass, c.Fail, c.Unknown))
		}
		fmt.Fprintf(w, "  %-28s %s\n", cut(a.Name, 28), strings.Join(parts, "; "))
	}
	for _, c := range r.Comparisons {
		fmt.Fprintf(w, "\n%s against the baseline, over %d pairs", c.Arm, c.Pairs)
		if c.Dropped > 0 {
			fmt.Fprintf(w, " (%d dropped: a run couldn't be made)", c.Dropped)
		}
		fmt.Fprintln(w, ":")
		for _, line := range c.Readings {
			fmt.Fprintf(w, "  - %s\n", line)
		}
	}
	fmt.Fprintln(w, "\nWHAT THIS SAMPLE CAN AND CANNOT SHOW")
	for _, l := range r.Limits {
		fmt.Fprintf(w, "  - %s\n", l)
	}
	for _, l := range r.Warnings {
		fmt.Fprintf(w, "  ! %s\n", l)
	}
	var sessions []string
	for _, a := range r.Arms {
		sessions = append(sessions, a.Sessions...)
	}
	if len(sessions) > 0 {
		fmt.Fprintf(w, "\nThe runs are recorded as sessions: %s\n", strings.Join(sessions, " "))
	}
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
