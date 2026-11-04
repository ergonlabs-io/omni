package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// A host without unprivileged user namespaces, such as a default container, is
// refused unless sandbox.external is on, and then it runs commands.
func TestHostWithoutUserNamespaces(t *testing.T) {
	// What bubblewrap says, and does, when it can't make a user namespace.
	bwrap := write(t, filepath.Join(t.TempDir(), "bwrap"),
		"#!/bin/sh\necho 'bwrap: No permissions to creating new namespace, likely because the kernel does not allow non-privileged user namespaces.' >&2\nexit 1\n")
	if err := os.Chmod(bwrap, 0o755); err != nil {
		t.Fatal(err)
	}
	backendFor = func(string) (backend, error) { return bubblewrap{path: bwrap, arch: runtime.GOARCH}, nil }
	defer func() { backendFor = newBackend }()
	opts := Options{
		Policy:   func() (Policy, error) { return Policy{}, nil },
		Home:     t.TempDir(),
		OmniHome: t.TempDir(),
	}

	_, err := New(opts)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("without external: %v", err)
	}
	for _, want := range []string{"user namespaces", "external = true"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal doesn't say %q: %v", want, err)
		}
	}

	opts.External = true
	sb, err := New(opts)
	if err != nil {
		t.Fatalf("with external: %v", err)
	}
	defer sb.Close()
	cmd, err := sb.Confine(tools.Command{Argv: []string{"/bin/sh", "-c", "echo ran"}, Dir: sb.Scratch(), Env: os.Environ()})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Argv[0] == bwrap {
		t.Fatal("external still went through bubblewrap")
	}
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir = cmd.Env, cmd.Dir
	out, err := c.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ran" {
		t.Errorf("ran: %q, %v", out, err)
	}
}
