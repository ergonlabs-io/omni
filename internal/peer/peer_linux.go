package peer

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Of returns the PID that connected a Unix socket, 0 if there's no telling, which
// includes a process in another PID namespace.
func Of(conn net.Conn) int {
	var pid int
	control(conn, func(fd int) {
		if cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			pid = int(cred.Pid)
		}
	})
	return pid
}

// UID returns the user that connected a Unix socket, and false if the kernel won't
// say.
func UID(conn net.Conn) (uint32, bool) {
	var uid uint32
	var ok bool
	control(conn, func(fd int) {
		if cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			uid, ok = cred.Uid, true
		}
	})
	return uid, ok
}

// Snapshot returns every live process by PID.
func Snapshot() (map[int]Process, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	table := make(map[int]Process, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		// One that has gone since the listing is one that isn't there.
		if p, err := Get(pid); err == nil {
			table[pid] = p
		}
	}
	return table, nil
}

// Get returns one live process.
func Get(pid int) (Process, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return Process{}, err
	}
	return parseStat(pid, string(data))
}

// parseStat reads proc(5)'s stat. The command name can hold anything, so the fields
// start after its last ')', with state at [0], ppid [1], pgrp [2], tty_nr [4],
// tpgid [5] and starttime [19].
func parseStat(pid int, stat string) (Process, error) {
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return Process{}, errors.New("peer: no such process")
	}
	var numbers [4]int
	for i, at := range []int{1, 2, 4, 5} {
		n, err := strconv.Atoi(fields[at])
		if err != nil {
			return Process{}, err
		}
		numbers[i] = n
	}
	return Process{
		PID: pid, PPID: numbers[0], PGID: numbers[1], TTY: uint64(uint32(numbers[2])), TPGID: numbers[3], Start: fields[19],
	}, nil
}
