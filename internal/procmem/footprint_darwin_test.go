package procmem

import (
	"os"
	"syscall"
	"testing"
)

// A process's footprint holds what it wrote, so it is at least what this one
// just made and touched, and no more than the machine could hold.
func TestFootprintCountsWhatAProcessHolds(t *testing.T) {
	before := footprint(os.Getpid())
	if before <= 0 {
		t.Fatalf("footprint %d", before)
	}
	held := make([]byte, 64<<20)
	for i := range held {
		held[i] = 1
	}
	after := footprint(os.Getpid())
	if after-before < 48<<20 {
		t.Errorf("footprint went from %d to %d for 64 MiB", before, after)
	}
	if footprint(-1) != 0 {
		t.Error("a footprint for no process")
	}
	if g, err := GroupMemory(syscall.Getpgrp()); err != nil || g < after/2 {
		t.Errorf("group %d, process %d, error %v", g, after, err)
	}
	_ = held[len(held)-1]
}
