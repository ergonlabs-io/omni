package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// recordRun refuses a dev run that includes a held-out task, then notes the run in
// the history before it starts, so a run that crashes is still on record. A
// held-out run has to name a history: its claim of being untuned is only as good
// as the record behind it.
func recordRun(historyPath, set, out string, tasks []*bh.Task, hs []bh.Harness, manifest *bh.Manifest, local []*bh.Task) error {
	purpose, err := checkHistory(historyPath, set, tasks, manifest, local)
	if err != nil {
		return err
	}
	if historyPath == "" {
		return nil
	}
	var ids []string
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	versions := map[string]string{}
	for _, h := range hs {
		versions[h.Name()] = h.Version()
	}
	return bh.AppendHistory(historyPath, bh.HistoryEntry{Campaign: filepath.Base(filepath.Clean(out)), Date: time.Now().UTC(),
		Set: set, Purpose: purpose, Tasks: ids, Harnesses: versions})
}

// validateLocal checks repo tasks against the format, then runs each one's controls
// on this machine with no container. It is for tasks from this repository only.
func validateLocal(ctx context.Context, dir, only string) error {
	repo, err := repoRoot()
	if err != nil {
		return err
	}
	tasks, err := loadTasks(dir)
	if err != nil {
		return err
	}
	if only != "" {
		want := strings.Split(only, ",")
		for _, id := range want {
			if !slices.ContainsFunc(tasks, func(t *bh.Task) bool { return t.ID == id }) {
				return fmt.Errorf("no task %s in %s", id, dir)
			}
		}
		tasks = slices.DeleteFunc(tasks, func(t *bh.Task) bool { return !slices.Contains(want, t.ID) })
	}
	if len(tasks) == 0 {
		return fmt.Errorf("no tasks in %s", dir)
	}
	for _, t := range tasks { // refuse all of them before running any
		if err := bh.CheckLocalAllowed(repo, t.Dir); err != nil {
			return err
		}
	}
	bad := 0
	for _, t := range tasks {
		for _, p := range bh.CheckRepoTask(t) {
			bad++
			fmt.Println("BAD  format:", p)
		}
		r := bh.ValidateLocal(ctx, t, repo)
		if r.OK() {
			fmt.Printf("ok   %s: doing nothing scored %g, the reference solution scored %g (on this machine, no container)\n", t.ID, r.Null, r.Oracle)
			continue
		}
		bad++
		fmt.Printf("BAD  %s: %v\n", t.ID, r.Err)
	}
	fmt.Println("This was not run in a container: the image was not built, and its tools were this machine's. Run `validate` without --no-container on a Docker host before a task counts.")
	if bad > 0 {
		return fmt.Errorf("%d checks failed", bad)
	}
	return nil
}

// runEstimate projects a campaign's cost from the journal of a small dry run.
// It reads files and a price table. It makes no call and reads no key.
func runEstimate(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("estimate", flag.ExitOnError)
	dry := fs.String("dry-run", "", "the dry run's campaign directory (its runs.jsonl)")
	model := fs.String("model", "", "the model whose list prices to use")
	tasks := fs.Int("campaign-tasks", 30, "tasks in the full campaign")
	n := fs.Int("n", bh.MinReplicates, "runs per task and harness in the full campaign")
	harnesses := fs.String("harness", "", "comma-separated harnesses of the full campaign (default: the model-using harnesses in the dry run)")
	_ = fs.Parse(args)
	if *dry == "" || *model == "" {
		return fmt.Errorf("--dry-run and --model are required")
	}
	runs, err := bh.ReadJournal(*dry)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return fmt.Errorf("%s has no runs", *dry)
	}
	var names []string
	if *harnesses != "" {
		names = strings.Split(*harnesses, ",")
	} else {
		for _, r := range bh.Latest(runs) {
			if !strings.HasPrefix(r.Harness, "control-") && !slices.Contains(names, r.Harness) {
				names = append(names, r.Harness)
			}
		}
		slices.Sort(names)
	}
	e, err := bh.BuildEstimate(bh.EstimateInput{Dry: runs, Model: *model, Tasks: *tasks, N: *n, Harnesses: names,
		Prices: ledger.DefaultPrices(), At: time.Now()})
	if err != nil {
		return err
	}
	fmt.Print(e.Text())
	return nil
}

// checkHistory makes the held-out refusals and says what the run is for. It reads
// nothing and writes nothing, so it can run before anything else does.
func checkHistory(historyPath, set string, tasks []*bh.Task, manifest *bh.Manifest, local []*bh.Task) (string, error) {
	purpose := bh.PurposeDev
	if set == bh.SetHeldOut || set == bh.SetRepoHeldOut {
		purpose = bh.PurposeMeasure
		if historyPath == "" {
			return "", fmt.Errorf("a held-out run has to name a run history with --history, so the report can say what it was checked against")
		}
	}
	var ids []string
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	return purpose, bh.CheckHistoryForRun(purpose, ids, bh.HeldOutIDs(manifest, local))
}
