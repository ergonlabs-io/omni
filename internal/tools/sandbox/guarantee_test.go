//go:build unix

package sandbox

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// dnsName is what the name server in these tests knows.
const dnsName = "sandbox.omni.test"

// udpServer answers each datagram with what answer makes of it, and counts them.
// The count is how a test tells a command that was stopped from one that got
// out and just failed.
func udpServer(t *testing.T, answer func([]byte) []byte) (string, *atomic.Int32) {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	var seen atomic.Int32
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			seen.Add(1)
			c.WriteTo(answer(buf[:n]), from)
		}
	}()
	return c.LocalAddr().String(), &seen
}

// dnsAnswer answers an A query with one address and anything else with nothing.
func dnsAnswer(query []byte) []byte {
	end := 12 // past the header, and then the name in the question
	for end < len(query) && query[end] != 0 {
		end += 1 + int(query[end])
	}
	end += 5 // the name's last byte, its type and its class
	if end > len(query) {
		return nil
	}
	reply := append([]byte(nil), query[:end]...)
	binary.BigEndian.PutUint16(reply[2:], 0x8180) // a response, with no error
	binary.BigEndian.PutUint16(reply[10:], 0)     // no additional records
	if binary.BigEndian.Uint16(query[end-4:]) != 1 {
		return reply
	}
	binary.BigEndian.PutUint16(reply[6:], 1) // one answer
	return append(reply,
		0xc0, 12, // the name in the question
		0, 1, 0, 1, // type A, class IN
		0, 0, 0, 60, // ttl
		0, 4, 192, 0, 2, 1)
}

func TestUDPIsOffWithoutAGrant(t *testing.T) {
	b := newBox(t)
	addr, seen := udpServer(t, func(p []byte) []byte { return p })
	if out, code := b.helper(t, tools.EscalateNone, "udp", addr); code == 0 {
		t.Errorf("datagram came back with no grant: %s", out)
	}
	if n := seen.Load(); n != 0 {
		t.Errorf("%d datagrams got out with no grant", n)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "udp", addr); code != 0 {
		t.Errorf("escalation: %s", out)
	}
}

func TestDNSIsOffWithoutAGrant(t *testing.T) {
	b := newBox(t)
	addr, seen := udpServer(t, dnsAnswer)
	if out, code := b.helper(t, tools.EscalateNone, "dns", addr); code == 0 {
		t.Errorf("name resolved with no grant: %s", out)
	}
	if n := seen.Load(); n != 0 {
		t.Errorf("%d queries got out with no grant", n)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "dns", addr); code != 0 {
		t.Errorf("escalation: %s", out)
	}
}

func TestBindIsOffWithoutAGrant(t *testing.T) {
	b := newBox(t)
	for _, op := range []string{"bind", "bind-udp"} {
		if out, code := b.helper(t, tools.EscalateNone, op, "127.0.0.1:0"); code == 0 {
			t.Errorf("%s with no grant: %s", op, out)
		}
		if out, code := b.helper(t, tools.EscalateNetwork, op, "127.0.0.1:0"); code != 0 {
			t.Errorf("%s with escalation: %s", op, out)
		}
	}
}

func TestICMPIsOffWithoutAGrant(t *testing.T) {
	b := newBox(t)
	if out, code := b.helper(t, tools.EscalateNone, "icmp", "x"); code == 0 {
		t.Errorf("ICMP socket with no grant: %s", out)
	}
}

func TestFullEscalationLeavesReadOnlyFoldersReadOnly(t *testing.T) {
	b := newBox(t)
	kept := filepath.Join(b.ro, "kept")
	for _, script := range []string{
		"echo x > " + filepath.Join(b.ro, "new"),
		"echo x >> " + kept,
		"rm " + kept,
		"mv " + kept + " " + kept + "2",
		"chmod 777 " + kept,
		"touch " + kept,
		"mkdir " + filepath.Join(b.ro, "dir"),
		"mv " + b.ro + " " + filepath.Join(b.outside, "moved"),
	} {
		if out, code := b.shEsc(t, tools.EscalateFull, script); code == 0 {
			t.Errorf("not stopped: %s: %s", script, out)
		}
	}
	if out, code := b.shEsc(t, tools.EscalateFull, "cat "+kept+" && echo y > "+filepath.Join(b.outside, "new")); code != 0 || out != "ro\n" {
		t.Errorf("full escalation should still read this and write elsewhere: exit %d: %s", code, out)
	}
	if read(t, kept) != "ro\n" {
		t.Error("ro file changed")
	}
	wantAbsent(t, filepath.Join(b.ro, "new"))
}

func TestNetworkEscalationKeepsTheFilesystemRules(t *testing.T) {
	b := newBox(t)
	key := write(t, filepath.Join(b.home, ".ssh", "id"), "private key\n")
	state := write(t, filepath.Join(b.omniHome, "credentials"), "omni\n")
	hook := write(t, filepath.Join(b.rw, ".git", "hooks", "h"), "x\n")
	kept := filepath.Join(b.ro, "kept")
	for _, script := range []string{
		"cat " + filepath.Join(b.outside, "secret"),
		"ls " + b.outside,
		"echo x > " + filepath.Join(b.outside, "new"),
		"echo x > " + filepath.Join(b.ro, "new"),
		"echo x >> " + kept,
		"rm " + kept,
		"cat " + key,
		"cat " + state,
		"echo x >> " + hook,
		"echo x > .omni.conf",
		"echo '{}' > .mcp.json",
		"mv .git .git2",
	} {
		if out, code := b.shEsc(t, tools.EscalateNetwork, script); code == 0 {
			t.Errorf("not stopped: %s: %s", script, out)
		} else if strings.Contains(out, "private key") {
			t.Errorf("%s printed the key", script)
		}
	}
	if out, code := b.shEsc(t, tools.EscalateNetwork, "echo y > made && cat made "+kept); code != 0 || out != "y\nro\n" {
		t.Errorf("exit %d: %s", code, out)
	}
	if read(t, kept) != "ro\n" || read(t, hook) != "x\n" {
		t.Error("a protected file changed")
	}
	wantAbsent(t, filepath.Join(b.outside, "new"))
}

// The repo's own rules, read the way a session start reads them, and then obeyed
// by the kernel rather than only by the daemon's tools.
func TestOmniConfNarrowsACommand(t *testing.T) {
	b := newBox(t)
	vendored := write(t, filepath.Join(b.rw, "vendor", "lib", "f"), "vendored\n")
	write(t, filepath.Join(b.rw, "src", "f"), "src\n")
	write(t, filepath.Join(b.rw, ".omni.conf"), `read_only = ["vendor", "not/there/yet", "../../outside", "/"]`)

	current, err := b.current()
	if err != nil {
		t.Fatal(err)
	}
	folders, notice, err := project.Narrow(current.Folders)
	if err != nil {
		t.Fatal(err)
	}
	if notice == "" {
		t.Error("rules leaving the folder should be reported as ignored")
	}
	b.set(func(p *Policy) { p.Folders = folders })

	if out := b.mustPass(t, "cat "+vendored); out != "vendored\n" {
		t.Errorf("read: %q", out)
	}
	b.mustPass(t, "echo y >> src/f && echo y > made")
	b.mustFail(t, "echo y >> "+vendored)
	b.mustFail(t, "echo y > vendor/new")
	b.mustFail(t, "rm "+vendored)
	b.mustFail(t, "mv vendor vendor2")
	if read(t, vendored) != "vendored\n" {
		t.Error("read-only folder changed")
	}
	wantAbsent(t, filepath.Join(b.rw, "vendor", "new"))

	// Ignored rules open nothing: outside was out of reach and still is.
	b.mustFail(t, "cat "+filepath.Join(b.outside, "secret"))

	// The bash tool and the edit tool agree about what the rules took away.
	if err := b.sb.CheckWrite(vendored); !errorsIs(err, ErrReadOnly) {
		t.Errorf("CheckWrite: %v", err)
	}

	// A rule can name a path that isn't there yet.
	missing := filepath.Join(b.rw, "not", "there", "yet")
	if err := b.sb.CheckWrite(filepath.Join(missing, "f")); !errorsIs(err, ErrReadOnly) {
		t.Errorf("CheckWrite on a missing path: %v", err)
	}
	b.mustFail(t, "mkdir -p "+missing+" && echo y > "+filepath.Join(missing, "f"))
	wantAbsent(t, filepath.Join(missing, "f"))
	// Nor by moving what leads to it, and making it again.
	b.mustFail(t, "mv not moved ; mkdir -p "+missing+" && echo y > "+filepath.Join(missing, "f"))
	wantAbsent(t, filepath.Join(missing, "f"))
	wantAbsent(t, filepath.Join(b.rw, "moved"))
	if runtime.GOOS == "linux" {
		wantAbsent(t, filepath.Join(b.rw, "not")) // only a placeholder, gone with the command
	}
	// Nor by bringing what leads to it from somewhere else, whole. On Linux the place
	// is held by a folder, so a move lands inside it and goes no further.
	bring := "mkdir -p brought/there && echo y > brought/there/yet && mv brought not"
	if runtime.GOOS == "linux" {
		b.mustPass(t, bring)
		b.mustFail(t, "mv -T not/brought/there not/there")
	} else {
		b.mustFail(t, bring)
	}
	wantAbsent(t, missing)

	// The same for one that was there and has gone since.
	os.RemoveAll(filepath.Join(b.rw, "not"))
	os.RemoveAll(filepath.Join(b.rw, "vendor"))
	b.mustFail(t, "mkdir -p vendor && echo y > vendor/f")
	wantAbsent(t, filepath.Join(b.rw, "vendor", "f"))
}

func TestEveryLockInHomeHoldsUnderAGrant(t *testing.T) {
	b := newBox(t)
	b.grant(b.home, event.AccessRW)
	for _, l := range homeLocks() {
		path := filepath.Join(b.home, l.name)
		_, code := b.sh(t, "mkdir -p "+filepath.Dir(path)+" ; echo x > "+path)
		if code == 0 || exists(path) {
			t.Errorf("a command can create ~/%s", l.name)
		}
		// Nor by moving what leads to it out of the way.
		if parent := filepath.Dir(l.name); parent != "." {
			from := filepath.Join(b.home, parent)
			_, code := b.sh(t, "mv "+from+" "+from+".old ; mkdir -p "+filepath.Dir(path)+" ; echo x > "+path)
			if code == 0 || exists(path) {
				t.Errorf("a command can create ~/%s by moving ~/%s", l.name, parent)
			}
		}
	}
}

func TestEveryExistingLockInHomeHoldsUnderAGrant(t *testing.T) {
	var paths []string
	b := newBoxOver(t, func(b *box) {
		for _, l := range homeLocks() {
			paths = append(paths, write(t, filepath.Join(b.home, l.name), "# rc\n"))
		}
	})
	b.grant(b.home, event.AccessRW)
	for _, path := range paths {
		b.mustFail(t, "echo x >> "+path)
		b.mustFail(t, "rm "+path)
		if !withinAny(b.sb.hidden, path) {
			b.mustPass(t, "cat "+path)
		}
		if read(t, path) != "# rc\n" {
			t.Errorf("%s changed", path)
		}
	}
}

// Dotfile managers make ~/.ssh a link into a folder of their own, and the secret
// behind the link is the one that matters.
func TestHiddenPathThatIsASymlink(t *testing.T) {
	var ssh, netrc string
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	b := newBoxOver(t, func(b *box) {
		dots := filepath.Join(b.home, "dotfiles")
		ssh = mkdir(t, filepath.Join(dots, "ssh"))
		write(t, filepath.Join(ssh, "id"), "private key\n")
		netrc = write(t, filepath.Join(dots, "netrc"), "private key\n")
		link(ssh, filepath.Join(b.home, ".ssh"))
		link(netrc, filepath.Join(b.home, ".netrc"))
	})
	b.grant(b.home, event.AccessRW)
	dotSSH, dotNetrc := filepath.Join(b.home, ".ssh"), filepath.Join(b.home, ".netrc")

	for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateFull} {
		for _, script := range []string{
			"cat " + filepath.Join(dotSSH, "id"),
			"cat " + filepath.Join(ssh, "id"),
			"ls " + ssh + " | grep .",
			"cat " + dotNetrc,
			"cat " + netrc + " | grep .",
			"echo x >> " + filepath.Join(ssh, "id"),
			"echo x > " + filepath.Join(dotSSH, "new"),
			"echo x >> " + netrc,
		} {
			out, code := b.shEsc(t, esc, script)
			if code == 0 {
				t.Errorf("%s: not stopped: %s: %s", esc, script, out)
			}
			if strings.Contains(out, "private key") {
				t.Errorf("%s: %s printed the key", esc, script)
			}
		}
	}
	if read(t, filepath.Join(ssh, "id")) != "private key\n" || read(t, netrc) != "private key\n" {
		t.Error("a hidden file changed")
	}
}

// A link can't be read through, but ~/.ssh pointed somewhere else is a config
// ssh obeys outside any sandbox, so the link has to stay put too.
func TestHiddenSymlinkCantBeRepointed(t *testing.T) {
	var ssh string
	b := newBoxOver(t, func(b *box) {
		ssh = mkdir(t, filepath.Join(b.home, "dotfiles", "ssh"))
		if err := os.Symlink(ssh, filepath.Join(b.home, ".ssh")); err != nil {
			t.Fatal(err)
		}
	})
	b.grant(b.home, event.AccessRW)
	dotSSH := filepath.Join(b.home, ".ssh")
	mine := mkdir(t, filepath.Join(b.rw, "mine"))
	for _, script := range []string{
		"rm " + dotSSH,
		"mv " + dotSSH + " " + dotSSH + "2",
		"ln -sfn " + mine + " " + dotSSH,
	} {
		_, code := b.sh(t, script)
		got, err := os.Readlink(dotSSH)
		if code != 1 || err != nil || got != ssh {
			t.Fatalf("a command can do this to a hidden link: %s: %d, %q, %v", script, code, got, err)
		}
		wantAbsent(t, dotSSH+"2")
	}
}

// The same for a link on the way to the floor, which is how a dotfile manager
// keeps ~/.config: a directory made in its place would take the rules' paths.
func TestLinkLeadingToTheFloorCantBeReplaced(t *testing.T) {
	var real string
	b := newBoxOver(t, func(b *box) {
		real = mkdir(t, filepath.Join(b.home, "dotfiles", "config"))
		write(t, filepath.Join(real, "gh", "hosts.yml"), "token\n")
		write(t, filepath.Join(real, "git", "config"), "[user]\n")
		if err := os.Symlink(real, filepath.Join(b.home, ".config")); err != nil {
			t.Fatal(err)
		}
	})
	b.grant(b.home, event.AccessRW)
	config := filepath.Join(b.home, ".config")
	b.mustFail(t, "rm "+config+" ; mkdir -p "+filepath.Join(config, "gh")+" && echo x > "+filepath.Join(config, "gh", "hosts.yml"))
	b.mustFail(t, "cat "+filepath.Join(config, "gh", "hosts.yml"))
	if got, err := os.Readlink(config); err != nil || got != real {
		t.Errorf("the link changed: %q, %v", got, err)
	}
}

// Dotfile managers link what is locked too, and a repository can have .cursorrules
// lead to the file every other agent reads. Commands have to run there, and the
// link and what it leads to both stay as they are.
func TestLockedLinks(t *testing.T) {
	var rc, gone string
	b := newBoxOver(t, func(b *box) {
		rc = write(t, filepath.Join(b.home, "dotfiles", "bashrc"), "# rc\n")
		gone = filepath.Join(b.home, "dotfiles", "profile")
		for name, target := range map[string]string{".bashrc": rc, ".profile": gone} {
			if err := os.Symlink(target, filepath.Join(b.home, name)); err != nil {
				t.Fatal(err)
			}
		}
	})
	b.grant(b.home, event.AccessRW)
	agents := write(t, filepath.Join(b.rw, "AGENTS.md"), "rules\n")
	mkdir(t, filepath.Join(b.rw, "src"))
	links := []string{filepath.Join(b.home, ".bashrc"), filepath.Join(b.home, ".profile")}
	for _, name := range []string{".cursorrules", ".mcp.json"} {
		link := filepath.Join(b.rw, name)
		if err := os.Symlink(agents, link); err != nil {
			t.Fatal(err)
		}
		links = append(links, link)
	}
	for _, link := range links {
		want, err := os.Readlink(link)
		if err != nil {
			t.Fatal(err)
		}
		b.mustFail(t, "echo x >> "+link)
		b.mustFail(t, "rm "+link)
		b.mustFail(t, "rm "+link+" ; echo x > "+link)
		b.mustFail(t, "ln -sfn "+filepath.Join(b.rw, "mine")+" "+link)
		if got, err := os.Readlink(link); err != nil || got != want {
			t.Errorf("%s changed: %q, %v", link, got, err)
		}
	}
	if read(t, rc) != "# rc\n" {
		t.Error("the file behind the link changed")
	}
	if read(t, agents) != "rules\n" {
		t.Error("the file behind the link changed")
	}
	wantAbsent(t, gone)

	// Everything else in the folder can still be worked on.
	b.mustPass(t, "mkdir src/deep && echo y > src/deep/f")
	if err := b.sb.CheckWrite(agents); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
}
