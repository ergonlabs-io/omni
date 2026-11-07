// Package eval turns a recorded native session into an experiment: fork it at a turn,
// restore its files as they were then into a scratch folder, run variants from that
// point several times each, paired against a re-run of the original, and say what
// came of it without claiming more than the sample can show.
//
// The package holds the plan, the outcome checks that read a run's log, the statistics
// and the report. Starting sessions is not its business: an Executor does that, which
// is the daemon in omni eval fork and a script in these tests.
package eval

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// MinRuns is the fewest runs of an arm that eval takes. Fewer say nothing at all.
const MinRuns = 5

// MaxRuns bounds a plan, so a typo can't start thousands of sessions.
const MaxRuns = 100

// Variant is what one arm changes about the fork.
type Variant struct {
	// Name is how the report calls it.
	Name string `json:"name"`
	// Model is the model it runs on. Empty keeps the recorded session's.
	Model string `json:"model,omitempty"`
	// Prompt replaces the input the recorded session gave next. Empty keeps it.
	Prompt string `json:"prompt,omitempty"`
}

// BaselineName is the name of the arm that changes nothing.
const BaselineName = "baseline"

var variantKey = regexp.MustCompile(`;(model|prompt)=`)

// ParseVariant reads --variant's value: model=<id>, prompt=<text>, or both joined by
// a semicolon, as model=<id>;prompt=<text>. Anything else is refused by name, as a
// setting that is silently ignored would make a variant that changes nothing.
func ParseVariant(s string) (Variant, error) {
	var v Variant
	s = strings.TrimSpace(s)
	idx := variantKey.FindAllStringIndex(s, -1)
	starts := []int{0}
	for _, i := range idx {
		starts = append(starts, i[0]+1)
	}
	for n, from := range starts {
		to := len(s)
		if n+1 < len(starts) {
			to = starts[n+1] - 1
		}
		key, value, ok := strings.Cut(s[from:to], "=")
		if !ok || value == "" {
			return v, fmt.Errorf("variant %q: want key=value, as model=<id> or prompt=<text>", s)
		}
		switch strings.TrimSpace(key) {
		case "model":
			if v.Model != "" {
				return v, fmt.Errorf("variant %q gives model twice", s)
			}
			v.Model = strings.TrimSpace(value)
		case "prompt":
			if v.Prompt != "" {
				return v, fmt.Errorf("variant %q gives prompt twice", s)
			}
			v.Prompt = value
		default:
			return v, fmt.Errorf("variant %q: %q is not something a variant can change here: only model and prompt are", s, key)
		}
	}
	if v.Model == "" && v.Prompt == "" {
		return v, fmt.Errorf("variant %q changes nothing", s)
	}
	var parts []string
	if v.Model != "" {
		parts = append(parts, "model="+v.Model)
	}
	if v.Prompt != "" {
		parts = append(parts, "prompt="+event.Excerpt(v.Prompt, 24))
	}
	v.Name = strings.Join(parts, ";")
	return v, nil
}

// Source is the recorded session and where in it the runs start.
type Source struct {
	Session event.SessionID `json:"session"`
	// Turn is how many of the session's turns the fork keeps. 0 forks before the
	// first. Its files are the checkpoint after that turn.
	Turn int `json:"turn"`
	// Seq is the last entry of the log the fork copies.
	Seq uint64 `json:"seq"`
	// Prompt is the input every run is given, which is what the recorded session was
	// given next after the turn, unless the plan or a variant says otherwise.
	Prompt string `json:"prompt"`
	// Model is the model the recorded session ran on.
	Model string `json:"model,omitempty"`
}

// RunSpec is one run.
type RunSpec struct {
	Source    Source
	Arm       Variant
	Index     int
	Workspace string
	// Prompt is what the run is given.
	Prompt string
}

// RunResult is what an executor brings back from a run.
type RunResult struct {
	// Session is the fork the run was, which stays recorded like any session.
	Session string
	// Entries is the fork's whole log.
	Entries []event.Entry
	Wall    time.Duration
	// TimedOut says the run was stopped for taking too long.
	TimedOut bool
}

// Executor starts the fork, runs it to the end of its turn, and reads its log back.
// An error means the run could not be made at all: a run that was made and went badly
// is a result, and is judged by its log.
type Executor interface {
	Run(ctx context.Context, spec RunSpec) (RunResult, error)
}

// Plan is an experiment.
type Plan struct {
	Source   Source
	Variants []Variant
	// Baseline adds the arm that changes nothing, which every variant is paired
	// against. Without it there is nothing to compare with, and no deltas.
	Baseline bool
	Runs     int
	// Prompt, if set, replaces the recorded prompt for every arm that sets none.
	Prompt string
	Checks []Check
	Prices *ledger.PriceTable
	// Restore writes the checkpoint the runs start from into an empty folder.
	Restore func(ctx context.Context, dest string) error
	// Scratch makes the folder a run works in, and a function that removes it. Nil
	// makes one under the system's temp directory.
	Scratch func() (dir string, remove func(), err error)
	// Progress hears about each run as it starts and as it ends. Nil hears nothing.
	Progress func(string)
}

// Validate says what is wrong with a plan, before anything runs.
func (p Plan) Validate() error {
	switch {
	case p.Runs < MinRuns:
		return fmt.Errorf("--runs %d: fewer than %d runs of an arm say nothing, so eval takes %d at least", p.Runs, MinRuns, MinRuns)
	case p.Runs > MaxRuns:
		return fmt.Errorf("--runs %d: at most %d", p.Runs, MaxRuns)
	case len(p.Variants) == 0 && !p.Baseline:
		return errors.New("nothing to run: give a --variant, or --baseline to re-run the session as it was")
	case len(p.Checks) == 0:
		return errors.New("no checks")
	case p.Prices == nil:
		return errors.New("no price table")
	case p.Restore == nil:
		return errors.New("no way to restore the checkpoint")
	}
	seen := map[string]bool{}
	for _, v := range p.Variants {
		if v.Name == "" || v.Name == BaselineName || seen[v.Name] {
			return fmt.Errorf("variant %q repeats another, or is named like the baseline", v.Name)
		}
		seen[v.Name] = true
	}
	return nil
}

// Arms lists the arms in the order they are reported: the baseline first.
func (p Plan) Arms() []Variant {
	var arms []Variant
	if p.Baseline {
		arms = append(arms, Variant{Name: BaselineName})
	}
	return append(arms, p.Variants...)
}

// Calls is the most model calls the plan can make: every run of every arm using all
// of a turn's steps. A budget can stop it sooner and nothing makes it more, except
// the calls that compact a long conversation, which can add some.
func (p Plan) Calls(maxSteps int) int { return len(p.Arms()) * p.Runs * maxSteps }

// Run is one run of one arm, with what was seen of it.
type Run struct {
	Arm     string `json:"arm"`
	Index   int    `json:"index"`
	Session string `json:"session,omitempty"`
	// Error says why a run could not be made, and then it has no Observation.
	Error string       `json:"error,omitempty"`
	Obs   *Observation `json:"observation,omitempty"`
}

// Execute runs the plan, one run at a time, and reports. The arms take turns inside
// each round, and the order they take within a round rotates, so that nothing that
// drifts with time, such as a provider's cache or load, favours one arm. Run i of
// every arm is a pair: the same start, the same prompt.
func Execute(ctx context.Context, p Plan, ex Executor) (*Report, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	arms := p.Arms()
	var runs []Run
	for i := 0; i < p.Runs; i++ {
		for k := range arms {
			arm := arms[(k+i)%len(arms)]
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			runs = append(runs, p.one(ctx, ex, arm, i))
		}
	}
	return buildReport(p, runs), nil
}

func (p Plan) one(ctx context.Context, ex Executor, arm Variant, i int) Run {
	r := Run{Arm: arm.Name, Index: i}
	say := func(format string, a ...any) {
		if p.Progress != nil {
			p.Progress(fmt.Sprintf(format, a...))
		}
	}
	say("run %d, %s: starting", i+1, arm.Name)
	scratch := p.Scratch
	if scratch == nil {
		scratch = tempScratch
	}
	dir, remove, err := scratch()
	if err != nil {
		r.Error = err.Error()
		return r
	}
	defer remove()
	if err := p.Restore(ctx, dir); err != nil {
		r.Error = "restoring the checkpoint: " + err.Error()
		say("run %d, %s: %s", i+1, arm.Name, r.Error)
		return r
	}
	prompt := p.Source.Prompt
	if p.Prompt != "" {
		prompt = p.Prompt
	}
	if arm.Prompt != "" {
		prompt = arm.Prompt
	}
	res, err := ex.Run(ctx, RunSpec{Source: p.Source, Arm: arm, Index: i, Workspace: dir, Prompt: prompt})
	r.Session = res.Session
	if err != nil {
		r.Error = err.Error()
		say("run %d, %s: %s", i+1, arm.Name, r.Error)
		return r
	}
	obs := Measure(res, p.Checks, p.Prices)
	r.Obs = &obs
	say("run %d, %s: %s", i+1, arm.Name, obs.Ending)
	return r
}

func tempScratch() (string, func(), error) {
	dir, err := os.MkdirTemp("", "omni-eval-")
	if err != nil {
		return "", nil, err
	}
	// The sandbox and the checkpoints know a folder by its real path.
	if real, err := evalSymlinks(dir); err == nil {
		dir = real
	}
	return dir, func() { os.RemoveAll(dir) }, nil
}
