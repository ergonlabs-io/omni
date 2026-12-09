package peer

import (
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// Of returns the PID that connected a Unix socket, 0 if there's no telling. macOS
// updates this as a socket is used, so a caller reads it once, as it accepts.
func Of(conn net.Conn) int {
	var pid int
	control(conn, func(fd int) {
		if got, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID); err == nil {
			pid = got
		}
	})
	return pid
}

// UID returns the user that connected a Unix socket, and false if the kernel won't
// say. It is the kernel's answer from when the connection was made, not the
// client's.
func UID(conn net.Conn) (uint32, bool) {
	var uid uint32
	var ok bool
	control(conn, func(fd int) {
		if cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED); err == nil {
			uid, ok = cred.Uid, true
		}
	})
	return uid, ok
}

// Snapshot returns every live process by PID.
func Snapshot() (map[int]Process, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	table := make(map[int]Process, len(procs))
	for i := range procs {
		if p, ok := process(&procs[i]); ok {
			table[p.PID] = p
		}
	}
	return table, nil
}

// Get returns one live process.
func Get(pid int) (Process, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return Process{}, err
	}
	p, ok := process(info)
	if !ok || p.PID != pid {
		return Process{}, errors.New("peer: no such process")
	}
	return p, nil
}

// noDevice is NODEV, and szomb a process that has exited and not been waited for.
const (
	noDevice = -1
	szomb    = 5
)

func process(k *unix.KinfoProc) (Process, bool) {
	if k.Proc.P_stat == szomb {
		return Process{}, false
	}
	p := Process{
		PID:   int(k.Proc.P_pid),
		PPID:  int(k.Eproc.Ppid),
		PGID:  int(k.Eproc.Pgid),
		TPGID: int(k.Eproc.Tpgid),
		Start: fmt.Sprintf("%d.%06d", k.Proc.P_starttime.Sec, k.Proc.P_starttime.Usec),
	}
	if k.Eproc.Tdev != noDevice {
		p.TTY = uint64(uint32(k.Eproc.Tdev))
	}
	return p, true
}
