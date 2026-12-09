package benchharness

import (
	"crypto/sha256"
	"io/fs"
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
	if len(tasks) != 40 {
		t.Fatalf("%d drills", len(tasks))
	}
	for _, task := range tasks {
		for _, p := range CheckRepoTask(task) {
			t.Errorf("%s", p)
		}
		if task.Visibility != VisibilityPublic {
			t.Errorf("%s is not public", task.ID)
		}
		if task.Category == "tool-calls" && len(task.Expect) == 0 {
			t.Errorf("%s: a tool-call drill names the calls it expects", task.ID)
		}
		if task.Par == 0 || len(task.Writes) == 0 {
			t.Errorf("%s: a drill sets a par and the files it writes", task.ID)
		}
		if task.Split == SplitHeldOut {
			held[task.Category]++
		}
	}
	for _, c := range []string{"read-search", "edit", "write-bash", "loop", "tool-calls"} {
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

// What the reference solution leaves behind is what a drill allows, so a run that
// does no more than it is never called stray.
func TestADrillAllowsWhatItsSolutionWrites(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	files := func(dir string) Snapshot {
		snap := Snapshot{}
		must(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, err := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			snap[filepath.ToSlash(rel)] = snapshotFile{sum: sha256.Sum256(data)}
			return err
		}))
		return snap
	}
	for _, task := range loadDrills(t) {
		t.Run(task.ID, func(t *testing.T) {
			dir := t.TempDir()
			must(t, copyTree(filepath.Join(task.Dir, "environment", "files"), dir))
			before := files(dir)
			solve, err := task.Oracle()
			must(t, err)
			cmd := exec.CommandContext(t.Context(), "bash", "-c", solve)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got := strays(before, files(dir), task.Writes); len(got) > 0 {
				t.Errorf("the solution writes %v, which the drill doesn't allow", got)
			}
		})
	}
}

// Wrong or faked work a verifier once passed, and sound answers it once refused.
func TestDrillVerifiersTellWorkFromItsImitation(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 isn't on PATH")
	}
	for _, c := range []struct {
		task, name, solve string
		passes            bool
	}{
		{"c08-bash-background", "token read from the source", "grep -o 'token [0-9a-f]*' slow.py | head -1 > answer.txt", false},
		{"l07-read-the-errors", "result written by hand", "echo 'deployed to staging for REL-2291' > deployed.txt", false},
		{"w03-fix-build-script", "script that prints the old answer", "printf '#!/bin/bash\\nmkdir -p out\\nprintf \"alice\\\\nbob\\\\ncarol\\\\n\" > out/result.txt\\n' > build.sh", false},
		{"e07-add-method", "module that exits", "echo 'import sys; sys.exit(0)' > inventory.py", false},
		{"l04-fix-until-green", "module that exits", "echo 'import os; os._exit(0)' > mathx.py", false},
		{"w02-write-json", "numbers for booleans and floats", "python3 -c \"import json; d={'name':'release-bot','version':'2.1.0','enabled':1,'owner':None,'rules':[{'match':r'^v\\\\d+\\\\.\\\\d+$','label':'a \\\"stable\\\" tag'},{'match':'.*','label':'other'}],'limits':{'per_hour':30.0,'burst':5}}; json.dump(d, open('bot.json','w'))\"", false},
		{"c11-mcp-list-tools", "answer right but a file deleted", "printf 'schedule_create\\nschedule_delete\\nschedule_list\\nschedule_pause\\n' > answer.txt; command rm -f README.md", false},
		{"l02-ordered-steps", "version raised before the first stamp", "mkdir -p build; echo 3.4.10 > build/VERSION; python3 stamp.py; python3 stamp.py; echo 'release 3.4.10' > build/notes.txt; echo 3.4.10 >> HISTORY; touch build/done", false},
		{"c03-search-glob", "paths with ./", "printf './conf/beta.yaml\\n./conf/delta.yaml\\n' > answer.txt", true},
		{"r04-find-definition", "path with ./", "echo ./shop/pricing/rules.py > answer.txt", true},
		{"l03-value-not-there", "lower case", "echo missing > answer.txt", true},
		{"r01-config-value", "figure with its unit", "echo '45 seconds' > answer.txt", true},
		{"w07-top-addresses", "trailing spaces", "printf '10.0.0.7 \\n10.0.0.12 \\n10.0.0.3\\n' > top.txt", true},
	} {
		t.Run(c.task+"/"+c.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), c.task)
			must(t, copyTree(filepath.Join("drills", c.task), dir))
			must(t, os.WriteFile(filepath.Join(dir, "solution", "solve.sh"), []byte("#!/bin/bash\nset -e\n"+c.solve+"\n"), 0o755))
			task, err := LoadTask(dir)
			must(t, err)
			r := validateLocal(t.Context(), task)
			if r.Null != 0 || r.Oracle < 0 || (r.Oracle == 1) != c.passes {
				t.Errorf("scored %g, want pass %v: %v", r.Oracle, c.passes, r.Err)
			}
		})
	}
}
