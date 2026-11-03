package firstparty_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/enablement"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
)

// driverScript is the fake server's script in a fake driver bundle. The bundle's Node
// is this test binary, which serves when it is given the script.
const driverScript = "fake-server.js"

// installDriver puts a fake driver bundle among the rig's shipped servers and returns
// a launcher that runs on it.
func installDriver(t *testing.T, r *rig) (*firstparty.Launcher, driver.Bundle) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	node, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(r.root, "build")
	for path, body := range map[string][]byte{driver.NodePath: node, driverScript: []byte("// mock server\n")} {
		p := filepath.Join(build, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := driver.WriteManifest(build, driver.Platform())
	if err != nil {
		t.Fatal(err)
	}
	b := driver.Bundle{Root: r.root, Platform: driver.Platform(), Manifest: sum}
	if err := os.MkdirAll(filepath.Dir(b.Dir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(build, b.Dir()); err != nil {
		t.Fatal(err)
	}
	def := firstparty.Definition{Name: name, Script: driverScript, Level: enablement.Mock, Args: []string{"mock-arg"}}
	l := firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def}, Driver: b, Enabled: func() []string { return *r.on.Load() }})
	t.Cleanup(l.Close)
	return l, b
}

func TestAServerRunsOnACheckedCopyOfTheDriver(t *testing.T) {
	r := newRig(t)
	l, b := installDriver(t, r)
	p := r.launch(t, l)

	got := firstpartytest.Whoami(t, p)
	staged := filepath.Join(filepath.Dir(p.Socket()), "driver")
	if exe, _ := filepath.EvalSymlinks(got.Executable); exe != filepath.Join(staged, "bin", "node") {
		t.Errorf("ran %s, not the staged Node in %s", got.Executable, staged)
	}
	if want := []string{filepath.Join(staged, driverScript), "mock-arg"}; len(got.Args) != 3 || got.Args[1] != want[0] || got.Args[2] != want[1] {
		t.Errorf("args %q, want the staged script then %q", got.Args, want)
	}
	p.Stop()
	r.empty(t)
	if err := b.Verify(); err != nil {
		t.Errorf("the installed bundle after a launch: %v", err)
	}
}

func TestAChangedDriverDoesNotRun(t *testing.T) {
	r := newRig(t)
	l, b := installDriver(t, r)
	if err := os.WriteFile(filepath.Join(b.Dir(), "planted.js"), []byte("// mock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := l.Launch(context.Background(), name)
	if !errors.Is(err, driver.ErrNotPinned) || !strings.Contains(err.Error(), "won't run") || !strings.Contains(err.Error(), "planted.js") {
		t.Fatalf("got %v, want a refusal naming planted.js", err)
	}
	r.empty(t)
}

func TestNoDriverNoLaunch(t *testing.T) {
	r := newRig(t)
	def := firstparty.Definition{Name: name, Script: driverScript, Level: enablement.Mock}
	l := firstparty.New(firstparty.Options{Dir: r.dir, Root: r.root, Catalog: []firstparty.Definition{def}, Enabled: func() []string { return *r.on.Load() }})
	t.Cleanup(l.Close)
	if _, err := l.Launch(context.Background(), name); err == nil || !strings.Contains(err.Error(), "no browser driver") {
		t.Fatalf("got %v", err)
	}
	r.empty(t)
}
