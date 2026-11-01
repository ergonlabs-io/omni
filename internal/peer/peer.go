// Package peer asks the kernel about the process at the other end of a socket and
// the processes around it. What a client says about itself proves nothing, so
// anything deciding who a client is goes by this.
package peer

// Process is one line of the process table.
type Process struct {
	PID   int
	PPID  int
	PGID  int
	TPGID int    // the foreground process group of its terminal
	TTY   uint64 // its controlling terminal's device, 0 for none
	Start string // when it started, which exec doesn't change and a reused PID does
}

// Foreground reports whether it has a terminal and is what that terminal is running.
func (p Process) Foreground() bool { return p.TTY != 0 && p.PGID == p.TPGID }
