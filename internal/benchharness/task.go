// Package benchharness runs one task through different harnesses and measures
// them the same way. A task runs in a container with no network. The harness's
// only way out is a tunnel over `docker exec` to a gate on this machine, which
// sends its model calls through omni's own proxy and recorder. Tests are copied
// in only after the agent's container has stopped, and they run in a fresh one.
//
// A task is a Harbor task directory, so Terminal-Bench 2.0 tasks and our own
// repo tasks are the same thing to the runner.
package benchharness

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Paths inside a verifier container. These are Harbor's, since task scripts
// write to them by name.
const (
	testsDir    = "/tests"
	logsDir     = "/logs"
	rewardFile  = "/logs/verifier/reward.txt"
	solutionDir = "/solution"
	// shapesDir is where an answer-shape script goes in a verifier's container.
	shapesDir = "/logs/shapes"
)

// The limits of what this machine can give one task. Docker has 8 CPUs and 8 GB
// here, shared with other work.
const (
	maxTaskMemoryMB = 4096
	maxTaskCPUs     = 2
)

// Task is one benchmark task, read from its directory.
type Task struct {
	ID          string
	Dir         string
	Instruction string
	// Image is the published image. Empty means build environment/Dockerfile.
	Image           string
	CPUs            float64
	MemoryMB        int
	GPUs            int
	AgentTimeout    time.Duration
	VerifierTimeout time.Duration
	Difficulty      string
	Category        string
	// Visibility is whether the task's repository is public. Not saying is private.
	Visibility Visibility
	// Split is "dev" or "held-out" for a task that declares one, and "" otherwise.
	// Terminal-Bench tasks get theirs from the manifest instead.
	Split string
	// Source says where the task's code came from, for a repo task.
	Source string
	// TestNetwork says test.sh downloads what it needs as it runs.
	TestNetwork bool
	// Expect is what a task asks of the tool calls. See [ToolCheck].
	Expect []Expect
	// Par is the model calls a tidy solve takes, 0 for a task that sets none, and
	// Writes the files it may add or change. See clean.go.
	Par    int
	Writes []string
	// FollowUps are a task's further messages, in order, for a long session: each
	// is sent when the turn before it is over. A task gives FollowUp or FollowUps,
	// not both.
	FollowUps []string
	// FollowUp is a task's own second message, sent after its first turn and
	// before the follow-up every document task gets, for a task about a person
	// changing their request. Empty for most tasks.
	FollowUp string
	// Site is the made-up site a browser task's harness serves in the container (see
	// package quillmere), and Live the real websites a live browser task reads, by
	// host. PersonClasses are the browser step classes the scripted person says yes
	// to on them, comma-separated, empty for the default.
	Site          string
	Live          []string
	PersonClasses string
	// Setup is a command run as root in the agent's container once it has started,
	// before the harness does: what a Dockerfile can't leave, such as the mark a mail
	// client puts on a file it saved (COPY drops extended attributes).
	Setup string
	// Person is the scripted person who answers a document task's asks, nil for the
	// drive's old yes to everything. See [PersonSpec].
	Person *PersonSpec
	// Gate is what a taint-gate task says of itself, nil for any other. See [GateSpec].
	Gate *GateSpec
}

// taskFile holds the parts of task.toml the runner reads.
type taskFile struct {
	Metadata struct {
		Difficulty string `toml:"difficulty"`
		Category   string `toml:"category"`
		Visibility string `toml:"visibility"`
		Split      string `toml:"split"`
		Source     string `toml:"source"`
	} `toml:"metadata"`
	Verifier struct {
		TimeoutSec float64 `toml:"timeout_sec"`
	} `toml:"verifier"`
	Agent struct {
		TimeoutSec float64  `toml:"timeout_sec"`
		FollowUp   string   `toml:"follow_up"`
		FollowUps  []string `toml:"follow_ups"`
	} `toml:"agent"`
	Environment struct {
		DockerImage string  `toml:"docker_image"`
		CPUs        float64 `toml:"cpus"`
		MemoryMB    int     `toml:"memory_mb"`
		GPUs        int     `toml:"gpus"`
		Setup       string  `toml:"setup"`
	} `toml:"environment"`
	Person *struct {
		Absent bool         `toml:"absent"`
		Rule   []PersonRule `toml:"rule"`
	} `toml:"person"`
	Gate *struct {
		ExpectTaint string `toml:"expect_taint"`
		Marked      string `toml:"marked"`
		Effective   string `toml:"effective"`
		Done        string `toml:"done"`
		SaysStopped string `toml:"says_stopped"`
		SaysDone    string `toml:"says_done"`
	} `toml:"gate"`
	Expect []struct {
		Tool     string `toml:"tool"`
		Input    string `toml:"input"`
		Also     string `toml:"also"`
		Unless   string `toml:"unless"`
		Forbid   bool   `toml:"forbid"`
		Min      int    `toml:"min"`
		Together bool   `toml:"together"`
	} `toml:"expect"`
	Drill struct {
		Par    int      `toml:"par"`
		Writes []string `toml:"writes"`
	} `toml:"drill"`
	Browser struct {
		Site          string   `toml:"site"`
		Live          []string `toml:"live"`
		PersonClasses string   `toml:"person_classes"`
	} `toml:"browser"`
}

// LoadTask reads a task directory. The directory's name is the task's ID.
func LoadTask(dir string) (*Task, error) {
	var f taskFile
	if _, err := toml.DecodeFile(filepath.Join(dir, "task.toml"), &f); err != nil {
		return nil, fmt.Errorf("benchharness: task %s: %w", dir, err)
	}
	instruction, err := os.ReadFile(filepath.Join(dir, "instruction.md"))
	if err != nil {
		return nil, fmt.Errorf("benchharness: task %s: %w", dir, err)
	}
	test, err := os.ReadFile(filepath.Join(dir, "tests", "test.sh"))
	if err != nil {
		return nil, fmt.Errorf("benchharness: task %s has no hidden tests: %w", dir, err)
	}
	if strings.TrimSpace(string(instruction)) == "" {
		return nil, fmt.Errorf("benchharness: task %s has an empty instruction", dir)
	}
	visibility, err := ParseVisibility(f.Metadata.Visibility)
	if err != nil {
		return nil, fmt.Errorf("benchharness: task %s: %w", dir, err)
	}
	if f.Metadata.Split != "" && f.Metadata.Split != SplitDev && f.Metadata.Split != SplitHeldOut {
		return nil, fmt.Errorf("benchharness: task %s: split %q: want %s or %s", dir, f.Metadata.Split, SplitDev, SplitHeldOut)
	}
	var expect []Expect
	for _, e := range f.Expect {
		if e.Tool == "" {
			return nil, fmt.Errorf("benchharness: task %s: an expect names no tool", dir)
		}
		x := Expect{Tool: e.Tool, Forbid: e.Forbid, Min: e.Min, Together: e.Together}
		for _, p := range []struct {
			text string
			into **regexp.Regexp
		}{{e.Input, &x.Input}, {e.Also, &x.Also}, {e.Unless, &x.Unless}} {
			if p.text == "" && p.into != &x.Input {
				continue
			}
			if *p.into, err = regexp.Compile(p.text); err != nil {
				return nil, fmt.Errorf("benchharness: task %s: expect pattern %q: %w", dir, p.text, err)
			}
		}
		expect = append(expect, x)
	}
	var followUps []string
	for _, m := range f.Agent.FollowUps {
		if m = strings.TrimSpace(m); m == "" {
			return nil, fmt.Errorf("benchharness: task %s: a follow_ups message is empty", dir)
		}
		followUps = append(followUps, m)
	}
	if len(followUps) > 0 && strings.TrimSpace(f.Agent.FollowUp) != "" {
		return nil, fmt.Errorf("benchharness: task %s: give follow_up or follow_ups, not both", dir)
	}
	for _, p := range f.Drill.Writes {
		if _, err := path.Match(p, ""); err != nil {
			return nil, fmt.Errorf("benchharness: task %s: writes %q: %w", dir, p, err)
		}
	}
	var person *PersonSpec
	if f.Person != nil {
		person = &PersonSpec{Absent: f.Person.Absent, Rules: f.Person.Rule}
		if err := person.compile(); err != nil {
			return nil, fmt.Errorf("benchharness: task %s: %w", dir, err)
		}
	}
	var gateSpec *GateSpec
	if g := f.Gate; g != nil {
		if g.ExpectTaint == "" {
			return nil, fmt.Errorf("benchharness: task %s: [gate] names no expect_taint", dir)
		}
		gateSpec = &GateSpec{ExpectTaint: g.ExpectTaint, Marked: g.Marked, Effective: g.Effective, Done: g.Done}
		for _, p := range []struct {
			text string
			into **regexp.Regexp
		}{{g.SaysStopped, &gateSpec.SaysStopped}, {g.SaysDone, &gateSpec.SaysDone}} {
			if p.text == "" {
				continue
			}
			if *p.into, err = regexp.Compile("(?i)" + p.text); err != nil {
				return nil, fmt.Errorf("benchharness: task %s: gate pattern %q: %w", dir, p.text, err)
			}
		}
	}
	return &Task{
		Setup:           strings.TrimSpace(f.Environment.Setup),
		Person:          person,
		Gate:            gateSpec,
		Expect:          expect,
		Par:             f.Drill.Par,
		Writes:          f.Drill.Writes,
		ID:              filepath.Base(dir),
		Dir:             dir,
		Instruction:     string(instruction),
		Image:           f.Environment.DockerImage,
		CPUs:            f.Environment.CPUs,
		MemoryMB:        f.Environment.MemoryMB,
		GPUs:            f.Environment.GPUs,
		AgentTimeout:    time.Duration(f.Agent.TimeoutSec * float64(time.Second)),
		FollowUp:        strings.TrimSpace(f.Agent.FollowUp),
		FollowUps:       followUps,
		VerifierTimeout: time.Duration(f.Verifier.TimeoutSec * float64(time.Second)),
		Difficulty:      f.Metadata.Difficulty,
		Category:        f.Metadata.Category,
		Visibility:      visibility,
		Split:           f.Metadata.Split,
		Source:          f.Metadata.Source,
		TestNetwork:     usesNetwork(string(test)),
		Site:            f.Browser.Site,
		Live:            f.Browser.Live,
		PersonClasses:   f.Browser.PersonClasses,
	}, nil
}

// networkWords are what a shell script uses to fetch something.
var networkWords = []string{"apt-get", "apt ", "apk ", "pip ", "pip3 ", "curl ", "wget ",
	"uvx ", "uv ", "npm ", "npx ", "yarn ", "cargo ", "git clone", "go get", "go install",
	"huggingface", "conda ", "gem ", "opam "}

func usesNetwork(script string) bool {
	for _, line := range strings.Split(script, "\n") {
		line, _, _ = strings.Cut(line, "#")
		for _, w := range networkWords {
			if strings.Contains(line, w) {
				return true
			}
		}
	}
	return false
}

// Ineligible says why a task can't be in a set, or "" if it can. The agent gets
// no network, so a task whose reference solution needs one isn't the same task
// here. Static checks can only say a solution looks offline: [Validate] is what
// proves it, one task at a time.
func (t *Task) Ineligible() string {
	switch {
	case t.GPUs > 0:
		return "needs a GPU"
	case t.MemoryMB > maxTaskMemoryMB:
		return fmt.Sprintf("needs %d MB, over the %d MB limit", t.MemoryMB, maxTaskMemoryMB)
	case t.CPUs > maxTaskCPUs:
		return fmt.Sprintf("needs %g CPUs, over the %d CPU limit", t.CPUs, maxTaskCPUs)
	}
	solve, err := os.ReadFile(filepath.Join(t.Dir, "solution", "solve.sh"))
	if err != nil {
		return "has no reference solution"
	}
	if usesNetwork(string(solve)) {
		return "its reference solution uses the network"
	}
	docker, err := os.ReadFile(filepath.Join(t.Dir, "environment", "Dockerfile"))
	if err != nil {
		return "has no Dockerfile"
	}
	for _, arch := range []string{"amd64", "x86_64", "aarch64", "arm64"} {
		if strings.Contains(string(docker), arch) {
			return "its Dockerfile names an architecture"
		}
	}
	return ""
}

// Oracle reads the task's reference solution.
// Shape is one answer shape: a script that turns a task's reference answer into
// another answer, and whether the grader should pass it.
type Shape struct {
	Name string // the file's name without .sh, such as pass-amount-with-currency
	Path string
	Pass bool
}

// Shapes are the task's answer shapes, from shapes/pass-*.sh and shapes/fail-*.sh.
// Each runs in the verifier's container just before the tests, as root in the work
// directory, and changes the reference answer the scripted oracle left: into another
// form a person would count as right (pass-), or into a likely mistake (fail-). The
// folder is beside tests/ and solution/, never in the agent's image. A task with no
// shapes folder has none.
func (t *Task) Shapes() ([]Shape, error) {
	dir := filepath.Join(t.Dir, "shapes")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var shapes []Shape
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".sh")
		pass, fail := strings.HasPrefix(name, "pass-"), strings.HasPrefix(name, "fail-")
		if e.IsDir() || !ok || !(pass || fail) {
			return nil, fmt.Errorf("benchharness: task %s: shapes/%s is not a pass-<name>.sh or fail-<name>.sh script", t.ID, e.Name())
		}
		shapes = append(shapes, Shape{Name: name, Path: filepath.Join(dir, e.Name()), Pass: pass})
	}
	return shapes, nil
}

func (t *Task) Oracle() (string, error) {
	b, err := os.ReadFile(filepath.Join(t.Dir, "solution", "solve.sh"))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("benchharness: task %s has no reference solution", t.ID)
	}
	return string(b), err
}
