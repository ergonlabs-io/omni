package benchharness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func scoredRuns(harnesses []string, tasks int, reps int, pass func(h string, task, rep int) bool) []*RunResult {
	var runs []*RunResult
	for _, h := range harnesses {
		for k := 0; k < tasks; k++ {
			for rep := 1; rep <= reps; rep++ {
				r := &RunResult{Task: "task-" + string(rune('a'+k)), Harness: h, Replicate: rep, Attempt: 1, Status: StatusFailed}
				if pass(h, k, rep) {
					r.Status, r.Reward = StatusPassed, 1
				}
				runs = append(runs, r)
			}
		}
	}
	return runs
}

func notesOf(r *Report) string { return strings.Join(r.Caveats, "\n") }

func TestReportSaysNoHarnessWasTunedOnHeldOutAndChecksTheHistory(t *testing.T) {
	runs := scoredRuns([]string{"a", "b"}, 4, 5, func(h string, task, rep int) bool { return h == "a" || task < 2 })
	ctx := ReportContext{Set: SetHeldOut, Model: "qwen3:4b", N: 5, HeldOut: []string{"task-a", "task-b"}}

	t.Run("no history is said, not assumed clean", func(t *testing.T) {
		got := notesOf(BuildReport(ctx, runs))
		for _, w := range []string{"No harness was tuned on the held-out tasks", "2 tasks are held out (task-a, task-b)", "WARNING: no run history was given"} {
			if !strings.Contains(got, w) {
				t.Errorf("lacks %q:\n%s", w, got)
			}
		}
	})
	t.Run("a clean history clears it, with its limit", func(t *testing.T) {
		c := ctx
		c.HistoryGiven = true
		c.History = []HistoryEntry{{Campaign: "d1", Set: SetTuning, Purpose: PurposeDev, Tasks: []string{"task-x"}},
			{Campaign: "m1", Set: SetHeldOut, Purpose: PurposeMeasure, Tasks: []string{"task-a"}}}
		got := notesOf(BuildReport(c, runs))
		if !strings.Contains(got, "no held-out task was in a dev run") || strings.Contains(got, "WARNING") {
			t.Errorf("clean history:\n%s", got)
		}
		if !strings.Contains(got, "a run made without recording is invisible") {
			t.Error("the check's limit isn't stated")
		}
	})
	t.Run("a dev run on a held-out task warns, naming it", func(t *testing.T) {
		c := ctx
		c.HistoryGiven = true
		c.History = []HistoryEntry{{Campaign: "oops", Date: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Set: SetFixture, Purpose: PurposeDev, Tasks: []string{"task-c", "task-b"}}}
		got := notesOf(BuildReport(c, runs))
		for _, w := range []string{`WARNING: campaign "oops"`, "included held-out task-b", "can't be called held out"} {
			if !strings.Contains(got, w) {
				t.Errorf("lacks %q:\n%s", w, got)
			}
		}
	})
	t.Run("nothing recorded as held out says so", func(t *testing.T) {
		got := notesOf(BuildReport(ReportContext{Set: SetTuning, N: 5}, runs))
		if !strings.Contains(got, "nothing here can be called untuned") {
			t.Errorf("\n%s", got)
		}
	})
}

func TestReportStatesWhatTheSampleCanAndCantProve(t *testing.T) {
	runs := scoredRuns([]string{"a", "b"}, 4, 5, func(h string, task, rep int) bool { return h == "a" || task < 2 })
	got := notesOf(BuildReport(ReportContext{Set: SetTuning, Model: "qwen3:4b", N: 5}, runs))
	for _, w := range []string{
		"The sample is 4 tasks with 5 runs of each",
		"not independent",
		"lower bound",
		"could not reach p<0.05", // 4 tasks can't separate by a sign test
		"widest paired pass-rate interval",
		"can't show how they rank on other tasks",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("lacks %q:\n%s", w, got)
		}
	}
	// With enough tasks a sign test can separate, and the note says how many must differ.
	big := scoredRuns([]string{"a", "b"}, 12, 5, func(h string, task, rep int) bool { return h == "a" })
	if got := notesOf(BuildReport(ReportContext{Set: SetTuning, N: 5}, big)); !strings.Contains(got, "at least 6 tasks differ") {
		t.Errorf("12 tasks:\n%s", got)
	}
	one := scoredRuns([]string{"a"}, 12, 5, func(string, int, int) bool { return true })
	if got := notesOf(BuildReport(ReportContext{Set: SetTuning, N: 5}, one)); !strings.Contains(got, "nothing is compared") {
		t.Errorf("one harness:\n%s", got)
	}
}

func TestHistoryFileRoundTripsAndRefusesHoles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	if err := AppendHistory(path, HistoryEntry{Campaign: "c1", Set: SetTuning, Purpose: PurposeDev, Tasks: []string{"x"}}); err != nil {
		t.Fatal(err)
	}
	if err := AppendHistory(path, HistoryEntry{Campaign: "c2", Purpose: "whatever"}); err == nil {
		t.Error("a made-up purpose was recorded")
	}
	got, err := ReadHistory(path)
	if err != nil || len(got) != 1 || got[0].Campaign != "c1" {
		t.Fatalf("%+v %v", got, err)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("{not json\n")
	f.Close()
	if _, err := ReadHistory(path); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("a torn history was accepted: %v", err)
	}
}

func TestHeldOutIDsAndTheDevRunGuard(t *testing.T) {
	m, err := LoadManifest()
	if err != nil {
		t.Fatal(err)
	}
	ids := HeldOutIDs(m, []*Task{{ID: "repo-1", Split: SplitHeldOut}, {ID: "repo-2", Split: SplitDev}})
	if len(ids) != heldOutTasks+1 || !strings.Contains(strings.Join(ids, " "), "repo-1") || strings.Contains(strings.Join(ids, " "), "repo-2") {
		t.Errorf("held out %v", ids)
	}
	if err := CheckHistoryForRun(PurposeDev, []string{"repo-1"}, ids); err == nil {
		t.Error("a dev run on a held-out task was allowed")
	}
	if err := CheckHistoryForRun(PurposeMeasure, []string{"repo-1"}, ids); err != nil {
		t.Errorf("a measuring run was refused: %v", err)
	}
	if err := CheckHistoryForRun(PurposeDev, []string{"repo-2"}, ids); err != nil {
		t.Errorf("a dev run on a dev task: %v", err)
	}
}
