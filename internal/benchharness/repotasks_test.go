package benchharness

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const repoTasksDir = "repotasks"

func loadRepoTasks(t *testing.T) []*Task {
	t.Helper()
	entries, err := os.ReadDir(repoTasksDir)
	if err != nil {
		t.Fatal(err)
	}
	var tasks []*Task
	for _, e := range entries {
		if e.IsDir() {
			task, err := LoadTask(filepath.Join(repoTasksDir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			tasks = append(tasks, task)
		}
	}
	if len(tasks) < 2 {
		t.Fatalf("%d example repo tasks", len(tasks))
	}
	return tasks
}

func needGo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go isn't on PATH")
	}
}

func TestExampleRepoTasksFollowTheFormat(t *testing.T) {
	for _, task := range loadRepoTasks(t) {
		for _, p := range CheckRepoTask(task) {
			t.Errorf("%s", p)
		}
	}
}

// Runs the tasks' own scripts in a temp directory. No Docker, no network: it is
// the check `validate --no-container` runs.
func TestExampleRepoTasksValidateWithoutContainers(t *testing.T) {
	needGo(t)
	for _, task := range loadRepoTasks(t) {
		t.Run(task.ID, func(t *testing.T) {
			r := ValidateLocal(t.Context(), task, "../..")
			if !r.OK() {
				t.Fatalf("null=%g oracle=%g: %v", r.Null, r.Oracle, r.Err)
			}
		})
	}
}

// copyTask makes a throwaway copy of an example task to break on purpose.
func copyTask(t *testing.T, id string) *Task {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	must(t, copyTree(filepath.Join(repoTasksDir, id), dir))
	task, err := LoadTask(dir)
	must(t, err)
	return task
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	must(t, err)
	_, err = f.WriteString(text)
	must(t, err)
	must(t, f.Close())
}

func problems(task *Task) string {
	var s []string
	for _, p := range CheckRepoTask(task) {
		s = append(s, p.Msg)
	}
	return strings.Join(s, "\n")
}

func TestRepoTaskCheckCatchesLeaksOfTheHiddenTests(t *testing.T) {
	const id = "fix-wilson-interval"
	cases := map[string]struct {
		breakIt func(t *testing.T, dir string)
		want    string
	}{
		"a hidden test copied into the image": {func(t *testing.T, dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "tests", "hidden_test.go.txt"))
			must(t, os.WriteFile(filepath.Join(dir, "environment", "renamed_test.go"), b, 0o644))
		}, "is a copy of tests/hidden_test.go.txt"},
		"the solution copied into the image": {func(t *testing.T, dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "solution", "solve.sh"))
			must(t, os.WriteFile(filepath.Join(dir, "environment", "notes.txt"), b, 0o644))
		}, "is a copy of solution/solve.sh"},
		"a tests directory in the build context": {func(t *testing.T, dir string) {
			must(t, os.MkdirAll(filepath.Join(dir, "environment", "tests"), 0o755))
		}, "environment/tests exists"},
		"a Dockerfile that copies the tests": {func(t *testing.T, dir string) {
			appendTo(t, filepath.Join(dir, "environment", "Dockerfile"), "COPY tests /app/tests\n")
		}, "could put the hidden tests or solution"},
		"an instruction naming the tests": {func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, "instruction.md"), []byte("Make /tests/test.sh pass."), 0o644))
		}, "points the agent at the hidden tests"},
		"visibility left unsaid": {func(t *testing.T, dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "task.toml"))
			must(t, os.WriteFile(filepath.Join(dir, "task.toml"), []byte(strings.ReplaceAll(string(b), "visibility =", "# visibility =")), 0o644))
		}, "must set visibility"},
		"tests that fetch from the network": {func(t *testing.T, dir string) {
			appendTo(t, filepath.Join(dir, "tests", "test.sh"), "curl -s https://example.com\n")
		}, "fetches something from the network"},
		"tests that never write a reward": {func(t *testing.T, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, "tests", "test.sh"), []byte("#!/bin/bash\ngo test ./...\n"), 0o755))
		}, "never writes /logs/verifier/reward.txt"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			task := copyTask(t, id)
			if got := problems(task); got != "" {
				t.Fatalf("the copy isn't clean to start with: %s", got)
			}
			c.breakIt(t, task.Dir)
			broken, err := LoadTask(task.Dir)
			must(t, err)
			if got := problems(broken); !strings.Contains(got, c.want) {
				t.Errorf("problems %q lack %q", got, c.want)
			}
		})
	}
}

func TestLocalValidationFailsATaskThatCantBeScored(t *testing.T) {
	needGo(t)
	// Tests that pass on the untouched workspace prove nothing.
	task := copyTask(t, "fix-wilson-interval")
	must(t, os.WriteFile(filepath.Join(task.Dir, "tests", "test.sh"),
		[]byte("#!/bin/bash\necho 1 > /logs/verifier/reward.txt\n"), 0o755))
	if r := validateLocal(t.Context(), task); r.OK() || r.Err == nil || !strings.Contains(r.Err.Error(), "doing nothing scored 1") {
		t.Errorf("%+v", r)
	}
	// A reference solution that doesn't solve it.
	task = copyTask(t, "fix-wilson-interval")
	must(t, os.WriteFile(filepath.Join(task.Dir, "solution", "solve.sh"), []byte("#!/bin/bash\ntrue\n"), 0o755))
	if r := validateLocal(t.Context(), task); r.OK() || r.Err == nil || !strings.Contains(r.Err.Error(), "reference solution scored 0") {
		t.Errorf("%+v", r)
	}
	// A Dockerfile this can't stage is refused and not guessed at.
	task = copyTask(t, "fix-wilson-interval")
	appendTo(t, filepath.Join(task.Dir, "environment", "Dockerfile"), "COPY --chown=1000 go.mod /app/x\n")
	if r := validateLocal(t.Context(), task); r.Err == nil || !strings.Contains(r.Err.Error(), "can be staged") {
		t.Errorf("%+v", r)
	}
}

func TestLocalValidationStaysInItsTempDir(t *testing.T) {
	needGo(t)
	// /app is rewritten to a temp workspace, so a solution that writes under it
	// doesn't touch the real /app.
	task := copyTask(t, "fix-wilson-interval")
	appendTo(t, filepath.Join(task.Dir, "solution", "solve.sh"), "echo x > /app/marker\n")
	if r := validateLocal(t.Context(), task); !r.OK() {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat("/app/marker"); err == nil {
		t.Error("the solution wrote to the real /app")
	}
}

func TestLocalValidationRefusesTasksFromOutsideTheRepoTasksDir(t *testing.T) {
	needGo(t)
	repo, err := filepath.Abs("../..")
	must(t, err)
	// A copy in a temp directory, as a downloaded task would be.
	outside := copyTask(t, "fix-wilson-interval")
	if r := ValidateLocal(t.Context(), outside, repo); r.Err == nil || !strings.Contains(r.Err.Error(), "use `validate` without --no-container") {
		t.Errorf("a task outside the repo ran: %+v", r)
	}
	// The repotasks directory itself is not a task.
	if err := CheckLocalAllowed(repo, RepoTasksPath(repo)); err == nil {
		t.Error("the repotasks directory itself was allowed")
	}
	// A symlink to an outside task, placed inside repotasks, resolves outside.
	link := filepath.Join(RepoTasksPath(repo), "zz-link-test")
	if err := os.Symlink(outside.Dir, link); err != nil {
		t.Skip("can't make a symlink here")
	}
	defer os.Remove(link)
	if err := CheckLocalAllowed(repo, link); err == nil {
		t.Error("a task directory symlinked out of repotasks was allowed")
	}
	// An allowed task holding a symlink that leads out is refused too.
	secret := filepath.Join(t.TempDir(), "secret.txt")
	must(t, os.WriteFile(secret, []byte("x"), 0o644))
	inner := filepath.Join(RepoTasksPath(repo), "fix-wilson-interval", "environment", "zz-escape")
	if err := os.Symlink(secret, inner); err != nil {
		t.Skip("can't make a symlink here")
	}
	defer os.Remove(inner)
	if err := CheckLocalAllowed(repo, filepath.Join(RepoTasksPath(repo), "fix-wilson-interval")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("a symlink out of the task was allowed: %v", err)
	}
}
