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
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
)

const usage = `omni-bench — run tasks through coding agents and report how they did

USAGE
    omni-bench sets     --tasks <dir>                 print the fixed sample
    omni-bench validate --tasks <dir> --task <id>     prove a task can be scored
    omni-bench run      --tasks <dir> --out <dir> ... run a paired campaign
    omni-bench report   --out <dir>                   rebuild a campaign's report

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
		"sets": runSets, "validate": runValidate, "run": runCampaign, "report": runReport,
		"relay": runRelay, "drive": runDrive, "install-engine": runInstallEngine, "docs-eval": runDocsEval,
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

func repoRoot() (string, error) { return os.Getwd() }

// runValidate proves a task is usable: doing nothing has to fail, and its reference
// solution has to pass with no network.
func runValidate(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	dir := fs.String("tasks", "", "dataset checkout")
	task := fs.String("task", "", "comma-separated task IDs")
	out := fs.String("out", "", "where to put the results")
	_ = fs.Parse(args)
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
	set := fs.String("set", bh.SetTuning, "tuning, held-out or fixture")
	only := fs.String("only", "", "comma-separated tasks of the set, instead of all of them")
	harnesses := fs.String("harness", "omni-native", "comma-separated: omni-native, opencode, control-null, control-oracle")
	n := fs.Int("n", bh.MinReplicates, "runs per task and harness")
	model := fs.String("model", "", "model name")
	modelURL := fs.String("model-url", "http://127.0.0.1:11434", "the local model server")
	scripted := fs.Bool("scripted-oracle", false, "use a script of each task's reference solution for a model, not a real one")
	limits := fs.Int("scripted-limits", 0, "with --scripted-oracle, refuse this many calls of each run with a 429")
	heldOut := fs.Bool("held-out", false, "required to run the held-out set: it can only be measured, never tuned on")
	maxHold := fs.Duration("max-hold", 30*time.Minute, "how long one run may wait on rate limits")
	_ = fs.Parse(args)

	if *set == bh.SetHeldOut && !*heldOut {
		return errors.New("the held-out set is for measuring, so it has to be asked for with --held-out")
	}
	if *out == "" || *dir == "" || *model == "" {
		return errors.New("--tasks, --out and --model are required")
	}
	manifest, err := bh.LoadManifest()
	if err != nil {
		return err
	}
	var pinned []bh.PinnedTask
	if *set == bh.SetFixture {
		fixtures, err := loadTasks(*dir)
		if err != nil {
			return err
		}
		for _, t := range fixtures {
			pinned = append(pinned, bh.PinnedTask{ID: t.ID})
		}
	} else if pinned, err = manifest.Tasks(*set); err != nil {
		return err
	}
	if *only != "" {
		want := strings.Split(*only, ",")
		for _, id := range want {
			if !slices.ContainsFunc(pinned, func(p bh.PinnedTask) bool { return p.ID == id }) {
				return fmt.Errorf("%s isn't in the %s set", id, *set)
			}
		}
		pinned = slices.DeleteFunc(slices.Clone(pinned), func(p bh.PinnedTask) bool { return !slices.Contains(want, p.ID) })
	}

	repo, err := repoRoot()
	if err != nil {
		return err
	}
	commit, err := bh.GitCommit(ctx, repo)
	if err != nil {
		return err
	}
	cache, err := cacheDir()
	if err != nil {
		return err
	}
	var hs []bh.Harness
	for _, name := range strings.Split(*harnesses, ",") {
		switch name {
		case "omni-native":
			hs = append(hs, bh.Native{Commit: commit, SystemTools: *set == bh.SetFixture})
		case "opencode":
			hs = append(hs, bh.Opencode{})
		case "control-null":
			hs = append(hs, bh.Null{})
		case "control-oracle":
			hs = append(hs, bh.Oracle{})
		default:
			return fmt.Errorf("no harness %q", name)
		}
	}

	digest := "scripted"
	if !*scripted {
		if digest, err = bh.CheckLocalModel(ctx, *modelURL, *model); err != nil {
			return err
		}
	}
	engine := bh.Docker{}
	c := &bh.Campaign{Engine: engine, Binaries: &bh.Binaries{Repo: repo, Cache: cache, Ctx: ctx}, Harnesses: hs,
		Images: map[string]string{}, Model: *model, ModelDigest: digest, Set: *set, N: *n, Out: *out,
		Version: commit, MaxHold: *maxHold, Log: log.Default()}
	for _, p := range pinned {
		t, err := bh.LoadTask(filepath.Join(*dir, p.ID))
		if err != nil {
			return err
		}
		log.Printf("preparing image for %s", p.ID)
		image, err := bh.ImageFor(ctx, engine, t, p.Image)
		if err != nil {
			return fmt.Errorf("image for %s: %w", p.ID, err)
		}
		c.Tasks = append(c.Tasks, t)
		c.Images[p.ID] = image
	}
	c.Backend = func(*bh.Task) (string, func(), error) { return *modelURL, func() {}, nil }
	if *scripted {
		c.Backend = func(t *bh.Task) (string, func(), error) { return scriptedBackend(t, *model, *limits) }
	}
	if err := c.Run(ctx); err != nil {
		return err
	}
	return writeReport(*out, reportContext(*set, *model, digest, *scripted, *n, commit))
}

// scriptedBackend serves a task's reference solution as a model's replies, on a
// loopback port of its own.
func scriptedBackend(t *bh.Task, model string, limits int) (string, func(), error) {
	steps, err := bh.OracleScript(t)
	if err != nil {
		return "", nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: &bh.Scripted{Model: model, Steps: steps, RateLimits: limits, RetryAfter: 1},
		ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return "http://" + ln.Addr().String(), func() { _ = srv.Close() }, nil
}

func reportContext(set, model, digest string, scripted bool, n int, commit string) bh.ReportContext {
	dataset, at := "terminal-bench-2", bh.DatasetCommit
	if set == bh.SetFixture {
		dataset, at = "omni fixtures", commit
	}
	return bh.ReportContext{Set: set, Model: model, ModelDigest: digest, Scripted: scripted, Dataset: dataset,
		Commit: at, HostArch: runtime.GOOS + "/" + runtime.GOARCH, Published: runtime.GOARCH == "amd64", N: n, OmniCommit: commit}
}

func writeReport(out string, ctx bh.ReportContext) error {
	runs, err := bh.ReadJournal(out)
	if err != nil {
		return err
	}
	report := bh.BuildReport(ctx, runs)
	if err := report.Write(out); err != nil {
		return err
	}
	log.Printf("report: %s", filepath.Join(out, "report.md"))
	return nil
}

func runReport(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	out := fs.String("out", "", "campaign directory")
	scripted := fs.Bool("scripted-oracle", false, "the campaign used a scripted model")
	_ = fs.Parse(args)
	data, err := os.ReadFile(filepath.Join(*out, "pins.json"))
	if err != nil {
		return err
	}
	var pins bh.Pins
	if err := json.Unmarshal(data, &pins); err != nil {
		return err
	}
	commit := ""
	for _, v := range pins.Harnesses {
		commit = v
	}
	return writeReport(*out, reportContext(pins.Set, pins.Model, pins.ModelDigest, *scripted, pins.N, commit))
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
	followUp := fs.String("follow-up", "", "a second message, sent when the first turn is over")
	_ = fs.Parse(args)
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	var more []string
	if *followUp != "" {
		more = append(more, *followUp)
	}
	result, err := bh.Drive(ctx, dir, *model, string(prompt), more...)
	if encErr := json.NewEncoder(os.Stdout).Encode(result); err == nil {
		err = encErr
	}
	return err
}
