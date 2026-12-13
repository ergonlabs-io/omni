//go:build unix

package main

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

func TestSessionsMarksAStuckWriterWithItsPID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		w    *api.StuckWriter
		want string
	}{
		{nil, ""},
		{&api.StuckWriter{PID: 4242}, "pid 4242"},
		{&api.StuckWriter{}, "pid unknown"},
	} {
		if got := stuckCell(tc.w); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.w, got, tc.want)
		}
	}
}

func TestKillWriterLeavesAWriterThatIsNotStuck(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	startServe(t, home)
	waitUntil(t, "the daemon", func() bool { return lockPid(home) != 0 })
	c := dialDaemon(t, home)
	createSession(t, c, "calm")

	_, stderr, err := omni(t, env, "session", "kill-writer", "calm", "--yes")
	if code := exitCode(t, err); code != exitUnavailable {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{"isn't stuck", "nothing was ended"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("%q is missing %q", stderr, want)
		}
	}

	if _, stderr, err := omni(t, env, "session", "kill-writer"); exitCode(t, err) != exitUsage {
		t.Errorf("no session: %v, %s", err, stderr)
	}
}
