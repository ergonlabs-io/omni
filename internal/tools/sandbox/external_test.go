//go:build unix

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// externalSetup is a fake home with a key on the floor, and a session with one
// read-write folder and one read-only one, in sandbox.external.
type externalSetup struct {
	sb               *Sandbox
	home, rw, ro, sk string
}

func newExternal(t *testing.T) externalSetup {
	t.Helper()
	root := canonical(t, t.TempDir())
	home := mkdir(t, filepath.Join(root, "home"))
	key := write(t, filepath.Join(home, ".ssh", "id_ed25519"), "not a real key\n")
	rw := mkdir(t, filepath.Join(home, "work"))
	ro := mkdir(t, filepath.Join(home, "docs"))
	write(t, filepath.Join(ro, "notes.txt"), "hello\n")
	// A backend that can't work, so that a test passes only if External never asks for one.
	backendFor = func(string) (backend, error) { return nil, errors.New("no backend for external") }
	t.Cleanup(func() { backendFor = newBackend })
	sb, err := New(Options{
		Policy: func() (Policy, error) {
			return Policy{Folders: []event.Folder{{Path: rw, Access: event.AccessRW}, {Path: ro, Access: event.AccessRO}}}, nil
		},
		Home:     home,
		OmniHome: filepath.Join(root, "omni"),
		External: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	return externalSetup{sb: sb, home: home, rw: rw, ro: ro, sk: key}
}

func TestExternalRunsCommandsAsTheyAre(t *testing.T) {
	e := newExternal(t)
	if !e.sb.External() {
		t.Fatal("External() is false")
	}
	if e.sb.ShutsOwnPorts() {
		t.Error("a session omni doesn't sandbox says omni's ports are shut to it")
	}
	argv := []string{"/bin/sh", "-c", "echo hi"}
	got, err := e.sb.Confine(tools.Command{Argv: argv, Dir: e.rw, Env: []string{"PATH=/usr/bin:/bin"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Argv, argv) || got.Wrapped || len(got.ExtraFiles) != 0 {
		t.Errorf("command changed: %+v", got)
	}
	// It does run, which is the point.
	c := exec.Command(got.Argv[0], got.Argv[1:]...)
	c.Env, c.Dir = got.Env, got.Dir
	out, err := c.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "hi" {
		t.Errorf("ran: %q, %v", out, err)
	}
}

func TestExternalStillStripsTheEnvironment(t *testing.T) {
	e := newExternal(t)
	got, err := e.sb.Confine(tools.Command{
		Argv: []string{"/bin/true"}, Dir: e.rw,
		Env: []string{"PATH=/usr/bin:/bin", "ANTHROPIC_API_KEY=sk-ant-not-real", "AWS_SECRET_ACCESS_KEY=x", "HOME=" + e.home, "LD_PRELOAD=/tmp/x.so"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range got.Env {
		name, value, _ := strings.Cut(kv, "=")
		switch name {
		case "ANTHROPIC_API_KEY", "AWS_SECRET_ACCESS_KEY", "LD_PRELOAD":
			t.Errorf("%s reached the command", name)
		case "HOME":
			if value == e.home {
				t.Error("HOME is the real home")
			}
		}
	}
	if !slices.Contains(got.Env, envMarker+"=1") || !slices.Contains(got.Env, "PATH=/usr/bin:/bin") {
		t.Errorf("env: %v", got.Env)
	}
}

func TestExternalStillChecksReadAndEdit(t *testing.T) {
	e := newExternal(t)
	outside := write(t, filepath.Join(e.home, "elsewhere.txt"), "x\n")
	for name, c := range map[string]struct {
		err  error
		want error
	}{
		"read in a folder":          {e.sb.CheckRead(filepath.Join(e.ro, "notes.txt")), nil},
		"read a key":                {e.sb.CheckRead(e.sk), ErrProtected},
		"read outside the folders":  {e.sb.CheckRead(outside), ErrOutside},
		"write in a rw folder":      {e.sb.CheckWrite(filepath.Join(e.rw, "new.txt")), nil},
		"write in a ro folder":      {e.sb.CheckWrite(filepath.Join(e.ro, "notes.txt")), ErrReadOnly},
		"write outside the folders": {e.sb.CheckWrite(outside), ErrOutside},
		"write a key":               {e.sb.CheckWrite(e.sk), ErrProtected},
	} {
		t.Run(name, func(t *testing.T) {
			if !errorsIs(c.err, c.want) {
				t.Errorf("got %v, want %v", c.err, c.want)
			}
		})
	}
	held, err := e.sb.Held()
	if err != nil || !slices.Contains(held, e.ro) {
		t.Errorf("held %v, %v", held, err)
	}
}

func TestExternalExplainsNothing(t *testing.T) {
	e := newExternal(t)
	// What the sandbox would say about these isn't so: nothing here refused them.
	for _, out := range []string{"curl: (6) Could not resolve host: example.com", "touch: /etc/x: Permission denied", "bwrap: setting up uid map: Permission denied"} {
		if got := e.sb.Explain(out); got != "" {
			t.Errorf("%q: %q", out, got)
		}
	}
}

// failingBackend fails the probe the way a host that can't sandbox does.
type failingBackend struct{ passthrough }

func (failingBackend) wrap(_ *Sandbox, _ *plan, argv []string, _ string) ([]string, []*os.File, error) {
	return []string{"/bin/sh", "-c", "echo 'bwrap: No permissions to creating new namespace' >&2; exit 1"}, nil, nil
}

func TestNoSilentFallbackToExternal(t *testing.T) {
	backendFor = func(string) (backend, error) { return failingBackend{}, nil }
	defer func() { backendFor = newBackend }()
	sb, err := New(Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: t.TempDir(),
	})
	if err == nil {
		sb.Close()
		t.Fatal("a host that can't sandbox got a session")
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Errorf("got %v", err)
	}
	// The way out is said, and nothing more.
	if !strings.Contains(err.Error(), "external = true") {
		t.Errorf("no remedy: %v", err)
	}
}

func TestExternalRemedyIsPlain(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"darwin", "linux"} {
		if r := remedy(goos); !strings.Contains(r, "[sandbox]") || !strings.Contains(r, "no sandbox of omni's") {
			t.Errorf("%s: %q", goos, r)
		}
	}
}
