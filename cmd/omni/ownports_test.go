package main

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/profile"
)

func heldPort(t *testing.T, home string, port int) bool {
	t.Helper()
	held, err := ownports.Ports(home)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(held, port)
}

// The model proxy's port is noted, or the launch is refused wherever a daemon could
// be running; only with no run directory to hold a daemon does it go ahead without.
func TestHoldProxyPort(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	release, err := holdProxyPort(home, "127.0.0.1:4242")
	if err != nil || !heldPort(t, home, 4242) {
		t.Fatalf("not noted: %v", err)
	}
	release()
	if heldPort(t, home, 4242) {
		t.Fatal("still noted once released")
	}

	// A run directory whose list can't be written: a daemon could be there.
	broken := t.TempDir()
	if err := os.MkdirAll(daemon.PathsFor(broken).Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownports.Dir(broken), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := holdProxyPort(broken, "127.0.0.1:4242"); err == nil {
		t.Fatal("served with a run directory it couldn't note the port in")
	}

	// No run directory, and none can be made: a home in a folder that can't be
	// written. No daemon can be there either. Root writes there all the same.
	t.Run("no run directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write a folder that is shut to writing")
		}
		locked := t.TempDir()
		if err := os.Chmod(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(locked, 0o700) })
		missing := filepath.Join(locked, "omni")
		if release, err := holdProxyPort(missing, "127.0.0.1:4242"); err != nil {
			t.Fatalf("refused with no run directory: %v", err)
		} else {
			release()
		}
		if _, err := os.Stat(daemon.PathsFor(missing).Dir); err == nil {
			t.Fatal("a run directory was made after all")
		}
	})

	// Something else where the run directory goes: no daemon can be there.
	none := t.TempDir()
	if err := os.WriteFile(daemon.PathsFor(none).Dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if release, err := holdProxyPort(none, "127.0.0.1:4242"); err != nil {
		t.Fatalf("refused with no daemon possible: %v", err)
	} else {
		release()
	}
}

// The idle hooks are omni's own port while they listen.
func TestIdleHooksAreOmnisOwnPort(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	d := planIdle(home, &api.Host{}, profile.Lookup("claude"), nil, []string{"CLAUDE_CONFIG_DIR=" + t.TempDir()}, nudgeFromSession)
	if d.hooks == nil {
		d.close()
		t.Fatalf("no hooks: %q", d.unavailable)
	}
	_, p, _ := net.SplitHostPort(strings.TrimPrefix(d.hooks.Origin(), "http://"))
	port, _ := strconv.Atoi(p)
	if !heldPort(t, home, port) {
		t.Errorf("the hooks' port %d isn't noted", port)
	}
	d.close()
	if heldPort(t, home, port) {
		t.Errorf("the hooks' port %d is still noted", port)
	}

	// A home that can't take the note gets no hooks.
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "run"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	x := planIdle(bad, &api.Host{}, profile.Lookup("claude"), nil, []string{"CLAUDE_CONFIG_DIR=" + t.TempDir()}, nudgeFromSession)
	defer x.close()
	if x.hooks != nil || x.unavailable == "" {
		t.Errorf("hooks without their port noted: %+v", x)
	}
}
