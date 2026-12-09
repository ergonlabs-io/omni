//go:build darwin || linux

package procmem

import (
	"sync"
	"syscall"
)

// proc is one process as a snapshot of the machine reads it.
type proc struct {
	pid, ppid, pgid int
	rss             int64 // bytes
}

// A process can leave its group with setsid or setpgid, and one whose parent has
// exited is handed to init, so neither the group nor the parent chain can be
// trusted alone. A tracker follows a run's root by group and by parent, and
// remembers every process it has counted, with the start time that tells that
// process from a later one that takes its PID. A remembered process stays
// counted, and gets stopped, however it has since moved or been re-parented.
type tracker struct {
	root      int
	rootStart uint64 // 0 until read
	rootGone  bool   // the root's PID is now someone else's
	seen      map[int]uint64
}

var (
	registryMu sync.Mutex
	registry   = map[int]*tracker{}
)

// trackerFor is the run's tracker, made on its first sample: the callers hand the
// readers only the root's PID.
func trackerFor(root int) *tracker {
	registryMu.Lock()
	defer registryMu.Unlock()
	t := registry[root]
	if t == nil {
		t = &tracker{root: root, seen: map[int]uint64{}}
		registry[root] = t
	}
	return t
}

func forget(root int) {
	registryMu.Lock()
	delete(registry, root)
	registryMu.Unlock()
}

// groupMemory adds up the memory of the run: its group, its descendants, and any
// process it counted earlier.
func groupMemory(root int, held func(proc) int64) (int64, error) {
	snap, err := snapshot()
	if err != nil {
		return 0, err
	}
	t := trackerFor(root)
	registryMu.Lock()
	defer registryMu.Unlock()
	var total int64
	for _, p := range t.members(snap) {
		total += held(p)
	}
	return total, nil
}

// members finds the run's processes in a snapshot and updates what it remembers.
func (t *tracker) members(snap []proc) map[int]proc {
	byPID := make(map[int]proc, len(snap))
	for _, p := range snap {
		byPID[p.pid] = p
	}
	in := map[int]proc{}
	seen := map[int]uint64{}
	add := func(p proc) {
		in[p.pid] = p
		if s, ok := startOf(p.pid); ok {
			seen[p.pid] = s
		}
	}
	// The root counts as a parent only while it is still the process it was.
	if p, ok := byPID[t.root]; ok && !t.rootGone {
		s, ok := startOf(t.root)
		switch {
		case !ok:
		case t.rootStart == 0:
			// Not yet sampled: a root already out of its group may be a stranger
			// that took the PID, so only a group's own leader is believed.
			if p.pgid == t.root {
				t.rootStart = s
				add(p)
			}
		case s == t.rootStart:
			add(p)
		default:
			t.rootGone = true
		}
	}
	for _, p := range snap {
		if p.pgid == t.root {
			add(p)
		}
	}
	// What was counted before still is, if it is the same process.
	for pid, was := range t.seen {
		if _, ok := in[pid]; ok {
			continue
		}
		if p, ok := byPID[pid]; ok {
			if s, ok := startOf(pid); ok && s == was {
				in[pid], seen[pid] = p, s
			}
		}
	}
	// Then whatever is a child of a process that is counted.
	for changed := true; changed; {
		changed = false
		for _, p := range snap {
			if _, ok := in[p.pid]; ok || p.pid == p.ppid {
				continue
			}
			if _, ok := in[p.ppid]; ok {
				add(p)
				changed = true
			}
		}
	}
	t.seen = seen
	return in
}

// Kill stops everything the run holds: its group, each descendant, each
// remembered process, and the group each of those leads. A process the run has
// not yet been sampled with is found by walking from its root.
func Kill(root int) {
	registryMu.Lock()
	defer registryMu.Unlock()
	t := registry[root]
	if t == nil {
		t = &tracker{root: root, seen: map[int]uint64{}}
	}
	delete(registry, root)
	stopped := map[int]bool{}
	var last map[int]proc
	// Stop them first so that none can start another while the rest are found.
	for range 8 {
		snap, err := snapshot()
		if err != nil {
			break
		}
		last = t.members(snap)
		fresh := false
		for pid := range last {
			if !stopped[pid] {
				stopped[pid], fresh = true, true
				_ = syscall.Kill(pid, syscall.SIGSTOP)
			}
		}
		if !fresh {
			break
		}
	}
	for pid, p := range last {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		if p.pgid == pid {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	_ = syscall.Kill(-root, syscall.SIGKILL)
	// A reading that failed still has the processes remembered from earlier.
	if last == nil {
		for pid, was := range t.seen {
			if s, ok := startOf(pid); ok && s == was {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
}
