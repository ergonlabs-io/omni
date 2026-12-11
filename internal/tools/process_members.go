//go:build unix && !darwin

package tools

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// groupMembers only exists for macOS, whose killpg refuses more than others.
func groupMembers(int) ([]int, error) {
	return nil, errors.New("tools: group members are not listed on this platform")
}

// processTable lists the system's live processes. A platform with no /proc gets an
// error, and so finds no process that has left its group.
func processTable() ([]proc, error) {
	dirs, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var table []proc
	for _, dir := range dirs {
		pid, err := strconv.Atoi(dir.Name())
		if err != nil {
			continue
		}
		fields, err := procStat(pid)
		if err != nil {
			continue // it has gone since the listing
		}
		parent, _ := strconv.Atoi(fields[1])
		group, _ := strconv.Atoi(fields[2])
		table = append(table, proc{pid, parent, group})
	}
	return table, nil
}

// startsRepeat says whether processStart's answer can come round again after a
// reboot. Clock ticks since boot do.
const startsRepeat = true

// bootID names this boot, as the kernel does.
func bootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("tools: no boot id")
	}
	return id, nil
}

// processStart says when a live process started, in clock ticks since boot, which
// exec doesn't change. A platform with no /proc gets an error, and so no record.
func processStart(pid int) (string, error) {
	fields, err := procStat(pid)
	if err != nil {
		return "", err
	}
	return fields[19], nil
}

// procStat reads a live process's stat fields, from state, which is field 3 of
// proc(5), so ppid is [1], pgrp [2] and starttime [19].
func procStat(pid int) ([]string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil, err
	}
	// The command name can hold anything, so the fields start after its last ')'.
	stat := string(data)
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return nil, errors.New("tools: no such process")
	}
	return fields, nil
}
