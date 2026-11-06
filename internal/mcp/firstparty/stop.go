package firstparty

import (
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/peer"
)

// Stopping a server is three steps, each only if the one before wasn't enough: its
// pipe closes, which a server that cooperates takes as the end; then SIGTERM; then
// SIGKILL. Each signal goes to the server's process group and to the group of
// everything it started. A browser driver starts Chrome in a process group of its own,
// so the server's group alone misses it, and once the server has gone nothing ties
// Chrome to it any more. So what it started is found while the server is still their
// parent, and looked at again before each signal.
const (
	// termGrace is how long SIGTERM gets before SIGKILL. A Node driver can ignore it,
	// and Chrome takes a moment to write its profile.
	termGrace = 2 * time.Second
	// stopPoll is how often a stop looks for what is left.
	stopPoll = 50 * time.Millisecond
)

// family is a server's processes: the server and everything below it, by PID, with
// when each started, so a PID given to a later process is never signalled.
type family map[int]peer.Process

// familyOf finds the processes under root, as the process table has them now. It is
// empty where the table can't be read, which leaves the server's own group.
func familyOf(root int) family {
	f := family{}
	if p, err := peer.Get(root); err == nil {
		f[root] = p
	}
	f.grow()
	return f
}

// grow adds whatever a process in f has started since, and drops what has gone.
func (f family) grow() {
	table, err := peer.Snapshot()
	if err != nil {
		return
	}
	for pid, p := range f {
		if now, ok := table[pid]; !ok || now.Start != p.Start {
			delete(f, pid)
		}
	}
	for added := true; added; {
		added = false
		for pid, p := range table {
			if _, ok := f[pid]; ok {
				continue
			}
			if _, parent := f[p.PPID]; parent {
				f[pid] = p
				added = true
			}
		}
	}
}

// signal sends sig to the leader's group and to each process in f and its group.
// Never this process's own group, whatever a process in f says.
func (f family) signal(leader int, sig syscall.Signal) {
	own := syscall.Getpgrp()
	_ = syscall.Kill(-leader, sig)
	groups := map[int]bool{leader: true}
	for pid, p := range f {
		if p.PGID > 1 && p.PGID != own && !groups[p.PGID] {
			groups[p.PGID] = true
			_ = syscall.Kill(-p.PGID, sig)
		}
		if pid > 1 && pid != own {
			_ = syscall.Kill(pid, sig)
		}
	}
}

// gone waits up to wait for the leader to have been waited for and everything else in
// f to have exited.
func (f family) gone(done <-chan struct{}, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		select {
		case <-done:
			f.grow()
			if len(f) == 0 {
				return true
			}
		default:
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(stopPoll)
	}
}
