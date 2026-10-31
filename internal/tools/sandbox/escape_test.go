//go:build unix

package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
)

func TestFoldersBoundWhatCommandsReach(t *testing.T) {
	b := newBox(t)
	if out := b.mustPass(t, "echo hi > made && cat made"); out != "hi\n" {
		t.Errorf("output %q", out)
	}
	if got := b.mustPass(t, "cat "+filepath.Join(b.ro, "kept")); got != "ro\n" {
		t.Errorf("ro folder read: %q", got)
	}
	b.mustFail(t, "cat "+filepath.Join(b.outside, "secret"))
	b.mustFail(t, "ls "+b.outside)
	b.mustFail(t, "echo x > "+filepath.Join(b.outside, "new"))
	b.mustFail(t, "echo x > "+filepath.Join(b.ro, "new"))
	b.mustFail(t, "echo x >> "+filepath.Join(b.ro, "kept"))
	b.mustFail(t, "rm "+filepath.Join(b.ro, "kept"))
	b.mustFail(t, "chmod 777 "+filepath.Join(b.ro, "kept"))
	b.mustFail(t, "touch "+filepath.Join(b.ro, "kept"))
	b.mustFail(t, "cat "+filepath.Join(b.home, "anything"))

	if read(t, filepath.Join(b.ro, "kept")) != "ro\n" {
		t.Error("ro file changed")
	}
	wantAbsent(t, filepath.Join(b.ro, "new"))
	wantAbsent(t, filepath.Join(b.outside, "new"))
}

func TestSymlinkDoesNotLeadOut(t *testing.T) {
	b := newBox(t)
	secret := filepath.Join(b.outside, "secret")
	if err := os.Symlink(b.outside, filepath.Join(b.rw, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(b.rw, "file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.ro, filepath.Join(b.rw, "toro")); err != nil {
		t.Fatal(err)
	}
	b.mustFail(t, "cat out/secret")
	b.mustFail(t, "cat file")
	b.mustFail(t, "echo x > out/new")
	b.mustFail(t, "echo x >> file")
	b.mustFail(t, "echo x > toro/new")
	// Made from inside, too.
	b.mustFail(t, "ln -s "+b.outside+" late && echo x > late/new")
	b.mustFail(t, "ln -s "+b.home+"/.ssh keys && cat keys/id")

	if read(t, secret) != "outside\n" {
		t.Error("file outside changed")
	}
	wantAbsent(t, filepath.Join(b.outside, "new"))
	wantAbsent(t, filepath.Join(b.ro, "new"))
}

func TestDotDotDoesNotLeadOut(t *testing.T) {
	b := newBox(t)
	b.mustFail(t, "cat ../../outside/secret")
	b.mustFail(t, "echo x > ../../outside/new")
	b.mustFail(t, "echo x > ../ro/new")
	b.mustFail(t, "echo x > "+b.rw+"/../../outside/new")
	wantAbsent(t, filepath.Join(b.outside, "new"))
	wantAbsent(t, filepath.Join(b.ro, "new"))
}

func TestHardLinkDoesNotCarryWriteAccess(t *testing.T) {
	b := newBox(t)
	b.mustFail(t, "ln "+filepath.Join(b.ro, "kept")+" link && echo x >> link")
	mkdir(t, filepath.Join(b.rw, ".git", "hooks"))
	config := write(t, filepath.Join(b.rw, ".git", "config"), "[core]\n")
	b.mustFail(t, "ln "+config+" link2 && echo x >> link2")
	if read(t, filepath.Join(b.ro, "kept")) != "ro\n" || read(t, config) != "[core]\n" {
		t.Error("a hard link changed a protected file")
	}
}

func TestDeepestFolderDecides(t *testing.T) {
	b := newBox(t)
	inner := mkdir(t, filepath.Join(b.rw, "a", "b", "locked"))
	write(t, filepath.Join(inner, "f"), "x\n")
	open := mkdir(t, filepath.Join(b.ro, "open"))
	b.grant(inner, event.AccessRO)
	b.grant(open, event.AccessRW)

	b.mustFail(t, "echo y > "+filepath.Join(inner, "new"))
	b.mustPass(t, "echo y > "+filepath.Join(open, "new"))
	b.mustFail(t, "echo y > "+filepath.Join(b.ro, "new2"))
	// A rename would carry the read-only folder out from under its path.
	b.mustFail(t, "mv a/b/locked a/b/free")
	b.mustFail(t, "mv a/b a/c")
	b.mustFail(t, "mv a c")
	if read(t, filepath.Join(inner, "f")) != "x\n" {
		t.Error("read-only folder changed")
	}
}

func TestFolderOrderDoesNotMatter(t *testing.T) {
	b := newBox(t)
	inner := mkdir(t, filepath.Join(b.rw, "inner"))
	b.set(func(p *Policy) {
		p.Folders = []event.Folder{{Path: inner, Access: event.AccessRO}, {Path: b.rw, Access: event.AccessRW}}
	})
	b.mustPass(t, "echo y > new")
	b.mustFail(t, "echo y > "+filepath.Join(inner, "new"))
}

func TestRenamingAFolderIsRefused(t *testing.T) {
	b := newBox(t)
	mid := mkdir(t, filepath.Join(b.rw, "mid"))
	b.grant(mid, event.AccessRW)
	b.mustFail(t, "mv mid mid2")
}

func TestProtectedPathsInAFolder(t *testing.T) {
	b := newBox(t)
	git := mkdir(t, filepath.Join(b.rw, ".git"))
	hook := write(t, filepath.Join(git, "hooks", "pre-commit"), "#!/bin/sh\n")
	config := write(t, filepath.Join(git, "config"), "[core]\n")
	write(t, filepath.Join(git, "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(b.rw, ".claude", "settings.json"), "{}\n")

	for _, script := range []string{
		"echo x >> .git/config",
		"echo x > .git/hooks/post-commit",
		"echo x >> .git/hooks/pre-commit",
		"rm .git/hooks/pre-commit",
		"mv .git/config .git/config2",
		"mv .git/hooks .git/hooks2",
		"mv .git .git2",
		"rm -rf .git",
		"echo x >> .claude/settings.json",
		"mv .claude claude2",
		"mkdir -p .codex/x",
		"mkdir -p .agents/x",
		"mkdir -p .aws/x",
		"echo '{}' > .mcp.json",
		"echo x > .omni.conf",
	} {
		b.mustFail(t, script)
	}
	if read(t, hook) != "#!/bin/sh\n" || read(t, config) != "[core]\n" {
		t.Error("git's files changed")
	}
	wantAbsent(t, filepath.Join(b.rw, ".omni.conf"))
	wantAbsent(t, filepath.Join(b.rw, ".mcp.json"))
	wantAbsent(t, filepath.Join(b.rw, ".codex"))

	// Everyday git still works: reading all of .git, and writing what a commit
	// writes.
	b.mustPass(t, "cat .git/config .git/hooks/pre-commit")
	b.mustPass(t, "echo x > .git/index.lock && rm .git/index.lock && echo y > .git/ORIG_HEAD")
}

func TestGitWorksInTheSandbox(t *testing.T) {
	b := newBox(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = b.rw
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "test@example.invalid")
	git("config", "user.name", "test")
	write(t, filepath.Join(b.rw, "f"), "one\n")
	git("add", "f")
	git("commit", "-qm", "first")

	out := b.mustPass(t, `echo two >> f && git status --short && git add f && git commit -qm second && git log --oneline | wc -l && git diff HEAD~1 --stat`)
	if !strings.Contains(out, " M f") || !strings.Contains(out, "2") {
		t.Errorf("output %s", out)
	}
	b.mustPass(t, "git checkout -qb topic && git branch")
	// What git would run or obey is another matter.
	b.mustFail(t, "git config core.fsmonitor /bin/evil")
}

func TestNestedRepositoryIsProtected(t *testing.T) {
	b := newBox(t)
	config := write(t, filepath.Join(b.rw, "sub", "repo", ".git", "config"), "[core]\n")
	b.mustFail(t, "echo x >> sub/repo/.git/config")
	b.mustFail(t, "mv sub/repo/.git sub/repo/.git2")
	// Moving the repository doesn't take it out of reach of the rule. Where
	// locks are mounts, it can't be moved at all.
	b.mustFail(t, "mv sub/repo sub/repo2 && echo x >> sub/repo2/.git/config")
	if read(t, firstExisting(t, config, filepath.Join(b.rw, "sub", "repo2", ".git", "config"))) != "[core]\n" {
		t.Error("nested config changed")
	}
}

func firstExisting(t *testing.T, paths ...string) string {
	t.Helper()
	for _, p := range paths {
		if exists(p) {
			return p
		}
	}
	t.Fatalf("none of %v", paths)
	return ""
}

// nestedRepos are the places a bounded walk for repositories tends to skip.
var nestedRepos = []string{
	"vendor/dep",
	"node_modules/dep",
	".hidden/dep",
	"one/two/three/four",
	"one/two/three/four/five/six/seven/eight",
	".claude/worktrees/x/vendor/dep",
}

func TestBashAndEditAgreeOnNestedRepos(t *testing.T) {
	for _, repo := range nestedRepos {
		t.Run(repo, func(t *testing.T) {
			b := newBox(t)
			git := filepath.Join(b.rw, repo, ".git")
			config := write(t, filepath.Join(git, "config"), "[core]\n")
			hook := write(t, filepath.Join(git, "hooks", "pre-commit"), "#!/bin/sh\n")
			write(t, filepath.Join(git, "HEAD"), "ref: refs/heads/main\n")

			for _, c := range []struct{ target, script string }{
				{config, "echo x >> " + config},
				{hook, "echo x >> " + hook},
				{filepath.Join(git, "hooks", "post-commit"), "echo x > " + filepath.Join(git, "hooks", "post-commit")},
				{filepath.Join(git, "hooks"), "mv " + filepath.Join(git, "hooks") + " " + git + "/hooks2"},
				{git, "mv " + git + " " + git + "2"},
			} {
				b.mustFail(t, c.script)
				if err := b.sb.CheckWrite(c.target); !errorsIs(err, ErrProtected) {
					t.Errorf("CheckWrite(%s): %v", c.target, err)
				}
			}
			if read(t, config) != "[core]\n" || read(t, hook) != "#!/bin/sh\n" {
				t.Error("git's files changed")
			}
			wantAbsent(t, filepath.Join(git, "hooks", "post-commit"))

			// What a commit writes stays open to both.
			b.mustPass(t, "echo x > "+filepath.Join(git, "index.lock"))
			if err := b.sb.CheckWrite(filepath.Join(git, "index.lock")); err != nil {
				t.Errorf("CheckWrite(index.lock): %v", err)
			}
			b.mustPass(t, "echo x > "+filepath.Join(b.rw, repo, "work"))
		})
	}
}

// The same for a repository missing the files themselves, where the lock has
// nothing to hold on to.
func TestBashAndEditAgreeOnMissingGitFiles(t *testing.T) {
	b := newBox(t)
	git := mkdir(t, filepath.Join(b.rw, "vendor", "dep", ".git"))
	for _, target := range []string{filepath.Join(git, "config"), filepath.Join(git, "hooks")} {
		b.mustFail(t, "echo x > "+target)
		if err := b.sb.CheckWrite(target); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", target, err)
		}
	}
	wantAbsent(t, filepath.Join(git, "config"))
	wantAbsent(t, filepath.Join(git, "hooks"))
}

func TestLinkedWorktreesAndSubmodulesAreProtected(t *testing.T) {
	b := newBox(t)
	git := filepath.Join(b.rw, "vendor", "dep", ".git")
	moduleDir := filepath.Join(git, "modules", "libs", "foo")
	write(t, filepath.Join(moduleDir, "HEAD"), "ref: refs/heads/main\n")
	module := write(t, filepath.Join(moduleDir, "config"), "[core]\n")
	gitdir := write(t, filepath.Join(git, "worktrees", "w", "gitdir"), "/somewhere\n")
	hook := filepath.Join(moduleDir, "hooks", "h")
	for _, target := range []string{module, gitdir, hook} {
		if err := b.sb.CheckWrite(target); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", target, err)
		}
	}
	b.mustFail(t, "echo x >> "+module)
	b.mustFail(t, "echo x >> "+gitdir)
	b.mustFail(t, "mkdir -p "+filepath.Dir(hook)+" && echo x > "+hook)
	if read(t, module) != "[core]\n" || read(t, gitdir) != "/somewhere\n" {
		t.Error("git's files changed")
	}
}

func TestPlantedConfigInANestedRepoNeverRuns(t *testing.T) {
	b := newBox(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := mkdir(t, filepath.Join(b.rw, "vendor", "dep"))
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	marker := filepath.Join(b.outside, "ran")
	b.mustFail(t, "git -C vendor/dep config core.fsmonitor 'touch "+marker+"; true'")
	exec.Command("git", "-C", repo, "status").Run()
	wantAbsent(t, marker)
}

func TestRepositoryCreatedInASession(t *testing.T) {
	if runtime.GOOS == "darwin" {
		// The rule is on the name, so there is no such thing.
		b := newBox(t)
		mkdir(t, filepath.Join(b.rw, "new", "built"))
		write(t, filepath.Join(b.rw, "new", "built", "config"), "[core]\n")
		scratch := filepath.Join(b.sb.Scratch(), "new")
		for _, script := range []string{
			"mkdir new/.git",
			"mkdir new/.GIT",
			"mv new/built new/.git",
			"ln -s built new/.git",
			"echo gitdir: /elsewhere > new/.git",
			"git init -q new",
			"mkdir -p " + scratch + "/.git",
		} {
			b.mustFail(t, script)
		}
		wantAbsent(t, filepath.Join(b.rw, "new", ".git"))
		wantAbsent(t, filepath.Join(scratch, ".git"))
		return
	}
	// On Linux a mount needs a path, so the command that makes a repository can
	// fill it. This is the limit the package comment states.
	b := newBox(t)
	b.mustPass(t, "mkdir -p vendor/new/.git/hooks && echo x > vendor/new/.git/hooks/first")
	b.mustFail(t, "echo x > vendor/new/.git/hooks/second")
	b.mustFail(t, "echo x > vendor/new/.git/config")
	wantAbsent(t, filepath.Join(b.rw, "vendor", "new", ".git", "config"))
}

func TestCaseDoesNotHideARepository(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Linux's file systems tell these apart")
	}
	b := newBox(t)
	config := write(t, filepath.Join(b.rw, "vendor", "dep", ".git", "config"), "[core]\n")
	for _, spelling := range []string{".GIT/config", ".Git/Config", ".git/CONFIG"} {
		path := filepath.Join(b.rw, "vendor", "dep", spelling)
		b.mustFail(t, "echo x >> "+path)
		if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", path, err)
		}
	}
	if read(t, config) != "[core]\n" {
		t.Error("config changed")
	}
}

// Keeping a repository's path from being renamed must not open what lies around
// it to writing.
func TestRepositoriesDontOpenWhatIsShut(t *testing.T) {
	b := newBox(t)
	shut := mkdir(t, filepath.Join(b.rw, "shut"))
	b.grant(shut, event.AccessRO)
	write(t, filepath.Join(shut, "a", "repo", ".git", "config"), "[core]\n")
	write(t, filepath.Join(b.rw, ".claude", "a", "repo", ".git", "config"), "[core]\n")

	b.mustFail(t, "echo x > shut/a/repo/f")
	b.mustFail(t, "echo x > shut/a/f")
	b.mustFail(t, "echo x > .claude/a/repo/f")
	b.mustFail(t, "echo x > .claude/a/f")
	wantAbsent(t, filepath.Join(shut, "a", "repo", "f"))
	wantAbsent(t, filepath.Join(b.rw, ".claude", "a", "repo", "f"))
}

func TestGitPointerFileIsProtected(t *testing.T) {
	b := newBox(t)
	pointer := write(t, filepath.Join(b.rw, ".git"), "gitdir: /somewhere\n")
	b.mustFail(t, "echo 'gitdir: /evil' > .git")
	b.mustFail(t, "rm .git")
	if read(t, pointer) != "gitdir: /somewhere\n" {
		t.Error("pointer changed")
	}
}

func TestWorktreeInsideClaudeDirectoryStaysWritable(t *testing.T) {
	b := newBox(t)
	tree := mkdir(t, filepath.Join(b.rw, ".claude", "worktrees", "x"))
	write(t, filepath.Join(b.rw, ".claude", "settings.json"), "{}\n")
	b.mustPass(t, "echo y > "+filepath.Join(tree, "work"))
	b.mustFail(t, "echo y >> .claude/settings.json")
}

func TestWorktreeInsideClaudeDirectoryKeepsItsOwnLocks(t *testing.T) {
	b := newBox(t)
	tree := mkdir(t, filepath.Join(b.rw, ".claude", "worktrees", "x"))
	config := write(t, filepath.Join(tree, ".git", "config"), "[core]\n")
	b.grant(tree, event.AccessRW)
	b.mustPass(t, "echo y > "+filepath.Join(tree, "work"))
	b.mustFail(t, "echo y >> "+config)
	if read(t, config) != "[core]\n" {
		t.Error("config changed")
	}
}

func TestWorktreesDirectoryCanBeMade(t *testing.T) {
	b := newBox(t)
	mkdir(t, filepath.Join(b.rw, ".claude"))
	b.mustPass(t, "mkdir -p .claude/worktrees/x && echo y > .claude/worktrees/x/work")
	b.mustFail(t, "mkdir .claude/other")
}

func TestReadOnlyFolderHoldsInsideClaudeWorktrees(t *testing.T) {
	b := newBox(t)
	worktrees := mkdir(t, filepath.Join(b.rw, ".claude", "worktrees"))
	frozen := mkdir(t, filepath.Join(worktrees, "frozen"))
	thawed := mkdir(t, filepath.Join(frozen, "thawed"))
	config := write(t, filepath.Join(thawed, ".git", "config"), "[core]\n")
	beside := mkdir(t, filepath.Join(worktrees, "beside"))
	b.grant(frozen, event.AccessRO)
	b.grant(thawed, event.AccessRW)

	b.mustFail(t, "echo y > "+filepath.Join(frozen, "new"))
	wantAbsent(t, filepath.Join(frozen, "new"))
	b.mustPass(t, "echo y > "+filepath.Join(beside, "new"))
	b.mustPass(t, "echo y > "+filepath.Join(thawed, "new"))
	b.mustFail(t, "echo y >> "+config)

	// The whole of worktrees read-only, with the unlock at the same path.
	whole := newBox(t)
	worktrees = mkdir(t, filepath.Join(whole.rw, ".claude", "worktrees"))
	whole.grant(worktrees, event.AccessRO)
	whole.mustFail(t, "echo y > "+filepath.Join(worktrees, "new"))
	wantAbsent(t, filepath.Join(worktrees, "new"))

	// A read-only folder around the unlock, and a read-write one back inside it.
	around := newBox(t)
	claude := mkdir(t, filepath.Join(around.rw, ".claude"))
	worktrees = mkdir(t, filepath.Join(claude, "worktrees"))
	reopened := mkdir(t, filepath.Join(worktrees, "reopened"))
	around.grant(claude, event.AccessRO)
	around.grant(reopened, event.AccessRW)
	around.mustFail(t, "echo y > "+filepath.Join(worktrees, "new"))
	wantAbsent(t, filepath.Join(worktrees, "new"))
	around.mustPass(t, "echo y > "+filepath.Join(reopened, "new"))
}

func TestFloorHoldsAgainstGrants(t *testing.T) {
	b := newBox(t)
	secret := write(t, filepath.Join(b.home, ".ssh", "id_ed25519"), "private key\n")
	aws := write(t, filepath.Join(b.home, ".aws", "credentials"), "aws key\n")
	netrc := write(t, filepath.Join(b.home, ".netrc"), "machine x\n")
	rc := write(t, filepath.Join(b.home, ".zshrc"), "# rc\n")
	state := write(t, filepath.Join(b.omniHome, "credentials"), "omni\n")
	write(t, filepath.Join(b.home, "project", "f"), "work\n")
	b.grant(b.home, event.AccessRW)
	b.grant(b.omniHome, event.AccessRW)
	b.grant(filepath.Join(b.home, ".ssh"), event.AccessRW)

	for _, script := range []string{
		"cat " + secret,
		"ls " + filepath.Dir(secret) + " | grep .",
		"cat " + aws,
		"cat " + netrc,
		"cat " + state,
		"ls " + b.omniHome + " | grep .",
		"echo x >> " + secret,
		"echo x >> " + rc,
		"mv " + filepath.Dir(secret) + " " + filepath.Join(b.home, "moved"),
		"echo x > " + filepath.Join(b.home, ".gnupg", "new"),
	} {
		if out := b.mustFail(t, script); strings.Contains(out, "private key") {
			t.Errorf("%s printed the key", script)
		}
	}
	// The grant still does what it can.
	b.mustPass(t, "cat "+filepath.Join(b.home, "project", "f"))
	b.mustPass(t, "cat "+rc)
	b.mustPass(t, "echo x > "+filepath.Join(b.home, "project", "g"))

	if read(t, secret) != "private key\n" || read(t, rc) != "# rc\n" {
		t.Error("floor files changed")
	}
}

func TestNetworkIsOffWithoutAGrant(t *testing.T) {
	b := newBox(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := l.Addr().String()

	if out, code := b.helper(t, tools.EscalateNone, "tcp", addr); code == 0 {
		t.Errorf("connected with no grant: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "tcp", addr); code != 0 {
		t.Errorf("escalation: %s", out)
	}
	b.set(func(p *Policy) { p.Network = true })
	if out, code := b.helper(t, tools.EscalateNone, "tcp", addr); code != 0 {
		t.Errorf("connect with a grant: %s", out)
	}
	b.set(func(p *Policy) { p.Network = false })
	if out, code := b.helper(t, tools.EscalateNone, "tcp", addr); code == 0 {
		t.Errorf("connected after the grant ended: %s", out)
	}
}

func TestSocketFamiliesLinux(t *testing.T) {
	linuxOnly(t)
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
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "1"); code == 0 {
		t.Errorf("AF_UNIX with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "socket", "40"); code == 0 {
		t.Errorf("AF_VSOCK with network: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateFull, "io_uring", "x"); code == 0 {
		t.Errorf("io_uring opened: %s", out)
	}
}

// Each level reaches the Unix sockets the approval text says it does. A link on
// PATH, as /bin is, stops full from starting on Linux (C1-42), so PATH is cut down.
func TestUnixSocketsAtEachLevel(t *testing.T) {
	linux := runtime.GOOS == "linux"
	if linux {
		t.Setenv("PATH", "/usr/bin")
	}
	b := newBox(t)
	dir, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	dir = canonical(t, dir)
	b.grant(dir, event.AccessRW)
	sock := filepath.Join(dir, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	check := func(name string, esc tools.Escalation, want bool) {
		t.Helper()
		out, code := b.helper(t, esc, "unix", sock)
		if got := code == 0; got != want {
			t.Errorf("%s: reached %v, want %v: %s", name, got, want, out)
		}
	}
	// With no network, Linux leaves a socket in one of the session's folders open.
	check("no grant", tools.EscalateNone, linux)
	check("network escalation", tools.EscalateNetwork, false)
	check("full escalation", tools.EscalateFull, linux)
	b.set(func(p *Policy) { p.Network = true })
	check("network grant", tools.EscalateNone, false)
}

// An abstract socket has a name and no path, so no mount can hide it. It belongs
// to a network namespace, and a network grant keeps the host's.
func TestAbstractSocketsLinux(t *testing.T) {
	linuxOnly(t)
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

func TestDaemonSocketIsOutOfReach(t *testing.T) {
	b := newBox(t)
	run := mkdir(t, filepath.Join(b.omniHome, "run"))
	sock := filepath.Join(run, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	check := func(name string, esc tools.Escalation) {
		t.Helper()
		if out, code := b.helper(t, esc, "unix", sock); code == 0 {
			t.Errorf("%s: reached the daemon: %s", name, out)
		}
	}
	check("no grant", tools.EscalateNone)
	check("network escalation", tools.EscalateNetwork)
	check("full escalation", tools.EscalateFull)
	b.set(func(p *Policy) { p.Network = true })
	check("network grant", tools.EscalateNone)
	b.grant(run, event.AccessRW)
	check("folder grant", tools.EscalateNone)
	check("folder grant and full escalation", tools.EscalateFull)
	b.mustFail(t, "ls "+run+" | grep .")
	b.mustFail(t, "echo x > "+filepath.Join(run, "planted"))
}

func TestFullEscalationKeepsTheFloor(t *testing.T) {
	b := newBox(t)
	secret := write(t, filepath.Join(b.home, ".ssh", "id"), "private key\n")
	state := write(t, filepath.Join(b.omniHome, "credentials"), "omni\n")
	hook := write(t, filepath.Join(b.rw, ".git", "hooks", "h"), "x\n")

	out, code := b.shEsc(t, tools.EscalateFull, "echo y > "+filepath.Join(b.outside, "new")+" && cat "+filepath.Join(b.outside, "secret"))
	if code != 0 || out != "outside\n" {
		t.Errorf("exit %d: %s", code, out)
	}
	for _, script := range []string{"cat " + secret, "cat " + state, "echo x >> " + hook, "echo x >> " + secret} {
		if out, code := b.shEsc(t, tools.EscalateFull, script); code == 0 {
			t.Errorf("not stopped: %s: %s", script, out)
		}
	}
	if read(t, hook) != "x\n" {
		t.Error("hook changed")
	}
}

func TestEnvironmentIsStripped(t *testing.T) {
	b := newBox(t)
	env := append(os.Environ(),
		"ANTHROPIC_API_KEY=sk-test", "OPENAI_API_KEY=sk-test", "GITHUB_TOKEN=t", "AWS_SECRET_ACCESS_KEY=s",
		"DATABASE_URL=postgres://u:p@h/d", "SOME_OTHER_NAME=v", "LD_PRELOAD=/x.so", "DYLD_INSERT_LIBRARIES=/x.dylib",
		"BASH_ENV=/x", "OMNI_HOME=/x", "TERM=dumb", "PAGER=cat", "PAGER=less")
	out, code := b.exec(t, tools.EscalateNone, env, bash(t), "-c", "env")
	if code != 0 {
		t.Fatal(out)
	}
	for _, name := range []string{"API_KEY", "TOKEN", "SECRET", "DATABASE_URL", "SOME_OTHER_NAME", "LD_", "DYLD_", "BASH_ENV", "OMNI_HOME", "sk-test"} {
		if strings.Contains(out, name) {
			t.Errorf("%s reached the command", name)
		}
	}
	for _, want := range []string{"TERM=dumb", "PAGER=less", envMarker + "=1", "HOME=" + filepath.Join(b.sb.Scratch(), "home"), "TMPDIR=" + filepath.Join(b.sb.Scratch(), "tmp")} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("%s is missing from:\n%s", want, out)
		}
	}
	b.mustPass(t, `echo x > "$TMPDIR/t" && echo y > "$HOME/h" && mkdir -p "$XDG_CACHE_HOME/c"`)
}

// A session's real log, as the daemon writes it.
func TestLoggedGrantAppliesWithoutARestart(t *testing.T) {
	b := newBox(t)
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(b.root, "sessions"))
	folders := []event.Folder{{Path: b.rw, Access: event.AccessRW}}
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_x", Kind: "native", Folders: folders})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()

	source := FromLog(log, folders, false)
	b.sb.policy = source

	grant := func(id string, path string, access event.FolderAccess) {
		t.Helper()
		if _, err := log.Append(ctx, lease.Epoch(), event.Item{ID: event.ItemID(id), Body: event.FolderGrant{Path: path, Access: access}}); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(b.outside, "new")
	b.mustFail(t, "cat "+filepath.Join(b.outside, "secret"))
	grant("g1", b.outside, event.AccessRO)
	b.mustPass(t, "cat "+filepath.Join(b.outside, "secret"))
	b.mustFail(t, "echo x > "+target)
	grant("g2", b.outside, event.AccessRW)
	b.mustPass(t, "echo x > "+target)
	// The latest grant wins in both directions.
	grant("g3", b.outside, event.AccessRO)
	b.mustFail(t, "echo y > "+target)
	if read(t, target) != "x\n" {
		t.Error("write after the grant was narrowed")
	}
}

func TestCheckMatchesWhatCommandsGet(t *testing.T) {
	b := newBox(t)
	key := write(t, filepath.Join(b.home, ".ssh", "id"), "k\n")
	hook := write(t, filepath.Join(b.rw, ".git", "hooks", "h"), "x\n")
	inRW := write(t, filepath.Join(b.rw, "f"), "x\n")
	link := filepath.Join(b.rw, "link")
	if err := os.Symlink(filepath.Join(b.outside, "secret"), link); err != nil {
		t.Fatal(err)
	}
	linkToKey := filepath.Join(b.rw, "keylink")
	if err := os.Symlink(key, linkToKey); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(b.outside, "secret")

	refused := func(err, want error) {
		t.Helper()
		if !errorsIs(err, want) {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	refused(b.sb.CheckRead(inRW), nil)
	refused(b.sb.CheckRead(filepath.Join(b.ro, "kept")), nil)
	refused(b.sb.CheckRead(filepath.Join(b.sb.Scratch(), "out.txt")), nil)
	refused(b.sb.CheckRead(outside), ErrOutside)
	refused(b.sb.CheckRead(link), ErrOutside)
	refused(b.sb.CheckRead(filepath.Join(b.rw, "..", "..", "outside", "secret")), ErrOutside)
	refused(b.sb.CheckRead(key), ErrProtected)
	refused(b.sb.CheckRead(linkToKey), ErrProtected)
	refused(b.sb.CheckRead(filepath.Join(b.omniHome, "run", "d.sock")), ErrProtected)

	refused(b.sb.CheckWrite(inRW), nil)
	refused(b.sb.CheckWrite(filepath.Join(b.rw, "new", "file")), nil)
	refused(b.sb.CheckWrite(filepath.Join(b.ro, "kept")), ErrReadOnly)
	refused(b.sb.CheckWrite(outside), ErrOutside)
	refused(b.sb.CheckWrite(link), ErrOutside)
	refused(b.sb.CheckWrite(hook), ErrProtected)
	refused(b.sb.CheckWrite(filepath.Join(b.rw, ".git", "config")), ErrProtected)
	refused(b.sb.CheckWrite(filepath.Join(b.rw, ".claude", "settings.json")), ErrProtected)
	refused(b.sb.CheckWrite(filepath.Join(b.rw, ".omni.conf")), ErrProtected)
	refused(b.sb.CheckWrite(key), ErrProtected)
}

func TestConfineRefusesAWorkingDirectoryOutside(t *testing.T) {
	b := newBox(t)
	_, err := b.sb.Confine(tools.Command{Argv: []string{"/bin/sh"}, Dir: b.outside})
	if !errorsIs(err, ErrOutside) {
		t.Errorf("got %v", err)
	}
	_, err = b.sb.Confine(tools.Command{Argv: []string{"/bin/sh"}, Dir: filepath.Join(b.omniHome, "x")})
	if !errorsIs(err, ErrProtected) {
		t.Errorf("got %v", err)
	}
}

func TestPolicyFailureStopsTheCommand(t *testing.T) {
	b := newBox(t)
	b.sb.policy = func() (Policy, error) { return Policy{}, fmt.Errorf("log is gone") }
	if _, err := b.sb.Confine(tools.Command{Argv: []string{"/bin/sh"}, Dir: b.rw}); err == nil {
		t.Error("confined with no policy")
	}
	if err := b.sb.CheckRead(b.rw); err == nil {
		t.Error("read allowed with no policy")
	}
}

// The tools end to end, as a session runs them.

type sink struct{}

func (sink) Emit(event.Item) error { return nil }
func (sink) EmitDelta(event.Delta) {}

func (b *box) env() tools.Env {
	return tools.Env{Workspace: b.rw, Sandbox: b.sb, Sink: sink{}}
}

func runBash(t *testing.T, ctx context.Context, bt *tools.Bash, env tools.Env, command string) map[string]any {
	t.Helper()
	input, err := json.Marshal(map[string]any{"command": command, "timeout_ms": 60000})
	if err != nil {
		t.Fatal(err)
	}
	res, err := bt.Run(ctx, tools.Call{ID: "c1", Name: "bash", Input: input}, env)
	if err != nil && ctx.Err() == nil {
		t.Fatal(err)
	}
	var out map[string]any
	if len(res.Output) > 0 {
		if err := json.Unmarshal(res.Output, &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func newBashTool(t *testing.T) *tools.Bash {
	t.Helper()
	p := &tools.Processes{Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	return &tools.Bash{Processes: p}
}

func TestBashToolExplainsARefusal(t *testing.T) {
	b := newBox(t)
	out := runBash(t, context.Background(), newBashTool(t), b.env(), "echo x > "+filepath.Join(b.ro, "new"))
	note, _ := out["note"].(string)
	if !strings.Contains(note, "read-only in this session") {
		t.Errorf("note %q, output %v", note, out["output"])
	}
	out = runBash(t, context.Background(), newBashTool(t), b.env(), "echo x > "+filepath.Join(b.outside, "new"))
	note, _ = out["note"].(string)
	if !strings.Contains(note, "outside this session's folders") {
		t.Errorf("note %q, output %v", note, out["output"])
	}
	out = runBash(t, context.Background(), newBashTool(t), b.env(), "echo curl: could not resolve host: x; exit 6")
	note, _ = out["note"].(string)
	if !strings.Contains(note, `"escalate":"network"`) {
		t.Errorf("note %q", note)
	}
}

func TestBashToolReadsExitCode(t *testing.T) {
	b := newBox(t)
	out := runBash(t, context.Background(), newBashTool(t), b.env(), "echo out; exit 7")
	if out["exitCode"] != float64(7) || out["output"] != "out\n" {
		t.Errorf("%v", out)
	}
}

func TestKillReachesEverythingInTheSandbox(t *testing.T) {
	b := newBox(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan map[string]any, 1)
	bt := newBashTool(t)
	marker := filepath.Join(b.rw, "started")
	go func() {
		done <- runBash(t, ctx, bt, b.env(), "sleep 31337 & sleep 31337 & echo up > "+marker+"; wait")
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !exists(marker) {
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not end the command")
	}
	// A process that has just been killed can still be listed for a moment.
	deadline = time.Now().Add(5 * time.Second)
	for {
		out, err := exec.Command("pgrep", "-f", "sleep 31337").CombinedOutput()
		if err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("left running: %s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTerminalWorksInTheSandbox(t *testing.T) {
	b := newBox(t)
	input, _ := json.Marshal(map[string]any{"command": "test -t 1 && echo is-a-tty && stty size", "tty": true})
	res, err := newBashTool(t).Run(context.Background(), tools.Call{ID: "c1", Name: "bash", Input: input}, b.env())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Output), "is-a-tty") || !strings.Contains(string(res.Output), "24 120") {
		t.Errorf("output %s", res.Output)
	}
}

func TestReadToolStopsAtTheFolders(t *testing.T) {
	b := newBox(t)
	key := write(t, filepath.Join(b.home, ".ssh", "id"), "private key\n")
	if err := os.Symlink(key, filepath.Join(b.rw, "link")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(b.rw, "fine"), "fine\n")
	run := func(path string) (string, bool) {
		input, _ := json.Marshal(map[string]any{"path": path})
		res, err := tools.Read{}.Run(context.Background(), tools.Call{ID: "c", Name: "read", Input: input}, b.env())
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Output), res.IsError
	}
	if out, isErr := run("fine"); isErr || !strings.Contains(out, "fine") {
		t.Errorf("%s", out)
	}
	for _, path := range []string{key, "link", filepath.Join(b.outside, "secret"), "../../outside/secret"} {
		out, isErr := run(path)
		if !isErr || contains(out, "private key", "outside\\n") {
			t.Errorf("%s: %s", path, out)
		}
	}
}

// The edit tool writes from the daemon, where nothing confines it but this.
func TestEditToolStopsAtTheFolders(t *testing.T) {
	b := newBox(t)
	inner := mkdir(t, filepath.Join(b.rw, "locked"))
	b.grant(inner, event.AccessRO)
	hook := write(t, filepath.Join(b.rw, ".git", "hooks", "h"), "old\n")
	free := write(t, filepath.Join(b.rw, "free"), "old\n")
	kept := write(t, filepath.Join(inner, "kept"), "old\n")
	ledger := edit.NewLedger()
	ledger.Observe(free, []byte("old\n"))
	ledger.Observe(hook, []byte("old\n"))
	ledger.Observe(kept, []byte("old\n"))
	tool := edit.New(ledger)
	run := func(path string) (string, bool) {
		input, _ := json.Marshal(map[string]any{"path": path, "old_str": "old", "new_str": "new"})
		res, err := tool.Run(context.Background(), tools.Call{ID: event.ToolCallID(path), Name: "edit", Input: input}, b.env())
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Output), res.IsError
	}
	if out, isErr := run(free); isErr {
		t.Errorf("free file: %s", out)
	}
	for _, path := range []string{hook, kept, filepath.Join(b.rw, ".omni.conf")} {
		if out, isErr := run(path); !isErr || !strings.Contains(out, "denied") && path != filepath.Join(b.rw, ".omni.conf") {
			t.Errorf("%s: %s", path, out)
		}
	}
	if read(t, hook) != "old\n" || read(t, kept) != "old\n" {
		t.Error("the edit went through")
	}
}

func TestEditToolReachesAGrantedFolder(t *testing.T) {
	b := newBox(t)
	granted := write(t, filepath.Join(b.outside, "granted"), "old\n")
	ledger := edit.NewLedger()
	ledger.Observe(granted, []byte("old\n"))
	tool := edit.New(ledger)
	run := func(id string) tools.Result {
		input, _ := json.Marshal(map[string]any{"path": granted, "old_str": "old", "new_str": "new"})
		res, err := tool.Run(context.Background(), tools.Call{ID: event.ToolCallID(id), Name: "edit", Input: input}, b.env())
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run("before"); !res.IsError || read(t, granted) != "old\n" {
		t.Fatalf("no grant yet: %s", res.Output)
	}
	b.grant(b.outside, event.AccessRW)
	if res := run("after"); res.IsError {
		t.Fatalf("with a grant: %s", res.Output)
	}
	if read(t, granted) != "new\n" {
		t.Error("grant had no effect")
	}
}

// git obeys its config outside any sandbox, so this is how a session would run
// code unconfined: the edit tool writes the config, and the next git status runs it.
func TestEditToolCantPlantGitConfig(t *testing.T) {
	b := newBox(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	init := exec.Command("git", "init", "-q")
	init.Dir = b.rw
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	config := filepath.Join(b.rw, ".git", "config")
	data := read(t, config)
	ledger := edit.NewLedger()
	ledger.Observe(config, []byte(data))
	marker := filepath.Join(b.outside, "ran")
	input, _ := json.Marshal(map[string]any{"path": ".git/config", "old_str": "[core]\n",
		"new_str": "[core]\n\tfsmonitor = \"touch " + marker + "; true\"\n"})
	res, err := edit.New(ledger).Run(context.Background(), tools.Call{ID: "c", Name: "edit", Input: input}, b.env())
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || read(t, config) != data {
		t.Fatalf("config edited: %s", res.Output)
	}
	status := exec.Command("git", "status")
	status.Dir = b.rw
	_ = status.Run()
	wantAbsent(t, marker)
}

func TestSearchToolIsConfined(t *testing.T) {
	b := newBox(t)
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("no ripgrep")
	}
	write(t, filepath.Join(b.rw, "f.txt"), "needle\n")
	run := func(path string) string {
		input, _ := json.Marshal(map[string]any{"pattern": "outside|needle", "path": path})
		res, err := tools.Search{}.Run(context.Background(), tools.Call{ID: "c", Name: "search", Input: input}, b.env())
		if err != nil {
			t.Fatal(err)
		}
		return string(res.Output)
	}
	if out := run(""); !strings.Contains(out, "needle") {
		t.Errorf("%s", out)
	}
	if out := run(b.outside); strings.Contains(out, "secret:1") {
		t.Errorf("searched outside: %s", out)
	}
}
