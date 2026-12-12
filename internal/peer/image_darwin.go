package peer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Exec returns what a live process is running. The path is the kernel's, from the
// vnode the process executed, so it is the file and not a link to it.
func Exec(pid int) (Image, error) {
	const (
		callPIDInfo  = 2    // PROC_INFO_CALL_PIDINFO
		pidPathInfo  = 11   // PROC_PIDPATHINFO
		maxPathBytes = 4096 // PROC_PIDPATHINFO_MAXSIZE
	)
	var buf [maxPathBytes]byte
	_, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, callPIDInfo, uintptr(pid), pidPathInfo, 0, uintptr(unsafe.Pointer(&buf[0])), maxPathBytes)
	if errno != 0 {
		return Image{}, errno
	}
	path := string(buf[:max(0, bytes.IndexByte(buf[:], 0))])
	if path == "" {
		return Image{}, errors.New("peer: the kernel names no file for this process")
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return Image{}, err
	}
	args, env, err := parseProcArgs(raw)
	if err != nil {
		return Image{}, err
	}
	return Image{Path: path, Args: args, Env: env}, nil
}

// parseProcArgs reads KERN_PROCARGS2: argc, the path exec was given, padding, then
// argc arguments and the environment, each ending in a NUL.
func parseProcArgs(raw []byte) (args, env []string, err error) {
	if len(raw) < 4 {
		return nil, nil, errors.New("peer: short procargs")
	}
	argc := int(binary.LittleEndian.Uint32(raw))
	rest := raw[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return nil, nil, errors.New("peer: no exec path in procargs")
	}
	rest = rest[end:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	for len(rest) > 0 {
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			end = len(rest)
		}
		s := string(rest[:end])
		rest = rest[min(end+1, len(rest)):]
		if len(args) < argc {
			args = append(args, s)
			continue
		}
		if s == "" {
			break
		}
		env = append(env, s)
	}
	if len(args) < argc {
		return nil, nil, errors.New("peer: short argument list in procargs")
	}
	return args, env, nil
}
