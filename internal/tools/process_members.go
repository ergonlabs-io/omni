//go:build unix && !darwin

package tools

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// groupMembers only exists for macOS, whose killpg refuses more than others.
func groupMembers(int) ([]int, error) {
	return nil, errors.New("tools: group members are not listed on this platform")
}

// processStart says when a live process started, in clock ticks since boot, which
// exec doesn't change. A platform with no /proc gets an error, and so no record.
func processStart(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	// The command name can hold anything, so the fields start after its last ')'.
	stat := string(data)
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
	// state is field 3 of proc(5) and starttime 22, and this starts at 3.
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return "", errors.New("tools: no such process")
	}
	return fields[19], nil
}
