package sandbox

import (
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestSocketFamiliesLinux(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, family := range []string{"2", "10", "40"} {
		if out, code := b.helper(t, tools.EscalateNone, "socket", family); code == 0 {
			t.Errorf("family %s opened: %s", family, out)
		}
	}
	if out, code := b.helper(t, tools.EscalateNone, "socket", "1"); code != 0 {
		t.Errorf("Unix sockets should open: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "2"); code != 0 {
		t.Errorf("AF_INET with network: %s", out)
	}
	// The namespace is the command's own, so a Unix socket reaches no more than with
	// no network, and the bridge needs one to reach the proxy.
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "1"); code != 0 {
		t.Errorf("AF_UNIX with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "40"); code == 0 {
		t.Errorf("AF_VSOCK with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateFull, "io_uring", "x"); code == 0 {
		t.Errorf("io_uring opened: %s", out)
	}
}

// An abstract socket has a name and no path, so no mount can hide it. It belongs
// to a network namespace, and only full keeps the host's.
func TestAbstractSocketsLinux(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	b := newBox(t)
	stream := "@" + filepath.Base(b.omniHome) + "-stream"
	gram := "@" + filepath.Base(b.omniHome) + "-gram"
	seq := "@" + filepath.Base(b.omniHome) + "-seq"

	l, err := net.Listen("unix", stream)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	g, err := net.ListenPacket("unixgram", gram)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	s, err := net.Listen("unixpacket", seq)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	shut := func(name string, esc tools.Escalation) {
		t.Helper()
		for _, c := range [][2]string{
			{"unix", stream}, {"unixgram", gram},
			{"pair-stream", stream}, {"pair-dgram", gram}, {"pair-seqpacket", seq},
		} {
			if out, code := b.helper(t, esc, c[0], c[1]); code == 0 {
				t.Errorf("%s: %s reached %s: %s", name, c[0], c[1], out)
			}
		}
	}
	shut("no grant", tools.EscalateNone)
	shut("network escalation", tools.EscalateNetwork)
	if out, code := b.helper(t, tools.EscalateFull, "unix", stream); code != 0 {
		t.Errorf("full escalation is said to reach these: %s", out)
	}
	b.set(func(p *Policy) { p.Network = true })
	shut("network grant", tools.EscalateNone)
}

func TestFullEscalationWithALinkedPathEntry(t *testing.T) {
	b := newBoxOver(t, func(*box) { t.Setenv("PATH", "/usr/bin:/bin") })
	if info, err := os.Lstat("/bin"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		unmet(t, "/bin isn't a link here")
	}
	if out, code := b.shEsc(t, tools.EscalateFull, "echo ran"); code != 0 || out != "ran\n" {
		t.Errorf("exit %d: %s", code, out)
	}
}

// A second command can start while the first holds the place it needs, and then
// the first can end. Removing the placeholder then would detach the second one's
// mount, and with it the lock. The two can be in different sessions.
func TestPlaceholderStaysForTheLastCommand(t *testing.T) {
	t.Parallel()
	need(t, "bash")
	for _, name := range []string{"one session", "two sessions"} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			other := b.sb
			if name == "two sessions" {
				s, err := build(Options{Policy: b.sb.policy, Home: b.home, OmniHome: b.omniHome}, b.sb.backend)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { s.Close() })
				other = s
			}
			ready, proceed := filepath.Join(b.sb.Scratch(), "ready"), filepath.Join(b.sb.Scratch(), "go")
			first, err := other.Confine(tools.Command{Argv: []string{"/bin/true"}, Env: os.Environ(), Dir: b.rw})
			if err != nil {
				t.Fatal(err)
			}
			second, err := b.sb.Confine(tools.Command{
				Argv: []string{bash(t), "-c", "touch " + ready + "; while [ ! -e " + proceed + " ]; do sleep 0.05; done; echo x > .omni.conf"},
				Env:  os.Environ(),
				Dir:  b.rw,
			})
			if err != nil {
				first.Cleanup()
				t.Fatal(err)
			}
			c := exec.Command(second.Argv[0], second.Argv[1:]...)
			c.Env, c.Dir, c.ExtraFiles = second.Env, second.Dir, second.ExtraFiles
			if err := c.Start(); err != nil {
				first.Cleanup()
				second.Cleanup()
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !exists(ready) {
				if time.Now().After(deadline) {
					first.Cleanup()
					second.Cleanup()
					_ = c.Process.Kill()
					_ = c.Wait()
					t.Fatal("the second command never started")
				}
				// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
				time.Sleep(10 * time.Millisecond)
			}
			first.Cleanup()
			write(t, proceed, "")
			if c.Wait() == nil {
				t.Error("the lock went with the first command")
			}
			second.Cleanup()
			wantAbsent(t, filepath.Join(b.rw, ".omni.conf"))
		})
	}
}

// bubblewrap can't mount on a link, so the directory holding one takes no new names
// and loses none. Everything already in it stays as writable as it was.
func TestDirectoryHoldingAHiddenLinkIsFrozen(t *testing.T) {
	t.Parallel()
	var note, ssh string
	b := newBoxOver(t, func(b *box) {
		ssh = mkdir(t, filepath.Join(b.home, "dotfiles", "ssh"))
		note = write(t, filepath.Join(b.home, "note"), "note\n")
		mkdir(t, filepath.Join(b.home, "src"))
		if err := os.Symlink(ssh, filepath.Join(b.home, ".ssh")); err != nil {
			t.Fatal(err)
		}
	})
	b.grant(b.home, event.AccessRW)
	b.mustPass(t, "echo y >> "+note)
	b.mustPass(t, "echo y > "+filepath.Join(b.home, "src", "new"))
	b.mustPass(t, "mkdir "+filepath.Join(b.home, "src", "deep"))
	b.mustFail(t, "echo y > "+filepath.Join(b.home, "new"))
	wantAbsent(t, filepath.Join(b.home, "new"))
	b.mustFail(t, "rm "+note)
	b.mustFail(t, "mv "+filepath.Join(b.home, "src")+" "+filepath.Join(b.home, "src2"))
	if read(t, note) != "note\ny\n" {
		t.Error("note changed")
	}
}

// git has to keep working in a repository with a link at its top, which is what a
// .cursorrules link makes of it. A new file at the top can't be added.
func TestRepositoryWithALockedLinkStillCommits(t *testing.T) {
	t.Parallel()
	need(t, "git")
	b := newBox(t)
	gitIn(t, b.rw, "init", "-q")
	work := write(t, filepath.Join(b.rw, "work"), "one\n")
	write(t, filepath.Join(b.rw, "src", "f"), "one\n")
	write(t, filepath.Join(b.rw, "AGENTS.md"), "rules\n")
	if err := os.Symlink("AGENTS.md", filepath.Join(b.rw, ".cursorrules")); err != nil {
		t.Fatal(err)
	}
	b.mustPass(t, "echo two >> work && echo two >> src/f && echo new > src/new && git add -A && git -c user.name=t -c user.email=t@example.com commit -qm first")
	b.mustFail(t, "echo y > new")
	wantAbsent(t, filepath.Join(b.rw, "new"))
	if read(t, work) != "one\ntwo\n" {
		t.Error("work changed")
	}
}

// The price of a link in .git, which is rare: commands run, the link stays, and
// git can't commit, because the names in .git are frozen too.
func TestLinkedHooksFreezeTheGitDirectory(t *testing.T) {
	t.Parallel()
	need(t, "git")
	b := newBox(t)
	gitIn(t, b.rw, "init", "-q")
	mine := mkdir(t, filepath.Join(b.rw, "githooks"))
	hooks := filepath.Join(b.rw, ".git", "hooks")
	if err := os.RemoveAll(hooks); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mine, hooks); err != nil {
		t.Fatal(err)
	}
	b.mustPass(t, "git status --short")
	b.mustFail(t, "rm "+hooks)
	b.mustFail(t, "echo y > f && git add f")
	if got, err := os.Readlink(hooks); err != nil || got != mine {
		t.Errorf("the link changed: %q, %v", got, err)
	}
}

// The Secret Service answers on the session bus, and MCP sign-ins are there. A
// full command has / and with it every socket, but not these: the bus, the one
// an address names, and systemd's, which would start a program outside. These
// are sockets made for the test, where a desktop's would be.
func TestSessionBusIsOutOfReachLinux(t *testing.T) {
	var runtimeDir, named, other string
	b := newBoxOver(t, func(b *box) {
		// A Unix socket's path has to be short, and t.TempDir's isn't.
		dir, err := os.MkdirTemp("/tmp", "omni-run")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		runtimeDir = canonical(t, dir)
		mkdir(t, filepath.Join(runtimeDir, "systemd"))
		named = filepath.Join(runtimeDir, "named-bus")
		other = filepath.Join(runtimeDir, "other")
		t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
		t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+named+",guid=0123")
	})
	buses := []string{filepath.Join(runtimeDir, "bus"), filepath.Join(runtimeDir, "systemd", "private"), named}
	for _, path := range append([]string{other}, buses...) {
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
	}
	// A socket next to them is in reach, so it is the cover that shuts them.
	if out, code := b.helper(t, tools.EscalateFull, "unix", other); code != 0 {
		t.Fatalf("full escalation should reach any other socket: %s", out)
	}
	for _, path := range buses {
		if out, code := b.helper(t, tools.EscalateFull, "unix", path); code == 0 {
			t.Errorf("full escalation reached %s: %s", path, out)
		}
	}
	// Moving the directory takes the cover with it, since a mount stays on what it
	// covers. Here / is the real one, so the test puts the directory back.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	moved := runtimeDir + "-moved"
	t.Cleanup(func() { _ = os.Rename(moved, runtimeDir) })
	script := `mv "$1" "$2" && exec "$3" "$4" unix "$2/bus"`
	if out, code := b.exec(t, tools.EscalateFull, os.Environ(), "/bin/sh", "-c", script, "sh", runtimeDir, moved, exe, helperArg); code == 0 {
		t.Errorf("full escalation reached the bus by moving its directory: %s", out)
	}
	if err := os.Rename(moved, runtimeDir); err != nil {
		t.Fatalf("the command should have moved the directory: %v", err)
	}
	// A folder over the runtime directory brings them in as well.
	b.grant(runtimeDir, event.AccessRW)
	if out, code := b.helper(t, tools.EscalateNone, "unix", other); code != 0 {
		t.Fatalf("a folder grant should reach a socket in it: %s", out)
	}
	for _, path := range buses {
		if out, code := b.helper(t, tools.EscalateNone, "unix", path); code == 0 {
			t.Errorf("a folder grant reached %s: %s", path, out)
		}
	}
	// The cover is the command's own: the bus still answers outside.
	for _, path := range buses {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatalf("%s should still answer outside the sandbox: %v", path, err)
		}
		c.Close()
	}
}

// What root, as a container runs commands, could read in /etc: keys, VPN and network
// passwords, and services' credentials.
func TestSystemSecretsOnLinuxAreHidden(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, path := range hiddenSystem["linux"] {
		if err := b.sb.CheckRead(filepath.Join(path, "x")); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead in %s: %v", path, err)
		}
		// A mask shows an empty file or folder in its place.
		if exists(path) {
			if out, _ := b.sh(t, "cat '"+path+"' 2>/dev/null; find '"+path+"' -mindepth 1 2>/dev/null"); out != "" {
				t.Errorf("%s shows through: %q", path, out)
			}
		}
	}
	// What a build reads there stays open.
	for _, path := range []string{"/etc/passwd", "/etc/hosts", "/etc/ssl/certs"} {
		if err := b.sb.CheckRead(path); errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
	}
}

// What ordinary users can't read in /etc is hidden, named or not, so root, as a
// container runs commands, can't read it either. The test's own folder stands in
// for /etc, holding a file only its owner, the user running the test, can read:
// without the rule the command would read it as that owner.
func TestWhatOthersCantReadInEtcIsHidden(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	etc := mkdir(t, filepath.Join(b.ro, "etc"))
	secret := write(t, filepath.Join(etc, "service", "token"), "root only\n")
	if err := os.Chmod(secret, 0o600); err != nil {
		t.Fatal(err)
	}
	keys := mkdir(t, filepath.Join(etc, "keys"))
	write(t, filepath.Join(keys, "a.key"), "root only\n")
	if err := os.Chmod(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(keys, 0o755) })
	conf := write(t, filepath.Join(etc, "service", "service.conf"), "open\n")
	// A named secret folder others can open, as /etc/ssh is, holding a key they
	// can't: it is hidden whole, and nothing in it gets a mask of its own, which
	// bubblewrap would have nowhere to put.
	ssh := mkdir(t, filepath.Join(etc, "ssh"))
	hostKey := write(t, filepath.Join(ssh, "ssh_host_ed25519_key"), "root only\n")
	if err := os.Chmod(hostKey, 0o600); err != nil {
		t.Fatal(err)
	}
	b.sb.hidden = append(b.sb.hidden, ssh)
	b.sb.unreadable = []string{etc}
	if out, code := b.sh(t, "cat '"+hostKey+"' 2>/dev/null; true"); code != 0 || strings.Contains(out, "root only") {
		t.Errorf("a command with a key in a hidden folder: %d %q", code, out)
	}
	for _, path := range []string{secret, filepath.Join(keys, "a.key")} {
		if err := b.sb.CheckRead(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
		if out, _ := b.sh(t, "cat '"+path+"' 2>/dev/null; ls '"+filepath.Dir(path)+"' 2>/dev/null | grep -v service.conf"); strings.Contains(out, "root only") || strings.Contains(out, "a.key") {
			t.Errorf("%s shows through: %q", path, out)
		}
	}
	if out, code := b.sh(t, "cat '"+conf+"'"); code != 0 || out != "open\n" {
		t.Errorf("%s, which others can read, didn't read: %d %q", conf, code, out)
	}

	// And the real /etc: whatever in it others can't read is hidden, whether or not
	// it is named. Debian has /etc/.pwd.lock, which isn't.
	var unnamed []string
	err := filepath.WalkDir("/etc", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		perm := info.Mode().Perm()
		closed := (d.IsDir() && perm&0o001 == 0) || (d.Type().IsRegular() && perm&0o004 == 0)
		if !closed || withinAny(hiddenSystem["linux"], path) || slices.ContainsFunc(publicInEtc, func(name string) bool { return within(filepath.Join("/etc", name), path) }) {
			return nil
		}
		unnamed = append(unnamed, path)
		if d.IsDir() {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(unnamed) == 0 {
		t.Fatal("nothing in /etc that others can't read but the named list, so the rule went untested here")
	}
	real := newBox(t)
	for _, path := range unnamed {
		if err := real.sb.CheckRead(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
	}
}

// Root under full access can write /etc, where a place for a missing secret would
// stand while the command runs: a directory where the system expects its own file.
// One that isn't there is left alone, having nothing to hide.
func TestMissingSystemSecretsGetNoPlace(t *testing.T) {
	t.Parallel()
	// One that isn't on this machine, so there is always one missing.
	missing := filepath.Join("/etc", "omni-test-secret-"+filepath.Base(t.TempDir()))
	was := hiddenSystem["linux"]
	hiddenSystem["linux"] = append(slices.Clone(was), missing)
	t.Cleanup(func() { hiddenSystem["linux"] = was })
	b := newBox(t)
	p, err := b.sb.plan(tools.EscalateFull)
	if err != nil {
		t.Fatal(err)
	}
	if !p.isHidden(missing) {
		t.Fatalf("%s isn't hidden", missing)
	}
	var placed []string
	args, _, err := bubblewrapArgs(p, b.rw, func(l lockedName) (bool, error) {
		placed = append(placed, l.name)
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(placed, missing) || slices.Contains(args, missing) {
		t.Errorf("%s had a place made or a mount: placed %q", missing, placed)
	}
}

// The same for an entry the walk of /etc found that went before the command ran.
func TestAVanishedUnreadableEntryGetsNoPlace(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	etc := mkdir(t, filepath.Join(b.rw, "etc"))
	b.sb.unreadable = []string{etc}
	p, err := b.sb.plan(tools.EscalateFull)
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(etc, "gone.key")
	p.hidden = append(p.hidden, gone)
	var placed []string
	args, _, err := bubblewrapArgs(p, b.rw, func(l lockedName) (bool, error) {
		placed = append(placed, l.name)
		return false, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(placed, gone) || slices.Contains(args, gone) {
		t.Errorf("%s had a place made or a mount: placed %q", gone, placed)
	}
}
