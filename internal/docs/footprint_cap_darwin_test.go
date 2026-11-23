package docs

import (
	"os/exec"
	"reflect"
	"syscall"
	"testing"
)

// The memory cap counts what macOS compressed out of a worker's resident set. The
// memory test's engine can't make macOS compress on cue, so it would pass with
// the cap reading RSS alone; these fail if it does. groupMemory takes a process's
// footprint where that is above its resident set, and the cap reads groupMemory.
func TestTheMemoryCapCountsTheFootprint(t *testing.T) {
	if reflect.ValueOf(memoryOf).Pointer() != reflect.ValueOf(groupMemory).Pointer() {
		t.Fatal("the memory cap doesn't read groupMemory")
	}
	sleeper := exec.Command("/bin/sleep", "30")
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sleeper.Process.Kill(); sleeper.Wait() })
	pid := sleeper.Process.Pid
	resident := groupMemory(pid)
	if resident <= 0 || resident > 64<<20 {
		t.Fatalf("a sleep holds %d", resident)
	}
	// As if most of what it held had been compressed: small resident set, large
	// footprint.
	saved := footprintOf
	t.Cleanup(func() { footprintOf = saved })
	footprintOf = func(p int) int64 {
		if p == pid {
			return 1 << 30
		}
		return saved(p)
	}
	if got := groupMemory(pid); got < 1<<30 {
		t.Fatalf("group of a process with a 1 GiB footprint holds %d", got)
	}
}
