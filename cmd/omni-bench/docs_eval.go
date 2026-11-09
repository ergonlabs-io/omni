package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	bh "github.com/ergonlabs-io/omni/internal/benchharness"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/bundles"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// runInstallEngine installs the document engine and the Node runtime it runs on in
// this omni home, from their archives in a folder, as a packaged omni's first start
// does. It runs in an eval's container, where nothing can fetch them.
func runInstallEngine(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("install-engine", flag.ExitOnError)
	dir := fs.String("dir", "", "the folder holding the engine's and the Node runtime's .tar.gz")
	_ = fs.Parse(args)
	home, err := config.Home()
	if err != nil {
		return err
	}
	b, err := documentengine.ForThisBuild(filepath.Join(home, "servers"))
	if err != nil {
		return err
	}
	var logged []string
	item := bundles.Item{Name: "document engine", Word: "documents", Bundle: b.Shared()}
	bundles.Settle([]bundles.Item{item}, *dir, time.Now(), func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) })
	if err := b.Verify(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.Join(logged, "; "))
	}
	return nil
}

// docConfig is one column of the document eval: an arm and the policy that
// stands in for the model.
type docConfig struct {
	Arm     bh.DocArm
	Persona string
}

func (c docConfig) String() string { return c.Arm.Name + "/" + c.Persona }

// docConfigs are the columns a run can pick from.
var docConfigs = map[string]docConfig{
	"shell":       {bh.ArmShell, "shell"},
	"python":      {bh.ArmPython, "python"},
	"doc":         {bh.ArmDoc, "omni"},
	"guard":       {bh.ArmGuard, "omni"},
	"doc-habit":   {bh.ArmDoc, "python"},
	"guard-habit": {bh.ArmGuard, "python"},
	"doc-shell":   {bh.ArmDoc, "shell"},
	"guard-shell": {bh.ArmGuard, "shell"},
}

// DocRow is one line of an eval's results.
type DocRow struct {
	Config string `json:"config"`
	// Calls is how many model calls the scripted policy served, Heard how many of
	// them came after a document check had told it something.
	Calls int `json:"model_calls"`
	Heard int `json:"heard_check"`
	*bh.RunResult
}

// runDocsEval runs the document tasks through the arms, offline, with scripted
// policies for a model. Nothing here reaches a model or the network.
func runDocsEval(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("docs-eval", flag.ExitOnError)
	docops := fs.String("docops", "", "a DocOps checkout")
	engineArchive := fs.String("engine", "", "the document engine archive for linux/arm64 or amd64, as make document-engine leaves it")
	out := fs.String("out", "", "where results go")
	only := fs.String("only", "", "comma-separated task keys; default all")
	modelURL := fs.String("model-url", "", "a model on this machine, instead of the scripted policies. Prepared, not run: hosted models stay off until the sandbox review and a human-approved budget")
	model := fs.String("model", "", "with --model-url, the model's name")
	configs := fs.String("configs", "shell,python,doc,guard,doc-habit,guard-habit", "comma-separated columns, or null for the do-nothing control")
	_ = fs.Parse(args)
	if *docops == "" || *out == "" {
		return errors.New("--docops and --out are required")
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
	if *modelURL != "" {
		if *model == "" {
			return errors.New("--model-url needs --model")
		}
		// The one place that refuses anything but a model on loopback.
		if _, err := bh.CheckLocalModel(ctx, *modelURL, *model); err != nil {
			return err
		}
	}
	engine := bh.Docker{}
	bins := &bh.Binaries{Repo: repo, Cache: cache, Ctx: ctx}
	tasksDir := filepath.Join(*out, "tasks")
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	journal, err := os.OpenFile(filepath.Join(*out, "results.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer journal.Close()

	for _, dt := range bh.DocCatalog {
		if *only != "" && !strings.Contains(","+*only+",", ","+dt.Key+",") {
			continue
		}
		dir, err := bh.MakeDocTask(*docops, dt, tasksDir)
		if err != nil {
			return err
		}
		task, err := bh.LoadTask(dir)
		if err != nil {
			return err
		}
		image, err := bh.ImageFor(ctx, engine, task, "")
		if err != nil {
			return fmt.Errorf("image for %s: %w", dt.Key, err)
		}
		for _, name := range strings.Split(*configs, ",") {
			row, err := runDocConfig(ctx, engine, bins, task, image, name, *engineArchive, *modelURL, *model, filepath.Join(*out, "runs", dt.Key, name), commit)
			if err != nil {
				return err
			}
			b, _ := json.Marshal(row)
			fmt.Fprintf(journal, "%s\n", b)
			log.Printf("%s %-12s %s reward=%v extra=%s", dt.Key, name, row.Status, row.Reward, row.Extra)
		}
	}
	return nil
}

func runDocConfig(ctx context.Context, engine bh.Docker, bins *bh.Binaries, task *bh.Task, image, name, archive, modelURL, model, dir, commit string) (*DocRow, error) {
	cfg := RunConfigFor(task, image, dir, commit)
	cfg.Engine, cfg.Binaries = engine, bins
	if name == "null" {
		cfg.Harness = bh.DocControl{}
		return &DocRow{Config: name, RunResult: bh.Run(ctx, cfg)}, nil
	}
	c, ok := docConfigs[name]
	if !ok {
		return nil, fmt.Errorf("no column %q", name)
	}
	if modelURL != "" {
		cfg.ModelURL, cfg.Model = modelURL, model
		cfg.Harness = bh.DocNative{Native: bh.Native{Commit: commit, SystemTools: true}, Arm: c.Arm, Persona: "model", EngineArchive: archive}
		return &DocRow{Config: name, RunResult: bh.Run(ctx, cfg)}, nil
	}
	policy, err := bh.LoadPolicy(task.ID, c.Persona)
	if err != nil {
		return nil, err
	}
	scripted := &bh.Reactive{Model: "scripted-doc", Steps: policy.Steps, Repair: policy.Repair, Done: "Yes, the file is ready."}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: scripted, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	cfg.ModelURL, cfg.Model = "http://"+ln.Addr().String(), "scripted-doc"
	cfg.Harness = bh.DocNative{Native: bh.Native{Commit: commit, SystemTools: true}, Arm: c.Arm, Persona: c.Persona, EngineArchive: archive}
	res := bh.Run(ctx, cfg)
	return &DocRow{Config: name, Calls: scripted.Calls(), Heard: int(scripted.Heard.Load()), RunResult: res}, nil
}

// RunConfigFor is the part of a run's configuration that doesn't depend on the column.
func RunConfigFor(task *bh.Task, image, dir, commit string) bh.RunConfig {
	return bh.RunConfig{Task: task, Image: image, Replicate: 1, Attempt: 1, Dir: dir, MaxHold: time.Minute, Version: commit}
}
