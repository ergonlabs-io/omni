//go:build unix

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
)

// versionEnv makes the test binary, run as omni, report that version, so one binary
// can play the omni from before an upgrade and the one after.
const versionEnv = "OMNI_TEST_VERSION"

const (
	oldVersion = "1.0.0"
	newVersion = "1.1.0"
)

// upgradeEnv is a home and a user home of the test's own, and an omni of a version.
// HOME is made up so that nothing here can find a service a person installed.
func upgradeEnv(t *testing.T, home, version string) []string {
	t.Helper()
	return []string{config.HomeEnvVar + "=" + home, "HOME=" + t.TempDir(), "XDG_CONFIG_HOME=", versionEnv + "=" + version}
}

func daemonVersionOn(t *testing.T, home string) string {
	t.Helper()
	r, err := daemon.Probe(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	return r.Version
}

// oldDaemon leaves a daemon of oldVersion serving home, as an omni of that version
// would have.
func oldDaemon(t *testing.T, home string) (pid int) {
	t.Helper()
	if _, stderr, err := omni(t, upgradeEnv(t, home, oldVersion), "init"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	waitUntil(t, "the old daemon", func() bool { return daemon.Ready(home) })
	if got := daemonVersionOn(t, home); got != oldVersion {
		t.Fatalf("the daemon is %q", got)
	}
	return lockPid(home)
}

func TestANewerOmniRestartsAnIdleOlderDaemon(t *testing.T) {
	t.Parallel()
	// init is how install.sh ends, and sessions is any command that talks to it.
	for _, command := range []string{"init", "sessions"} {
		t.Run(command, func(t *testing.T) {
			home := serveHome(t)
			pid := oldDaemon(t, home)

			_, stderr, err := omni(t, upgradeEnv(t, home, newVersion), command)
			if err != nil {
				t.Fatalf("%v: %s", err, stderr)
			}
			if want := "restarted the daemon: it was omni 1.0.0, and this is 1.1.0"; !strings.Contains(stderr, want) {
				t.Errorf("stderr %q", stderr)
			}
			if got := daemonVersionOn(t, home); got != newVersion {
				t.Errorf("the daemon is %q", got)
			}
			if lockPid(home) == pid {
				t.Error("the same process is serving")
			}
		})
	}
}

func TestAnOlderOmniLeavesANewerDaemon(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	pid := oldDaemon(t, home)
	_, stderr, err := omni(t, upgradeEnv(t, home, "0.9.0"), "session")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(stderr, "newer than this one (0.9.0)") {
		t.Errorf("stderr %q", stderr)
	}
	if lockPid(home) != pid {
		t.Error("an older omni replaced a newer daemon")
	}
}

func TestAnOlderDaemonInTheMiddleOfATurnIsLeft(t *testing.T) {
	noKeys(t)
	home := serveHome(t)
	asked := make(chan struct{}, 8)
	release := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(model.Close)
	t.Cleanup(func() { close(release) })
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConf(t, home, "[native]\nmodel = \"local-model\"\nbackend = \"fake\"\n\n[backends.fake]\nbase_url = \""+model.URL+"\"\napi_style = \"anthropic\"\n")
	pid := oldDaemon(t, home)
	c := dialDaemon(t, home)
	s := createSession(t, c, "busy one")
	submit(t, c, s.ID, "go", "hello")
	select {
	case <-asked:
	case <-time.After(30 * time.Second):
		t.Fatalf("no model call; the daemon's log is %s", daemon.PathsFor(home).Log)
	}

	newer := upgradeEnv(t, home, newVersion)
	_, stderr, err := omni(t, newer, "session")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	for _, want := range []string{"still omni 1.0.0", `"busy one" is in the middle of a turn`, "omni daemon restart --force"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("%q is missing %q", stderr, want)
		}
	}
	for _, verb := range []string{"restart", "stop", "uninstall"} {
		_, stderr, err := omni(t, newer, "daemon", verb)
		if code := exitCode(t, err); code != exitUnavailable || !strings.Contains(stderr, "daemon "+verb+" --force") {
			t.Errorf("daemon %s: exit %d: %s", verb, code, stderr)
		}
	}
	if lockPid(home) != pid || !daemon.Ready(home) {
		t.Fatal("the busy daemon was touched")
	}

	stdout, stderr, err := omni(t, newer, "daemon", "restart", "--force")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(stdout, "omni 1.1.0") || lockPid(home) == pid {
		t.Errorf("stdout %q", stdout)
	}
}

func TestDaemonStopAndStatus(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := upgradeEnv(t, home, oldVersion)
	say := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := omni(t, env, append([]string{"daemon"}, args...)...)
		if err != nil {
			t.Fatalf("daemon %v: %v: %s", args, err, stderr)
		}
		return stdout
	}
	// Asking about a daemon, or to stop one, never starts one.
	for _, args := range [][]string{{}, {"status"}, {"stop"}} {
		if got := say(args...); !strings.Contains(got, "isn't running") {
			t.Errorf("daemon %v: %q", args, got)
		}
	}
	if daemon.Ready(home) {
		t.Fatal("a daemon was started")
	}
	// restart starts one where there is none.
	if _, stderr, err := omni(t, env, "init"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	waitUntil(t, "a daemon", func() bool { return daemon.Ready(home) })
	say("stop")
	if daemon.Ready(home) {
		t.Fatal("it is still answering")
	}
	if got := say("restart"); !strings.Contains(got, "omni 1.0.0") {
		t.Errorf("restart: %q", got)
	}
	if got := say("stop"); !strings.Contains(got, "stopped the daemon") {
		t.Errorf("stop: %q", got)
	}

	if _, stderr, err := omni(t, env, "daemon", "bounce"); exitCode(t, err) != exitUsage {
		t.Errorf("%v: %s", err, stderr)
	}
}

func TestDaemonUninstallRemovesTheServiceAndSaysWhatIsLeft(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("no service manager")
	}
	home := serveHome(t)
	env := upgradeEnv(t, home, oldVersion)
	// A service manager that has nothing loaded and records what it is asked.
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	for _, name := range []string{"launchctl", "systemctl"} {
		script := "#!/bin/sh\necho \"$@\" >>" + calls + "\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env = append(env, "PATH="+bin+":"+os.Getenv("PATH"))

	if _, stderr, err := omni(t, env, "init"); err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	waitUntil(t, "a daemon", func() bool { return daemon.Ready(home) })
	stdout, stderr, err := omni(t, env, "serve", "--install")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	unit := strings.TrimPrefix(strings.SplitN(stdout, "\n", 2)[0], "wrote ")
	if _, err := os.Stat(unit); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err = omni(t, env, "daemon", "uninstall")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	for _, want := range []string{"removed the service " + unit, "rm -rf " + home, "omni-provider-keys", "the program: rm "} {
		if !strings.Contains(stdout, want) {
			t.Errorf("%q is missing %q", stdout, want)
		}
	}
	if daemon.Ready(home) {
		t.Error("the daemon is still answering")
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Errorf("the unit is still there: %v", err)
	}
	if _, err := os.Stat(config.GlobalConfigPath(home)); err != nil {
		t.Errorf("uninstall deleted the person's config: %v", err)
	}
	// Nothing was loaded from this unit, so nothing was unloaded.
	asked, _ := os.ReadFile(calls)
	for _, not := range []string{"bootout", "disable"} {
		if strings.Contains(string(asked), not) {
			t.Errorf("service manager asked: %s", asked)
		}
	}
}

func TestReadOnlyConfigCommandsStartNoDaemon(t *testing.T) {
	t.Parallel()
	home := serveHome(t)
	env := []string{config.HomeEnvVar + "=" + home}
	writeConf(t, home, "")
	for _, args := range [][]string{{"config", "show"}, {"config", "check"}, {"config", "path"}} {
		if _, stderr, err := omni(t, env, args...); err != nil {
			t.Fatalf("%v: %v: %s", args, err, stderr)
		}
	}
	// A daemon makes the run directory before anything else, and so does starting one.
	if _, err := os.Stat(daemon.PathsFor(home).Dir); !os.IsNotExist(err) {
		t.Errorf("something started a daemon: %v", err)
	}
}

func TestAnUpgradeKeepsARunningWrappedSession(t *testing.T) {
	t.Parallel()
	home := socketHome(t)
	userHome := "HOME=" + t.TempDir()
	r := startWrapped(t, home, t.TempDir(), []string{userHome, versionEnv + "=" + oldVersion}, "--record")
	s := onlySession(t, home)
	r.call(0)
	waitUntil(t, "the first call to be logged", func() bool { return onlySession(t, home).LastSeq >= 2 })
	before := onlySession(t, home).LastSeq
	pid := lockPid(home)

	_, stderr, err := omni(t, upgradeEnv(t, home, newVersion), "init")
	if err != nil {
		t.Fatalf("%v: %s", err, stderr)
	}
	if !strings.Contains(stderr, "restarted the daemon") || lockPid(home) == pid {
		t.Fatalf("no restart: %s", stderr)
	}

	// The agent carries on, and the new daemon has the session it had, whole.
	r.call(1)
	waitUntil(t, "the second call to be logged", func() bool { return onlySession(t, home).LastSeq > before })
	after := onlySession(t, home)
	if after.ID != s.ID || after.State == api.StateUnknown || after.State == api.StateEnded {
		t.Errorf("session %s, state %q", after.ID, after.State)
	}
	if got := daemonVersionOn(t, home); got != newVersion {
		t.Errorf("the daemon is %q", got)
	}
	if got := warnings(r.finish()); len(got) != 0 {
		t.Errorf("warnings: %q", got)
	}
	if r.calls.Load() != 2 {
		t.Errorf("%d calls reached the upstream", r.calls.Load())
	}
}

// On macOS uninstall names the Keychain item omni's Chrome for Testing kept cookies
// under, and how to delete it, warning that other Chromium browsers share it.
func TestUninstallNamesTheBrowsersKeychainItemOnMacOS(t *testing.T) {
	t.Parallel()
	mac := leftBehind("/h", "/bin/omni", "darwin")
	for _, want := range []string{`"Chromium Safe Storage"`, "Other Chromium-based", "security delete-generic-password -s 'Chromium Safe Storage'"} {
		if !strings.Contains(mac, want) {
			t.Errorf("%q is missing %q", mac, want)
		}
	}
	if linux := leftBehind("/h", "/bin/omni", "linux"); strings.Contains(linux, "Safe Storage") {
		t.Errorf("Linux has no such item: %q", linux)
	}
}
