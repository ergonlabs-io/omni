package benchharness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Campaigns compared with each other: the same tasks on the same model, before and
// after a change to the harness. Unlike a report's paired differences, which are
// between harnesses run side by side, these were run at different times.

// minTasksForInterval is how many tasks resampling needs before its interval says
// much. With one task it has no width at all.
const minTasksForInterval = 10

type campaignSide struct {
	dir  string
	pins Pins
	// runs holds each task's scored runs.
	runs map[string][]*RunResult
}

func readSide(dir, harness string) (campaignSide, error) {
	s := campaignSide{dir: dir, runs: map[string][]*RunResult{}}
	data, err := os.ReadFile(filepath.Join(dir, pinsName))
	if err != nil {
		return s, fmt.Errorf("benchharness: %s is no campaign: %w", dir, err)
	}
	if err := json.Unmarshal(data, &s.pins); err != nil {
		return s, fmt.Errorf("benchharness: %s: %w", dir, err)
	}
	journal, err := ReadJournal(dir)
	if err != nil {
		return s, err
	}
	for _, r := range journal {
		if r.Harness == harness && scored(r) {
			s.runs[r.Task] = append(s.runs[r.Task], r)
		}
	}
	return s, nil
}

// Compare says how harness did in the campaign at after against the one at before,
// over the tasks both scored, as Markdown.
func Compare(before, after, harness string) (string, error) {
	a, err := readSide(before, harness)
	if err != nil {
		return "", err
	}
	b, err := readSide(after, harness)
	if err != nil {
		return "", err
	}
	var shared []string
	for _, task := range sortedKeys(a.runs) {
		if len(b.runs[task]) > 0 {
			shared = append(shared, task)
		}
	}
	if len(shared) == 0 {
		return "", fmt.Errorf("benchharness: the campaigns have no task %s scored in both", harness)
	}

	var out strings.Builder
	fmt.Fprintf(&out, "# %s: before and after\n\n- Before: `%s` at `%s`\n- After: `%s` at `%s`\n- Model: `%s`\n",
		harness, before, a.pins.Harnesses[harness], after, b.pins.Harnesses[harness], b.pins.Model)

	// Anything but the harness that moved makes the difference mean something else.
	var warn []string
	if a.pins.Model != b.pins.Model {
		warn = append(warn, fmt.Sprintf("different models: %s and %s", a.pins.Model, b.pins.Model))
	}
	if a.pins.ModelDigest != b.pins.ModelDigest {
		warn = append(warn, fmt.Sprintf("different model server or upstream: %s and %s", a.pins.ModelDigest, b.pins.ModelDigest))
	}
	var changed []string
	for _, task := range shared {
		if a.pins.Images[task] != b.pins.Images[task] {
			changed = append(changed, task)
		}
	}
	if len(changed) > 0 {
		warn = append(warn, "the task's image changed: "+strings.Join(changed, ", "))
	}
	if n := len(a.runs) + len(b.runs) - 2*len(shared); n > 0 {
		warn = append(warn, fmt.Sprintf("%d tasks were scored on one side only and are left out", n))
	}
	if a.pins.Harnesses[harness] == b.pins.Harnesses[harness] {
		warn = append(warn, "both sides ran the same build, so any difference is noise")
	}
	if len(shared) < minTasksForInterval {
		warn = append(warn, fmt.Sprintf("only %d tasks: the intervals below are far narrower than the truth", len(shared)))
	}
	for _, w := range warn {
		fmt.Fprintf(&out, "- **Warning:** %s\n", w)
	}

	measures := []struct {
		name string
		of   func(*RunResult) (float64, bool)
	}{
		{"Pass rate", func(r *RunResult) (float64, bool) { return passValue(r), true }},
		{"Clean solve rate", func(r *RunResult) (float64, bool) {
			if r.Clean == nil {
				return 0, false
			}
			return boolValue(*r.Clean), true
		}},
		{"Model calls per run", func(r *RunResult) (float64, bool) { return float64(r.Usage.Calls), true }},
		{"Input tokens per run", func(r *RunResult) (float64, bool) {
			var sum *int64
			for _, n := range []*int64{r.Usage.Tokens.Uncached, r.Usage.Tokens.CacheWrite, r.Usage.Tokens.CacheRead} {
				addTo(&sum, n)
			}
			if sum == nil {
				return 0, false
			}
			return float64(*sum), true
		}},
		{"Output tokens per run", func(r *RunResult) (float64, bool) {
			if r.Usage.Tokens.Output == nil {
				return 0, false
			}
			return float64(*r.Usage.Tokens.Output), true
		}},
		{"Calls over par per run", func(r *RunResult) (float64, bool) { return float64(r.OverPar), r.Clean != nil }},
		{"Stray files per run", func(r *RunResult) (float64, bool) { return float64(len(r.Strays)), r.Clean != nil }},
		{"Tool calls that didn't complete, per run", signal(func(s *Signals) (n float64) {
			for _, t := range s.Tools {
				n += float64(t.Failed)
			}
			return n
		})},
		{"First edit accepted (runs that used edit)", func(r *RunResult) (float64, bool) {
			if !current(r) || r.Signals.Tools["edit"].Calls == 0 {
				return 0, false
			}
			return boolValue(!r.Signals.Tools["edit"].FirstFailed), true
		}},
		{"Tool call expectations held (share)", func(r *RunResult) (float64, bool) {
			if !current(r) || len(r.Signals.Checks) == 0 {
				return 0, false
			}
			met := 0
			for _, c := range r.Signals.Checks {
				if c.Met {
					met++
				}
			}
			return float64(met) / float64(len(r.Signals.Checks)), true
		}},
		{"Calls repeated to no purpose, per run", signal(func(s *Signals) float64 { return float64(s.Repeats) })},
		{"Missing program or sandbox hits per run", signal(func(s *Signals) float64 { return float64(s.EnvFaults) })},
		{"Billed USD per run", func(r *RunResult) (float64, bool) {
			if r.Signals == nil || r.Signals.BilledUSD == nil {
				return 0, false
			}
			return *r.Signals.BilledUSD, true
		}},
		{"Wall seconds per run", func(r *RunResult) (float64, bool) { return r.WallSec, true }},
	}
	out.WriteString("\nEach figure is the mean over tasks of the task's mean. The interval resamples tasks, so one\nthat includes 0 is not a change you can rely on.\n\n| Measure | Before | After | Change (95% CI over tasks) |\n|---|---|---|---|\n")
	for _, m := range measures {
		var diffs [][]float64
		var sumA, sumB float64
		for _, task := range shared {
			x, okA := meanOf(a.runs[task], m.of)
			y, okB := meanOf(b.runs[task], m.of)
			if okA && okB {
				sumA, sumB = sumA+x, sumB+y
				diffs = append(diffs, []float64{y - x})
			}
		}
		if len(diffs) == 0 {
			fmt.Fprintf(&out, "| %s | unknown | unknown | unknown |\n", m.name)
			continue
		}
		n := float64(len(diffs))
		ci := clusterBootstrap("compare/"+m.name, diffs)
		fmt.Fprintf(&out, "| %s | %.4g | %.4g | %+.4g (%+.4g to %+.4g) |\n", m.name, sumA/n, sumB/n, (sumB-sumA)/n, ci.Low, ci.High)
	}

	rejectedMarkdown(&out, shared, a, b)
	out.WriteString("\n## Tasks\n\n| Task | Passed before | Passed after | Calls before | Calls after |\n|---|---|---|---|---|\n")
	passed := func(rs []*RunResult) string {
		n := len(slices.DeleteFunc(slices.Clone(rs), func(r *RunResult) bool { return r.Status != StatusPassed }))
		return fmt.Sprintf("%d/%d", n, len(rs))
	}
	calls := func(r *RunResult) (float64, bool) { return float64(r.Usage.Calls), true }
	for _, task := range shared {
		x, _ := meanOf(a.runs[task], calls)
		y, _ := meanOf(b.runs[task], calls)
		fmt.Fprintf(&out, "| %s | %s | %s | %.1f | %.1f |\n", task, passed(a.runs[task]), passed(b.runs[task]), x, y)
	}
	return out.String(), nil
}

// rejectedMarkdown counts both sides' rejected calls by cause: a change can move
// failures from one cause to another and leave their number where it was.
func rejectedMarkdown(out *strings.Builder, tasks []string, a, b campaignSide) {
	var sides [2]map[string]int
	for i, side := range []campaignSide{a, b} {
		sides[i] = map[string]int{}
		for _, task := range tasks {
			for _, r := range side.runs[task] {
				if current(r) {
					for k, n := range r.Signals.Rejected {
						sides[i][k] += n
					}
				}
			}
		}
	}
	all := map[string]int{}
	for _, m := range sides {
		for k := range m {
			all[k] = 0
		}
	}
	if len(all) == 0 {
		return
	}
	out.WriteString("\n## Rejected calls by cause\n\n| Tool and error | Before | After |\n|---|---|---|\n")
	for _, k := range sortedKeys(all) {
		fmt.Fprintf(out, "| %s | %d | %d |\n", oneLine(k, 60), sides[0][k], sides[1][k])
	}
}

// current is that a run's signals were counted the way this build counts them.
func current(r *RunResult) bool { return r.Signals != nil && r.Signals.Version == signalsVersion }

func boolValue(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}

func signal(of func(*Signals) float64) func(*RunResult) (float64, bool) {
	return func(r *RunResult) (float64, bool) {
		if !current(r) {
			return 0, false
		}
		return of(r.Signals), true
	}
}

// meanOf is the mean over the runs that have the figure.
func meanOf(runs []*RunResult, of func(*RunResult) (float64, bool)) (float64, bool) {
	sum, n := 0.0, 0
	for _, r := range runs {
		if v, ok := of(r); ok {
			sum, n = sum+v, n+1
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}
