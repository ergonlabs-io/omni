package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/checkpoint"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/eval"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const evalHelp = `omni eval — re-run variants of a recorded session; route children on the result

USAGE
    omni eval fork <session> --at <turn> --variant <setting> [--variant ...]
                   [--runs 5] [--baseline] [--prompt <text>] [--check <names>]
                   [--timeout <duration>] [--yes] [--json]
    omni eval route add|list|remove ...   (omni eval route --help)

omni eval fork takes a recorded native session, goes back to just after one of its
turns, and runs what the session was given next again from there, once per run and
arm. The runs are paired: run 1 of every arm starts from the same files and history
and gets the same prompt, and the report compares each variant with the baseline pair
by pair.

--at <turn> counts as omni revert --list does: 1 is the state after the session's
first turn, and 0 is before it did anything. The fork copies the log to that point.
Its files are the checkpoint after that turn, restored into a scratch folder of
its own for every run: the session's own project folder is never touched, and a run
gets no write access to it. Secrets, .gitignore'd files and anything over 16 MiB
aren't in a checkpoint, so a run doesn't have them. The prompt is the input the
recorded session was given after that turn, unless --prompt says another.

FLAGS
    --at <turn>        where to fork, as above (required)
    --variant <s>      what an arm changes: model=<id>, prompt=<text>, or both as
                       model=<id>;prompt=<text>. Repeat for more arms
    --baseline         also re-run the session as it was, and compare every variant
                       with it. Without it there is nothing to compare with
    --runs <n>         runs per arm, 5 to 100 (default 5)
    --prompt <text>    the input every run is given, in place of the recorded one
    --check <names>    outcome checks, comma separated (default tests,finish)
                         tests   did the tests pass after the last edit: the last
                                 test command's exit status in the log
                         finish  did the turn finish, and not give up, fail or hit
                                 a limit
                       A run is a success when every check passes.
    --timeout <d>      the longest one run may take (default 15m); a run that is
                       still going is stopped and counts as not finished
    --yes              start without asking. It is needed when stdin isn't a terminal
    --json             print one versioned JSON object, not text

Every run is a native session under your normal config, budget and sandbox, and is
recorded like any session. eval refuses to start unless omni.conf sets a per-session
cap (budget.session_max_tokens or budget.session_max_dollars), and before it starts
it says how many model calls the runs could make, and asks. A run that waits for an
approval nobody gives times out.

The report gives, for each arm, the success rate with its Wilson interval, and for
each variant against the baseline the paired differences in cost, tokens, model calls
and wall time with 95% t intervals. It says plainly what the number of runs can and
cannot show: with few runs, "consistent with no difference" is the usual answer.
Costs are list prices from the ledger. Runs are sequential.
`

type evalArgs struct {
	session  string
	at       int
	atSet    bool
	variants []eval.Variant
	runs     int
	baseline bool
	prompt   string
	checks   []string
	timeout  time.Duration
	yes      bool
	json     bool
}

func parseEvalFork(args []string) (*evalArgs, int) {
	a := &evalArgs{runs: eval.MinRuns, timeout: 15 * time.Minute, checks: eval.DefaultChecks()}
	// value reads a flag's value, from --flag=value or the next argument.
	value := func(i *int, name string) (string, bool) {
		if v, ok := strings.CutPrefix(args[*i], name+"="); ok {
			return v, v != ""
		}
		if args[*i] != name {
			return "", false
		}
		if *i+1 == len(args) {
			return "", false
		}
		*i++
		return args[*i], true
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--help", "-h":
			fmt.Fprint(os.Stdout, evalHelp)
			return nil, exitOK
		case "--baseline":
			a.baseline = true
		case "--yes", "-y":
			a.yes = true
		case "--json":
			a.json = true
		case "--at", "--runs", "--variant", "--prompt", "--check", "--timeout":
			v, ok := value(&i, name)
			if !ok {
				return nil, usageErr(evalHelp, "%s requires a value", name)
			}
			switch name {
			case "--at":
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					return nil, usageErr(evalHelp, "--at wants a turn number from 0, not %q", v)
				}
				a.at, a.atSet = n, true
			case "--runs":
				n, err := strconv.Atoi(v)
				if err != nil {
					return nil, usageErr(evalHelp, "--runs wants a number, not %q", v)
				}
				a.runs = n
			case "--variant":
				variant, err := eval.ParseVariant(v)
				if err != nil {
					return nil, usageErr(evalHelp, "%v", err)
				}
				a.variants = append(a.variants, variant)
			case "--prompt":
				a.prompt = v
			case "--check":
				a.checks = strings.Split(v, ",")
			case "--timeout":
				d, err := time.ParseDuration(v)
				if err != nil || d <= 0 {
					return nil, usageErr(evalHelp, "--timeout wants a duration like 20m, not %q", v)
				}
				a.timeout = d
			}
		case "":
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, usageErr(evalHelp, "unknown eval fork argument %q", arg)
			}
			if a.session != "" {
				return nil, usageErr(evalHelp, "eval fork takes one session")
			}
			a.session = arg
		}
	}
	switch {
	case a.session == "":
		return nil, usageErr(evalHelp, "eval fork needs a session")
	case !a.atSet:
		return nil, usageErr(evalHelp, "eval fork needs --at <turn>: where in the session to fork it")
	case len(a.variants) == 0 && !a.baseline:
		return nil, usageErr(evalHelp, "nothing to run: give a --variant, or --baseline to re-run the session as it was")
	case a.runs < eval.MinRuns || a.runs > eval.MaxRuns:
		return nil, usageErr(evalHelp, "--runs %d: from %d to %d, since fewer runs say nothing", a.runs, eval.MinRuns, eval.MaxRuns)
	}
	if _, unknown := eval.Lookup(a.checks...); len(unknown) > 0 {
		return nil, usageErr(evalHelp, "no check %s: the checks are %s", strings.Join(unknown, ", "), strings.Join(eval.Names(), ", "))
	}
	seen := map[string]bool{}
	for _, v := range a.variants {
		if seen[v.Name] {
			return nil, usageErr(evalHelp, "variant %s is given twice", v.Name)
		}
		seen[v.Name] = true
	}
	return a, exitOK
}

func runEval(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, evalHelp)
		return exitUsage
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprint(os.Stdout, evalHelp)
		return exitOK
	case "route":
		return runRoute(args[1:])
	case "fork":
	default:
		return usageErr(evalHelp, "unknown eval command %q", args[0])
	}
	a, code := parseEvalFork(args[1:])
	if a == nil {
		return code
	}
	ctx, stop := signalContext()
	defer stop()
	if err := evalFork(ctx, a, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return report(err)
	}
	return exitOK
}

// evalLimits is what config says about how much a run can spend.
type evalLimits struct {
	maxSteps int
	budget   config.Budget
}

// readEvalLimits refuses a home that sets no per-session cap. Each run is a session,
// and a run that nothing bounds is how an experiment becomes a bill.
func readEvalLimits(home string) (evalLimits, error) {
	eff, err := config.LoadFrom(home, daemon.NativeAgent, config.AgentDefaults{})
	if err != nil {
		return evalLimits{}, &failure{code: exitConfig, msg: err.Error()}
	}
	l := evalLimits{maxSteps: eff.NativeMaxSteps.V, budget: eff.Budget()}
	switch {
	case l.budget.Broken != "":
		return l, &failure{code: exitConfig, msg: fmt.Sprintf("%s in omni.conf can't be a budget, so nothing runs until it's fixed", l.budget.Broken)}
	case l.budget.SessionTokens == 0 && l.budget.SessionDollars == 0:
		return l, &failure{code: exitConfig, msg: "no per-session budget is set, and eval won't start runs nothing can stop", hints: []string{
			"every run is a session: cap it in omni.conf, with budget.session_max_tokens or budget.session_max_dollars",
			"for example:  [budget]  session_max_tokens = 2000000",
		}}
	}
	return l, nil
}

func (l evalLimits) cap() string {
	var parts []string
	if l.budget.SessionTokens > 0 {
		parts = append(parts, fmt.Sprintf("%d tokens", l.budget.SessionTokens))
	}
	if l.budget.SessionDollars > 0 {
		parts = append(parts, fmt.Sprintf("$%.2f", l.budget.SessionDollars))
	}
	return strings.Join(parts, " or ")
}

// evalFork runs an experiment. in, out and diag are stdin, stdout and stderr.
func evalFork(ctx context.Context, a *evalArgs, in *os.File, out, diag io.Writer) error {
	home, err := config.Home()
	if err != nil {
		return &failure{code: exitConfig, msg: err.Error()}
	}
	limits, err := readEvalLimits(home)
	if err != nil {
		return err
	}
	d, err := connect(ctx)
	if err != nil {
		return err
	}
	defer d.close()
	id, err := resolveSession(ctx, d, a.session)
	if err != nil {
		return err
	}
	root := filepath.Join(home, "sessions")
	store := sessionlog.NewStore(root)
	meta, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	if meta.Kind != "native" {
		return &failure{code: exitUsage, msg: fmt.Sprintf("session %s is a wrapped session: eval forks native sessions, which keep checkpoints", id)}
	}
	entries, err := store.Peek(ctx, id, 0)
	if err != nil {
		return err
	}
	src, err := eval.Locate(entries, a.at)
	if err != nil {
		return &failure{code: exitUsage, msg: err.Error()}
	}
	src.Session, src.Model = id, meta.Model
	if src.Prompt == "" && a.prompt == "" {
		return &failure{code: exitUsage, msg: fmt.Sprintf("session %s has no input after turn %d to run again", id, a.at), hints: []string{"give one with --prompt"}}
	}
	checks, _ := eval.Lookup(a.checks...)

	dir, err := sessionlog.Dir(root, id)
	if err != nil {
		return err
	}
	cpDir := filepath.Join(dir, "checkpoints")
	if _, err := os.Stat(filepath.Join(cpDir, "refs")); err != nil {
		return &failure{code: exitUnavailable, msg: fmt.Sprintf("session %s kept no checkpoints, so there are no files to restore a fork onto", id), hints: []string{"checkpoints are removed with the session or 30 days after it last changed anything"}}
	}
	workTree := dir
	if len(meta.Folders) > 0 {
		workTree = meta.Folders[0].Path
	}
	turns := eval.Turns(entries)
	var restored checkpoint.Export
	restore := func(ctx context.Context, dest string) error {
		s, err := checkpoint.Open(checkpoint.Options{Dir: cpDir, Root: workTree})
		if err != nil {
			return err
		}
		at := a.at
		out, err := s.Export(ctx, checkpoint.Target{AfterTurn: &at}, turns, dest)
		if err == nil {
			restored = out
		}
		return err
	}

	plan := eval.Plan{Source: src, Variants: a.variants, Baseline: a.baseline, Runs: a.runs, Prompt: a.prompt,
		Checks: checks, Prices: ledger.DefaultPrices(), Restore: restore}
	if err := plan.Validate(); err != nil {
		return &failure{code: exitUsage, msg: err.Error()}
	}
	if err := confirmEval(plan, limits, a, in, diag); err != nil {
		return err
	}
	if !a.json {
		plan.Progress = func(s string) { fmt.Fprintln(diag, "eval: "+s) }
	}
	rep, err := eval.Execute(ctx, plan, &daemonRunner{d: d, store: store, timeout: a.timeout})
	if err != nil {
		return err
	}
	if len(restored.NotKept) > 0 {
		rep.Warnings = append(rep.Warnings, fmt.Sprintf("the checkpoint doesn't hold %d files (secrets, .gitignore'd paths, files over 16 MiB), so every run started without them: %s", len(restored.NotKept), strings.Join(firstN(restored.NotKept, 5), ", ")))
	}
	if a.json {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return err
		}
	} else {
		rep.WriteText(out)
	}
	for _, arm := range rep.Arms {
		if arm.Observed == 0 {
			return &failure{code: exitUnavailable, msg: fmt.Sprintf("no run of %s could be made", arm.Name), hints: firstErrors(rep.Runs, arm.Name)}
		}
	}
	return nil
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(s[:n:n], "…")
	}
	return s
}

func firstErrors(runs []eval.Run, arm string) []string {
	for _, r := range runs {
		if r.Arm == arm && r.Error != "" {
			return []string{r.Error}
		}
	}
	return nil
}

// confirmEval says what the experiment could cost and asks, unless told not to. A
// terminal answers for itself, and anything else has to say --yes.
func confirmEval(p eval.Plan, l evalLimits, a *evalArgs, in *os.File, diag io.Writer) error {
	arms := p.Arms()
	names := make([]string, len(arms))
	for i, arm := range arms {
		names[i] = arm.Name
	}
	sessions := len(arms) * p.Runs
	fmt.Fprintf(diag, "eval: %d arms (%s) x %d runs = %d native sessions, each forked after turn %d of %s and run for one turn.\n",
		len(arms), strings.Join(names, ", "), p.Runs, sessions, p.Source.Turn, p.Source.Session)
	fmt.Fprintf(diag, "eval: each can make up to %d model calls (native.max_steps), so the runs could make up to %d in all, spending against the per-session cap of %s in omni.conf. Compaction can add calls.\n",
		l.maxSteps, p.Calls(l.maxSteps), l.cap())
	if l.budget.DayTokens > 0 || l.budget.DayDollars > 0 {
		fmt.Fprintln(diag, "eval: the day's cap in omni.conf applies too, and stops the runs that come after it is reached.")
	}
	if a.yes {
		return nil
	}
	if in == nil || !term.IsTerminal(int(in.Fd())) {
		return &failure{code: exitUsage, msg: "eval won't start runs without asking, and stdin isn't a terminal", hints: []string{"say yes in advance with --yes"}}
	}
	fmt.Fprint(diag, "Start? [y/N] ")
	line, _ := bufio.NewReader(in).ReadString('\n')
	if s := strings.ToLower(strings.TrimSpace(line)); s != "y" && s != "yes" {
		return &failure{code: exitUsage, msg: "not started"}
	}
	return nil
}

// daemonRunner runs an arm's run through the daemon: it forks the recorded session
// into the run's scratch folder, gives the fork its prompt, and waits for the turn to
// end.
type daemonRunner struct {
	d       *daemonConn
	store   sessionlog.Store
	timeout time.Duration
}

func (r *daemonRunner) Run(ctx context.Context, spec eval.RunSpec) (eval.RunResult, error) {
	start := time.Now()
	seq := spec.Source.Seq
	var forked api.ForkResult
	err := r.d.call(ctx, "session.fork", api.ForkParams{SessionID: spec.Source.Session, ClientMsgID: rand.Text(),
		FromSeq: &seq, Model: spec.Arm.Model, Path: spec.Workspace}, &forked)
	if err != nil {
		return eval.RunResult{}, fmt.Errorf("fork: %w", err)
	}
	id := forked.Session.ID
	res := eval.RunResult{Session: string(id)}

	run, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	var sent api.SubmitResult
	err = r.d.call(run, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: rand.Text(),
		Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: spec.Prompt}}}}, &sent)
	if err != nil {
		return res, fmt.Errorf("submit: %w", err)
	}
	w := &awaited{warn: io.Discard}
	f := newFollower(r.d, id, "attach", followArgs{from: &sent.Seq, out: io.Discard})
	f.watch = func(e event.Entry) {
		if w.take(e) {
			f.finishAt(e.Seq)
		}
	}
	ferr := f.run(run)
	switch {
	case ctx.Err() != nil:
		r.stop(id)
		return res, ctx.Err()
	case run.Err() != nil:
		res.TimedOut = true
		r.stop(id)
	case ferr != nil:
		return res, fmt.Errorf("following the run: %w", ferr)
	}
	res.Wall = time.Since(start)
	res.Entries, err = r.store.Peek(ctx, id, 0)
	if err != nil {
		return res, fmt.Errorf("reading the run's log: %w", err)
	}
	return res, nil
}

// stop interrupts a run that is still going, on a context of its own as the run's is over.
func (r *daemonRunner) stop(id event.SessionID) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.d.call(ctx, "session.interrupt", api.InterruptParams{SessionID: id, ClientMsgID: rand.Text()}, &api.Empty{})
}
