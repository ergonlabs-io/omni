package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
)

const fixtures = "../../internal/benchharness/testdata/tasks"

// These runs are refused before anything is built or asked, so they need no
// Docker, no model and no key.
func TestRunRefusesBeforeDoingAnything(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"a hosted free model on private tasks", []string{"--model-class", "hosted-free", "--model-url", "https://models.invalid"},
			[]string{"hosted free model", "public tasks only"}},
		{"a hosted model marked local", []string{"--model-class", "local", "--model-url", "https://models.invalid"},
			[]string{"needs a loopback model URL"}},
		{"a paid model on a routine run", []string{"--model-url", "https://models.invalid"},
			[]string{"not marked free", "--milestone"}},
		{"a paid run with no cap", []string{"--model-url", "https://models.invalid", "--milestone", "L-11"},
			[]string{"no budget cap"}},
		{"a paid run over its cap", []string{"--model-url", "https://models.invalid", "--milestone", "L-11", "--budget-usd", "1"},
			[]string{"over the $1.00 cap"}},
		{"a held-out run with nothing held out", []string{"--set", "repo", "--held-out"}, []string{"nothing to run"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"--tasks", fixtures, "--set", "fixture", "--out", t.TempDir(), "--model", "claude-sonnet-5-5", "--harness", "omni-native"}, c.args...)
			err := runCampaign(context.Background(), args)
			if err == nil {
				t.Fatal("the run was allowed")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

func TestHeldOutRunsNeedAHistoryAndDevRunsCantUseHeldOutTasks(t *testing.T) {
	m, err := bh.LoadManifest()
	if err != nil {
		t.Fatal(err)
	}
	held := m.HeldOut[0].ID
	tasks := []*bh.Task{{ID: held}}
	if err := recordRun("", bh.SetHeldOut, "out", tasks, nil, m, nil); err == nil || !strings.Contains(err.Error(), "--history") {
		t.Errorf("held-out run with no history: %v", err)
	}
	hist := filepath.Join(t.TempDir(), "history.jsonl")
	if err := recordRun(hist, bh.SetTuning, "out", tasks, nil, m, nil); err == nil || !strings.Contains(err.Error(), "can't include held-out") {
		t.Errorf("dev run on a held-out task: %v", err)
	}
	if err := recordRun(hist, bh.SetHeldOut, "out/campaign-1", tasks, nil, m, nil); err != nil {
		t.Fatal(err)
	}
	got, err := bh.ReadHistory(hist)
	if err != nil || len(got) != 1 || got[0].Purpose != bh.PurposeMeasure || got[0].Campaign != "campaign-1" {
		t.Errorf("history %+v %v", got, err)
	}
}

func TestEstimateCommandReadsADryRunJournal(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "runs.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for i, task := range []string{"a", "b", "c"} {
		run := map[string]any{"task": task, "harness": "omni-native", "replicate": 1, "attempt": 1, "status": "passed",
			"usage": map[string]any{"calls": 4, "tokens": map[string]any{"uncached": 200000 * (i + 1), "cache_read": 0, "cache_write": 0, "output": 20000}}}
		_ = json.NewEncoder(f).Encode(run)
	}
	f.Close()

	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	err = runEstimate(context.Background(), []string{"--dry-run", dir, "--model", "claude-sonnet-5-5", "--campaign-tasks", "30", "--n", "5"})
	w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Cost projection for 30 tasks x 5 replicates on claude-sonnet-5-5", "omni-native", "ceiling", "No call was made"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if err := runEstimate(context.Background(), []string{"--dry-run", dir, "--model", "no-such-model"}); err == nil {
		t.Error("an unpriced model was projected")
	}
}

func TestNoContainerValidationRefusesTasksOutsideTheRepo(t *testing.T) {
	// Fixture tasks are valid Harbor tasks but not repo tasks, so they would be
	// run unsandboxed on this machine if the location weren't checked.
	t.Chdir("../..") // the repository root, where omni-bench is run from
	err := validateLocal(context.Background(), "internal/benchharness/testdata/tasks", "")
	if err == nil || !strings.Contains(err.Error(), "use `validate` without --no-container") {
		t.Errorf("tasks outside repotasks: %v", err)
	}
	if err := validateLocal(context.Background(), "internal/benchharness/repotasks", ""); err != nil {
		t.Errorf("the repo's own tasks: %v", err)
	}
}

func TestRepoRootIsFoundByGoModAndNeverGuessed(t *testing.T) {
	t.Chdir("../../internal/benchharness")
	root, err := repoRoot()
	if err != nil || !strings.HasSuffix(filepath.ToSlash(root), "/") && filepath.Base(root) == "benchharness" {
		t.Errorf("from a subdirectory: %q %v", root, err)
	}
	t.Chdir(t.TempDir())
	if root, err := repoRoot(); err == nil {
		t.Errorf("found %q outside any checkout", root)
	}
	// With no root, the no-container check refuses and runs nothing.
	if err := validateLocal(context.Background(), ".", ""); err == nil {
		t.Error("validate --no-container ran with no repository root")
	}
}
