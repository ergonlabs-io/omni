package mcp

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The browser server takes the omni app's own browser, omni Browser, only as the
// daemon names it: by that program's name, with the app's version for it to check, for
// real websites signed out, headless, and keyed by nothing. No test here starts it: each
// case ends at the server's check of its arguments. The live tests drive it when
// OMNI_TEST_APP_BROWSER names one (testAppBrowser).
func TestTheAppsBrowserIsTakenOnlyAsTheDaemonNamesIt(t *testing.T) {
	t.Parallel()
	node, server, _, _ := cftServer(t)
	dir := shortDir(t)
	host := filepath.Join(dir, "omni.app", "Contents", "MacOS", "omni Browser")
	other := filepath.Join(dir, "omni.app", "Contents", "MacOS", "omni")
	for _, p := range []string{host, other} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("not a program\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// --egress is wrong in every case and checked last: a run that gets as far as
	// saying so passed the rest.
	const passed = "--egress must be"
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"omni Browser at a version", []string{"--chrome", host, "--app-browser", "1.0.0"}, passed},
		{"a prerelease", []string{"--chrome", host, "--app-browser", "1.0.0-beta.2"}, passed},
		{"the app's own program", []string{"--chrome", other, "--app-browser", "1.0.0"}, "--app-browser runs only omni Browser"},
		{"no version", []string{"--chrome", host, "--app-browser", ""}, "takes the app's version"},
		{"a version with more in it", []string{"--chrome", host, "--app-browser", "1.0.0 --remote-debugging-port=9222"}, "takes the app's version"},
		{"keyed sign-ins", []string{"--chrome", host, "--app-browser", "1.0.0", "--os-keys"}, "--os-keys"},
		{"a window", []string{"--chrome", host, "--app-browser", "1.0.0", "--headed"}, "headless"},
		{"the practice browser", []string{"--chrome", host, "--app-browser", "1.0.0", "--practice", "--loopback-only"}, "headless"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{server, "--profile", filepath.Join(dir, "profile"), "--egress", "nowhere"}, c.args...)
			cmd := exec.Command(node, args...)
			cmd.Stdin = bytes.NewReader(nil)
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), c.want) {
				t.Fatalf("got %v: %s", err, out)
			}
		})
	}
}
