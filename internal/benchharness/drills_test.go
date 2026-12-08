package benchharness

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func loadDrills(t *testing.T) []*Task {
	t.Helper()
	entries, err := os.ReadDir("drills")
	must(t, err)
	var tasks []*Task
	for _, e := range entries {
		if e.IsDir() {
			task, err := LoadTask(filepath.Join("drills", e.Name()))
			must(t, err)
			tasks = append(tasks, task)
		}
	}
	return tasks
}

// Drills go to hosted models, so each says it is public, and each category keeps
// some back from tuning.
func TestDrillsFollowTheFormat(t *testing.T) {
	held := map[string]int{}
	tasks := loadDrills(t)
	if len(tasks) != 28 {
		t.Fatalf("%d drills", len(tasks))
	}
	for _, task := range tasks {
		for _, p := range CheckRepoTask(task) {
			t.Errorf("%s", p)
		}
		if task.Visibility != VisibilityPublic {
			t.Errorf("%s is not public", task.ID)
		}
		if task.Split == SplitHeldOut {
			held[task.Category]++
		}
	}
	for _, c := range []string{"read-search", "edit", "write-bash", "loop"} {
		if held[c] != 2 {
			t.Errorf("%s: %d held out, want 2", c, held[c])
		}
	}
}

// Doing nothing has to fail each drill and its reference solution has to pass.
func TestDrillsValidateWithoutContainers(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	for _, task := range loadDrills(t) {
		t.Run(task.ID, func(t *testing.T) {
			t.Parallel()
			if r := ValidateLocal(t.Context(), task, "../.."); !r.OK() {
				t.Fatalf("null=%g oracle=%g: %v", r.Null, r.Oracle, r.Err)
			}
		})
	}
}

// A drill that allows no change to the other files has to notice one.
func TestADrillFailsOnCollateralDamage(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	dir := filepath.Join(t.TempDir(), "e03-repeated-block")
	must(t, copyTree(filepath.Join("drills", "e03-repeated-block"), dir))
	// Setting every environment's timeout is the obvious wrong edit.
	must(t, os.WriteFile(filepath.Join(dir, "solution", "solve.sh"), []byte(
		"#!/bin/bash\nsed 's/timeout_seconds: 30/timeout_seconds: 60/' environments.yml > x && mv x environments.yml\n"), 0o755))
	task, err := LoadTask(dir)
	must(t, err)
	if r := validateLocal(t.Context(), task); r.Err == nil || !strings.Contains(r.Err.Error(), "reference solution scored 0") {
		t.Errorf("%+v", r)
	}
}
