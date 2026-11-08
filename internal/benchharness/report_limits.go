package benchharness

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/eval"
)

// heldOutNotes says which tasks are held out and whether the history clears them.
// With no history it says that it can't, rather than saying nothing: the absence
// of a record is not a record of absence.
func heldOutNotes(c ReportContext) []string {
	if len(c.HeldOut) == 0 {
		return []string{"No held-out tasks are recorded for this report, so nothing here can be called untuned."}
	}
	notes := []string{fmt.Sprintf("No harness was tuned on the held-out tasks. %d tasks are held out (%s). A harness may be changed on the tuning or dev tasks only, and a held-out run is asked for by name.",
		len(c.HeldOut), strings.Join(c.HeldOut, ", "))}
	if !c.HistoryGiven {
		return append(notes, "WARNING: no run history was given, so that claim could not be checked here. Pass --history to check it.")
	}
	uses := HeldOutUses(c.History, c.HeldOut)
	if len(uses) == 0 {
		return append(notes, fmt.Sprintf("Checked against the run history (%d campaigns): no held-out task was in a dev run. The history only knows what was recorded in it: a run made without recording is invisible to this check.", len(c.History)))
	}
	for _, u := range uses {
		notes = append(notes, "WARNING: "+u+". Anything fitted to what that run showed has seen held-out tasks, and this set can't be called held out.")
	}
	return notes
}

// sampleSizeNotes says what this many tasks and runs can and can't show, in the
// style of the internal/eval report, using its interval code. They are written
// from the report's own numbers and never left out.
func sampleSizeNotes(r *Report) []string {
	tasks, n := 0, 0
	for _, h := range r.Harnesses {
		tasks = max(tasks, h.Tasks)
		n = max(n, r.Context.N)
	}
	if tasks == 0 {
		return []string{"No runs were scored, so there is no result and nothing to read a sample size from."}
	}
	var out []string
	_, hi0 := eval.Wilson(0, tasks)
	lo1, _ := eval.Wilson(tasks, tasks)
	out = append(out, fmt.Sprintf("The sample is %d tasks with %d runs of each. Replicates of one task are not independent, so the pass-rate intervals are taken over the %d tasks and not the runs, and the narrower interval over runs shouldn't be quoted. Even %d of %d tasks passed has a 95%% lower bound of %.0f%%, and 0 of %d an upper bound of %.0f%%.",
		tasks, n, tasks, tasks, tasks, 100*lo1, tasks, 100*hi0))
	if len(r.Paired) == 0 {
		out = append(out, "Fewer than two harnesses were scored on the same runs, so nothing is compared: a harness's numbers stand alone, and a difference from another report could be run-to-run noise.")
	} else {
		need := 0
		for k := 1; k <= tasks; k++ {
			if eval.SignTest(k, 0) < 0.05 {
				need = k
				break
			}
		}
		if need == 0 {
			out = append(out, fmt.Sprintf("With %d tasks, even if one harness did better on every task where they differed, a sign test could not reach p<0.05. Pass rates can't be separated at this size.", tasks))
		} else {
			out = append(out, fmt.Sprintf("With %d tasks, pass rates only separate at p<0.05 by a sign test over tasks if at least %d tasks differ and all go one way.", tasks, need))
		}
		wide := 0.0
		for _, d := range r.Paired {
			wide = max(wide, (d.Interval.High-d.Interval.Low)/2)
		}
		out = append(out, fmt.Sprintf("The widest paired pass-rate interval here is about +/-%.2f. A true difference smaller than that cannot be told from noise at this size, and a result of no difference is the likeliest outcome of a real but modest one.", wide))
		if len(r.Harnesses) > 2 {
			out = append(out, fmt.Sprintf("%d harnesses give %d comparisons, each with its own 95%% interval, so one looking different by chance is likelier than 1 in 20.", len(r.Harnesses), len(r.Paired)))
		}
	}
	out = append(out, "This can show how these harnesses did on these tasks with this model. It can't show how they rank on other tasks, repositories or models, that equal pass rates mean equal harnesses, or what any of them would cost on a different model's tokens.")
	if !slices.Contains([]string{SetHeldOut, SetRepoHeldOut}, r.Context.Set) {
		out = append(out, "Time and cost depend on this machine and this model's speed on the day.")
	}
	return out
}
