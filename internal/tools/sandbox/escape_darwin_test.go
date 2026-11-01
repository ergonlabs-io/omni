package sandbox

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// The system resolver is a Unix socket here, so turning IP off isn't enough.
func TestSystemResolverIsOffWithoutAGrant(t *testing.T) {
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
	b, kid := worktreeBox(t)
	b.mustFail(t, "mv repo/.GIT/WORKTREES/W repo/.git/worktrees/X")
	if !exists(filepath.Join(kid, "commondir")) {
		t.Error("the worktree's entry moved")
	}
}
