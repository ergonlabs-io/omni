package procmem

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// GroupRSS adds up the resident memory of every process in a group, as ps
// reports it. macOS has no /proc, and the daemon runs ps outside any sandbox.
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

var psOutput = func(ctx context.Context) ([]byte, error) {
	return exec.CommandContext(ctx, "/bin/ps", "-A", "-o", "pid=,ppid=,pgid=,rss=").Output()
}

func snapshot() ([]proc, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := psOutput(ctx)
	if err != nil {
		return nil, fmt.Errorf("read process memory with ps: %w", err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, fmt.Errorf("ps returned no process memory readings")
	}
	var all []proc
	for _, line := range bytes.Split(out, []byte("\n")) {
		f := bytes.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 4 {
			return nil, fmt.Errorf("ps returned an invalid process memory reading")
		}
		pid, pidErr := strconv.Atoi(string(f[0]))
		ppid, ppidErr := strconv.Atoi(string(f[1]))
		group, groupErr := strconv.Atoi(string(f[2]))
		kib, rssErr := strconv.ParseInt(string(f[3]), 10, 64)
		if pidErr != nil || ppidErr != nil || groupErr != nil || rssErr != nil || kib < 0 || kib > (1<<63-1)>>10 {
			return nil, fmt.Errorf("ps returned an invalid process memory reading")
		}
		all = append(all, proc{pid: pid, ppid: ppid, pgid: group, rss: kib << 10})
	}
	return all, nil
}

// startOf is when a process started, from proc_pidinfo, which tells it from a
// later process that takes its PID.
var startOf = func(pid int) (uint64, bool) {
	const (
		callPIDInfo = 2   // PROC_INFO_CALL_PIDINFO
		bsdInfo     = 3   // PROC_PIDTBSDINFO
		startAt     = 120 // pbi_start_tvsec, then pbi_start_tvusec
		size        = 136 // sizeof(struct proc_bsdinfo)
	)
	var buf [size]byte
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, callPIDInfo, uintptr(pid), bsdInfo, 0, uintptr(unsafe.Pointer(&buf[0])), size)
	if errno != 0 || n != size {
		return 0, false
	}
	sec := uint64(buf[startAt]) | uint64(buf[startAt+1])<<8 | uint64(buf[startAt+2])<<16 | uint64(buf[startAt+3])<<24 | uint64(buf[startAt+4])<<32 | uint64(buf[startAt+5])<<40 | uint64(buf[startAt+6])<<48 | uint64(buf[startAt+7])<<56
	usec := uint64(buf[startAt+8]) | uint64(buf[startAt+9])<<8 | uint64(buf[startAt+10])<<16 | uint64(buf[startAt+11])<<24
	return sec*1e6 + usec + 1, true
}
