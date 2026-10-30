package sandbox

import (
	"encoding/binary"
	"fmt"
	"os"
	"syscall"
)

// Linux audit architectures, and what seccomp's data offers at which offset.
const (
	auditArchAMD64 = 0xC000003E
	auditArchARM64 = 0xC00000B7

	dataNr   = 0
	dataArch = 4
	dataArg0 = 16

	x32Bit = 0x40000000

	retAllow = 0x7FFF0000
	retErrno = 0x00050000

	bpfLdAbsW = 0x20
	bpfJeqK   = 0x15
	bpfJgeK   = 0x35
	bpfRetK   = 0x06

	afInet   = 2
	afInet6  = 10
	afPacket = 17
	afVsock  = 40
)

// seccompArch holds the numbers that differ by architecture. io_uring's are
// the same on both.
type seccompArch struct {
	audit  uint32
	socket uint32
	x32    bool
}

var seccompArches = map[string]seccompArch{
	"amd64": {auditArchAMD64, 41, true},
	"arm64": {auditArchARM64, 198, false},
}

var ioUringCalls = []uint32{425, 426, 427}

type bpfInsn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

// seccompProgram builds a filter that lets everything through but sockets a
// session has no business with. The new network namespace already does the work;
// this covers what crosses one. AF_VSOCK reaches a VM's host whatever the
// namespace, and io_uring can open a socket without calling socket. A process
// of any other architecture is refused outright, since it would get different
// numbers, and on x86 a different way of making the call.
func seccompProgram(arch string, network bool) ([]bpfInsn, error) {
	a, ok := seccompArches[arch]
	if !ok {
		return nil, fmt.Errorf("%w: no seccomp filter for %s", ErrUnavailable, arch)
	}
	deny := []uint32{afVsock}
	if !network {
		deny = append(deny, afInet, afInet6, afPacket)
	}

	const refuse = -1 // a jump target, resolved below
	type step struct {
		insn bpfInsn
		// Where a jump goes if taken: refuse, or 0 to fall through.
		taken int
	}
	var prog []step
	add := func(code uint16, k uint32, taken int) {
		prog = append(prog, step{bpfInsn{code: code, k: k}, taken})
	}

	add(bpfLdAbsW, dataArch, 0)
	prog = append(prog, step{bpfInsn{code: bpfJeqK, jt: 1, k: a.audit}, 0})
	add(bpfRetK, retErrno|uint32(syscall.EPERM), 0)
	add(bpfLdAbsW, dataNr, 0)
	if a.x32 {
		add(bpfJgeK, x32Bit, refuse)
	}
	for _, nr := range ioUringCalls {
		add(bpfJeqK, nr, refuse)
	}
	prog = append(prog, step{bpfInsn{code: bpfJeqK, jt: 1, k: a.socket}, 0})
	add(bpfRetK, retAllow, 0)
	add(bpfLdAbsW, dataArg0, 0)
	for _, af := range deny {
		add(bpfJeqK, af, refuse)
	}
	add(bpfRetK, retAllow, 0)
	last := len(prog)
	add(bpfRetK, retErrno|uint32(syscall.EPERM), 0)

	out := make([]bpfInsn, len(prog))
	for i, s := range prog {
		if s.taken == refuse {
			s.insn.jt = uint8(last - i - 1)
		}
		out[i] = s.insn
	}
	return out, nil
}

// seccompFile returns the compiled filter as a file with no name, positioned at
// its start. No name means a command can't reach it to rewrite the filter for
// the commands after it.
func seccompFile(arch string, network bool) (*os.File, error) {
	prog, err := seccompProgram(arch, network)
	if err != nil {
		return nil, err
	}
	data := make([]byte, 0, len(prog)*8)
	for _, in := range prog {
		data = binary.LittleEndian.AppendUint16(data, in.code)
		data = append(data, in.jt, in.jf)
		data = binary.LittleEndian.AppendUint32(data, in.k)
	}
	f, err := os.CreateTemp("", "omni-seccomp-")
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	if err := os.Remove(f.Name()); err != nil {
		f.Close()
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		f.Close()
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	return f, nil
}
