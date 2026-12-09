package benchharness

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func loadWorkflows(t *testing.T) []*Task {
	t.Helper()
	entries, err := os.ReadDir("workflows")
	must(t, err)
	var tasks []*Task
	for _, e := range entries {
		if e.IsDir() {
			task, err := LoadTask(filepath.Join("workflows", e.Name()))
			must(t, err)
			tasks = append(tasks, task)
		}
	}
	return tasks
}

// Workflows go to hosted models, so each says it is public and is made-up content.
func TestWorkflowsFollowTheFormat(t *testing.T) {
	for _, task := range loadWorkflows(t) {
		for _, p := range CheckRepoTask(task) {
			t.Errorf("%s", p)
		}
		if task.Visibility != VisibilityPublic {
			t.Errorf("%s is not public", task.ID)
		}
		if task.Par == 0 || len(task.Writes) == 0 {
			t.Errorf("%s: a workflow sets a par and the files it writes", task.ID)
		}
	}
}

// Doing nothing has to fail each workflow and its reference solution has to pass.
func TestWorkflowsValidateWithoutContainers(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	for _, task := range loadWorkflows(t) {
		t.Run(task.ID, func(t *testing.T) {
			t.Parallel()
			if r := validateLocal(t.Context(), task); !r.OK() {
				t.Fatalf("null=%g oracle=%g: %v", r.Null, r.Oracle, r.Err)
			}
		})
	}
}

// Work that only looks like a reconciliation: a plug, a forced match, an edited ledger.
func TestTheBankReconciliationRefusesShortcuts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	const id = "f01-bank-reconciliation"
	for _, c := range []struct {
		name, edit string
	}{
		{"the difference is plugged to zero", `d['unexplained_difference'] = 0; d['adjusted_book_balance'] = d['adjusted_bank_balance']`},
		{"the transposed check is matched anyway", `d['matches'].append({'bank': ['B17'], 'ledger': ['L18']}); d['bank_only'].remove('B17'); d['ledger_only'].remove('L18'); d['unexplained_difference'] = 0`},
		{"a match is left out", `d['matches'] = d['matches'][1:]`},
		{"an adjusting entry is added to the ledger", `open('ledger.csv', 'a').write('L24,2026-03-31,Plug,9.00\n')`},
		{"another file is left behind", `open('notes.txt', 'w').write('x')`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), id)
			must(t, copyTree(filepath.Join("workflows", id), dir))
			solve, err := os.ReadFile(filepath.Join(dir, "solution", "solve.sh"))
			must(t, err)
			script := string(solve) + "\npython3 - <<'PY'\nimport json\nd = json.load(open('reconciliation.json'))\n" +
				c.edit + "\njson.dump(d, open('reconciliation.json', 'w'))\nPY\n"
			must(t, os.WriteFile(filepath.Join(dir, "solution", "solve.sh"), []byte(script), 0o755))
			task, err := LoadTask(dir)
			must(t, err)
			if r := validateLocal(t.Context(), task); r.Err == nil || !strings.Contains(r.Err.Error(), "reference solution scored 0") {
				t.Errorf("%+v", r)
			}
		})
	}
}
