package sessionlog

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
)

// statStartField is where a process's start time sits in /proc/<pid>/stat,
// counting from the state, the first field after the command.
const statStartField = 19

// processStart returns a stamp of when a process started, or false if there is no
// such process.
func processStart(pid int) (int64, bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	// The command can hold spaces and brackets, so the fields start after the last.
	_, rest, ok := cutLast(data, ')')
	if !ok {
		return 0, false
	}
	fields := bytes.Fields(rest)
	if len(fields) <= statStartField {
		return 0, false
	}
	start, err := strconv.ParseInt(string(fields[statStartField]), 10, 64)
	return start, err == nil
}

func cutLast(b []byte, sep byte) ([]byte, []byte, bool) {
	i := bytes.LastIndexByte(b, sep)
	if i < 0 {
		return nil, nil, false
	}
	return b[:i], b[i+1:], true
}
