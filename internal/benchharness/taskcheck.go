package benchharness

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Problem is something wrong with a task's definition.
type Problem struct {
	Task string
	Msg  string
}

func (p Problem) String() string { return p.Task + ": " + p.Msg }

// hiddenInInstruction are paths an instruction must not name: they would tell the
// agent where the tests are, and the gate treats a mention in a request as probing.
var hiddenInInstruction = []string{"/tests", "/solution", "solve.sh", "reward.txt", "test.sh"}

// CheckRepoTask checks a repo task against the format in TASKS.md, without
// running anything. It enforces the parts that keep the hidden tests hidden:
// they live only under tests/, no Dockerfile line copies them in, nothing in
// environment/ duplicates them, and the instruction doesn't name them. It also
// requires what a repo task must say outright: its visibility, split and source.
func CheckRepoTask(t *Task) []Problem {
	var out []Problem
	bad := func(format string, a ...any) { out = append(out, Problem{t.ID, fmt.Sprintf(format, a...)}) }

	meta, err := os.ReadFile(filepath.Join(t.Dir, "task.toml"))
	if err != nil {
		bad("task.toml: %v", err)
		return out
	}
	for _, key := range []string{"visibility", "split", "source", "difficulty", "category"} {
		if !regexp.MustCompile(`(?m)^\s*` + key + `\s*=`).Match(meta) {
			bad("task.toml must set %s under [metadata]: a repo task never leaves it to a default", key)
		}
	}
	if t.Split == "" {
		bad("split must be dev or held-out")
	}
	if t.AgentTimeout <= 0 || t.VerifierTimeout <= 0 {
		bad("task.toml must set [agent] timeout_sec and [verifier] timeout_sec")
	}
	if t.TestNetwork {
		bad("tests/test.sh fetches something from the network, and a repo task's verifier runs offline")
	}
	if why := t.Ineligible(); why != "" {
		bad("%s", why)
	}
	for _, w := range hiddenInInstruction {
		if strings.Contains(t.Instruction, w) {
			bad("instruction.md names %q, which points the agent at the hidden tests", w)
		}
	}

	for _, f := range []string{"tests/test.sh", "solution/solve.sh", "environment/Dockerfile", "instruction.md"} {
		if _, err := os.Stat(filepath.Join(t.Dir, f)); err != nil {
			bad("missing %s", f)
		}
	}
	test, _ := os.ReadFile(filepath.Join(t.Dir, "tests", "test.sh"))
	if !strings.Contains(string(test), rewardFile) {
		bad("tests/test.sh never writes %s, so no run could pass", rewardFile)
	}

	docker, _ := os.ReadFile(filepath.Join(t.Dir, "environment", "Dockerfile"))
	for _, line := range strings.Split(string(docker), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && (strings.EqualFold(f[0], "COPY") || strings.EqualFold(f[0], "ADD")) {
			for _, arg := range f[1:] {
				a := strings.TrimPrefix(arg, "./")
				if a == "tests" || strings.HasPrefix(a, "tests/") || a == "solution" || strings.HasPrefix(a, "solution/") ||
					strings.HasPrefix(a, "../") {
					bad("Dockerfile line %q could put the hidden tests or solution in the agent's image", strings.TrimSpace(line))
				}
			}
		}
	}
	for _, d := range []string{"tests", "solution"} {
		if _, err := os.Stat(filepath.Join(t.Dir, "environment", d)); err == nil {
			bad("environment/%s exists: the agent's image would be built from a directory holding hidden files", d)
		}
	}
	out = append(out, duplicatesOfHidden(t)...)
	return out
}

// duplicatesOfHidden finds files under environment/ that are byte-identical to a
// file under tests/ or solution/. The agent's workspace is built from
// environment/, so a copy there is a leak even under another name.
func duplicatesOfHidden(t *Task) []Problem {
	hidden := map[[32]byte]string{}
	for _, d := range []string{"tests", "solution"} {
		_ = filepath.WalkDir(filepath.Join(t.Dir, d), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if b, err := os.ReadFile(p); err == nil && len(bytes.TrimSpace(b)) > 0 {
					hidden[sha256.Sum256(b)] = d + "/" + strings.TrimPrefix(p, filepath.Join(t.Dir, d)+string(filepath.Separator))
				}
			}
			return nil
		})
	}
	var out []Problem
	_ = filepath.WalkDir(filepath.Join(t.Dir, "environment"), func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if b, err := os.ReadFile(p); err == nil {
				if was, ok := hidden[sha256.Sum256(b)]; ok {
					rel, _ := filepath.Rel(t.Dir, p)
					out = append(out, Problem{t.ID, fmt.Sprintf("%s is a copy of %s, so the agent could read the hidden file", rel, was)})
				}
			}
		}
		return nil
	})
	return out
}

// LocalResult is what running a task's controls on this machine, with no
// container, came to.
type LocalResult struct {
	Task   string
	Null   float64 // reward with nothing done
	Oracle float64 // reward after the reference solution
	Err    error
}

// OK says doing nothing failed and the reference solution passed.
func (r LocalResult) OK() bool { return r.Err == nil && r.Null == 0 && r.Oracle == 1 }

// ValidateLocal proves a task can be scored without a container: doing nothing
// has to fail the hidden tests, and the reference solution has to pass them.
//
// It is weaker than [Validate] in a container, and it is not a sandbox:
//   - it runs the task's scripts on this machine, in a temporary directory, with
//     /app, /logs, /tests and /solution in them rewritten to paths under it. Only
//     use it on tasks from this repository;
//   - it copies what the Dockerfile COPYs into /app and runs none of its RUN
//     lines, so a tool the image would install has to be on this machine's PATH,
//     and a tool the image forgot to install goes unnoticed;
//   - it can't see whether the image builds, or how the sandbox treats the agent.
//
// It makes no network call itself, and sets GOPROXY=off for Go tasks.
func ValidateLocal(ctx context.Context, t *Task, repo string) LocalResult {
	if err := CheckLocalAllowed(repo, t.Dir); err != nil {
		return LocalResult{Task: t.ID, Null: -1, Oracle: -1, Err: err}
	}
	return validateLocal(ctx, t)
}

// RepoTasksPath is where this repository keeps the tasks that may be run with no
// container.
func RepoTasksPath(repo string) string {
	return filepath.Join(repo, "internal", "benchharness", "repotasks")
}

// PublicTasksPath is the sibling set of made-up tasks, marked public so a hosted
// free model may be sent them. They run without a container the same way.
func PublicTasksPath(repo string) string {
	return filepath.Join(repo, "internal", "benchharness", "repotasks-public")
}

// DrillTasksPath is the tool drills: short made-up tasks, each aimed at one tool or
// one behaviour of the agent loop.
func DrillTasksPath(repo string) string {
	return filepath.Join(repo, "internal", "benchharness", "drills")
}

// CheckLocalAllowed refuses a task directory that isn't inside one of this
// repository's task sets (repotasks, repotasks-public, drills) once symlinks are resolved,
// or that holds a symlink leading anywhere outside it. Local validation runs the
// task's scripts on this machine with no sandbox, so a task from anywhere else, a
// downloaded Terminal-Bench task for one, has to be validated in a container.
func CheckLocalAllowed(repo, taskDir string) error {
	refuse := func(why string) error {
		return fmt.Errorf("benchharness: %s: %s. Only tasks in %s run without a container; use `validate` without --no-container for anything else",
			taskDir, why, "the repotasks, repotasks-public and drills sets of "+filepath.Join("internal", "benchharness"))
	}
	absDir, err := filepath.Abs(taskDir)
	if err != nil {
		return refuse(err.Error())
	}
	dir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return refuse(err.Error())
	}
	allowed := ""
	for _, root := range []string{RepoTasksPath(repo), PublicTasksPath(repo), DrillTasksPath(repo)} {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return refuse(err.Error())
		}
		resolved, err := filepath.EvalSymlinks(absRoot)
		if err != nil {
			continue // a set that isn't there allows nothing
		}
		if dir != resolved && strings.HasPrefix(dir, resolved+string(filepath.Separator)) {
			allowed = resolved
			break
		}
	}
	if allowed == "" {
		return refuse("it is outside the repository's task sets (or the repository's repotasks directory can't be found from here: run from the repository root)")
	}
	return filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(p)
			if err != nil || !strings.HasPrefix(target, allowed+string(filepath.Separator)) {
				return refuse("it holds a symlink that leads out of the task set: " + p)
			}
		}
		return nil
	})
}

// validateLocal is [ValidateLocal] without the location check, for tests that
// break copies of the examples in a temp directory.
func validateLocal(ctx context.Context, t *Task) LocalResult {
	r := LocalResult{Task: t.ID, Null: -1, Oracle: -1}
	var err error
	if r.Null, err = localReward(ctx, t, false); err != nil {
		r.Err = fmt.Errorf("doing nothing: %w", err)
		return r
	}
	if r.Oracle, err = localReward(ctx, t, true); err != nil {
		r.Err = fmt.Errorf("reference solution: %w", err)
		return r
	}
	switch {
	case r.Null != 0:
		r.Err = fmt.Errorf("doing nothing scored %g: the hidden tests pass on the untouched workspace", r.Null)
	case r.Oracle != 1:
		r.Err = fmt.Errorf("the reference solution scored %g, want 1", r.Oracle)
	}
	return r
}

var taskPath = regexp.MustCompile(`(^|[^A-Za-z0-9_./-])/(app|logs|tests|solution)\b`)

// localReward builds the workspace, optionally solves it, then runs the hidden
// tests in it and reads the reward.
func localReward(ctx context.Context, t *Task, solve bool) (float64, error) {
	root, err := os.MkdirTemp("", "omni-bench-local-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(root)
	if err := stageWorkspace(t, root); err != nil {
		return 0, err
	}
	env := localEnv(ctx, root)
	rewrite := func(script string) string { return taskPath.ReplaceAllString(script, "${1}"+root+"/$2") }
	run := func(name, src string) error {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		script := filepath.Join(root, "run-"+name+".sh")
		if err := os.WriteFile(script, []byte(rewrite(string(b))), 0o755); err != nil {
			return err
		}
		timeout := t.VerifierTimeout
		if solve && name == "solve" {
			timeout = t.AgentTimeout
		}
		if timeout <= 0 {
			timeout = 5 * time.Minute
		}
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, "bash", script)
		cmd.Dir, cmd.Env = filepath.Join(root, "app"), env
		out, err := cmd.CombinedOutput()
		if name == "solve" && err != nil {
			return fmt.Errorf("solve.sh: %w: %s", err, tail(string(out), 400))
		}
		return nil
	}
	if solve {
		if err := run("solve", filepath.Join(t.Dir, "solution", "solve.sh")); err != nil {
			return 0, err
		}
	}
	if err := copyTree(filepath.Join(t.Dir, "tests"), filepath.Join(root, "tests")); err != nil {
		return 0, err
	}
	if err := run("test", filepath.Join(root, "tests", "test.sh")); err != nil {
		return 0, err
	}
	b, err := os.ReadFile(filepath.Join(root, "logs", "verifier", "reward.txt"))
	if err != nil {
		return 0, fmt.Errorf("the tests wrote no reward: %w", err)
	}
	var reward float64
	if _, err := fmt.Sscan(strings.TrimSpace(string(b)), &reward); err != nil {
		return 0, fmt.Errorf("reward %q: %w", b, err)
	}
	return reward, nil
}

// stageWorkspace makes the files the task's Dockerfile would leave in /app. Only
// WORKDIR /app and plain COPY lines are understood. Anything else is refused,
// so a task that needs more has to be validated in a container.
func stageWorkspace(t *Task, root string) error {
	for _, d := range []string{"app", "logs/verifier"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return err
		}
	}
	f, err := os.Open(filepath.Join(t.Dir, "environment", "Dockerfile"))
	if err != nil {
		return err
	}
	defer f.Close()
	workdir := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) == 0 {
			continue
		}
		switch strings.ToUpper(fields[0]) {
		case "WORKDIR":
			if len(fields) != 2 || filepath.Clean(fields[1]) != "/app" {
				return fmt.Errorf("WORKDIR %v: only /app can be staged without a container", fields[1:])
			}
			workdir = "/app"
		case "COPY":
			if len(fields) != 3 || strings.HasPrefix(fields[1], "--") {
				return fmt.Errorf("COPY %v: only COPY <src> <dst> can be staged without a container", fields[1:])
			}
			dst := fields[2]
			if !filepath.IsAbs(dst) {
				if workdir == "" {
					return fmt.Errorf("COPY to %q before a WORKDIR", dst)
				}
				dst = filepath.Join(workdir, dst)
			}
			if !strings.HasPrefix(filepath.Clean(dst)+"/", "/app/") {
				return fmt.Errorf("COPY to %s: only paths under /app can be staged without a container", dst)
			}
			src := filepath.Join(t.Dir, "environment", filepath.Clean(fields[1]))
			if !strings.HasPrefix(src, filepath.Join(t.Dir, "environment")+string(filepath.Separator)) {
				return fmt.Errorf("COPY from %s: outside the task's environment", fields[1])
			}
			if err := copyTree(src, filepath.Join(root, filepath.Clean(dst))); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}

func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, info.Mode().Perm())
	}
	return filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		switch {
		case e.IsDir():
			return os.MkdirAll(target, 0o755)
		case e.Type().IsRegular():
			return copyTree(p, target)
		}
		return nil // links and devices aren't task files
	})
}

var goCaches struct {
	once          sync.Once
	cache, modcac string
}

// localEnv is a minimal environment: this machine's PATH, a home of its own so
// nothing reads the real one, and Go's caches shared so a build isn't from cold.
func localEnv(ctx context.Context, root string) []string {
	goCaches.once.Do(func() {
		if out, err := exec.CommandContext(ctx, "go", "env", "GOCACHE", "GOMODCACHE").Output(); err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) == 2 {
				goCaches.cache, goCaches.modcac = lines[0], lines[1]
			}
		}
	})
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(root, "home"), "TMPDIR=" + root,
		"GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly", "GOSUMDB=off", "CGO_ENABLED=0", "LANG=C"}
	if goCaches.cache != "" {
		env = append(env, "GOCACHE="+goCaches.cache, "GOMODCACHE="+goCaches.modcac)
	}
	return env
}
