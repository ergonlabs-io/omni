package benchharness

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// A clean solve is a pass with nothing wasted or broken on the way: what the task
// expects of the calls held, no call was rejected or repeated to no purpose, the
// run stayed within one model call of the task's par, and it left no file the
// task didn't ask for. It sits beside the pass rate and never changes it. Only a
// task that declares a par has it.

// grade fills in a finished run's clean-solve figures.
func grade(r *RunResult, t *Task) {
	if t.Par == 0 || r.Signals == nil || r.Signals.Tools == nil {
		return
	}
	r.OverPar = max(0, r.Usage.Calls-t.Par)
	clean := r.Status == StatusPassed && len(r.Signals.Rejected) == 0 && r.Signals.Repeats == 0 &&
		r.OverPar <= 1 && len(r.Strays) == 0 &&
		!slices.ContainsFunc(r.Signals.Checks, func(c ToolCheck) bool { return !c.Met })
	r.Clean = &clean
}

// strays names the files a run added, changed or removed that none of allowed
// matches. A pattern is as [path.Match] has it, from the workspace's top.
func strays(before, after Snapshot, allowed []string) []string {
	var out []string
	stray := func(name string) {
		matches := func(p string) bool { ok, _ := path.Match(p, name); return ok }
		if !bytecode.MatchString(name) && !slices.ContainsFunc(allowed, matches) {
			out = append(out, name)
		}
	}
	for name, a := range after {
		if b, ok := before[name]; !ok || a.sum != b.sum {
			stray(name)
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			stray(name)
		}
	}
	slices.Sort(out)
	return out
}

// cleanMarkdown says how often each task was solved cleanly, and what spoiled the
// other runs.
func cleanMarkdown(b *strings.Builder, runs []*RunResult) {
	type key struct{ harness, task string }
	type tally struct{ runs, passed, clean, unmet, rejected, repeats, overPar, strays int }
	seen := map[key]*tally{}
	var order []key
	for _, r := range runs {
		if r.Clean == nil || !scored(r) {
			continue
		}
		k := key{r.Harness, r.Task}
		if seen[k] == nil {
			seen[k] = &tally{}
			order = append(order, k)
		}
		t := seen[k]
		t.runs++
		add := func(n *int, yes bool) {
			if yes {
				*n++
			}
		}
		add(&t.passed, r.Status == StatusPassed)
		add(&t.clean, *r.Clean)
		add(&t.unmet, slices.ContainsFunc(r.Signals.Checks, func(c ToolCheck) bool { return !c.Met }))
		add(&t.rejected, len(r.Signals.Rejected) > 0)
		add(&t.repeats, r.Signals.Repeats > 0)
		add(&t.overPar, r.OverPar > 1)
		add(&t.strays, len(r.Strays) > 0)
	}
	if len(order) == 0 {
		return
	}
	slices.SortStableFunc(order, func(a, z key) int { return strings.Compare(a.harness+"/"+a.task, z.harness+"/"+z.task) })
	b.WriteString("\n## Clean solves\n\nA pass with every expectation held, no rejected or pointless call, at most one model call over\npar and no stray file. The last five columns count the runs that broke each rule.\n\n")
	b.WriteString("| Task | Harness | Passed | Clean | Expectation | Rejected | Repeat | Over par | Stray file |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, k := range order {
		t := seen[k]
		fmt.Fprintf(b, "| %s | %s | %d/%d | %d/%d | %d | %d | %d | %d | %d |\n", k.task, k.harness, t.passed, t.runs, t.clean, t.runs,
			t.unmet, t.rejected, t.repeats, t.overPar, t.strays)
	}
}
