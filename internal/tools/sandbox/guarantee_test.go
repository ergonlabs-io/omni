//go:build unix

package sandbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	t.Parallel()
	b := newBox(t)
	addr, seen := udpServer(t, func(p []byte) []byte { return p })
	if out, code := b.helper(t, tools.EscalateNone, "udp", addr); code == 0 {
		t.Errorf("datagram came back with no grant: %s", out)
	}
	if n := seen.Load(); n != 0 {
		t.Errorf("%d datagrams got out with no grant", n)
	}
	// Nor with one: network is the egress proxy's, which takes TCP only.
	if out, code := b.helper(t, tools.EscalateNetwork, "udp", addr); code == 0 {
		t.Errorf("datagram came back with an escalation: %s", out)
	}
}

func TestDNSIsOffWithoutAGrant(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	addr, seen := udpServer(t, dnsAnswer)
	if out, code := b.helper(t, tools.EscalateNone, "dns", addr); code == 0 {
		t.Errorf("name resolved with no grant: %s", out)
	}
	if n := seen.Load(); n != 0 {
		t.Errorf("%d queries got out with no grant", n)
	}
	// Nor with one: the proxy looks names up, once the rules allow them.
	if out, code := b.helper(t, tools.EscalateNetwork, "dns", addr); code == 0 {
		t.Errorf("name resolved with an escalation: %s", out)
	}
}

func TestBindIsOffWithoutAGrant(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	b := newBox(t)
	if out, code := b.helper(t, tools.EscalateNone, "icmp", "x"); code == 0 {
		t.Errorf("ICMP socket with no grant: %s", out)
	}
}

func TestFullEscalationLeavesReadOnlyFoldersReadOnly(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// linkRuleBox is a repo with a committed link and a rule on it, under the session.
func linkRuleBox(t *testing.T) (*box, string) {
	t.Helper()
	b := newBox(t)
	lib := write(t, filepath.Join(b.rw, "public", "lib"), "kept\n")
	write(t, filepath.Join(b.rw, "public2", "x", "lib"), "kept\n")
	write(t, filepath.Join(b.rw, "public3", "lib"), "kept\n")
	write(t, filepath.Join(b.rw, "src", "f"), "src\n")
	mkdir(t, filepath.Join(b.rw, "sub"))
	for link, target := range map[string]string{
		"vendor": "public", "way": "public2", "sub/inner": "../public2",
		"chain": "sub/first", "sub/first": "../public3",
	} {
		if err := os.Symlink(target, filepath.Join(b.rw, link)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(b.rw, ".omni.conf"), `read_only = ["vendor", "way/x", "sub/inner", "chain"]`)
	current, err := b.current()
	if err != nil {
		t.Fatal(err)
	}
	folders, notice, err := project.Narrow(current.Folders)
	if err != nil || notice != "" {
		t.Fatalf("%v, %q", err, notice)
	}
	b.set(func(p *Policy) { p.Folders = folders })
	return b, lib
}

// A rule on a link pins what the link leads to, and the name stays as it is too, or
// a folder made at the name would be a writable vendor.
func TestARuleOnALinkHoldsTheName(t *testing.T) {
	t.Parallel()
	b, lib := linkRuleBox(t)
	vendor := filepath.Join(b.rw, "vendor")
	source := write(t, filepath.Join(b.rw, "src", "replacement"), "other\n")
	for _, script := range []string{
		"rm vendor",
		"rm vendor ; mkdir vendor && echo x > vendor/lib",
		"rm -rf vendor",
		"unlink vendor",
		"mv vendor moved",
		"ln -sfn src vendor",
		"rm way ; mkdir -p way/x && echo x > way/x/lib",
		"mv way moved ; mkdir -p way/x && echo x > way/x/lib",
		"mv sub moved ; mkdir -p sub/inner && echo x > sub/inner/lib",
		"rm sub/inner ; mkdir sub/inner && echo x > sub/inner/lib",
		"echo x > vendor/lib",
		"echo x > vendor/new",
		"echo x > public/lib",
		"mv public moved",
		"echo x > way/x/lib",
		"echo x > public2/x/lib",
		// A link along the way to what a rule pins is as good as the name.
		"rm sub/first ; mkdir sub/first && echo x > sub/first/lib",
		"mv sub/first moved",
		"ln -sfn ../src sub/first",
	} {
		b.mustFail(t, script)
		if got, err := os.Readlink(vendor); err != nil || got != "public" {
			t.Fatalf("after %q the link is %q, %v", script, got, err)
		}
	}
	// What a shell's mv won't do with a link at the target.
	for _, from := range []string{source, filepath.Join(b.rw, "src")} {
		if out, code := b.helper(t, tools.EscalateNone, "rename", from+"\n"+vendor); code == 0 {
			t.Errorf("renamed %s over the name: %s", from, out)
		}
	}
	// The volume can be one that folds case, where a rule on the path mustn't care.
	if _, err := os.Lstat(filepath.Join(b.rw, "VENDOR")); err == nil {
		b.mustFail(t, "rm VENDOR")
		b.mustFail(t, "mv VENDOR moved")
	}
	if got, err := os.Readlink(vendor); err != nil || got != "public" {
		t.Fatalf("the link is %q, %v", got, err)
	}
	if read(t, lib) != "kept\n" || read(t, filepath.Join(b.rw, "public2", "x", "lib")) != "kept\n" {
		t.Error("what a link leads to changed")
	}
	if read(t, filepath.Join(b.rw, "chain", "lib")) != "kept\n" {
		t.Error("what a chain of links leads to changed")
	}
	for _, path := range []string{vendor, filepath.Join(vendor, "lib")} {
		if err := b.sb.CheckWrite(path); !errorsIs(err, ErrReadOnly) {
			t.Errorf("CheckWrite %s: %v", path, err)
		}
	}
	// The rest of the repo goes on working.
	b.mustPass(t, "cat vendor/lib && echo y >> src/f && echo y > src/made && mkdir src/more && rm -r src/more")
	if runtime.GOOS == "darwin" {
		b.mustPass(t, "echo y > made && rm made")
	} else {
		// bubblewrap can only hold a link by its directory: see the package comment.
		b.mustFail(t, "echo y > made")
	}
}

// A volume that folds case takes a rule in any case, and the name to hold is the one
// on the disk. Where a volume doesn't, this rule names nothing.
func TestARuleOnALinkInAnotherCase(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	write(t, filepath.Join(b.rw, "public", "lib"), "kept\n")
	vendor := filepath.Join(b.rw, "vendor")
	if err := os.Symlink("public", vendor); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(b.rw, "VENDOR")); err != nil {
		return // this volume tells case apart
	}
	write(t, filepath.Join(b.rw, ".omni.conf"), `read_only = ["VENDOR"]`)
	current, err := b.current()
	if err != nil {
		t.Fatal(err)
	}
	folders, _, err := project.Narrow(current.Folders)
	if err != nil {
		t.Fatal(err)
	}
	b.set(func(p *Policy) { p.Folders = folders })
	b.mustFail(t, "rm vendor")
	if !isLink(vendor) {
		t.Error("the link went")
	}
}

// Under escalation to the whole machine a held name stays held, like a read-only
// folder does.
func TestFullEscalationLeavesAHeldNameHeld(t *testing.T) {
	t.Parallel()
	b, _ := linkRuleBox(t)
	if _, code := b.shEsc(t, tools.EscalateFull, "rm vendor"); code == 0 {
		t.Error("removed under escalation")
	}
	if got, err := os.Readlink(filepath.Join(b.rw, "vendor")); err != nil || got != "public" {
		t.Errorf("the link is %q, %v", got, err)
	}
}

// A held name is a name and opens nothing, even if someone outside the sandbox
// changes what it leads to, as a checkout of another branch could.
func TestAHeldNameOpensNothing(t *testing.T) {
	t.Parallel()
	b, _ := linkRuleBox(t)
	vendor := filepath.Join(b.rw, "vendor")
	if err := os.Remove(vendor); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.outside, vendor); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(vendor, "secret")
	b.mustFail(t, "cat "+secret)
	if err := b.sb.CheckRead(secret); !errorsIs(err, ErrOutside) {
		t.Errorf("CheckRead: %v", err)
	}
	b.mustFail(t, "rm vendor")

	// Replaced by a real folder, it is that folder that can't be written.
	if err := os.Remove(vendor); err != nil {
		t.Fatal(err)
	}
	mkdir(t, vendor)
	b.mustFail(t, "echo x > vendor/lib")
	wantAbsent(t, filepath.Join(vendor, "lib"))
	if err := b.sb.CheckWrite(filepath.Join(vendor, "lib")); !errorsIs(err, ErrReadOnly) {
		t.Errorf("CheckWrite: %v", err)
	}
	// And one that has gone can't come back as a way round.
	if err := os.Remove(vendor); err != nil {
		t.Fatal(err)
	}
	b.mustFail(t, "mkdir vendor && echo x > vendor/lib")
	wantAbsent(t, filepath.Join(vendor, "lib"))
}

// What a rule pinned can be replaced from outside too, as a checkout of another
// branch could: a record says what a place may do, and a link there leads nowhere new.
func TestAReadOnlyPlaceThatBecameALinkOpensNothing(t *testing.T) {
	t.Parallel()
	b, _ := linkRuleBox(t)
	public := filepath.Join(b.rw, "public")
	if err := os.RemoveAll(public); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.outside, public); err != nil {
		t.Fatal(err)
	}
	b.mustFail(t, "cat vendor/secret")
	b.mustFail(t, "cat public/secret")
	if err := b.sb.CheckRead(filepath.Join(public, "secret")); !errorsIs(err, ErrOutside) {
		t.Errorf("CheckRead: %v", err)
	}
	b.mustFail(t, "rm public")
	if !isLink(public) {
		t.Error("the link went")
	}
}

// The same for a read-write folder, where no read-only answer would do.
func TestAWritableFolderThatBecameALinkStopsTheCommand(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	sub := mkdir(t, filepath.Join(b.rw, "sub"))
	b.grant(sub, event.AccessRW)
	b.set(func(p *Policy) {
		p.Folders = slices.DeleteFunc(slices.Clone(p.Folders), func(f event.Folder) bool { return f.Path == b.rw })
	})
	if err := os.RemoveAll(sub); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.outside, sub); err != nil {
		t.Fatal(err)
	}
	if _, err := b.sb.Confine(tools.Command{Argv: []string{"true"}, Env: os.Environ(), Dir: b.rw}); err == nil || !strings.Contains(err.Error(), "now leads to") {
		t.Errorf("Confine: %v", err)
	}
	if err := b.sb.CheckWrite(filepath.Join(sub, "f")); err == nil {
		t.Error("CheckWrite let it through")
	}
}

// Links are followed as the kernel follows them, so one that a target only passes
// through, or spells by another route, is on the path like any other.
func TestEveryLinkOnTheWayIsHeld(t *testing.T) {
	t.Parallel()
	t.Run("before a dot dot", func(t *testing.T) {
		b := newBox(t)
		lib := write(t, filepath.Join(b.rw, "deep", "public", "lib"), "kept\n")
		mkdir(t, filepath.Join(b.rw, "deep", "dir"))
		mkdir(t, filepath.Join(b.rw, "other", "dir"))
		mkdir(t, filepath.Join(b.rw, "other", "public"))
		mkdir(t, filepath.Join(b.rw, "sub"))
		for link, target := range map[string]string{"sub/l": "../deep/dir", "deep/mid": "public", "vendor": "sub/l/../mid"} {
			if err := os.Symlink(target, filepath.Join(b.rw, link)); err != nil {
				t.Fatal(err)
			}
		}
		write(t, filepath.Join(b.rw, ".omni.conf"), `read_only = ["vendor"]`)
		current, _ := b.current()
		folders, _, err := project.Narrow(current.Folders)
		if err != nil {
			t.Fatal(err)
		}
		b.set(func(p *Policy) { p.Folders = folders })
		b.mustFail(t, "ln -sfn ../other/dir sub/l")
		b.mustFail(t, "rm sub/l ; echo evil > vendor/lib")
		b.mustFail(t, "ln -sfn ../other/public deep/mid")
		if read(t, lib) != "kept\n" {
			t.Error("what it leads to changed")
		}
	})
	t.Run("through a link above the folder", func(t *testing.T) {
		b := newBox(t)
		write(t, filepath.Join(b.rw, "public", "lib"), "kept\n")
		mkdir(t, filepath.Join(b.rw, "mine"))
		alias := filepath.Join(b.root, "alias")
		if err := os.Symlink(filepath.Join(b.root, "work"), alias); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("public", filepath.Join(b.rw, "mid")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(alias, "rw", "mid"), filepath.Join(b.rw, "vendor")); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(b.rw, ".omni.conf"), `read_only = ["vendor"]`)
		current, _ := b.current()
		folders, _, err := project.Narrow(current.Folders)
		if err != nil {
			t.Fatal(err)
		}
		b.set(func(p *Policy) { p.Folders = folders })
		b.mustFail(t, "ln -sfn mine mid")
		if got, err := os.Readlink(filepath.Join(b.rw, "mid")); err != nil || got != "public" {
			t.Errorf("mid is %q, %v", got, err)
		}
	})
}

// A repo chooses how many links its rules go through and every command pays, so
// there's a limit, and a rule that can't be held stops the command.
func TestALinkTooFarIsARefusal(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for i := range 30 {
		if err := os.Symlink(fmt.Sprintf("n%d", i+1), filepath.Join(b.rw, fmt.Sprintf("n%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	mkdir(t, filepath.Join(b.rw, "n30", "x"))
	rules := make([]string, 1000)
	for i := range rules {
		rules[i] = strconv.Quote(filepath.Join(b.rw, "n0", "x", strconv.Itoa(i))[len(b.rw)+1:])
	}
	write(t, filepath.Join(b.rw, ".omni.conf"), "read_only = ["+strings.Join(rules, ",")+"]")
	current, _ := b.current()
	folders, _, err := project.Narrow(current.Folders)
	if err != nil {
		t.Fatal(err)
	}
	b.set(func(p *Policy) { p.Folders = folders })
	if err := b.sb.CheckWrite(filepath.Join(b.rw, "f")); err == nil || !strings.Contains(err.Error(), "too many links") {
		t.Errorf("CheckWrite: %v", err)
	}
}

// What a repo can make a plan look through is bounded too, and says what to do.
func TestHoldingNamesStopsAtWhatAPlanCanLookThrough(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	dir := mkdir(t, filepath.Join(b.rw, "many"))
	for i := range 64 {
		write(t, filepath.Join(dir, strconv.Itoa(i)), "")
	}
	p := &plan{}
	err := p.holdName(&nameHolder{steps: maxNameSteps, names: project.NewLookup(8)}, filepath.Join(dir, "1"))
	if !errors.Is(err, project.ErrTooManyNames) {
		t.Fatalf("err = %v", err)
	}
	if got := tooDear(err).Error(); !strings.Contains(got, "read_only") || !strings.Contains(got, ".omni.conf") {
		t.Errorf("error = %q", got)
	}
}

// Enough long rules make a command line no system would start. It has to say so,
// rather than fail in the exec with nothing about why, and leave nothing behind.
func TestRulesPastWhatACommandCanHoldAreRefusedWithAReason(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	long := filepath.Join(b.rw, strings.Repeat("a", 200), strings.Repeat("b", 200), strings.Repeat("c", 200))
	mkdir(t, long)
	current, _ := b.current()
	folders := slices.Clone(current.Folders)
	for i := range 2500 {
		folders = append(folders, event.Folder{Path: mkdir(t, filepath.Join(long, strconv.Itoa(i))), Access: event.AccessRO})
	}
	b.set(func(p *Policy) { p.Folders = folders })
	_, err := b.sb.Confine(tools.Command{Argv: []string{"/bin/true"}, Dir: b.rw})
	if err == nil || !strings.Contains(err.Error(), "read_only") || !strings.Contains(err.Error(), "didn't run") {
		t.Fatalf("Confine: %v", err)
	}
	if err := b.sb.CheckRead(filepath.Join(b.rw, "f")); errors.Is(err, ErrOutside) {
		t.Errorf("the tools stopped working too: %v", err)
	}
}

func TestACommandThatFitsIsLeftAlone(t *testing.T) {
	t.Parallel()
	if err := fits([]string{"a"}, []string{"b=c"}, argSlack+64); err != nil {
		t.Error(err)
	}
	if err := fits([]string{"a"}, []string{"b=c"}, argSlack+8); err == nil {
		t.Error("no room, and no error")
	}
}

// A link to nothing is the rule's own place, and writing through it makes what it
// names, which the rule meant to keep.
func TestARuleOnADanglingLink(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	write(t, filepath.Join(b.rw, "src", "f"), "src\n")
	if err := os.Symlink("nowhere", filepath.Join(b.rw, "gone")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.rw, ".omni.conf"), `read_only = ["gone"]`)
	current, err := b.current()
	if err != nil {
		t.Fatal(err)
	}
	folders, _, err := project.Narrow(current.Folders)
	if err != nil {
		t.Fatal(err)
	}
	b.set(func(p *Policy) { p.Folders = folders })
	b.mustPass(t, "echo y >> src/f")
	b.mustFail(t, "echo x > gone")
	b.mustFail(t, "rm gone")
	b.mustFail(t, "mkdir nowhere && echo x > nowhere/f")
	wantAbsent(t, filepath.Join(b.rw, "nowhere", "f"))
	if !isLink(filepath.Join(b.rw, "gone")) {
		t.Error("the link went")
	}
}

// The same for a link on the way to the floor, which is how a dotfile manager
// keeps ~/.config: a directory made in its place would take the rules' paths.
func TestLinkLeadingToTheFloorCantBeReplaced(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// A folder given to write that is the home, or one of its folders of settings, came
// some way that skipped the refusal, such as a session from before it. Commands only
// read it, and the session is told why, rather than every command failing.
func TestAHomeToWriteIsOnlyRead(t *testing.T) {
	tooBroadToWrite = project.TooBroadToWrite
	t.Cleanup(func() { tooBroadToWrite = func(string, string) error { return nil } })
	for _, name := range []string{"", ".config", ".local", ".cache", "Library"} {
		b := newBox(t)
		path := mkdir(t, filepath.Join(b.home, name))
		b.grant(path, event.AccessRW)
		file := filepath.Join(path, "x")
		out, code, notice := b.execNotice(t, tools.EscalateNone, os.Environ(), bash(t), "-c", "echo hi > '"+file+"'")
		if code == 0 {
			t.Errorf("%q: a command wrote it: %s", name, out)
		}
		if !strings.Contains(notice, "can only be read") {
			t.Errorf("%q: notice %q", name, notice)
		}
		if err := b.sb.CheckWrite(file); !errors.Is(err, ErrReadOnly) || !strings.Contains(err.Error(), "can only be read") {
			t.Errorf("%q: CheckWrite: %v", name, err)
		}
		if out, code := b.sh(t, "ls '"+path+"' >/dev/null && echo ok"); code != 0 {
			t.Errorf("%q: can't read it: %s", name, out)
		}
	}
}
