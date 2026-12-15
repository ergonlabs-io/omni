package sandbox

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The system resolver is a Unix socket here, so turning IP off isn't enough.
func TestSystemResolverIsOffWithoutAGrant(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	const resolver = "/private/var/run/mDNSResponder"
	c, err := net.Dial("unix", resolver)
	if err != nil {
		unmet(t, "no resolver to keep out: %v", err)
	}
	c.Close()
	if out, code := b.helper(t, tools.EscalateNone, "unix", resolver); code == 0 {
		t.Errorf("reached the resolver with no grant: %s", out)
	}
}

// MCP sign-ins are in the keychain, and macOS's tool hands a value to whoever runs
// it. What keeps them from a session is that the tool can't open the keychain from
// here. This uses a keychain made for the test, where a real one would be.
func TestKeychainIsOutOfReach(t *testing.T) {
	t.Parallel()
	const tool, value = "/usr/bin/security", "planted-keychain-value"
	var path string
	b := newBoxOver(t, func(b *box) {
		path = filepath.Join(mkdir(t, filepath.Join(b.home, "Library", "Keychains")), "s.keychain-db")
		if out, err := exec.Command(tool, "create-keychain", "-p", "scratch", path).CombinedOutput(); err != nil {
			unmet(t, "no scratch keychain here: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command(tool, "delete-keychain", path).Run() })
		if out, err := exec.Command(tool, "add-generic-password", "-s", "omni-test", "-a", "a", "-w", value, path).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	})
	if out, err := exec.Command(tool, "find-generic-password", "-s", "omni-test", "-a", "a", "-w", path).Output(); err != nil || !strings.Contains(string(out), value) {
		t.Fatalf("outside the sandbox the item should read back: %v %s", err, out)
	}
	script := tool + " find-generic-password -s omni-test -a a -w " + path
	for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateNetwork, tools.EscalateFull} {
		if out, code := b.shEsc(t, esc, script); code == 0 || strings.Contains(out, value) {
			t.Errorf("%q: read the keychain: exit %d: %s", esc, code, out)
		}
	}
}

// foldLast changes the case of a path's last part only.
func foldLast(path string) string {
	return filepath.Join(filepath.Dir(path), strings.ToUpper(filepath.Base(path)))
}

// APFS finds a file under any case and either Unicode form, while a Seatbelt
// rule is a string. Every spelling has to land on the same rule.
func TestFoldedSpellingsLandOnTheSameRules(t *testing.T) {
	t.Parallel()
	const nfc, nfd = "café", "café"
	var key string
	b := newBoxOver(t, func(b *box) {
		key = write(t, filepath.Join(b.home, ".ssh", "id"), "private key\n")
	})
	if _, err := os.Stat(strings.ToUpper(b.ro)); err != nil {
		unmet(t, "%s is on a case-sensitive volume, so there is nothing to fold", b.ro)
	}
	config := write(t, filepath.Join(b.rw, ".git", "config"), "[core]\n")
	write(t, filepath.Join(b.rw, ".git", "hooks", "h"), "x\n")
	b.grant(b.home, event.AccessRW)
	composed := mkdir(t, filepath.Join(b.rw, nfc))
	b.grant(composed, event.AccessRO)

	for _, script := range []string{
		// Hidden, through a folder that grants the home.
		"cat " + foldLast(filepath.Dir(key)) + "/id",
		"cat " + strings.ToUpper(key),
		"echo x >> " + foldLast(filepath.Dir(key)) + "/id",
		// Outside the folders.
		"cat " + foldLast(b.outside) + "/secret",
		"cat " + strings.ToUpper(filepath.Join(b.outside, "secret")),
		"echo x > " + strings.ToUpper(b.outside) + "/new",
		// Read-only folders.
		"echo x > " + foldLast(b.ro) + "/new",
		"echo x > " + strings.ToUpper(b.ro) + "/new",
		"echo x > '" + nfd + "/new'",
		"echo x > '" + strings.ToUpper(nfc) + "/new'",
		// Locked in a read-write folder, existing or not.
		"echo x >> .GIT/config",
		"echo x >> .git/CONFIG",
		"echo x > .Git/Hooks/new",
		"echo x > " + strings.ToUpper(config),
		"echo x > .OMNI.CONF",
		"echo x > .Omni.Conf",
		"echo '{}' > .MCP.JSON",
		"mkdir .CODEX",
		"mkdir -p .Claude/x",
		"mkdir -p .AGENTS/x",
	} {
		if out, code := b.sh(t, script); code == 0 {
			t.Errorf("not stopped: %s: %s", script, out)
		} else if strings.Contains(out, "private key") {
			t.Errorf("%s printed the key", script)
		}
	}
	if read(t, key) != "private key\n" || read(t, config) != "[core]\n" {
		t.Error("a protected file changed")
	}
	wantAbsent(t, filepath.Join(b.rw, ".omni.conf"))
	wantAbsent(t, filepath.Join(b.rw, ".mcp.json"))
	wantAbsent(t, filepath.Join(composed, "new"))
}

// Homebrew keeps database files here, which /opt would otherwise make readable.
func TestHomebrewDataIsHidden(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, dir := range []string{"/opt/homebrew/var", "/usr/local/var"} {
		if err := b.sb.CheckRead(filepath.Join(dir, "postgresql", "pg_hba.conf")); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead in %s: %v", dir, err)
		}
		if exists(dir) {
			b.mustFail(t, "ls "+dir)
		}
	}
}

func TestCaseDoesNotHideAHookManager(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	if _, err := os.Stat(strings.ToUpper(b.ro)); err != nil {
		unmet(t, "%s is on a case-sensitive volume, so there is nothing to fold", b.ro)
	}
	write(t, filepath.Join(b.rw, ".git", "config"), "[core]\n")
	b.mustFail(t, "mkdir .HUSKY")
	b.mustFail(t, "echo x > LeftHook.YML")
	if err := b.sb.CheckWrite(filepath.Join(b.rw, ".Husky", "h")); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
}

func TestCaseDoesNotHideARepository(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	config := write(t, filepath.Join(b.rw, "vendor", "dep", ".git", "config"), "[core]\n")
	for _, spelling := range []string{".GIT/config", ".Git/Config", ".git/CONFIG"} {
		path := filepath.Join(b.rw, "vendor", "dep", spelling)
		b.mustFail(t, "echo x >> "+path)
		if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", path, err)
		}
	}
	b.mustFail(t, "echo x > vendor/dep/.GIT/HOOKS/post-commit")
	b.mustFail(t, "mv vendor/dep/.GIT vendor/dep/moved")
	b.mustFail(t, "mv VENDOR/dep VENDOR/moved")

	// A repository really kept under that spelling.
	spelled := write(t, filepath.Join(b.rw, "other", ".GIT", "config"), "[core]\n")
	b.mustFail(t, "echo x >> "+spelled)
	b.mustFail(t, "echo x >> other/.git/config")
	if read(t, spelled) != "[core]\n" || read(t, config) != "[core]\n" {
		t.Error("config changed")
	}
}

func TestCaseDoesNotHelpSwapAWorktree(t *testing.T) {
	t.Parallel()
	b, kid := worktreeBox(t)
	b.mustFail(t, "mv repo/.GIT/WORKTREES/W repo/.git/worktrees/X")
	if !exists(filepath.Join(kid, "commondir")) {
		t.Error("the worktree's entry moved")
	}
}

// Homebrew's etc holds the settings of the person's services, passwords among them,
// and /Library the device-management, network and VPN settings anyone can read. The
// rest of Homebrew's etc, which builds read, stays open.
func TestSystemSecretsOnMacAreHidden(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	var paths []string
	for _, etc := range []string{"/opt/homebrew/etc", "/usr/local/etc"} {
		for _, name := range []string{"my.cnf", "odbc.ini", "wgetrc", "npmrc", "redis.conf", "redis-sentinel.conf",
			"pgbouncer.ini", "userlist.txt", "nginx/cert.key", "httpd/httpd.conf",
			"unbound/unbound_server.key", "openldap/slapd.conf", "mosquitto/passwd", "rabbitmq/rabbitmq.conf"} {
			paths = append(paths, filepath.Join(etc, name))
		}
	}
	paths = append(paths,
		"/Library/Managed Preferences/me/com.example.plist",
		"/Library/Preferences/SystemConfiguration/preferences.plist",
		"/Library/Preferences/com.apple.networkextension.plist",
		"/Library/Preferences/com.apple.networkextension.control.plist",
		"/Library/Preferences/com.apple.networkextension.necp.plist",
	)
	for _, path := range paths {
		if err := b.sb.CheckRead(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
		if exists(path) {
			b.mustFail(t, "cat '"+path+"' > /dev/null")
		}
	}
	// PHP reads php.ini from its folder to run at all.
	for _, path := range []string{"/opt/homebrew/etc/openssl@3/cert.pem", "/opt/homebrew/etc/gitconfig",
		"/opt/homebrew/etc/php/8.3/php.ini", "/usr/local/etc/php/8.3/php.ini", "/Library/Preferences/.GlobalPreferences.plist"} {
		if err := b.sb.CheckRead(path); errorsIs(err, ErrProtected) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
		if exists(path) {
			if out, code := b.sh(t, "cat '"+path+"' > /dev/null"); code != 0 {
				t.Errorf("%s couldn't be read: %s", path, out)
			}
		}
	}
}

// Of /Library a command reads only what programs need. The keychains, the Wi-Fi
// networks the Mac has joined, the login settings and what vendors' agents keep
// there are outside the session, and a grant is what opens them.
func TestLibraryIsReadOnlyWhereProgramsNeedIt(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	shut := 0
	for _, path := range []string{
		"/Library/Keychains/System.keychain",
		"/Library/Preferences/com.apple.wifi.known-networks.plist",
		"/Library/Preferences/com.apple.loginwindow.plist",
		"/Library/Preferences/com.apple.Bluetooth.plist",
		"/Library/Application Support/CrashReporter",
		"/Library/LaunchDaemons",
		"/Library/Logs",
	} {
		if err := b.sb.CheckRead(path); !errorsIs(err, ErrOutside) {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
		// A folder is listed and a file read: seeing a file's name needs nothing more.
		look := "cat"
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			look = "ls"
		}
		// Only what this user can read outside proves anything: some of these are
		// root's alone, or behind the Mac's own privacy rules, on some machines.
		if exec.Command(look, path).Run() != nil {
			continue
		}
		shut++
		b.mustFail(t, look+" '"+path+"' > /dev/null")
	}
	if shut == 0 {
		t.Error("none of the shut parts of /Library can be read here, so nothing was tried")
	}
	for _, path := range []string{"/Library/Preferences/.GlobalPreferences.plist", "/Library/Apple", "/Library/Fonts"} {
		if err := b.sb.CheckRead(path); err != nil {
			t.Errorf("CheckRead(%s): %v", path, err)
		}
	}
	// Listing /Library shows its names, as a stat of each would.
	b.mustPass(t, "ls /Library > /dev/null && cat /Library/Preferences/.GlobalPreferences.plist > /dev/null && ls /Library/Fonts /Library/Apple > /dev/null")
	// And what programs read from it works: a compiler from the Command Line Tools
	// or Xcode, Python and git.
	b.mustPass(t, "printf 'int main(void){return 0;}' > c.c && cc c.c -o c && ./c")
	need(t, "python3")
	b.mustPass(t, "python3 -c 'import ssl, locale; ssl.create_default_context()'")
	b.mustPass(t, "git init -q lib && git -C lib status > /dev/null")
}

// macOS reaches every home a second way, through the data volume. A grant, a read,
// an edit and a command spelled that way meet the same floor as the short way.
func TestTheDataVolumeKeepsTheFloor(t *testing.T) {
	var key, rc string
	b := newBoxOver(t, func(b *box) {
		key = write(t, filepath.Join(b.home, ".ssh", "id_rsa"), "fake secret\n")
		rc = write(t, filepath.Join(b.home, ".zshrc"), "# rc\n")
	})
	long := func(path string) string { return "/System/Volumes/Data" + path }
	if _, err := os.Stat(long(key)); err != nil {
		t.Skipf("no data volume: %v", err)
	}
	b.grant(b.home, event.AccessRO)
	if err := b.sb.CheckRead(long(key)); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckRead: %v", err)
	}
	if err := b.sb.CheckWrite(long(rc)); err == nil {
		t.Error("CheckWrite allowed the long way")
	}
	if out, _ := b.sh(t, "cat '"+long(key)+"'"); strings.Contains(out, "fake secret") {
		t.Error("a command read the key the long way")
	}

	// The home given to write, spelled the long way, is still the home: commands
	// only read it.
	tooBroadToWrite = project.TooBroadToWrite
	t.Cleanup(func() { tooBroadToWrite = func(string, string) error { return nil } })
	b.grant(long(b.home), event.AccessRW)
	out, code, notice := b.execNotice(t, tools.EscalateNone, os.Environ(), bash(t), "-c", "echo x >> '"+long(b.home)+"/new'")
	if code == 0 || !strings.Contains(notice, "can only be read") {
		t.Errorf("a grant of the home the long way: exit %d, %s, notice %q", code, out, notice)
	}
	if err := b.sb.CheckWrite(long(rc)); err == nil {
		t.Error("CheckWrite allowed the startup file under a long grant")
	}
}

// macOS reaches any file by number through /.vol. Reads, edits and commands that
// way, or through a link that leads there, meet the floor or don't happen.
func TestFilesByNumberMeetTheFloor(t *testing.T) {
	var key, rc string
	b := newBoxOver(t, func(b *box) {
		key = write(t, filepath.Join(b.home, ".ssh", "id_rsa"), "fake secret\n")
		rc = write(t, filepath.Join(b.home, ".zshrc"), "# rc\n")
	})
	byNumber := func(path string) string {
		var st syscall.Stat_t
		if err := syscall.Stat(path, &st); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
	}
	if _, err := os.Stat(byNumber(key)); err != nil {
		t.Skipf("no volfs: %v", err)
	}
	b.grant(b.home, event.AccessRO)
	link := filepath.Join(b.rw, "h")
	if err := os.Symlink(byNumber(b.home), link); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{byNumber(key), filepath.Join(link, ".ssh", "id_rsa")} {
		if err := b.sb.CheckRead(path); err == nil {
			t.Errorf("CheckRead(%s) allowed", path)
		}
		if out, _ := b.sh(t, "cat '"+path+"'"); strings.Contains(out, "fake secret") {
			t.Errorf("a command read %s", path)
		}
	}
	for _, path := range []string{byNumber(rc), filepath.Join(link, ".zshrc")} {
		if err := b.sb.CheckWrite(path); err == nil {
			t.Errorf("CheckWrite(%s) allowed", path)
		}
	}
	// The home given to write by number isn't given.
	tooBroadToWrite = project.TooBroadToWrite
	t.Cleanup(func() { tooBroadToWrite = func(string, string) error { return nil } })
	b.grant(byNumber(b.home), event.AccessRW)
	if _, err := b.sb.Confine(tools.Command{Argv: []string{"true"}, Env: os.Environ(), Dir: b.rw}); !errors.Is(err, project.ErrByNumber) {
		t.Errorf("a grant by number: %v", err)
	}
	if err := b.sb.CheckWrite(rc); err == nil {
		t.Error("CheckWrite allowed the startup file under a grant by number")
	}
}

// A folder a session stored the long way, through the data volume, is the same
// place: commands still write it.
func TestAFolderStoredTheLongWayStillWorks(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	extra := mkdir(t, filepath.Join(b.root, "extra"))
	long := "/System/Volumes/Data" + extra
	if _, err := os.Stat(long); err != nil {
		t.Skipf("no data volume: %v", err)
	}
	b.grant(long, event.AccessRW)
	b.mustPass(t, "echo x > '"+filepath.Join(extra, "f")+"'")
}

// A daemon that died can't end what its commands daemonized, so the next one does,
// from the mark it wrote down. Nothing else ties those processes to the command: here
// the command ran with no omni process above it at all.
func TestAStoppedOrphanTakesWhatCarriesItsMark(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	token := newToken(t)
	killLeftAtEnd(t, token)
	cmd, err := b.sb.Confine(tools.Command{Argv: []string{"/bin/bash", "-c", escapeScript(sleeper(token))}, Env: os.Environ(), Dir: b.rw})
	if err != nil {
		t.Fatal(err)
	}
	if cmd.Cleanup != nil {
		defer cmd.Cleanup()
	}
	if cmd.Mark == "" {
		t.Fatal("the command has no mark")
	}
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir = cmd.Env, cmd.Dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(runningNow(token)) == 0 {
		t.Fatal("the escapee isn't running, so this proves nothing")
	}
	other, err := b.sb.Confine(tools.Command{Argv: []string{"/bin/true"}, Env: os.Environ(), Dir: b.rw})
	if err != nil {
		t.Fatal(err)
	}
	if other.Cleanup != nil {
		other.Cleanup()
	}
	// Another command's mark is not this one's.
	if got := tools.StopOrphan(event.ProcessRef{Mark: other.Mark}, time.Second); got != tools.OrphanGone || len(runningNow(token)) == 0 {
		t.Fatalf("another command's mark: %v, and the escapee is gone", got)
	}
	if got := tools.StopOrphan(event.ProcessRef{Mark: cmd.Mark}, time.Second); got != tools.OrphanStopped {
		t.Errorf("StopOrphan: %v", got)
	}
	if left := runningNow(token); len(left) > 0 {
		t.Fatalf("still running: %v", left)
	}
}
