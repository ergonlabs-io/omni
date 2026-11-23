package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"os/exec"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// groupMemory adds up the memory every process in a group holds, each counted
// as the larger of its resident set and its footprint. The footprint is what
// macOS charges a process, and holds what the GPU was given, which the
// resident set leaves out: a model on Metal is mostly that.
func groupMemory(pgid int) int64 {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pid=,pgid=,rss=").Output()
	if err != nil {
		return 0
	}
	var total int64
	for _, line := range bytes.Split(out, []byte("\n")) {
		f := bytes.Fields(line)
		if len(f) != 3 {
			continue
		}
		if g, _ := strconv.Atoi(string(f[1])); g != pgid {
			continue
		}
		pid, _ := strconv.Atoi(string(f[0]))
		kib, _ := strconv.ParseInt(string(f[2]), 10, 64)
		total += max(kib<<10, footprintOf(pid))
	}
	return total
}

// footprintOf is footprint; tests replace it.
var footprintOf = footprint

// footprint is a process's physical footprint, from proc_pid_rusage, or 0.
func footprint(pid int) int64 {
	const (
		callPIDRusage = 9  // PROC_INFO_CALL_PIDRUSAGE
		rusageInfoV0  = 0  // RUSAGE_INFO_V0
		footprintAt   = 72 // ri_phys_footprint: after a 16-byte uuid and seven uint64s
	)
	var buf [96]byte // rusage_info_v0
	_, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, callPIDRusage, uintptr(pid), rusageInfoV0, 0, uintptr(unsafe.Pointer(&buf[0])), 0)
	if errno != 0 {
		return 0
	}
	return int64(binary.LittleEndian.Uint64(buf[footprintAt:]))
}
