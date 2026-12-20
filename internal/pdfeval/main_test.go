package pdfeval_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// shared is the home every test's Env uses, with the document stage in it.
var shared struct {
	once   sync.Once
	home   string
	worker string
	stage  *docs.Stage
	err    error
}

// sharedHome is the shared home, its stage, and the worker binary Envs run: this
// package's worker, built once without the race detector.
func sharedHome(t *testing.T) (home string, stage *docs.Stage, worker string) {
	t.Helper()
	shared.once.Do(func() {
		dir, err := os.MkdirTemp("", "pdfeval-home-")
		if err == nil {
			// The sandbox's floor names the home by its real path.
			dir, err = filepath.EvalSymlinks(dir)
		}
		if err == nil {
			err = os.MkdirAll(filepath.Join(dir, ".omni"), 0o700)
		}
		if err != nil {
			shared.err = err
			return
		}
		worker := filepath.Join(dir, "worker")
		if out, err := exec.Command("go", "build", "-o", worker, "../docs/testdata/worker").CombinedOutput(); err != nil {
			shared.err = fmt.Errorf("building the worker: %v\n%s", err, out)
			return
		}
		shared.home, shared.worker = dir, worker
		shared.stage = docs.NewStage(documentengine.Bundle{}, filepath.Join(dir, ".omni"))
	})
	if shared.err != nil {
		t.Fatal(shared.err)
	}
	return shared.home, shared.stage, shared.worker
}

// TestMain lets this test binary be the document worker, as omni's own is.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == docs.Arg {
		os.Exit(docs.Worker(os.Stdin, os.Stdout))
	}
	code := m.Run()
	if shared.stage != nil {
		shared.stage.Close()
		os.RemoveAll(shared.home)
	}
	os.Exit(code)
}
