package sessionlog

import "golang.org/x/sys/unix"

// processStart returns a stamp of when a process started, or false if there is no
// such process.
func processStart(pid int) (int64, bool) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(info.Proc.P_pid) != pid {
		return 0, false
	}
	t := info.Proc.P_starttime
	return t.Sec*1_000_000 + int64(t.Usec), true
}
