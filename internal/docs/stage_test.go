package docs_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/scriptrun"
)

func stagedDirs(t *testing.T, omniHome string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(omniHome, "run", "docs-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// installedEngine installs the engine in the rig's omni home.
func installedEngine(t *testing.T, r *rig) documentengine.Bundle {
	t.Helper()
	return installEngine(t, filepath.Join(r.omniHome, "servers"))
}

// One daemon stages one engine: sessions' clients that share a Stage, calling at
// once, make one copy between them; it goes when the daemon's Stage is closed,
// and closing a session's client doesn't take it from the others.
func TestSharedStageServesConcurrentClientsOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	b := installedEngine(t, r)
	stage := docs.NewStage(b, r.omniHome)
	client := func() *docs.Client {
		return docs.New(docs.Options{Engine: b, OmniHome: r.omniHome, Home: r.home, Stage: stage,
			Folders: func() []event.Folder { return []event.Folder{{Path: r.project, Access: event.AccessRW}} }})
	}
	a, c := client(), client()
	doc := r.write(t, "a.docx", base("docx").zip(t))
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cl := a
			if i%2 == 1 {
				cl = c
			}
			res, err := cl.Do(context.Background(), docs.Request{Op: docs.OpInspect, Input: doc})
			if err != nil {
				errs <- err
				return
			}
			res.RemoveOutput()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if docs.IsKind(err, docs.Unavailable) && strings.Contains(err.Error(), "sandbox") {
			t.Skipf("sandbox unavailable: %v", err)
		}
		t.Fatal(err)
	}
	dirs := stagedDirs(t, r.omniHome)
	if len(dirs) != 1 || !strings.HasPrefix(filepath.Base(dirs[0]), fmt.Sprintf("docs-%d-", os.Getpid())) {
		t.Fatalf("staged copies: %v", dirs)
	}
	// A session ending doesn't take the engine from the daemon or the others.
	a.Close()
	if len(stagedDirs(t, r.omniHome)) != 1 {
		t.Fatal("a session's client removed the shared engine")
	}
	if res, err := c.Do(context.Background(), docs.Request{Op: docs.OpInspect, Input: doc}); err != nil {
		t.Fatalf("another client after one closed: %v", err)
	} else {
		res.RemoveOutput()
	}
	// The daemon stopping removes it, and nothing stages another.
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	if d := stagedDirs(t, r.omniHome); len(d) != 0 {
		t.Fatalf("left after the daemon stopped: %v", d)
	}
	if _, err := c.Do(context.Background(), docs.Request{Op: docs.OpRead, Input: doc}); !docs.IsKind(err, docs.Unavailable) {
		t.Fatalf("a call after the daemon stopped: %v", err)
	}
	if d := stagedDirs(t, r.omniHome); len(d) != 0 {
		t.Fatalf("staged again after stopping: %v", d)
	}
}

// A client given no Stage keeps its own, removed by its own Close.
func TestClientWithoutAStageStagesItsOwn(t *testing.T) {
	if testing.Short() {
		t.Skip("installs and runs the document engine")
	}
	r := newRig(t)
	c := realClient(t, r)
	doc := r.write(t, "a.docx", base("docx").zip(t))
	res, err := do(t, c, docs.Request{Op: docs.OpInspect, Input: doc})
	if err != nil {
		t.Fatal(err)
	}
	res.RemoveOutput()
	if len(stagedDirs(t, r.omniHome)) != 1 {
		t.Fatalf("staged: %v", stagedDirs(t, r.omniHome))
	}
	c.Close()
	if d := stagedDirs(t, r.omniHome); len(d) != 0 {
		t.Fatalf("left after Close: %v", d)
	}
}

// A copy that doesn't match the build's pins is never staged or used.
func TestStageRefusesAnEngineThatDoesNotMatchItsPins(t *testing.T) {
	if testing.Short() {
		t.Skip("installs the document engine")
	}
	r := newRig(t)
	b := installedEngine(t, r)
	var victim string
	filepath.WalkDir(b.Dir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && victim == "" && strings.HasSuffix(p, ".js") {
			victim = p
		}
		return nil
	})
	if victim == "" {
		t.Skip("no script to alter")
	}
	data, _ := os.ReadFile(victim)
	if err := os.WriteFile(victim, append(data, []byte("\n// altered\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	stage := docs.NewStage(b, r.omniHome)
	defer stage.Close()
	if _, err := stage.Dir(); !docs.IsKind(err, docs.Unavailable) || !strings.Contains(err.Error(), "pins") {
		t.Fatalf("an altered engine: %v", err)
	}
	if d := stagedDirs(t, r.omniHome); len(d) != 0 {
		t.Fatalf("a copy was left: %v", d)
	}
}

// Starting a daemon removes what a crashed one left, and only that.
func TestRemoveStaleKeepsOnlyLiveOwners(t *testing.T) {
	home := t.TempDir()
	run := filepath.Join(home, "run")
	live := fmt.Sprintf("docs-%d-keep", os.Getppid())
	for _, name := range []string{
		"docs-999999999-dead",                    // a pid no process has
		"docs-123456789",                         // a build before stages were shared
		fmt.Sprintf("docs-%d-mine", os.Getpid()), // this pid, reused: nothing of this process's is staged yet
		live,
		"other-thing",
	} {
		if err := os.MkdirAll(filepath.Join(run, name, "engine"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(run, "docs-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := docs.RemoveStale(home); err != nil {
		t.Fatal(err)
	}
	var left []string
	entries, _ := os.ReadDir(run)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := map[string]bool{live: true, "other-thing": true, "docs-file": true}
	if len(left) != len(want) {
		t.Fatalf("left: %v", left)
	}
	for _, n := range left {
		if !want[n] {
			t.Errorf("kept %s", n)
		}
	}
	if err := docs.RemoveStale(filepath.Join(home, "missing")); err != nil {
		t.Fatalf("no run directory: %v", err)
	}
}

// The Stage stages omni's pinned Node runtime on its own for the script tool: once,
// checked, in omni's home, and gone when the Stage closes. mcp_script's runner runs on
// it, under its permission model and the sandbox.
func TestStageStagesTheNodeRuntimeForScripts(t *testing.T) {
	if testing.Short() {
		t.Skip("installs the Node runtime")
	}
	r := newRig(t)
	if _, err := docs.NewStage(documentengine.Bundle{}, r.omniHome).Node(); err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("no engine installed: %v", err)
	}
	stage := docs.NewStage(installedEngine(t, r), r.omniHome)
	node, err := stage.Node()
	if err != nil {
		t.Fatal(err)
	}
	if again, err := stage.Node(); err != nil || again != node {
		t.Fatalf("staged twice: %s, %s, %v", node, again, err)
	}
	if !strings.HasPrefix(node, filepath.Join(r.omniHome, "run")+string(filepath.Separator)) {
		t.Errorf("Node is staged at %s", node)
	}
	runner := scriptrun.NodeRunner(node, r.home, r.omniHome)
	var reserved int64
	runner.Reserve = func(ctx context.Context, n int64) (func(), error) {
		reserved = n
		return stage.ReserveMemory(ctx, n)
	}
	out, err := runner.Run(context.Background(), scriptrun.Job{Code: "return typeof process === 'undefined' ? 1 + 1 : 'process'", Limit: 10 * time.Second,
		Do: func(context.Context, scriptrun.Step, scriptrun.Hold) scriptrun.Reply { return scriptrun.Reply{} }})
	var refused *scriptrun.Refused
	if errors.As(err, &refused) && strings.Contains(refused.Reason, "sandbox") {
		t.Skipf("no sandbox here: %v", err)
	}
	if err != nil || out.Failed() || !strings.Contains(out.Text(""), "--- returned ---\n2\n") {
		t.Fatalf("a script on the staged Node: %v failed=%v %q", err, out.Failed(), out.Text("header"))
	}
	if reserved != scriptrun.DefaultMaxRSS {
		t.Errorf("reserved %d", reserved)
	}
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(node); !os.IsNotExist(err) {
		t.Errorf("Node is still staged after Close: %v", err)
	}
}
