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
