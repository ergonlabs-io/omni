//go:build unix

package headless

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// An agent that has to be signalled is signalled as a group, so what it started goes
// with it.
func TestStoppingTheAgentStopsWhatItStarted(t *testing.T) {
	dir := t.TempDir()
	store := sessionlog.NewStore(filepath.Join(dir, "sessions"))
	log, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "ses_test", Kind: "wrapped:claude", Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	// An agent that doesn't leave when its input closes, with a child of its own.
	script, pidFile := filepath.Join(dir, "claude"), filepath.Join(dir, "child")
	text := "#!/bin/sh\nsleep 60 &\necho $! >" + pidFile + ".tmp\nmv " + pidFile + ".tmp " + pidFile + "\nwait\n"
	if err := os.WriteFile(script, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Claude, Spec{Path: script, Dir: dir, Log: leased{log, lease}, Env: os.Environ(), Label: "Claude Code"})
	}()

	child := 0
	for deadline := time.Now().Add(10 * time.Second); child == 0 && time.Now().Before(deadline); {
		if data, err := os.ReadFile(pidFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	if child == 0 {
		t.Fatal("the agent started nothing")
	}
	defer syscall.Kill(child, syscall.SIGKILL)

	cancel()
	select {
	case <-done:
	case <-time.After(3 * stopGrace):
		t.Fatal("Run didn't return")
	}
	for deadline := time.Now().Add(5 * time.Second); !errors.Is(syscall.Kill(child, 0), syscall.ESRCH); {
		if time.Now().After(deadline) {
			t.Fatal("the agent's child is still running")
		}
		time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
}
