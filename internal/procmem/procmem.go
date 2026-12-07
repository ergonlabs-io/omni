// Package procmem measures the memory a process group holds, for the daemon to hold
// a confined worker to a cap: the document worker, and a script's runner.
package procmem

// MaxReadFailures bounds how long a cap may go unchecked while transient memory
// read failures are retried at the caller's sampling interval.
const MaxReadFailures = 3
