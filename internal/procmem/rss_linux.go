package procmem

import (
	"bytes"
	"os"
	"strconv"
)

// GroupRSS adds up the resident memory of every process in a group, from
// /proc. A process that goes meanwhile is skipped.
func GroupRSS(pgid int) (int64, error) {
	snap, err := snapshot()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, p := range snap {
		if p.pgid == pgid {
			total += p.rss
		}
	}
	return total, nil
}

// GroupMemory adds up the resident memory of the run rooted at pid: its group,
// and every descendant even after it has left the group or been re-parented.
func GroupMemory(pgid int) (int64, error) {
	return groupMemory(pgid, func(p proc) int64 { return p.rss })
}

// stat reads one process's /proc entry: ppid, pgrp, start time and rss in pages.
func stat(name string) (ppid, pgrp int, start uint64, rssPages int64, ok bool) {
	b, err := os.ReadFile("/proc/" + name + "/stat")
	if err != nil {
		return
	}
	// The command is in parentheses and can hold anything, so fields count
	// from the last one: state, ppid, pgrp, ... start time, ... rss.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return
	}
	f := bytes.Fields(b[i+1:])
	if len(f) < 22 {
		return
	}
	ppid, _ = strconv.Atoi(string(f[1]))
	pgrp, _ = strconv.Atoi(string(f[2]))
	start, _ = strconv.ParseUint(string(f[19]), 10, 64)
	rssPages, _ = strconv.ParseInt(string(f[21]), 10, 64)
	return ppid, pgrp, start, rssPages, true
}

func snapshot() ([]proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	page := int64(os.Getpagesize())
	var out []proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		ppid, pgrp, _, rss, ok := stat(e.Name())
		if !ok {
			continue
		}
		out = append(out, proc{pid: pid, ppid: ppid, pgid: pgrp, rss: rss * page})
	}
	return out, nil
}

// startOf is when a process started, in clock ticks since boot, which tells it
// from a later process that takes its PID.
var startOf = func(pid int) (uint64, bool) {
	_, _, start, _, ok := stat(strconv.Itoa(pid))
	return start, ok
}
