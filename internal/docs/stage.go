package docs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/nodebundle"
)

// stagePrefix names the directories under <omni home>/run that hold a staged
// engine: "docs-<pid>-<random>", the pid being the daemon that staged it.
const stagePrefix = "docs-"

// Stage is one staged copy of the document engine, made on first use and shared
// by every Client given it: the daemon's guard and each session's `omni doc`.
// A copy is about 221 MB and takes about 2 s to make, so a daemon makes one.
// The copy is checked byte by byte against the build's pins as it is made, and
// is never used if it doesn't match. It lives in omni's home, on the sandbox's
// floor, where no command of a session can change it, and is removed by Close.
type Stage struct {
	engine   documentengine.Bundle
	omniHome string

	mu       sync.Mutex
	dir      string // the directory holding the copy, removed by Close
	staged   string // the engine inside it
	nodeDir  string // the directory holding a copy of the Node runtime alone, removed by Close
	node     string // Node inside it
	isClosed bool

	// The PDF engine's compiled form, made once by a priming call: pdfDir holds
	// it and is removed by Close; pdfTried says not to try again after a failure.
	pdfMu    sync.Mutex
	pdfDir   string
	pdfCache string
	pdfTried bool

	// budget is the memory every call made through this Stage shares: see
	// DefaultMemoryBudget.
	budgetOnce sync.Once
	budget     *budget
}

// NewStage returns a Stage. Nothing is staged until a call needs it.
func NewStage(engine documentengine.Bundle, omniHome string) *Stage {
	return &Stage{engine: engine, omniHome: omniHome}
}

// Dir is the staged engine, made now if it hasn't been. Concurrent callers wait
// for the one copy. A Stage that was closed stays closed.
func (s *Stage) Dir() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isClosed {
		return "", errorf(Unavailable, "The document worker has stopped.")
	}
	if s.staged != "" {
		return s.staged, nil
	}
	if !nodebundle.ValidHash(s.engine.Manifest) || s.engine.Root == "" {
		return "", errorf(Unavailable, "The document engine isn't installed. The person can install it with omni setup documents, outside a session.")
	}
	if err := s.engine.Verify(); err != nil {
		if errors.Is(err, documentengine.ErrNotInstalled) {
			return "", errorf(Unavailable, "The document engine isn't installed. The person can install it with omni setup documents, outside a session.")
		}
		return "", errorf(Unavailable, "The document engine isn't the one this build of omni pins, so it won't run.")
	}
	parent := filepath.Join(s.omniHome, "run")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", errorf(Unavailable, "The document engine couldn't be staged.")
	}
	dir, err := os.MkdirTemp(parent, fmt.Sprintf("%s%d-", stagePrefix, os.Getpid()))
	if err != nil {
		return "", errorf(Unavailable, "The document engine couldn't be staged.")
	}
	eng, err := s.engine.Stage(filepath.Join(dir, "engine"))
	if err != nil {
		os.RemoveAll(dir)
		return "", errorf(Unavailable, "The document engine isn't the one this build of omni pins, so it won't run.")
	}
	if err := os.WriteFile(filepath.Join(eng.Dir, scriptName), engineScript, 0o400); err != nil {
		os.RemoveAll(dir)
		return "", errorf(Unavailable, "The document engine couldn't be staged.")
	}
	s.dir, s.staged = dir, eng.Dir
	return s.staged, nil
}

// Node is the pinned Node runtime, staged now if it hasn't been: a copy of the
// runtime bundle alone, checked byte by byte as it is made, in omni's home on the
// sandbox's floor, and removed by Close. It is what omni's script tool (mcp_script)
// runs a model's code on, so that doesn't take staging the whole engine. An engine
// that carries its own Node, as a test's does, has it in its staged copy.
func (s *Stage) Node() (string, error) {
	if s.engine.Node == nil {
		dir, err := s.Dir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, filepath.FromSlash(documentengine.NodePath)), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isClosed {
		return "", errorf(Unavailable, "The document worker has stopped.")
	}
	if s.node != "" {
		return s.node, nil
	}
	if err := s.engine.Node.Verify(); err != nil {
		if errors.Is(err, nodebundle.ErrNotInstalled) {
			return "", errorf(Unavailable, "omni's Node runtime isn't installed. The person can install it with omni setup documents, outside a session.")
		}
		return "", errorf(Unavailable, "omni's Node runtime isn't the one this build of omni pins, so it won't run.")
	}
	parent := filepath.Join(s.omniHome, "run")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", errorf(Unavailable, "omni's Node runtime couldn't be staged.")
	}
	dir, err := os.MkdirTemp(parent, fmt.Sprintf("%s%d-", stagePrefix, os.Getpid()))
	if err != nil {
		return "", errorf(Unavailable, "omni's Node runtime couldn't be staged.")
	}
	d, err := s.engine.Node.Stage(filepath.Join(dir, "node"))
	if err != nil {
		os.RemoveAll(dir)
		return "", errorf(Unavailable, "omni's Node runtime isn't the one this build of omni pins, so it won't run.")
	}
	s.nodeDir, s.node = dir, d.Node
	return s.node, nil
}

func (s *Stage) closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isClosed
}

// Close removes the staged copy. Calls after it fail.
func (s *Stage) Close() error {
	s.pdfMu.Lock()
	var err error
	if s.pdfDir != "" {
		err = os.RemoveAll(s.pdfDir)
		s.pdfDir, s.pdfCache = "", ""
	}
	s.pdfTried = true
	s.pdfMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.isClosed = true
	for _, dir := range []string{s.dir, s.nodeDir} {
		if dir == "" {
			continue
		}
		if rerr := os.RemoveAll(dir); err == nil {
			err = rerr
		}
	}
	s.dir, s.staged, s.nodeDir, s.node = "", "", "", ""
	return err
}

// pdfCacheDir is the PDF engine's compile cache, made now by prime if it
// hasn't been: a directory in omni's home, on the sandbox's floor, that the
// worker can read and never write. Empty is no cache, and the worker compiles
// the engine itself, which is slower and uses more memory but works. A failed
// priming isn't tried again for the Stage's life.
func (s *Stage) pdfCacheDir(prime func(into string) error) string {
	if s.closed() {
		return ""
	}
	s.pdfMu.Lock()
	defer s.pdfMu.Unlock()
	if s.pdfCache != "" || s.pdfTried {
		return s.pdfCache
	}
	s.pdfTried = true
	parent := filepath.Join(s.omniHome, "run")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return ""
	}
	dir, err := os.MkdirTemp(parent, fmt.Sprintf("%s%d-", stagePrefix, os.Getpid()))
	if err != nil {
		return ""
	}
	cache := filepath.Join(dir, "pdfium")
	if err := prime(cache); err != nil {
		os.RemoveAll(dir)
		return ""
	}
	s.pdfDir, s.pdfCache = dir, cache
	return cache
}

// RemoveStale removes the staged engines a daemon that crashed left under the
// omni home's run directory. Call it once, as a daemon starts, holding the
// home. A directory named for a process that is still running is kept: it may
// be another omni's. One with no pid in its name was made by a build before
// stages were shared, and is removed.
func RemoveStale(omniHome string) error {
	parent := filepath.Join(omniHome, "run")
	entries, err := os.ReadDir(parent)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var first error
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), stagePrefix)
		if !ok || !e.IsDir() {
			continue
		}
		if pid, _, found := strings.Cut(rest, "-"); found {
			if n, err := strconv.Atoi(pid); err == nil && n != os.Getpid() && alive(n) {
				continue
			}
		}
		if err := os.RemoveAll(filepath.Join(parent, e.Name())); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// alive says whether a process with this pid exists. A pid we may not signal
// still exists.
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
