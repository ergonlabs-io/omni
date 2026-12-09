package procmem

import (
	"encoding/binary"
	"syscall"
	"unsafe"
)

// GroupMemory counts each process of the run rooted at pgid as the larger of its
// RSS and physical footprint. The run is its group and every descendant, even
// one that left the group or was re-parented. The footprint includes compressed
// pages and GPU allocations that RSS leaves out, so memory pressure cannot hide
// those allocations from a cap.
func GroupMemory(pgid int) (int64, error) {
	return groupMemory(pgid, func(p proc) int64 { return max(p.rss, footprintOf(p.pid)) })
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
