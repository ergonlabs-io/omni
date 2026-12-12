package tools

import (
	"sync"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Orphan is what became of a command whose owner died.
type Orphan int

const (
	// OrphanGone means it isn't running.
	OrphanGone Orphan = iota
	// OrphanStopped means it was running, and has been stopped.
	OrphanStopped
	// OrphanStuck means it was signalled and is still there.
	OrphanStuck
	// OrphanUnproven means its leader has gone and something still has its group
	// ID, which can't be shown to be the same command, so it was left alone.
	OrphanUnproven
)

// Identify says how to find a live process group's leader again later, in this
// boot.
func Identify(pgid int) (event.ProcessRef, error) {
	start, err := processStart(pgid)
	if err != nil {
		return event.ProcessRef{}, err
	}
	boot, err := thisBoot()
	if err != nil {
		return event.ProcessRef{}, err
	}
	return event.ProcessRef{PGID: pgid, Start: start, Boot: boot}, nil
}

var (
	bootOnce sync.Once
	boot     string
	bootErr  error
)

// thisBoot is bootID, read once: a running process stays in its boot.
func thisBoot() (string, error) {
	bootOnce.Do(func() { boot, bootErr = bootID() })
	return boot, bootErr
}

// thisBootsRef says whether ref was made in this boot, and so can name something
// running now. One from before refs named their boot is taken to be this boot's
// only where a start time can't come round again.
func thisBootsRef(ref event.ProcessRef) bool {
	if ref.Boot == "" {
		return !startsRepeat
	}
	now, err := thisBoot()
	return err == nil && now == ref.Boot
}

// StopOrphan ends a command a dead process started: SIGTERM, then SIGKILL once
// grace has passed. A pid is only worth signalling if it is still the same process,
// because nothing stops the system giving that number to something of the user's.
// What carries the command's mark goes too, wherever it is: a mark names nothing
// else, in this boot or any other.
func StopOrphan(ref event.ProcessRef, grace time.Duration) Orphan {
	state := stopOrphanGroup(ref, grace)
	if state == OrphanStuck {
		return state
	}
	found, gone := endMarked(ref.Mark, grace)
	switch {
	case !found:
	case !gone:
		return OrphanStuck
	case state == OrphanGone:
		return OrphanStopped
	}
	return state
}

func stopOrphanGroup(ref event.ProcessRef, grace time.Duration) Orphan {
	if ref.PGID <= 1 || !thisBootsRef(ref) || !groupAlive(ref.PGID) {
		return OrphanGone
	}
	start, err := processStart(ref.PGID)
	switch {
	case err != nil:
		return OrphanUnproven
	case start != ref.Start:
		return OrphanGone
	}
	if stopGroup(ref.PGID, grace) {
		return OrphanStopped
	}
	return OrphanStuck
}

// stopGroup sends a group SIGTERM, then SIGKILL once grace has passed, and says
// whether it has gone.
func stopGroup(pgid int, grace time.Duration) bool {
	p := process{pgid: pgid}
	_ = signalGroup(pgid, syscall.SIGTERM)
	if p.groupGone(grace) {
		return true
	}
	_ = signalGroup(pgid, syscall.SIGKILL)
	return p.groupGone(killWait)
}
