package main

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
)

func TestDeviceIsNamedOnce(t *testing.T) {
	t.Parallel()
	env := []string{config.HomeEnvVar + "=" + t.TempDir()}
	out, stderr, err := omni(t, env, "device")
	if err != nil || strings.TrimSpace(out) == "" {
		t.Fatalf("%q %q %v", out, stderr, err)
	}
	out, stderr, err = omni(t, env, "device", "priya-mac")
	if err != nil || out != "priya-mac\n" {
		t.Fatalf("%q %q %v", out, stderr, err)
	}
	out, _, err = omni(t, env, "device")
	if err != nil || out != "priya-mac\n" {
		t.Fatalf("%q %v", out, err)
	}
	if _, stderr, err := omni(t, env, "device", "priya-laptop"); err == nil || !strings.Contains(stderr, "already has a name") {
		t.Errorf("a second name: %q %v", stderr, err)
	}
	if _, stderr, err := omni(t, env, "device", "mac"); err == nil || !strings.Contains(stderr, "person-device") {
		t.Errorf("a bad name: %q %v", stderr, err)
	}
}
