package tools

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// szomb is p_stat for a zombie.
const szomb = 5

// groupMembers lists the group's live processes.
func groupMembers(pgid int) ([]int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, p := range procs {
		if p.Proc.P_stat != szomb {
			pids = append(pids, int(p.Proc.P_pid))
		}
	}
	return pids, nil
}

// processTable lists the system's live processes.
func processTable() ([]proc, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	table := make([]proc, 0, len(procs))
	for _, p := range procs {
		if p.Proc.P_stat != szomb {
			table = append(table, proc{int(p.Proc.P_pid), int(p.Eproc.Ppid), int(p.Eproc.Pgid)})
		}
	}
	return table, nil
}

// startsRepeat says whether processStart's answer can come round again after a
// reboot. On macOS it is a time of day, which doesn't.
const startsRepeat = false

// bootID names this boot: when it began.
func bootID() (string, error) {
	t, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec), nil
}

// processStart says when a live process started, which exec doesn't change.
func processStart(pid int) (string, error) {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	if int(p.Proc.P_pid) != pid || p.Proc.P_stat == szomb {
		return "", errors.New("tools: no such process")
	}
	t := p.Proc.P_starttime
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec), nil
}
