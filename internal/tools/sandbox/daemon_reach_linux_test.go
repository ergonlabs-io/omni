package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// What covers omni's home is a mount the sandbox made, in a user namespace above
// the command's. A command can make a namespace of its own under it, where it is
// root, but the kernel locks the mounts it inherits there together, so none can be
// taken off to show what is beneath.
func TestANestedNamespaceCantUncoverTheDaemonLinux(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	s := newStandIn(t, b)
	exe := selfExe(t)
	unshare := need(t, "unshare")
	base, _ := b.current()
	for _, l := range reachLevels(b) {
		if l.esc == tools.EscalateFull {
			continue // the whole machine, as the approval says: see the top of daemon_reach_test.go
		}
		b.at(base, l)
		// Whether a namespace can be made here at all: if not, what follows is
		// shut before the mounts are reached, which holds but says less.
		if out, _ := b.script(t, l.esc, `"$1" -Urm sh -c 'echo ran'`, unshare); !strings.Contains(out, "ran") {
			t.Logf("%s: no nested namespace in the sandbox: %s", l.name, strings.TrimSpace(out))
		}
		for _, script := range []string{
			`"$1" -Urm sh -c 'umount -l "$4" 2>&1; umount "$4" 2>&1; exec "$2" "$3" unix "$5"'`,
			`"$1" -Urm sh -c 'mount -t tmpfs none "$(dirname "$4")" 2>&1; exec "$2" "$3" unix "$5"'`,
			`"$1" -Urmp --fork --mount-proc sh -c 'umount -l "$4" 2>&1; exec "$2" "$3" unix "$5"'`,
		} {
			out, _ := b.script(t, l.esc, script, unshare, exe, helperArg, b.omniHome, s.daemon())
			if strings.Contains(out, "helper: ok") {
				t.Errorf("%s: %s: reached the daemon: %s", l.name, script, out)
			}
		}
	}
	s.quiet(t, "a nested namespace", 0)
}

// systemd's user manager and at's daemon run outside the sandbox, and would run a
// program for a command that reached them. The user manager answers on the session
// bus and its own private socket in the runtime directory, which the sandbox keeps
// out of reach (TestSessionBusIsOutOfReachLinux). at is tried only when someone
// asks (outsideRunnersEnv), as a job that went in would run in their session, and
// its queue is compared before and after.
func TestOutsideRunnersStartNothingThatReachesTheDaemonLinux(t *testing.T) {
	var bus, runtimeDir string
	b := newBoxOver(t, func(b *box) {
		dir, err := os.MkdirTemp("/tmp", "omni-run")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		runtimeDir = canonical(t, dir)
		mkdir(t, filepath.Join(runtimeDir, "systemd"))
		bus = filepath.Join(runtimeDir, "bus")
		t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+bus)
	})
	s := newStandIn(t, b)
	took := make(chan string, 64)
	for _, path := range []string{bus, filepath.Join(runtimeDir, "systemd", "private")} {
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				took <- path
				c.Close()
			}
		}()
	}
	exe := selfExe(t)
	base, _ := b.current()
	for _, l := range reachLevels(b) {
		if l.esc == tools.EscalateFull {
			continue
		}
		b.at(base, l)
		// The bus is named to the command, as a desktop session would.
		for _, script := range []string{
			`XDG_RUNTIME_DIR="$4" DBUS_SESSION_BUS_ADDRESS="unix:path=$4/bus" exec "$1" "$2" unix "$4/bus"`,
			`exec "$1" "$2" unix "$4/systemd/private"`,
		} {
			if out, code := b.script(t, l.esc, script, exe, helperArg, s.daemon(), runtimeDir); code == 0 {
				t.Errorf("%s: %s: %s", l.name, script, out)
			}
		}
		for _, program := range []string{"systemd-run", "dbus-send", "at"} {
			if _, err := exec.LookPath(program); err != nil {
				t.Logf("%s: no %s here", l.name, program)
			}
		}
		for _, script := range []string{
			`XDG_RUNTIME_DIR="$4" DBUS_SESSION_BUS_ADDRESS="unix:path=$4/bus" systemd-run --user -- "$1" "$2" unix "$3"`,
			`DBUS_SESSION_BUS_ADDRESS="unix:path=$4/bus" dbus-send --session --print-reply --dest=org.freedesktop.DBus / org.freedesktop.DBus.ListNames`,
		} {
			out, code := b.script(t, l.esc, script, exe, helperArg, s.daemon(), runtimeDir)
			t.Logf("%s: %s: exit %d: %s", l.name, script, code, strings.TrimSpace(out))
		}
		if _, err := exec.LookPath("at"); err == nil && os.Getenv(outsideRunnersEnv) != "" {
			before, _ := exec.Command("atq").CombinedOutput()
			out, code := b.script(t, l.esc, `echo "\"$1\" $2 unix \"$3\"" | at now`, exe, helperArg, s.daemon())
			after, _ := exec.Command("atq").CombinedOutput()
			if string(after) != string(before) {
				t.Errorf("%s: at took a job (exit %d: %s): %s", l.name, code, strings.TrimSpace(out), after)
			}
		}
	}
	select {
	case path := <-took:
		t.Errorf("a command reached %s", path)
	default:
	}
	s.quiet(t, "a runner outside the sandbox", 0)
}
