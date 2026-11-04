package main

import (
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// crashAtEnv names a step that deletes something, as "point" or "point:n", and has
// this omni kill itself with SIGKILL the n-th time it gets there. It is how
// internal/testenv shows that a crash at that step leaves a store that reads. It is
// the test's own binary that obeys it: omni itself has no such hook set.
const crashAtEnv = "OMNI_TEST_CRASH_AT"

func crashIfAsked() {
	at := os.Getenv(crashAtEnv)
	if at == "" {
		return
	}
	point, count, _ := strings.Cut(at, ":")
	n, err := strconv.Atoi(count)
	if err != nil || n < 1 {
		n = 1
	}
	var hits atomic.Int64
	sessionlog.SetCrashHook(func(p string) {
		if p != point {
			return
		}
		if hits.Add(1) == int64(n) {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	})
}
