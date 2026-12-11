package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Helpers is where omni writes down the processes it starts for itself rather than
// as a command, each in a process group of its own: a script's runner, a document
// worker, the OCR model's server. A call's command is on its session's log, so a
// new daemon finds it there; these are on no log, and the daemon that watched them
// is the only thing that would end them. So each has a file in a folder of the omni
// home while it runs, saying how to find it again, and a daemon that starts stops
// what one that died left (StopHelpersLeft). A nil *Helpers writes nothing.
type Helpers struct {
	dir   string
	owner event.ProcessRef
}

// helperRecord is one file of a Helpers folder.
type helperRecord struct {
	What    string           `json:"what"`
	Owner   event.ProcessRef `json:"owner"`
	Process event.ProcessRef `json:"process"`
}

// NewHelpers writes to dir, which is made if need be, for this process.
func NewHelpers(dir string) *Helpers {
	owner, err := Identify(os.Getpid())
	if err != nil {
		owner = event.ProcessRef{PGID: os.Getpid()}
	}
	return &Helpers{dir: dir, owner: owner}
}

// Record writes down the process group pgid leads, which has just started, until
// forget is called, once it has gone. A process that can't be written down still
// runs: it is no worse off than before there was a record, and the caller still
// stops it while it lives.
func (h *Helpers) Record(what string, pgid int) (forget func()) {
	if h == nil {
		return func() {}
	}
	ref, err := Identify(pgid)
	if err != nil {
		return func() {}
	}
	data, err := json.Marshal(helperRecord{What: what, Owner: h.owner, Process: ref})
	if err != nil {
		return func() {}
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return func() {}
	}
	f, err := os.CreateTemp(h.dir, fmt.Sprintf("%d-*.json", pgid))
	if err != nil {
		return func() {}
	}
	name := f.Name()
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(name)
		return func() {}
	}
	return func() { os.Remove(name) }
}

// StopHelpersLeft stops the processes written down in dir by an omni that has
// gone, each only if it is still the process that was written down, and says what
// it did through logf. A record whose omni is still running is left: it may be
// another omni's. One whose process couldn't be stopped is kept, so the next start
// tries again.
func StopHelpersLeft(dir string, grace time.Duration, logf func(string, ...any)) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	self, _ := Identify(os.Getpid())
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var r helperRecord
		if json.Unmarshal(data, &r) != nil || r.Process.PGID <= 1 {
			os.Remove(path) // half written as its omni died, or not one of these
			continue
		}
		if r.Owner != self && r.Owner.PGID > 0 && sameProcess(r.Owner) {
			continue
		}
		switch StopOrphan(r.Process, grace) {
		case OrphanStopped:
			logf("stopped the %s a stopped omni left running as process group %d", r.What, r.Process.PGID)
		case OrphanStuck:
			logf("the %s a stopped omni left running as process group %d could not be stopped", r.What, r.Process.PGID)
			continue
		case OrphanUnproven:
			logf("left process group %d alone: the %s a stopped omni started there has gone, and what is left can't be shown to be it", r.Process.PGID, r.What)
		}
		os.Remove(path)
	}
	return nil
}

// Recorded is what is written down in h's folder now, by any omni.
func (h *Helpers) Recorded() ([]event.ProcessRef, error) {
	entries, err := os.ReadDir(h.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var refs []event.ProcessRef
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(h.dir, e.Name()))
		if err != nil {
			continue
		}
		var r helperRecord
		if json.Unmarshal(data, &r) == nil {
			refs = append(refs, r.Process)
		}
	}
	return refs, nil
}
