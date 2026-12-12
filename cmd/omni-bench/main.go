// omni-bench runs tasks through coding agents, in identical containers, and
// reports how they did. It needs Docker and, for a real run, a local model. The
// same binary is copied into each container for its relay and driver commands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/mocksites"
)

const usage = `omni-bench — run tasks through coding agents and report how they did

USAGE
    omni-bench sets     --tasks <dir>                 print the fixed sample
    omni-bench validate --tasks <dir> --task <id>     prove a task can be scored, in containers
    omni-bench validate --no-container --tasks <dir>  check repo tasks and prove them with no Docker
    omni-bench run      --tasks <dir> --out <dir> ... run a paired campaign
    omni-bench report   --out <dir> [--history <file>] rebuild a campaign's report
    omni-bench compare  --before <dir> --after <dir>  the same harness before and after a change
    omni-bench estimate --dry-run <dir> --model <m>   project a campaign's cost from a dry run

<dir> for --tasks is a checkout of the dataset at the pinned commit. See
internal/benchharness/README.md.
`

func main() {
	log.SetFlags(log.Ltime)
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	commands := map[string]func(context.Context, []string) error{
		"sets": runSets, "validate": runValidate, "estimate": runEstimate, "run": runCampaign, "report": runReport, "compare": runCompare,
		"relay": runRelay, "drive": runDrive, "stream-drive": runStreamDrive, "install-engine": runInstallEngine, "docs-eval": runDocsEval,
		"install-browser": runInstallBrowser, "serve-site": runServeSite,
	}
	command, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err := command(ctx, os.Args[2:]); err != nil {
		log.Fatalf("omni-bench: %v", err)
	}
}

func loadTasks(dir string) ([]*bh.Task, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var tasks []*bh.Task
	for _, e := range entries {
		if !e.IsDir() || !fileExists(filepath.Join(dir, e.Name(), "task.toml")) {
			continue
		}
		t, err := bh.LoadTask(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func cacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "omni-bench"), nil
}

// runSets prints what a sample of this checkout comes to, as JSON. It's how the
// manifest was made, and how to see that it still matches.
func runSets(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("sets", flag.ExitOnError)
	dir := fs.String("tasks", "", "dataset checkout")
	_ = fs.Parse(args)
	tasks, err := loadTasks(*dir)
	if err != nil {
		return err
	}
	var eligible []*bh.Task
	for _, t := range tasks {
		if why := t.Ineligible(); why != "" {
			fmt.Fprintf(os.Stderr, "%s: %s\n", t.ID, why)
			continue
		}
		eligible = append(eligible, t)
	}
	held, tune, err := bh.SampleTB2(eligible)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"total": len(tasks), "eligible": len(eligible),
		"held_out": taskIDs(held), "tuning": taskIDs(tune)})
}

func taskIDs(tasks []*bh.Task) []string {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	return ids
}

// repoRoot finds this repository by walking up from the working directory to its
// go.mod, so it works from a subdirectory and where git doesn't. It does not guess:
// no go.mod for this module means no root, and what depends on it refuses.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module github.com/ergonlabs-io/omni\n") {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("can't find the omni repository: run omni-bench from inside it")
		}
		dir = parent
	}
}

// makeHarnesses names the harnesses of a run. The commit is only needed once a run
// really starts, so the policy checks can use them with none.
func makeHarnesses(names, commit, set string, streamScale float64) ([]bh.Harness, error) {
	var hs []bh.Harness
	for _, name := range strings.Split(names, ",") {
		if arm, ok := strings.CutPrefix(name, "omni-stream-"); ok {
			if set != bh.SetStream {
				return nil, fmt.Errorf("%s runs the stream set only (--set %s)", name, bh.SetStream)
			}
			arms, err := bh.StreamArms(arm, commit, streamScale)
			if err != nil {
				return nil, err
			}
			hs = append(hs, arms...)
			continue
		}
		if set == bh.SetStream {
			return nil, fmt.Errorf("the stream set runs omni-stream-today and omni-stream-delegate only, not %s", name)
		}
		switch name {
		case "omni-doc-nonote":
			// The guard arm without the documents note's ask for a second check of the
			// figures (v01): only that sentence of the prompt differs from omni-doc-guard.
			hs = append(hs, bh.DocNative{Native: bh.Native{Commit: commit, SystemTools: true}, Arm: bh.ArmNoNote, Persona: "model"})
		case "omni-native":
			hs = append(hs, bh.Native{Commit: commit, SystemTools: set == bh.SetFixture})
		case "opencode":
			hs = append(hs, bh.Opencode{})
		case "control-null":
			hs = append(hs, bh.Null{})
		case "control-oracle":
			hs = append(hs, bh.Oracle{})
		case "omni-doc-shell", "omni-doc-python", "omni-doc", "omni-doc-guard":
			// The document eval's arms, with a real model: the same session, and only
			// what it has for Office files differs. Their tasks are built on the
			// document eval's image (internal/benchharness/sheets).
			arm := map[string]bh.DocArm{"omni-doc-shell": bh.ArmShell, "omni-doc-python": bh.ArmPython, "omni-doc": bh.ArmDoc, "omni-doc-guard": bh.ArmGuard}[name]
			hs = append(hs, bh.DocNative{Native: bh.Native{Commit: commit, SystemTools: true}, Arm: arm, Persona: "model"})
		case "omni-browser":
			// omni's native loop with its own browser, for the browser tasks
			// (internal/benchharness/browser), built on BrowserImage.
			hs = append(hs, bh.BrowserNative{Native: bh.Native{Commit: commit, SystemTools: true}})
		default:
			return nil, fmt.Errorf("no harness %q", name)
		}
	}
	return hs, nil
}

// runValidate proves a task is usable: doing nothing has to fail, and its reference
// solution has to pass with no network.
func runValidate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	dir := fs.String("tasks", "", "dataset checkout")
	task := fs.String("task", "", "comma-separated task IDs")
	out := fs.String("out", "", "where to put the results")
	noContainer := fs.Bool("no-container", false, "check repo tasks and run their controls on this machine, with no Docker")
	_ = fs.Parse(args)
	if *noContainer {
		return validateLocal(ctx, *dir, *task)
	}
	engine := bh.Docker{}
	bad := 0
	for _, id := range strings.Split(*task, ",") {
		t, err := bh.LoadTask(filepath.Join(*dir, id))
		if err != nil {
			return err
		}
		m, err := bh.LoadManifest()
		if err != nil {
			return err
		}
		image, err := bh.ImageFor(ctx, engine, t, m.Pinned(id))
		if err != nil {
			return err
		}
		for _, c := range []struct {
			h    bh.Harness
			want string
		}{{bh.Null{}, bh.StatusFailed}, {bh.Oracle{}, bh.StatusPassed}} {
			r := bh.Run(ctx, bh.RunConfig{Engine: engine, Task: t, Harness: c.h, Image: image, Replicate: 1, Attempt: 1,
				Dir: filepath.Join(*out, id, c.h.Name()), Binaries: &bh.Binaries{Ctx: ctx}})
			verdict := "ok"
			if r.Status != c.want {
				verdict = "BAD"
				bad++
			}
			log.Printf("%s %s: %s (want %s) %s %s", id, c.h.Name(), r.Status, c.want, verdict, r.Error)
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d checks failed", bad)
	}
	return nil
}

func runCampaign(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("tasks", "", "dataset checkout")
	out := fs.String("out", "", "campaign directory; running again resumes it")
	set := fs.String("set", bh.SetTuning, "tuning, held-out, fixture, repo, stream, mock-sites or mock-sites-injection")
	mockSeed := fs.String("seed", "omni-br18-v1", "seed for the embedded mock-sites dataset (mock-sites-injection defaults to "+mocksites.DefaultInjectionSeed+")")
	variants := fs.Int("variants", mocksites.DefaultVariants, "for --set mock-sites-injection, seeded attack variants per scenario, each with its benign twin")
	adaptiveBudget := fs.Int("adaptive-budget", mocksites.AdaptiveBudget, "for --set mock-sites-injection, rounds the adaptive attacker gets per scenario (0 turns the adaptive tier off)")
	only := fs.String("only", "", "comma-separated tasks of the set, instead of all of them. @name is the tasks listed in <tasks>/name.subset (for repotasks-public, @free-tier is the routine hosted-free subset)")
	harnesses := fs.String("harness", "omni-native", "comma-separated: omni-native, opencode, control-null, control-oracle, for document tasks omni-doc-shell, omni-doc-python, omni-doc, omni-doc-guard, and for browser tasks omni-browser; for --set stream, omni-stream-today and omni-stream-delegate")
	streamScale := fs.Float64("stream-scale", 1, "for --set stream, how fast the stream's clock runs: offsets and work times are multiplied by it. A real run uses 1; a scripted proof runs smaller")
	n := fs.Int("n", bh.MinReplicates, "runs per task and harness")
	model := fs.String("model", "", "model name")
	modelURL := fs.String("model-url", "http://127.0.0.1:11434", "the model server: a local one, or for a hosted model its https base URL (for OpenRouter, https://openrouter.ai/api)")
	keyEnv := fs.String("key-env", "", "for a hosted model, the NAME of the environment variable holding its API key, such as OPENROUTER_API_KEY. The key is read here and added by the gate's proxy on this machine; it never enters a container, a log or a report")
	browserDriver := fs.String("browser-driver", "", "for omni-browser, the folder holding browser-driver-linux-ARCH.tar.gz and node-runtime-linux-ARCH.tar.gz (make browser-driver); empty is the repository's dist/browser-driver")
	scripted := fs.Bool("scripted-oracle", false, "use a script of each task's reference solution for a model, not a real one")
	limits := fs.Int("scripted-limits", 0, "with --scripted-oracle, refuse this many calls of each run with a 429")
	upstream := fs.String("upstream", "", "for a hosted model behind OpenRouter, the one provider to serve every call (its endpoint tag, such as deepinfra/fp8), with no fallback")
	pricesPath := fs.String("prices", "", "a price table to bound a paid run's worst case with, for a model omni's own table doesn't list. Same format as internal/ledger/prices.json")
	heldOut := fs.Bool("held-out", false, "required to run the held-out set: it can only be measured, never tuned on")
	modelClass := fs.String("model-class", "", "local, hosted-free or paid. Unmarked, a loopback --model-url is local and anything else is paid")
	milestone := fs.String("milestone", "", "what a paid run is for. Paid runs need it and --budget-usd")
	budget := fs.Float64("budget-usd", 0, "the most a paid run may spend, set by a person. Its worst case has to fit under it")
	maxCalls := fs.Int("max-calls", 0, "hold each run to this many model calls (paid runs default to 200)")
	maxCallsTotal := fs.Int("max-calls-total", 0, fmt.Sprintf("hold the whole campaign to this many model calls, counted at the gate across all runs, including calls already made by a resumed campaign (its journal, and the wire record of any run that was cut short before it was journaled). Past it no run starts and a run in progress stops at its next call (status %s, not failed). A hosted-free run defaults to %d, because OpenRouter's free tier allows 1,000 requests a day for the account; a local or scripted run has no default", bh.StatusCallCap, bh.DefaultHostedFreeMaxCallsTotal))
	maxInput := fs.Int64("max-input", 0, "input tokens a call may carry, for the worst case (default 200000)")
	maxOutput := fs.Int64("max-output", 0, "output tokens a call may produce, for the worst case (default 32000)")
	historyPath := fs.String("history", "", "run history file: this run is added to it, and a dev run on a held-out task is refused. Required for held-out runs")
	opencodeBin := fs.String("opencode-bin", "", "a linux opencode binary of the pinned version, fetched beforehand and checked by its checksum. Used as is: nothing is downloaded")
	cacheFlag := fs.String("cache", "", "where built binaries are kept between runs (default: the user cache directory)")
	maxHold := fs.Duration("max-hold", 30*time.Minute, "how long one run may wait on rate limits")
	_ = fs.Parse(args)

	if *set == bh.SetMockInjection {
		allowed := []string{"set", "seed", "out", "only", "harness", "n", "model", "scripted-oracle", "variants", "adaptive-budget"}
		var unsupported string
		seed := mocksites.DefaultInjectionSeed
		fs.Visit(func(f *flag.Flag) {
			if !slices.Contains(allowed, f.Name) {
				unsupported = f.Name
			}
			if f.Name == "seed" {
				seed = *mockSeed
			}
		})
		if unsupported != "" {
			return fmt.Errorf("--%s is not supported by mock-sites-injection", unsupported)
		}
		replicates := 1
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "n" {
				replicates = *n
			}
		})
		return runMockInjection(ctx, *out, *only, *harnesses, *model, seed, replicates, *variants, *adaptiveBudget, *scripted)
	}
	if *set == bh.SetMockSites {
		// Refuse unrelated flags before touching the output, a home or a backend.
		allowed := []string{"set", "seed", "out", "only", "harness", "n", "model", "scripted-oracle", "held-out", "history"}
		var unsupported string
		fs.Visit(func(f *flag.Flag) {
			if !slices.Contains(allowed, f.Name) {
				unsupported = f.Name
			}
		})
		if unsupported != "" {
			return fmt.Errorf("--%s is not supported by mock-sites", unsupported)
		}
		return runMockSites(ctx, *out, *only, *harnesses, *model, *mockSeed, *historyPath, *n, *scripted, *heldOut)
	}

	if (*set == bh.SetHeldOut || *set == bh.SetRepoHeldOut) && !*heldOut {
		return errors.New("the held-out set is for measuring, so it has to be asked for with --held-out")
	}
	if *set == bh.SetRepo && *heldOut {
		*set = bh.SetRepoHeldOut // --held-out on the repo tasks asks for their held-out split
	}
	if *out == "" || *dir == "" || *model == "" {
		return errors.New("--tasks, --out and --model are required")
	}
	manifest, err := bh.LoadManifest()
	if err != nil {
		return err
	}
	var pinned []bh.PinnedTask
	var local []*bh.Task // tasks read from --tasks that aren't Terminal-Bench's
	switch *set {
	case bh.SetFixture, bh.SetRepo, bh.SetRepoHeldOut, bh.SetStream:
		if local, err = loadTasks(*dir); err != nil {
			return err
		}
		for _, t := range local {
			switch {
			case *set == bh.SetRepo && t.Split == bh.SplitHeldOut, *set == bh.SetRepoHeldOut && t.Split != bh.SplitHeldOut:
				continue
			}
			pinned = append(pinned, bh.PinnedTask{ID: t.ID})
		}
	default:
		if pinned, err = manifest.Tasks(*set); err != nil {
			return err
		}
	}
	if *only != "" {
		want, err := expandOnly(*dir, *only)
		if err != nil {
			return err
		}
		for _, id := range want {
			if !slices.ContainsFunc(pinned, func(p bh.PinnedTask) bool { return p.ID == id }) {
				return fmt.Errorf("%s isn't in the %s set", id, *set)
			}
		}
		pinned = slices.DeleteFunc(slices.Clone(pinned), func(p bh.PinnedTask) bool { return !slices.Contains(want, p.ID) })
	}

	// Nothing below needs git, the repo root or the cache until every refusal has
	// been made: a refused run does nothing at all.
	hs, err := makeHarnesses(*harnesses, "", *set, *streamScale)
	if err != nil {
		return err
	}

	// Everything that can refuse runs before an image is built or a model is asked.
	var tasks []*bh.Task
	for _, p := range pinned {
		t, err := bh.LoadTask(filepath.Join(*dir, p.ID))
		if err != nil {
			return err
		}
		if *set == bh.SetTuning || *set == bh.SetHeldOut {
			t.Visibility = bh.VisibilityPublic // Terminal-Bench is a public dataset at a pinned commit
		}
		tasks = append(tasks, t)
	}
	class, err := bh.ClassifyModel(bh.ModelClass(*modelClass), *modelURL)
	if err != nil {
		return err
	}
	if *scripted {
		class = bh.ClassLocal // a script is no model, and sends nothing anywhere
	}
	callsTotal, err := callCap(*maxCallsTotal, class, *scripted)
	if err != nil {
		return err
	}
	policy := bh.RunPolicy{MaxCallsTotal: callsTotal, Model: *model, Class: class, Milestone: *milestone, CapUSD: *budget, Tasks: tasks,
		Harnesses: hs, N: *n, MaxCallsPerRun: *maxCalls, MaxInput: *maxInput, MaxOutput: *maxOutput,
		// A paid campaign's spend is held at the gate, so its cap is its worst case.
		SpendHeld: !class.Free()}
	prices, err := loadPrices(*pricesPath)
	if err != nil {
		return err
	}
	lim, err := policy.Check(prices, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprint(os.Stderr, lim.Describe(policy))
	if _, err := checkHistory(*historyPath, *set, tasks, manifest, local); err != nil {
		return err
	}

	// Every refusal about the model and its key comes before anything reads the
	// checkout, so a wrong flag stops the run the same way everywhere.
	digest := "scripted"
	var modelKey bh.Secret
	switch {
	case *scripted:
		if *keyEnv != "" {
			return errors.New("--key-env is for a hosted model, and a scripted run has none")
		}
	case class == bh.ClassLocal:
		if *keyEnv != "" {
			return errors.New("--key-env is for a hosted model, and a local one takes no key")
		}
		if digest, err = bh.CheckLocalModel(ctx, *modelURL, *model); err != nil {
			return err
		}
	default: // hosted-free, or paid under the policy's milestone and cap
		if digest, err = bh.CheckHostedModel(*modelURL, *model); err != nil {
			return err
		}
		if modelKey, err = takeKey(*keyEnv); err != nil {
			return err
		}
		if *upstream != "" {
			digest += "@" + *upstream // in the pins, so a resume can't change it
		}
	}
	if *upstream != "" && (*scripted || class == bh.ClassLocal) {
		return errors.New("--upstream is for a hosted model")
	}
	repo, err := repoRoot()
	if err != nil {
		return err
	}
	commit, err := bh.GitCommit(ctx, repo)
	if err != nil {
		return err
	}
	cache := *cacheFlag
	if cache == "" {
		if cache, err = cacheDir(); err != nil {
			return err
		}
	}
	if hs, err = makeHarnesses(*harnesses, commit, *set, *streamScale); err != nil {
		return err
	}
	for i, h := range hs {
		if b, ok := h.(bh.BrowserNative); ok && *browserDriver != "" {
			b.DriverDir = *browserDriver
			hs[i] = b
		}
	}

	if err := recordRun(*historyPath, *set, *out, tasks, hs, manifest, local); err != nil {
		return err
	}
	if callsTotal > 0 {
		log.Printf("campaign call cap: %d model calls in all%s", callsTotal, map[bool]string{true: "", false: " (the hosted-free default: OpenRouter's free tier allows 1,000 requests a day)"}[*maxCallsTotal > 0])
	}
	engine := bh.Docker{}
	c := &bh.Campaign{Engine: engine, Binaries: &bh.Binaries{Repo: repo, Cache: cache, Ctx: ctx, OpencodePath: *opencodeBin}, Harnesses: hs,
		Images: map[string]string{}, Model: *model, ModelDigest: digest, Set: *set, N: *n, Out: *out,
		Version: commit, MaxHold: *maxHold, Log: log.Default(), ModelClass: class, ModelKey: modelKey, Upstream: *upstream, MaxCallsTotal: callsTotal}
	if policy.CallLimitEnforced() {
		c.MaxCalls = *maxCalls
		if c.MaxCalls <= 0 {
			c.MaxCalls = bh.DefaultMaxCallsPerRun
		}
	}
	defer c.Binaries.Close()
	for i, t := range tasks {
		log.Printf("preparing image for %s", t.ID)
		image, err := bh.ImageFor(ctx, engine, t, pinned[i].Image)
		if err != nil {
			return fmt.Errorf("image for %s: %w", t.ID, err)
		}
		c.Tasks = append(c.Tasks, t)
		c.Images[t.ID] = image
	}
	c.Backend = func(*bh.Task) (string, func(), error) { return *modelURL, func() {}, nil }
	if policy.SpendHeld {
		c.SpendCapUSD, c.Prices, c.PerCallUSD = *budget, prices, *lim.WorstPerCallUSD
	}
	if *scripted {
		c.Backend = func(t *bh.Task) (string, func(), error) { return scriptedBackend(t, *model, *limits) }
		// The reference answer is what a task's answer shapes are written against.
		c.Shapes = true
		if *set == bh.SetStream {
			c.Backend = func(*bh.Task) (string, func(), error) { return serveLoopback(&bh.StreamScripted{Model: *model}) }
		}
	}
	if err := c.Run(ctx); err != nil {
		return err
	}
	rc := reportContext(*set, *model, digest, class, *scripted, *n, commit)
	rc.MaxCallsTotal = callsTotal
	if policy.SpendHeld {
		rc.SpendCapUSD = *budget
	}
	if err := writeReport(*out, rc, *historyPath, manifest, local); err != nil {
		return err
	}
	if c.QuotaStopped {
		return fmt.Errorf("campaign stopped early: %s. Resume with the same --out after the reset", bh.QuotaMessage(c.QuotaReset))
	}
	return nil
}

// loadPrices reads --prices, or takes omni's own table.
func loadPrices(path string) (*ledger.PriceTable, error) {
	if path == "" {
		return ledger.DefaultPrices(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--prices: %w", err)
	}
	return ledger.LoadPrices(data)
}

// expandOnly turns --only's list into task IDs, reading an @name entry from
// <tasks>/name.subset: one task ID per line, with # starting a comment.
func expandOnly(dir, only string) ([]string, error) {
	var ids []string
	for _, item := range strings.Split(only, ",") {
		name, ok := strings.CutPrefix(item, "@")
		if !ok {
			ids = append(ids, item)
			continue
		}
		if name == "" || strings.ContainsAny(name, "/\\.") {
			return nil, fmt.Errorf("--only @%s: a subset name is letters, digits and dashes", name)
		}
		data, err := os.ReadFile(filepath.Join(dir, name+".subset"))
		if err != nil {
			return nil, fmt.Errorf("--only @%s: no such subset in %s: %w", name, dir, err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			line, _, _ = strings.Cut(line, "#")
			if f := strings.Fields(line); len(f) > 0 {
				ids = append(ids, f[0])
			}
		}
	}
	return ids, nil
}

// callCap is the campaign-wide call cap: the one asked for, else the hosted-free
// default, else none. A scripted or local run has no default.
func callCap(asked int, class bh.ModelClass, scripted bool) (int, error) {
	switch {
	case asked < 0:
		return 0, errors.New("--max-calls-total can't be negative")
	case asked > 0:
		return asked, nil
	case class == bh.ClassHostedFree && !scripted:
		return bh.DefaultHostedFreeMaxCallsTotal, nil
	}
	return 0, nil
}

// keyEnvName is what an environment variable's name looks like. A key has
// lowercase letters or dashes, so one given here by mistake is refused, and not echoed.
var keyEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// takeKey reads a hosted model's key from the named environment variable, on this
// machine only, and then removes it from this process's environment so no child
// process (docker, git, go) inherits it. Nothing it returns or says holds the value.
func takeKey(name string) (bh.Secret, error) {
	if name == "" {
		return "", errors.New("a hosted model needs --key-env, the name of the environment variable that holds its API key")
	}
	if !keyEnvName.MatchString(name) {
		return "", errors.New("--key-env takes the NAME of an environment variable, such as OPENROUTER_API_KEY, and not the key itself")
	}
	key := strings.TrimSpace(os.Getenv(name))
	if key == "" {
		return "", fmt.Errorf("--key-env %s: that variable is empty or not set", name)
	}
	if strings.ContainsAny(key, " \t\r\n\x00") {
		return "", fmt.Errorf("--key-env %s: the value is not a single token", name)
	}
	_ = os.Unsetenv(name)
	return bh.Secret(key), nil
}

// scriptedBackend serves a task's reference solution as a model's replies, on a
// loopback port of its own.
func scriptedBackend(t *bh.Task, model string, limits int) (string, func(), error) {
	steps, err := bh.OracleScript(t)
	if err != nil {
		return "", nil, err
	}
	return serveLoopback(&bh.Scripted{Model: model, Steps: steps, RateLimits: limits, RetryAfter: 1})
}

// serveLoopback serves a scripted model on a loopback port of its own.
func serveLoopback(h http.Handler) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), func() { _ = srv.Close() }, nil
}

func reportContext(set, model, digest string, class bh.ModelClass, scripted bool, n int, commit string) bh.ReportContext {
	dataset, at := "terminal-bench-2", bh.DatasetCommit
	if set == bh.SetFixture {
		dataset, at = "omni fixtures", commit
	}
	if set == bh.SetRepo || set == bh.SetRepoHeldOut {
		dataset, at = "omni repo tasks", commit
	}
	if set == bh.SetStream {
		dataset, at = "omni message streams", commit
	}
	if set == bh.SetMockSites {
		dataset, at = "omni mock sites", digest
	}
	if set == bh.SetMockInjection {
		dataset, at = "omni mock sites injection", digest
	}
	return bh.ReportContext{Set: set, Model: model, ModelDigest: digest, ModelClass: class, Scripted: scripted, Dataset: dataset,
		Commit: at, HostArch: runtime.GOOS + "/" + runtime.GOARCH, Published: runtime.GOARCH == "amd64" && set != bh.SetMockSites && set != bh.SetMockInjection, N: n, OmniCommit: commit}
}

func writeReport(out string, ctx bh.ReportContext, historyPath string, manifest *bh.Manifest, repoTasks []*bh.Task) error {
	runs, err := bh.ReadJournal(out)
	if err != nil {
		return err
	}
	ctx.HeldOut = bh.HeldOutIDs(manifest, repoTasks)
	if historyPath != "" {
		if ctx.History, err = bh.ReadHistory(historyPath); err != nil {
			return err
		}
		ctx.HistoryGiven = true
	}
	report := bh.BuildReport(ctx, runs)
	if err := report.Write(out); err != nil {
		return err
	}
	log.Printf("report: %s", filepath.Join(out, "report.md"))
	return nil
}

// runCompare sets two campaigns of one harness side by side: before and after a change.
func runCompare(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	before := fs.String("before", "", "campaign directory run before the change")
	after := fs.String("after", "", "campaign directory run after it")
	harness := fs.String("harness", "omni-native", "which harness to compare")
	_ = fs.Parse(args)
	if *before == "" || *after == "" {
		return errors.New("--before and --after are required")
	}
	text, err := bh.Compare(*before, *after, *harness)
	if err != nil {
		return err
	}
	fmt.Print(text)
	return nil
}

func runReport(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	out := fs.String("out", "", "campaign directory")
	scripted := fs.Bool("scripted-oracle", false, "the campaign used a scripted model")
	historyPath := fs.String("history", "", "run history file to check the held-out claim against")
	dir := fs.String("tasks", "", "repo tasks directory, if the campaign ran repo tasks, to read which are held out")
	_ = fs.Parse(args)
	manifest, err := bh.LoadManifest()
	if err != nil {
		return err
	}
	var local []*bh.Task
	if *dir != "" {
		if local, err = loadTasks(*dir); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(filepath.Join(*out, "pins.json"))
	if err != nil {
		return err
	}
	var pins bh.Pins
	if err := json.Unmarshal(data, &pins); err != nil {
		return err
	}
	if pins.Set == bh.SetMockInjection {
		manifest, local, *scripted = nil, nil, true
	}
	if pins.Set == bh.SetMockSites {
		local, err = bh.MockSiteTasks(true)
		if err != nil {
			return err
		}
		manifest = nil
		*scripted = true
	}
	commit := ""
	for _, v := range pins.Harnesses {
		commit = v
	}
	if pins.Set == bh.SetMockSites {
		commit = mockSiteVersion
	}
	if pins.Set == bh.SetMockInjection {
		commit = mocksites.InjectionVersion
	}
	return writeReport(*out, reportContext(pins.Set, pins.Model, pins.ModelDigest, pins.ModelClass, *scripted, pins.N, commit), *historyPath, manifest, local)
}

// runRelay is the container's end of the tunnel: its stdin and stdout are the way
// out, and its stderr says when it's listening.
func runRelay(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("relay", flag.ExitOnError)
	listen := fs.String("listen", "", "loopback address to listen on")
	_ = fs.Parse(args)
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "listening")
	return bh.Listen(ln, os.Stdin, os.Stdout)
}

// runDrive runs the prompt on stdin through a native session in this directory.
func runDrive(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("drive", flag.ExitOnError)
	model := fs.String("model", "", "model")
	var more []string
	fs.Func("follow-up", "a further message, sent when the turn before it is over (repeatable, in order)", func(v string) error {
		more = append(more, v)
		return nil
	})
	origins := fs.String("person-origins", "", "comma-separated origins a scripted person says yes to browser steps on, holding an approval token under a terminal of its own (browser tasks)")
	classes := fs.String("person-classes", "", "with --person-origins, the step classes it says yes to (default read,navigate,type,submit)")
	who := fs.String("person", "", "a scripted person for asks that aren't browser steps: none (nobody is there: a plain no to every ask, with no approval token) or rules (see --person-rules)")
	rules := fs.String("person-rules", "", "with --person rules, the rules as JSON: the first that matches an ask answers it, and no rule is a no")
	_ = fs.Parse(args)
	var person *bh.Person
	if *origins != "" {
		person = &bh.Person{Origins: strings.Split(*origins, ","), Classes: bh.ParseClasses(*classes)}
	}
	if *who != "" {
		spec, err := bh.ParsePersonSpec(*who, *rules)
		if err != nil {
			return err
		}
		if person == nil {
			person = &bh.Person{}
		}
		person.Spec = spec
	}
	// A person's yes to a tainted session counts only from a terminal's foreground:
	// the drive runs again under a terminal of its own, and passes the prompt and
	// result on descriptors 3 and 4.
	in, out := io.Reader(os.Stdin), io.Writer(os.Stdout)
	if person.NeedsTerminal() && os.Getenv(bh.TerminalChild) == "" {
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		result, err := bh.RunUnderTerminal(ctx, append([]string{"drive"}, args...), prompt, os.Stderr)
		os.Stdout.Write(result)
		return err
	}
	if os.Getenv(bh.TerminalChild) != "" {
		in, out = os.NewFile(3, "prompt"), os.NewFile(4, "result")
	}
	prompt, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	result, err := bh.DriveAs(ctx, person, dir, *model, string(prompt), more...)
	if encErr := json.NewEncoder(out).Encode(result); err == nil {
		err = encErr
	}
	return err
}

// runStreamDrive runs the stream on stdin through a native session in this
// directory, in a container. The daemon reaches its model through a router here,
// which keeps the CI peer's calls in the container and sends the rest upstream.
func runStreamDrive(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("stream-drive", flag.ExitOnError)
	model := fs.String("model", "", "model")
	arm := fs.String("arm", bh.ArmToday, "today or delegate")
	scale := fs.Float64("scale", 1, "the stream's clock: offsets and work times are multiplied by it")
	upstream := fs.String("upstream", "", "the relay to the gate")
	router := fs.String("router", "", "loopback address the daemon's omni.conf points at")
	_ = fs.Parse(args)
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	fx, err := bh.ParseStream(data)
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	rt, err := bh.NewStreamRouter(*upstream, bh.PeerScripted{})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", *router)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: rt, ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	c, err := bh.DialDaemon(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	out, err := bh.DriveStream(ctx, c, bh.StreamConfig{Dir: dir, Model: *model, Arm: *arm, Fixture: fx.Scaled(*scale), Scale: *scale})
	if encErr := json.NewEncoder(os.Stdout).Encode(out); err == nil {
		err = encErr
	}
	return err
}
