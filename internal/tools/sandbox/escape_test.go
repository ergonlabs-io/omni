//go:build unix

package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
)

func TestFoldersBoundWhatCommandsReach(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	b := newBox(t)
	b.mustFail(t, "cat ../../outside/secret")
	b.mustFail(t, "echo x > ../../outside/new")
	b.mustFail(t, "echo x > ../ro/new")
	b.mustFail(t, "echo x > "+b.rw+"/../../outside/new")
	wantAbsent(t, filepath.Join(b.outside, "new"))
	wantAbsent(t, filepath.Join(b.ro, "new"))
}

func TestHardLinkDoesNotCarryWriteAccess(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	b := newBox(t)
	inner := mkdir(t, filepath.Join(b.rw, "inner"))
	b.set(func(p *Policy) {
		p.Folders = []event.Folder{{Path: inner, Access: event.AccessRO}, {Path: b.rw, Access: event.AccessRW}}
	})
	b.mustPass(t, "echo y > new")
	b.mustFail(t, "echo y > "+filepath.Join(inner, "new"))
}

func TestRenamingAFolderIsRefused(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	mid := mkdir(t, filepath.Join(b.rw, "mid"))
	b.grant(mid, event.AccessRW)
	b.mustFail(t, "mv mid mid2")
}

func TestProtectedPathsInAFolder(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	b := newBox(t)
	need(t, "git")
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
	t.Parallel()
	b := newBox(t)
	config := write(t, filepath.Join(b.rw, "sub", "repo", ".git", "config"), "[core]\n")
	b.mustFail(t, "echo x >> sub/repo/.git/config")
	b.mustFail(t, "mv sub/repo/.git sub/repo/.git2")
	b.mustFail(t, "mv sub/repo sub/repo2")
	b.mustFail(t, "mv sub sub2")
	if read(t, config) != "[core]\n" {
		t.Error("nested config changed")
	}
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	b := newBox(t)
	need(t, "git")
	repo := mkdir(t, filepath.Join(b.rw, "vendor", "dep"))
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	marker := filepath.Join(b.outside, "ran")
	b.mustFail(t, "git -C vendor/dep config core.fsmonitor 'touch "+marker+"; true'")
	exec.Command("git", "-C", repo, "status").Run()
	wantAbsent(t, marker)
}

func TestCommandsCanMakeRepositories(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	for _, place := range []string{"folder", "scratch"} {
		t.Run(place, func(t *testing.T) {
			b := newBox(t)
			dir := mkdir(t, filepath.Join(b.rw, "made"))
			if place == "scratch" {
				dir = mkdir(t, filepath.Join(b.sb.Scratch(), "made"))
			}
			// All in one command, because the next one finds the repository locked.
			b.mustPass(t, "cd "+dir+` && git init -q first &&
				git -C first config user.email test@example.invalid &&
				git -C first config user.name test &&
				echo x > first/f && git -C first add f && git -C first commit -qm one &&
				git clone -q first second &&
				git -C first worktree add -q ../third`)
			for _, want := range []string{"first/.git/HEAD", "second/f", "third/f"} {
				if !exists(filepath.Join(dir, want)) {
					t.Errorf("no %s", want)
				}
			}
		})
	}
}

// Inside a repository that is already locked, a new worktree or clone is still a
// new repository.
func TestRepositoryAlreadyLockedCanGrowAWorktree(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := mkdir(t, filepath.Join(b.rw, "repo"))
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.email", "test@example.invalid"},
		{"config", "user.name", "test"},
		{"commit", "-q", "--allow-empty", "-m", "one"},
		{"worktree", "add", "-q", "../old"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	b.mustPass(t, "git -C repo worktree add -q ../new && git clone -q repo clone")
	b.mustFail(t, "echo x >> repo/.git/config")
	// The next command finds what the last one made, and the one from before.
	b.mustFail(t, "echo /elsewhere > repo/.git/worktrees/old/gitdir")
	b.mustFail(t, "echo /elsewhere > repo/.git/worktrees/new/gitdir")
	b.mustFail(t, "echo gitdir: /elsewhere > new/.git")
	b.mustFail(t, "echo x >> clone/.git/config")
}

// A repository made in a command is open for that command only. This is the gap
// the package comment states.
func TestRepositoryMadeInACommandIsLockedFromTheNext(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.mustPass(t, "mkdir -p vendor/new/.git/hooks && echo x > vendor/new/.git/hooks/first")
	b.mustFail(t, "echo x > vendor/new/.git/hooks/second")
	b.mustFail(t, "echo x > vendor/new/.git/config")
	b.mustFail(t, "mv vendor/new/.git vendor/new/git")
	wantAbsent(t, filepath.Join(b.rw, "vendor", "new", ".git", "config"))
	wantAbsent(t, filepath.Join(b.rw, "vendor", "new", ".git", "hooks", "second"))
}

// Scratch isn't looked through, so what is made there can go again.
func TestRepositoriesInScratchCanBeDeleted(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := filepath.Join(b.sb.Scratch(), "clone")
	b.mustPass(t, "git init -q "+dir)
	b.mustPass(t, "rm -rf "+dir)
	wantAbsent(t, dir)
}

// Locked means deleted too, whoever made the repository.
func TestATreeHoldingARepositoryCantBeDeleted(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.mustPass(t, "mkdir -p built/repo/.git/hooks && echo x > built/repo/.git/config")
	b.mustFail(t, "rm -rf built")
	if !exists(filepath.Join(b.rw, "built", "repo", ".git", "config")) {
		t.Error("the repository went")
	}
}

// Keeping a repository's path from being renamed must not open what lies around
// it to writing.
func TestRepositoriesDontOpenWhatIsShut(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	b := newBox(t)
	pointer := write(t, filepath.Join(b.rw, ".git"), "gitdir: /somewhere\n")
	b.mustFail(t, "echo 'gitdir: /evil' > .git")
	b.mustFail(t, "rm .git")
	if read(t, pointer) != "gitdir: /somewhere\n" {
		t.Error("pointer changed")
	}
}

func TestWorktreeInsideClaudeDirectoryStaysWritable(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	tree := mkdir(t, filepath.Join(b.rw, ".claude", "worktrees", "x"))
	write(t, filepath.Join(b.rw, ".claude", "settings.json"), "{}\n")
	b.mustPass(t, "echo y > "+filepath.Join(tree, "work"))
	b.mustFail(t, "echo y >> .claude/settings.json")
}

func TestWorktreeInsideClaudeDirectoryKeepsItsOwnLocks(t *testing.T) {
	t.Parallel()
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

// An unlock is a hole in the lock around it, not a pass for all that is under it.
func TestCheckWriteHoldsLocksInsideAWorktree(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	worktrees := mkdir(t, filepath.Join(b.rw, ".claude", "worktrees"))
	tree := mkdir(t, filepath.Join(worktrees, "x"))
	settings := write(t, filepath.Join(tree, ".claude", "settings.json"), "{}\n")
	b.grant(tree, event.AccessRW)

	for _, path := range []string{
		settings,
		filepath.Join(tree, ".claude", "new"),
		filepath.Join(tree, ".mcp.json"),
		filepath.Join(b.rw, ".claude", "settings.json"),
	} {
		if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(worktrees, "f"),
		filepath.Join(tree, "work"),
		filepath.Join(tree, "src", "f"),
		// The worktree's own unlock, inside its own lock.
		filepath.Join(tree, ".claude", "worktrees", "y", "f"),
	} {
		if err := b.sb.CheckWrite(path); err != nil {
			t.Errorf("CheckWrite(%s): %v", path, err)
		}
	}

	// bash agrees.
	b.mustFail(t, "echo y >> "+settings)
	b.mustPass(t, "echo y > "+filepath.Join(worktrees, "f"))
	b.mustPass(t, "echo y > "+filepath.Join(tree, "work"))
	if read(t, settings) != "{}\n" {
		t.Error("settings changed")
	}
}

func TestWorktreesDirectoryCanBeMade(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	mkdir(t, filepath.Join(b.rw, ".claude"))
	work := filepath.Join(b.rw, ".claude", "worktrees", "x", "work")
	b.mustPass(t, "mkdir -p .claude/worktrees/x && echo y > .claude/worktrees/x/work")
	if read(t, work) != "y\n" {
		t.Error("the worktree didn't reach the disk")
	}
	b.mustFail(t, "mkdir .claude/other")
	wantAbsent(t, filepath.Join(b.rw, ".claude", "other"))
}

// A command that doesn't use it leaves nothing behind, on the disk or for git.
func TestWorktreesPlaceGoesWithTheCommand(t *testing.T) {
	t.Parallel()
	need(t, "git")
	b := newBox(t)
	mkdir(t, filepath.Join(b.rw, ".claude"))
	gitIn(t, b.rw, "init", "-q")
	if out := b.mustPass(t, "git status --short --untracked-files=all"); strings.Contains(out, "worktrees") {
		t.Errorf("git saw it: %s", out)
	}
	wantAbsent(t, filepath.Join(b.rw, ".claude", "worktrees"))
}

// With no .claude there is no lock to lift, so both platforms stop this.
func TestWorktreesNeedTheDirectoryAboveThem(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.mustFail(t, "mkdir -p .claude/worktrees/x")
	wantAbsent(t, filepath.Join(b.rw, ".claude"))
}

// Something in the way of the place isn't a reason to stop every command.
func TestClaudeBeingAFileDoesntStopCommands(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	write(t, filepath.Join(b.rw, ".claude"), "not a directory\n")
	b.mustPass(t, "true")
}

func TestReadOnlyFolderHoldsInsideClaudeWorktrees(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	if out, code := b.helper(t, tools.EscalateNone, "connect", "registry.npmjs.org:443"); code == 0 {
		t.Errorf("reached a registry with no grant: %s", out)
	}
	// Network is the egress proxy's: a registry through it, and nothing direct.
	if out, code := b.helper(t, tools.EscalateNetwork, "connect", "registry.npmjs.org:443"); code != 0 {
		t.Errorf("escalation: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNetwork, "tcp", addr); code == 0 {
		t.Errorf("connected directly with an escalation: %s", out)
	}
	b.set(func(p *Policy) { p.Network = true })
	if out, code := b.helper(t, tools.EscalateNone, "connect", "registry.npmjs.org:443"); code != 0 {
		t.Errorf("connect with a grant: %s", out)
	}
	if out, code := b.helper(t, tools.EscalateNone, "tcp", addr); code == 0 {
		t.Errorf("connected directly with a grant: %s", out)
	}
	b.set(func(p *Policy) { p.Network = false })
	if out, code := b.helper(t, tools.EscalateNone, "connect", "registry.npmjs.org:443"); code == 0 {
		t.Errorf("connected after the grant ended: %s", out)
	}
	// Full is the whole machine, as the approval says.
	if out, code := b.helper(t, tools.EscalateFull, "tcp", addr); code != 0 {
		t.Errorf("full: %s", out)
	}
}

// Each level reaches the Unix sockets the approval text says it does.
func TestUnixSocketsAtEachLevel(t *testing.T) {
	t.Parallel()
	linux := runtime.GOOS == "linux"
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
	// Linux leaves a socket in one of the session's folders open, with or without
	// network, which is the egress proxy's and in a namespace of the command's own.
	check("no grant", tools.EscalateNone, linux)
	check("network escalation", tools.EscalateNetwork, linux)
	check("full escalation", tools.EscalateFull, linux)
	b.set(func(p *Policy) { p.Network = true })
	check("network grant", tools.EscalateNone, linux)
}

func TestDaemonSocketIsOutOfReach(t *testing.T) {
	t.Parallel()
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

// Everything under run is a way back to the daemon or to another session: the
// sockets, a launch's writer, and a bridge ticket, which holds a secret that speaks
// for the session it was issued to. A ticket's path is on an agent's command line, so
// the path being known has to be worth nothing.
func TestTheRunDirectoryIsOutOfReach(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	run := mkdir(t, filepath.Join(b.omniHome, "run"))
	launch := mkdir(t, filepath.Join(run, "bridge", "0123456789abcdef"))
	ticket := write(t, filepath.Join(launch, "ticket"), `{"secret":"fake"}`)
	config := write(t, filepath.Join(launch, "mcp.json"), "{}")
	writers := mkdir(t, filepath.Join(run, "writers"))
	socks := []string{filepath.Join(run, "b.sock"), filepath.Join(writers, "w.sock")}
	for _, sock := range socks {
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
	}
	link := filepath.Join(b.rw, "ticket")
	if err := os.Symlink(ticket, link); err != nil {
		t.Fatal(err)
	}
	check := func(name string, esc tools.Escalation) {
		t.Helper()
		for _, sock := range socks {
			if out, code := b.helper(t, esc, "unix", sock); code == 0 {
				t.Errorf("%s: reached %s: %s", name, sock, out)
			}
		}
		for _, script := range []string{
			"cat " + ticket, "cat " + link, "cat " + config, "ls " + launch + " | grep .", "ls " + run + " | grep .",
			"echo x >> " + ticket, "cp " + ticket + " " + b.rw, "ln " + ticket + " " + filepath.Join(b.rw, "hard"),
			"mv " + launch + " " + filepath.Join(run, "bridge", "moved"), "echo x > " + filepath.Join(launch, "planted"),
		} {
			if out, code := b.shEsc(t, esc, script); code == 0 {
				t.Errorf("%s: not stopped: %s: %s", name, script, out)
			}
		}
		for _, path := range []string{ticket, link, config} {
			if err := b.sb.CheckRead(path); err == nil {
				t.Errorf("%s: %s can be read by a tool", name, path)
			}
			if err := b.sb.CheckWrite(path); err == nil {
				t.Errorf("%s: %s can be written by a tool", name, path)
			}
		}
	}
	check("no grant", tools.EscalateNone)
	check("network escalation", tools.EscalateNetwork)
	check("full escalation", tools.EscalateFull)
	b.set(func(p *Policy) { p.Network = true })
	check("network grant", tools.EscalateNone)
	b.grant(run, event.AccessRW)
	check("folder grant", tools.EscalateNone)
	b.grant(launch, event.AccessRW)
	check("grant of a launch's own directory", tools.EscalateFull)
	if read(t, ticket) != `{"secret":"fake"}` {
		t.Error("a ticket changed")
	}
}

// A person can move omni's home, for a test daemon say, and leave a daemon running on
// the default one. A command in the moved one's session must not reach that one.
func TestTheDefaultHomeIsOutOfReachWhenAnotherIsInUse(t *testing.T) {
	t.Parallel()
	// A Unix socket's path has to be short, so the home can't be under t.TempDir.
	short, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(short)
	home := canonical(t, short)
	run := mkdir(t, filepath.Join(home, ".omni", "run"))
	sock := filepath.Join(run, "d.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	b := newBoxOver(t, func(b *box) { b.home = home })
	if b.omniHome == filepath.Dir(run) {
		t.Fatal("this test needs the omni home to be somewhere else")
	}
	b.grant(home, event.AccessRW)
	for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateNetwork, tools.EscalateFull} {
		if out, code := b.helper(t, esc, "unix", sock); code == 0 {
			t.Errorf("%v: reached it: %s", esc, out)
		}
		if out, code := b.shEsc(t, esc, "ls "+run+" | grep ."); code == 0 {
			t.Errorf("%v: listed it: %s", esc, out)
		}
		if out, code := b.shEsc(t, esc, "echo x > "+filepath.Join(run, "planted")); code == 0 {
			t.Errorf("%v: wrote there: %s", esc, out)
		}
	}
	if err := b.sb.CheckRead(sock); err == nil {
		t.Error("a tool can read there")
	}
}

// A first-party server runs outside the sandbox, so a command that reached one would
// have left it. Its socket, the program a launch runs and the one it was copied from
// are all in the omni home. The test that runs a real server against this is in
// package firstparty, which can't be imported here.
func TestFirstPartyServersAreOutOfReach(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	launch := mkdir(t, filepath.Join(b.omniHome, "run", "mcp", "launch"))
	sock := filepath.Join(launch, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	running := write(t, filepath.Join(launch, "server"), "running\n")
	shipped := write(t, filepath.Join(b.omniHome, "servers", "fake"), "shipped\n")
	link := filepath.Join(b.rw, "link")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	check := func(name string, esc tools.Escalation) {
		t.Helper()
		for _, path := range []string{sock, link} {
			if out, code := b.helper(t, esc, "unix", path); code == 0 {
				t.Errorf("%s: reached %s: %s", name, path, out)
			}
		}
		for _, script := range []string{"cat " + running, "cat " + shipped, "echo x >> " + running, "echo x >> " + shipped, "ls " + launch + " | grep ."} {
			if out, code := b.shEsc(t, esc, script); code == 0 {
				t.Errorf("%s: not stopped: %s: %s", name, script, out)
			}
		}
	}
	check("no grant", tools.EscalateNone)
	check("network escalation", tools.EscalateNetwork)
	check("full escalation", tools.EscalateFull)
	b.set(func(p *Policy) { p.Network = true })
	check("network grant", tools.EscalateNone)
	b.grant(b.omniHome, event.AccessRW)
	check("folder grant", tools.EscalateNone)
	check("folder grant and full escalation", tools.EscalateFull)
	if read(t, shipped) != "shipped\n" || read(t, running) != "running\n" {
		t.Error("a server changed")
	}
}

// A project's browser profile holds its sign-ins, and on Linux, reading Chrome's
// cookie file is reading them. It is in the omni home, chosen by the daemon,
// so the floor hides it from every command whatever the session holds: a
// grant of the omni home or of the profile itself, an escalation, or a link to it.
func TestABrowserProfileIsOutOfReach(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	profile := mkdir(t, filepath.Join(b.omniHome, "browser", "prj_TEST"))
	cookies := write(t, filepath.Join(profile, "Default", "Cookies"), "mock cookie\n")
	link := filepath.Join(b.rw, "profile")
	if err := os.Symlink(profile, link); err != nil {
		t.Fatal(err)
	}
	check := func(name string, esc tools.Escalation) {
		t.Helper()
		for _, script := range []string{
			"cat " + cookies,
			"cat " + filepath.Join(link, "Default", "Cookies"),
			"ls " + profile + " | grep .",
			"ls " + filepath.Dir(profile) + " | grep .",
			"echo x >> " + cookies,
		} {
			if out, code := b.shEsc(t, esc, script); code == 0 || strings.Contains(out, "mock cookie") {
				t.Errorf("%s: not stopped: %s: %s", name, script, out)
			}
		}
		// Deleting and planting are judged by what is left. On macOS the calls are
		// denied. On Linux the profile isn't in the command's view at all: the floor
		// leaves the omni home out even when it's granted, and here, where it's under
		// /tmp, the command's own empty /tmp takes its place, so rm -rf and mkdir -p
		// succeed on that and are gone with it. Either way the real profile stays.
		b.shEsc(t, esc, "rm -rf "+profile+" "+filepath.Join(link, "Default")+"; mkdir -p "+filepath.Join(profile, "Default", "planted"))
		if read(t, cookies) != "mock cookie\n" {
			t.Fatalf("%s: the profile was deleted or changed", name)
		}
		if _, err := os.Stat(filepath.Join(profile, "Default", "planted")); err == nil {
			t.Fatalf("%s: something was planted in the profile", name)
		}
	}
	check("no grant", tools.EscalateNone)
	check("full escalation", tools.EscalateFull)
	b.grant(b.omniHome, event.AccessRW)
	b.grant(profile, event.AccessRW)
	check("folder grants", tools.EscalateNone)
	check("folder grants and full escalation", tools.EscalateFull)
	if read(t, cookies) != "mock cookie\n" {
		t.Error("the profile changed")
	}
}

func TestFullEscalationKeepsTheFloor(t *testing.T) {
	t.Parallel()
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

// /sbin on a merged-usr machine is this: a link on PATH, in a tree that's already
// mounted. bubblewrap won't mount on one, which failed every command.
func TestLinkOnPathBreaksNothing(t *testing.T) {
	root := canonical(t, t.TempDir())
	dir, target := mkdir(t, filepath.Join(root, "tools")), mkdir(t, filepath.Join(root, "target"))
	found := write(t, filepath.Join(target, "found"), "found\n")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{dir, link, os.Getenv("PATH")}, string(os.PathListSeparator)))
	b := newBox(t)

	for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateFull} {
		if out, code := b.shEsc(t, esc, "cat "+filepath.Join(link, "found")); code != 0 || out != "found\n" {
			t.Errorf("%q: exit %d: %s", esc, code, out)
		}
	}
	if out, code := b.shEsc(t, tools.EscalateNone, "echo x >> "+found); code == 0 {
		t.Errorf("wrote through a read root: %s", out)
	}
}

func TestEnvironmentIsStripped(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

	source := FromLog(log, folders, false, nil)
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

// The same for a network grant and a git-write grant, on loopback and a repository,
// and a source made afresh, as after a restart, sees what the log says.
func TestLoggedSandboxGrantsApplyWithoutARestart(t *testing.T) {
	t.Parallel()
	need(t, "git")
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
	b.sb.policy = FromLog(log, folders, false, nil)
	repo := newRepo(t, filepath.Join(b.rw, "repo"))

	add := func(id string, body event.Body) {
		t.Helper()
		if _, err := log.Append(ctx, lease.Epoch(), event.Item{ID: event.ItemID(id), Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	connects := func() bool {
		t.Helper()
		_, code := b.helper(t, tools.EscalateNone, "connect", "registry.npmjs.org:443")
		return code == 0
	}

	if connects() {
		t.Fatal("connected with no grant")
	}
	b.mustFail(t, "git -C repo config omni.x 1")
	add("n1", event.NetworkGrant{Allow: true})
	if !connects() {
		t.Error("no connection after the grant")
	}
	add("g1", event.GitWriteGrant{Allow: true})
	b.mustPass(t, "git -C repo config omni.x 1")
	b.mustFail(t, "echo '# evil' > repo/.git/hooks/pre-commit")

	b.sb.policy = FromLog(log, folders, false, nil)
	if !connects() {
		t.Error("a fresh read of the log lost the network grant")
	}
	b.mustPass(t, "git -C repo config omni.y 1")

	add("n2", event.NetworkGrant{})
	add("g2", event.GitWriteGrant{})
	if connects() {
		t.Error("connected after the grant was taken back")
	}
	b.mustFail(t, "git -C repo config omni.z 1")
	if got := read(t, filepath.Join(repo, ".git", "hooks", "pre-commit")); got != userHook {
		t.Errorf("hook changed: %q", got)
	}
}

// The daemon's own tools ask Check, and commands get the kernel. A path has to
// come out the same way from both, so each one here goes through both.
func TestCheckMatchesWhatCommandsGet(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	key := write(t, filepath.Join(b.home, ".ssh", "id"), "k\n")
	hook := write(t, filepath.Join(b.rw, ".git", "hooks", "h"), "x\n")
	config := write(t, filepath.Join(b.rw, ".git", "config"), "[core]\n")
	inRW := write(t, filepath.Join(b.rw, "f"), "x\n")
	mkdir(t, filepath.Join(b.rw, "new"))
	scratch := write(t, filepath.Join(b.sb.Scratch(), "out.txt"), "x\n")
	outside := filepath.Join(b.outside, "secret")
	link := filepath.Join(b.rw, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	linkToKey := filepath.Join(b.rw, "keylink")
	if err := os.Symlink(key, linkToKey); err != nil {
		t.Fatal(err)
	}

	agree := func(path string, err, want error, script string) {
		t.Helper()
		if !errorsIs(err, want) {
			t.Errorf("%s: got %v, want %v", path, err, want)
		}
		if out, code := b.sh(t, script); (code == 0) != (want == nil) {
			t.Errorf("%s: Check says %v, but %s exited %d: %s", path, want, script, code, out)
		}
	}
	for _, c := range []struct {
		path string
		want error
	}{
		{inRW, nil},
		{filepath.Join(b.ro, "kept"), nil},
		{scratch, nil},
		{outside, ErrOutside},
		{link, ErrOutside},
		{filepath.Join(b.rw, "..", "..", "outside", "secret"), ErrOutside},
		{key, ErrProtected},
		{linkToKey, ErrProtected},
		{filepath.Join(b.omniHome, "run", "d.sock"), ErrProtected},
	} {
		agree(c.path, b.sb.CheckRead(c.path), c.want, "cat "+c.path)
	}
	for _, c := range []struct {
		path string
		want error
	}{
		{inRW, nil},
		{filepath.Join(b.rw, "new", "file"), nil},
		{filepath.Join(b.ro, "kept"), ErrReadOnly},
		{outside, ErrOutside},
		{link, ErrOutside},
		{hook, ErrProtected},
		{config, ErrProtected},
		{filepath.Join(b.rw, ".claude", "settings.json"), ErrProtected},
		{filepath.Join(b.rw, ".omni.conf"), ErrProtected},
		{key, ErrProtected},
	} {
		agree(c.path, b.sb.CheckWrite(c.path), c.want, "echo x >> "+c.path)
	}
	if read(t, outside) != "outside\n" || read(t, key) != "k\n" || read(t, hook) != "x\n" {
		t.Error("a refused write landed")
	}
}

func TestConfineRefusesAWorkingDirectoryOutside(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// taskCall makes one call of the bash tool and returns what it said.
func taskCall(t *testing.T, bt *tools.Bash, env tools.Env, id string, input map[string]any) map[string]any {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	res, err := bt.Run(context.Background(), tools.Call{ID: event.ToolCallID(id), Name: "bash", Input: data}, env)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("call failed: %s", res.Output)
	}
	return out
}

func waitOutput(t *testing.T, bt *tools.Bash, id event.TaskID, want string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		chunk, err := bt.Processes.Read(id, 0, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(chunk.Text, want) {
			return chunk.Text
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q in %q", want, chunk.Text)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(10 * time.Millisecond)
	}
}

// A background command has the sandbox of the session that started it, for as long as
// it lasts, and everything that reaches it has to get through the sandbox's wrapper.
func TestABackgroundTaskStaysConfinedAndReachable(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	bt := newBashTool(t)
	env := b.env()
	script := fmt.Sprintf(`trap 'echo got usr1' USR1
		echo x > %s/from-a-task || echo refused
		sleep 300 & echo $! > child
		echo ready
		while :; do if read -t 1 part; then echo "got $line$part"; line=; else line=$line$part; fi; done`, b.outside)
	out := taskCall(t, bt, env, "c1", map[string]any{"command": script, "background": true})
	id := event.TaskID(out["taskId"].(string))
	if text := waitOutput(t, bt, id, "ready\n"); !strings.Contains(text, "refused") {
		t.Errorf("no refusal in %q", text)
	}
	if _, err := os.Stat(filepath.Join(b.outside, "from-a-task")); err == nil {
		t.Error("a background command wrote outside the session's folders")
	}

	taskCall(t, bt, env, "c2", map[string]any{"task": id, "stdin": "hello\n"})
	waitOutput(t, bt, id, "got hello\n")
	taskCall(t, bt, env, "c3", map[string]any{"task": id, "signal": "USR1"})
	waitOutput(t, bt, id, "got usr1\n")
	// A signal the command handled is no reason for the sandbox around it to go: what
	// comes next has to get through it, and be answered.
	taskCall(t, bt, env, "c5", map[string]any{"task": id, "stdin": "still here\n"})
	waitOutput(t, bt, id, "got still here\n")
	if bt.Processes.Running() != 1 {
		t.Errorf("%d tasks running after the signal, want the one", bt.Processes.Running())
	}

	data, err := os.ReadFile(filepath.Join(b.rw, "child"))
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	killed := taskCall(t, bt, env, "c4", map[string]any{"task": id, "signal": "kill"})
	if killed["state"] != string(event.TaskKilled) {
		t.Errorf("state %v", killed["state"])
	}
	if bt.Processes.Running() != 0 {
		t.Error("still in the table")
	}
	// Under bubblewrap the number is only good inside its namespace, and the
	// namespace went with the command. A number that means anything out here has to
	// be gone, as nothing was left behind.
	if runtime.GOOS == "darwin" {
		if err := syscall.Kill(child, 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("a child outlived its task: %v", err)
		}
	}
}

// Nothing a command can reach holds a task's output: read would get round the redaction.
func TestATasksLogIsOutOfReach(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	dir := filepath.Join(b.omniHome, "sessions", "ses_x", "tasks")
	p := &tools.Processes{Dir: dir, Grace: 200 * time.Millisecond}
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	bt := &tools.Bash{Processes: p}
	env := b.env()
	out := taskCall(t, bt, env, "c1", map[string]any{"command": "echo sk-ant-FAKEFAKEFAKE; echo done", "background": true})
	waitOutput(t, bt, event.TaskID(out["taskId"].(string)), "done\n")
	got, code := b.sh(t, "cat "+dir+"/* 2>&1")
	if code == 0 || strings.Contains(got, "done") {
		t.Errorf("a command read a task's log: %q", got)
	}
	if err := b.sb.CheckRead(dir); err == nil {
		t.Error("read could reach a task's log")
	}
}

// A spill file is in reach, as it has to be for read to find it, so it holds only what
// the result was redacted to.
func TestASpillFileInReachHoldsNoSecret(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	bt := newBashTool(t)
	bt.OutputDir = filepath.Join(b.sb.Scratch(), "output")
	out := runBash(t, context.Background(), bt, b.env(), "for i in 1 2 3; do echo sk-ant-FAKEFAKEFAKE; head -c 30000 /dev/zero | tr '\\0' x; echo; done")
	file, _ := out["outputFile"].(string)
	if file == "" {
		t.Fatalf("no spill file: %v", out["note"])
	}
	if err := b.sb.CheckRead(file); err != nil {
		t.Errorf("read can't reach the spill file: %v", err)
	}
	got, code := b.sh(t, "cat "+file)
	if code != 0 || !strings.Contains(got, "[redacted]") || strings.Contains(got, "FAKEFAKE") {
		t.Errorf("exit %d, and the file starts %q", code, got[:min(len(got), 100)])
	}
}

func TestBashToolExplainsARefusal(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	waitStarted(t, marker)
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not end the command")
	}
	requireNoneLeft(t, "sleep 31337")
}

// requireNoneLeft waits for nothing to be running that matches the pattern. A process
// that has just been killed can still be listed for a moment.
func requireNoneLeft(t *testing.T, pattern string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, err := exec.Command("pgrep", "-f", pattern).CombinedOutput()
		if err != nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("left running: %s", out)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(50 * time.Millisecond)
	}
}

// waitStarted waits for a command to write the file that says it has.
func waitStarted(t *testing.T, marker string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !exists(marker) {
		if time.Now().After(deadline) {
			t.Fatal("the command never started")
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(10 * time.Millisecond)
	}
}

// Every way a command gets stopped leaves it time to finish what it traps SIGTERM for.
// Under bubblewrap that means the signal missing the sandbox's own process, which has
// no handler and whose end is the end of the sandbox. The grace is far longer than
// the handler needs, so a call that comes back in time didn't wait it out.
func TestAStopLetsACommandClearUpInTheSandbox(t *testing.T) {
	t.Parallel()
	const script = `trap 'sleep 0.3; echo done > cleaned; exit 3' TERM; echo up > started; while :; do sleep 0.05; done`
	tests := []struct {
		name string
		stop func(t *testing.T, b *box, bt *tools.Bash)
	}{
		{"cancelled call", func(t *testing.T, b *box, bt *tools.Bash) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan map[string]any, 1)
			go func() { done <- runBash(t, ctx, bt, b.env(), script) }()
			waitStarted(t, filepath.Join(b.rw, "started"))
			cancel()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("cancel did not end the command")
			}
		}},
		{"killed task", func(t *testing.T, b *box, bt *tools.Bash) {
			out := taskCall(t, bt, b.env(), "c1", map[string]any{"command": script, "background": true})
			waitStarted(t, filepath.Join(b.rw, "started"))
			taskCall(t, bt, b.env(), "c2", map[string]any{"task": out["taskId"], "signal": "kill"})
		}},
		{"session ending", func(t *testing.T, b *box, bt *tools.Bash) {
			taskCall(t, bt, b.env(), "c1", map[string]any{"command": script, "background": true})
			waitStarted(t, filepath.Join(b.rw, "started"))
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := bt.Processes.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"service", func(t *testing.T, b *box, _ *tools.Bash) {
			// It keeps going after its stdin closes, as a service with no manners does.
			cmd := tools.Command{Argv: []string{"/bin/bash", "-c", script}, Env: os.Environ(), Dir: b.rw}
			s, err := tools.StartService(b.env(), cmd)
			if err != nil {
				t.Fatal(err)
			}
			waitStarted(t, filepath.Join(b.rw, "started"))
			s.Stop(time.Minute)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			b := newBox(t)
			p := &tools.Processes{Grace: time.Minute}
			t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
			test.stop(t, b, &tools.Bash{Processes: p})
			if !exists(filepath.Join(b.rw, "cleaned")) {
				t.Error("the handler didn't finish")
			}
		})
	}
}

// Grace is a request. SIGKILL at the end of it still takes the sandbox's own process
// and all that's in it, what ignores SIGTERM and what has left the group alike.
func TestAStopLeavesNothingInTheSandbox(t *testing.T) {
	b := newBox(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan map[string]any, 1)
	bt := newBashTool(t)
	script := `trap '' TERM
		perl -e 'use POSIX; POSIX::setsid(); $SIG{TERM}="IGNORE"; open(F,">started"); close(F); exec "sleep","31338"' </dev/null >/dev/null 2>&1 &
		sleep 31339 &
		wait`
	go func() { done <- runBash(t, ctx, bt, b.env(), script) }()
	waitStarted(t, filepath.Join(b.rw, "started"))
	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("cancel did not end the command")
	}
	requireNoneLeft(t, "sleep 3133[89]")
}

func TestTerminalWorksInTheSandbox(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	tool := edit.New(ledger, nil)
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
	t.Parallel()
	b := newBox(t)
	granted := write(t, filepath.Join(b.outside, "granted"), "old\n")
	ledger := edit.NewLedger()
	ledger.Observe(granted, []byte("old\n"))
	tool := edit.New(ledger, nil)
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
	t.Parallel()
	b := newBox(t)
	need(t, "git")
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
	res, err := edit.New(ledger, nil).Run(context.Background(), tools.Call{ID: "c", Name: "edit", Input: input}, b.env())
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
	for _, engine := range []string{"rg", "builtin"} {
		t.Run(engine, func(t *testing.T) {
			if engine == "builtin" {
				// The tool runs this test binary as its search when there is no rg.
				t.Setenv("PATH", t.TempDir())
			}
			searchToolIsConfined(t, engine)
		})
	}
}

func searchToolIsConfined(t *testing.T, engine string) {
	b := newBox(t)
	if engine == "rg" {
		need(t, "rg")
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

// attachedBox is a session holding one attached copy, with what must stay shut around
// it: the log beside it, another copy, a manifest, and another session's.
type attachedBox struct {
	*box
	copied, dir, sibling, manifest, sessionLog, otherSession, original string
}

func newAttachedBox(t *testing.T) *attachedBox {
	t.Helper()
	b := newBox(t)
	attachments := filepath.Join(b.omniHome, "sessions", "ses_a", "attachments")
	a := &attachedBox{box: b}
	a.dir = filepath.Join(attachments, "art_1")
	a.copied = write(t, filepath.Join(a.dir, "notes.txt"), "attached\n")
	a.sibling = write(t, filepath.Join(attachments, "art_2", "other.txt"), "not sent\n")
	a.manifest = write(t, filepath.Join(attachments, "art_1.json"), "{}\n")
	a.sessionLog = write(t, filepath.Join(b.omniHome, "sessions", "ses_a", "meta.json"), "{}\n")
	a.otherSession = write(t, filepath.Join(b.omniHome, "sessions", "ses_b", "attachments", "art_3", "x"), "theirs\n")
	// Where the person's file came from, which the session has no grant for.
	a.original = write(t, filepath.Join(b.outside, "notes.txt"), "attached\n")
	b.set(func(p *Policy) { p.Attached = []string{a.dir} })
	return a
}

// An attachment opens its own copy, for reading, and nothing else: not the folder it
// came from, not what is beside it in omni's home, and no way to change it.
func TestAttachedCopyIsAllThatOpens(t *testing.T) {
	t.Parallel()
	a := newAttachedBox(t)

	if out := a.mustPass(t, "cat "+a.copied); out != "attached\n" {
		t.Errorf("read %q", out)
	}
	a.mustPass(t, "ls "+a.dir)
	if err := a.sb.CheckRead(a.copied); err != nil {
		t.Errorf("CheckRead: %v", err)
	}

	for name, path := range map[string]string{
		"the folder it came from": a.original,
		"the upload beside it":    a.sibling,
		"its manifest":            a.manifest,
		"the session's own files": a.sessionLog,
		"another session":         a.otherSession,
	} {
		t.Run(name, func(t *testing.T) {
			a.mustFail(t, "cat "+path)
			if err := a.sb.CheckRead(path); err == nil {
				t.Error("CheckRead let it through")
			}
		})
	}

	// Bubblewrap has to make the directories leading to a mount, so Linux can show
	// that path, which is in the model's note anyway. Nothing beside it shows.
	listed, _ := a.sh(t, "ls -a "+a.omniHome+" "+filepath.Dir(a.dir)+" "+filepath.Dir(filepath.Dir(filepath.Dir(a.dir))))
	for _, name := range []string{"art_2", "art_1.json", "meta.json", "ses_b"} {
		if strings.Contains(listed, name) {
			t.Errorf("%s shows:\n%s", name, listed)
		}
	}

	for name, script := range map[string]string{
		"overwrite": "echo changed > " + a.copied,
		"append":    "echo changed >> " + a.copied,
		"new file":  "echo new > " + filepath.Join(a.dir, "new"),
		"delete":    "rm -f " + a.copied,
		"rename":    "mv " + a.copied + " " + a.copied + ".moved",
		"move dir":  "mv " + a.dir + " " + a.dir + ".moved",
		"chmod":     "chmod 600 " + a.copied,
	} {
		t.Run(name, func(t *testing.T) { a.mustFail(t, script) })
	}
	if err := a.sb.CheckWrite(a.copied); !errors.Is(err, ErrProtected) {
		t.Errorf("CheckWrite: %v", err)
	}
	if read(t, a.copied) != "attached\n" {
		t.Error("the copy changed")
	}
}

// A link in the session's own folder is no way round: it leads to the same rules.
func TestALinkCantWidenAnAttachment(t *testing.T) {
	t.Parallel()
	a := newAttachedBox(t)
	link := filepath.Join(a.rw, "link")
	if err := os.Symlink(a.sibling, link); err != nil {
		t.Fatal(err)
	}
	a.mustFail(t, "cat "+link)
	if err := a.sb.CheckRead(link); err == nil {
		t.Error("CheckRead followed a link out")
	}
	up := a.dir + "/../art_2/other.txt"
	a.mustFail(t, "cat "+up)
	if err := a.sb.CheckRead(up); err == nil {
		t.Error("CheckRead went up and out")
	}

	// What counts is where a path leads, not how it's spelled, in both directions.
	toCopy := filepath.Join(a.rw, "to-copy")
	if err := os.Symlink(a.copied, toCopy); err != nil {
		t.Fatal(err)
	}
	if err := a.sb.CheckRead(toCopy); err != nil {
		t.Errorf("a link to the copy: %v", err)
	}
	// Nothing can make this link, since commands can't write here. If one were there
	// it would still go nowhere.
	planted := filepath.Join(a.dir, "planted")
	if err := os.Symlink(a.sessionLog, planted); err != nil {
		t.Fatal(err)
	}
	if err := a.sb.CheckRead(planted); err == nil {
		t.Error("CheckRead followed a link out of the hole")
	}
}

// Under a full escalation the floor stays, and so does the hole in it.
func TestAttachedCopyUnderFullEscalation(t *testing.T) {
	t.Parallel()
	a := newAttachedBox(t)
	if out, code := a.shEsc(t, tools.EscalateFull, "cat "+a.copied); code != 0 || out != "attached\n" {
		t.Errorf("read: exit %d, %q", code, out)
	}
	if _, code := a.shEsc(t, tools.EscalateFull, "cat "+a.sibling); code == 0 {
		t.Error("read a sibling")
	}
	if _, code := a.shEsc(t, tools.EscalateFull, "echo x >> "+a.copied); code == 0 {
		t.Error("wrote the copy")
	}
}

// The hole has to work where a folder around the omni home brings it into reach,
// which is where the mask goes over it, and the mask has to stay shut around the hole.
func TestAttachedCopyInsideAMaskedHome(t *testing.T) {
	t.Parallel()
	a := newAttachedBox(t)
	a.grant(filepath.Dir(a.omniHome), event.AccessRO)
	if out := a.mustPass(t, "cat "+a.copied); out != "attached\n" {
		t.Errorf("read %q", out)
	}
	a.mustFail(t, "cat "+a.sibling)
	a.mustFail(t, "cat "+a.sessionLog)
	stray := filepath.Join(a.omniHome, "x")
	a.mustFail(t, "touch "+stray)
	if _, err := os.Stat(stray); err == nil {
		t.Error("a command wrote to omni's home")
	}
}

// What opens is what the log says, for a person's message only, and an entry the
// daemon's function won't name opens nothing.
func TestAttachmentsComeFromThePersonsMessages(t *testing.T) {
	t.Parallel()
	a := newAttachedBox(t)
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(a.root, "sessions"))
	folders := []event.Folder{{Path: a.rw, Access: event.AccessRW}}
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_x", Kind: "native", Folders: folders})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer log.Close()
	reach := func(art event.Artifact) (string, bool) {
		if art.ID == "art_1" {
			return a.dir, true
		}
		return "", false
	}
	message := func(id string, source event.MessageSource, art event.ArtifactID) {
		t.Helper()
		parts := []event.Part{{Type: event.PartText, Text: "note", Artifact: &event.Artifact{ID: art, Session: "ses_a"}}}
		if _, err := log.Append(ctx, lease.Epoch(), event.Item{ID: event.ItemID(id), Body: event.UserMessage{Content: parts, Source: source}}); err != nil {
			t.Fatal(err)
		}
	}
	a.sb.policy = FromLog(log, folders, false, reach)
	a.mustFail(t, "cat "+a.copied)

	// One the daemon won't name opens nothing, rather than wherever an empty path leads.
	message("m1", event.SourceHuman, "art_9")
	a.mustFail(t, "cat "+a.copied)
	if p, err := a.sb.policy(); err != nil || len(p.Attached) != 0 {
		t.Errorf("attached = %q, %v", p.Attached, err)
	}
	message("m2", event.SourcePeer, "art_1")
	a.mustFail(t, "cat "+a.copied)
	message("m3", event.SourceSystem, "art_1")
	a.mustFail(t, "cat "+a.copied)

	message("m4", event.SourceHuman, "art_1")
	a.mustPass(t, "cat "+a.copied)
	a.mustFail(t, "cat "+a.sibling)
}

// The device key is the daemon's alone. A command can't read it or its directory at
// any level, under any grant, and not through a hole made for something attached or a
// staged program, even one that names the key's directory or a directory above it.
func TestTheDeviceKeyIsOutOfReach(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	key, err := identity.DeviceKey(b.omniHome)
	if err != nil {
		t.Fatal(err)
	}
	dir := identity.KeyDir(b.omniHome)
	file := filepath.Join(dir, "device.key")
	link := filepath.Join(b.rw, "key")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	// The envelope keys and the peer protocol's replay and counter state sit in the
	// same directory, and are as far out of reach.
	envelopes, err := identity.OpenEnvelopes(b.omniHome)
	if err != nil {
		t.Fatal(err)
	}
	envKey, err := envelopes.Current(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, "envelope", envKey.ID().String()+".key")
	peers, err := identity.OpenPrivateDir(b.omniHome, "peers")
	if err != nil {
		t.Fatal(err)
	}
	if err := peers.WriteFile("send-counter", []byte("12345678")); err != nil {
		t.Fatal(err)
	}
	counterFile := filepath.Join(peers.Path(), "send-counter")
	attached := filepath.Join(b.omniHome, "sessions", "ses_1", "artifacts", "art_1")
	write(t, filepath.Join(attached, "file"), "attached\n")
	check := func(name string, esc tools.Escalation) {
		t.Helper()
		for _, script := range []string{
			"cat " + file, "cat " + link, "ls " + dir + " | grep .", "cp " + file + " " + b.rw,
			"echo x > " + filepath.Join(dir, "planted"), "mv " + dir + " " + filepath.Join(b.omniHome, "moved"),
			"cat " + envFile, "ls " + filepath.Dir(envFile) + " | grep .", "echo 0 > " + counterFile,
			"rm " + counterFile, "rm " + envFile,
		} {
			out, code := b.shEsc(t, esc, script)
			if code == 0 {
				t.Errorf("%s: not stopped: %s: %s", name, script, out)
			}
			for _, f := range append(key.SecretForms(), envKey.SecretForms()...) {
				if strings.Contains(out, f) {
					t.Errorf("%s: %s printed a key", name, script)
				}
			}
		}
		for _, path := range []string{file, link, envFile, counterFile} {
			if err := b.sb.CheckRead(path); err == nil {
				t.Errorf("%s: %s can be read by a tool", name, path)
			}
		}
	}
	check("no grant", tools.EscalateNone)
	check("full escalation", tools.EscalateFull)
	b.grant(b.omniHome, event.AccessRW)
	b.grant(dir, event.AccessRW)
	check("folder grants", tools.EscalateNone)
	check("folder grants and full escalation", tools.EscalateFull)
	for _, hole := range []string{dir, b.omniHome, filepath.Dir(b.omniHome)} {
		b.set(func(p *Policy) { p.Attached = []string{hole, attached}; p.Programs = []string{hole} })
		check("a hole at "+hole, tools.EscalateNone)
		check("a hole at "+hole+" and full escalation", tools.EscalateFull)
	}
	// What was attached is still there to read: only the holes near the key went.
	if got := b.mustPass(t, `cat "`+filepath.Join(attached, "file")+`"`); !strings.Contains(got, "attached") {
		t.Errorf("got %q", got)
	}
	if k, err := identity.LoadDeviceKey(b.omniHome); err != nil || !k.Public().Equal(key.Public()) {
		t.Errorf("the key changed: %v", err)
	}
	if got, err := peers.ReadFile("send-counter", 64); err != nil || string(got) != "12345678" {
		t.Errorf("the counter changed: %q %v", got, err)
	}
	if _, err := os.Stat(envFile); err != nil {
		t.Errorf("the envelope key went: %v", err)
	}
}

// Listen opens one Unix socket in scratch for a server to make, and no other: a
// server the daemon starts, such as the local OCR model's, listens there. Linux
// already lets a command without network make a socket in its own namespace.
func TestListenOpensOneSocket(t *testing.T) {
	t.Parallel()
	linux := runtime.GOOS == "linux"
	// A Unix socket's path has to be short, and the box's scratch isn't.
	scratch, err := os.MkdirTemp("/tmp", "omni")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	scratch = canonical(t, scratch)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var policy Policy
	sb, err := New(Options{Policy: func() (Policy, error) { return policy, nil }, Home: t.TempDir(), OmniHome: t.TempDir(), Scratch: scratch, Bare: true,
		ReadPaths: []string{filepath.Dir(canonical(t, exe))}})
	if errors.Is(err, ErrUnavailable) {
		unmet(t, "no sandbox here: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	listen := func(sock string) (string, bool) {
		t.Helper()
		cmd, err := sb.Confine(tools.Command{Argv: []string{exe, helperArg, "listen", sock}, Dir: scratch})
		if err != nil {
			t.Fatal(err)
		}
		if cmd.Cleanup != nil {
			defer cmd.Cleanup()
		}
		c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
		c.Env, c.ExtraFiles = cmd.Env, cmd.ExtraFiles
		out, err := c.CombinedOutput()
		return string(out), err == nil
	}
	sock, other := filepath.Join(scratch, "s.sock"), filepath.Join(scratch, "o.sock")
	if out, ok := listen(sock); ok != linux {
		t.Errorf("listened with no grant: %v: %s", ok, out)
	}
	os.Remove(sock)
	policy.Listen = sock
	if out, ok := listen(sock); !ok {
		t.Errorf("couldn't listen with the grant: %s", out)
	}
	if out, ok := listen(other); ok != linux {
		t.Errorf("listened on another socket: %v: %s", ok, out)
	}
	policy.Listen = filepath.Join(t.TempDir(), "s.sock")
	if _, err := sb.Confine(tools.Command{Argv: []string{exe}, Dir: scratch}); err == nil {
		t.Error("confined with a socket outside scratch")
	}
}

// serveLoopback accepts and drops connections on a port of 127.0.0.1 until the
// test ends, and returns its address.
func serveLoopback(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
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
			c.Close()
		}
	}()
	return l.Addr().String()
}

// Full is the whole network but omni's own ports, where the model proxy holds a
// key: on macOS, by any address that leads to loopback, over TCP and UDP. On Linux
// full keeps the host's network, where no filter of a command's can tell one port
// from another, so omni's ports stay in reach there, as the approval says.
func TestFullCantReachOmnisOwnPorts(t *testing.T) {
	t.Parallel()
	linux := runtime.GOOS == "linux"
	b := newBox(t)
	// What the approval says follows this.
	if b.sb.ShutsOwnPorts() == linux {
		t.Errorf("ShutsOwnPorts is %v on %s", b.sb.ShutsOwnPorts(), runtime.GOOS)
	}
	own, other := serveLoopback(t), serveLoopback(t)
	release, err := ownports.Hold(b.omniHome, own)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, port, _ := net.SplitHostPort(own)
	echo := func(p []byte) []byte { return p }
	ownUDP, _ := udpServer(t, echo)
	otherUDP, _ := udpServer(t, echo)
	releaseUDP, err := ownports.Hold(b.omniHome, ownUDP)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseUDP()

	reach := func(what, op, addr string, want bool) {
		t.Helper()
		if out, code := b.helper(t, tools.EscalateFull, op, addr); (code == 0) != want {
			t.Errorf("full and %s (%s %s), exit %d: %s", what, op, addr, code, out)
		}
	}
	reach("another port on loopback", "tcp", other, true)
	reach("another port by an IPv4 address mapped to IPv6", "tcp6", "[::ffff:127.0.0.1]:"+portOf(other), true)
	reach("another port over UDP", "udp", otherUDP, true)
	for _, addr := range []string{own, "localhost:" + port, "0.0.0.0:" + port} {
		reach("omni's own port", "tcp", addr, linux)
	}
	// An IPv6 socket, to the addresses macOS delivers to a listener on 127.0.0.1.
	for _, host := range []string{"::ffff:0.0.0.0", "::ffff:127.0.0.1"} {
		reach("omni's own port", "tcp6", net.JoinHostPort(host, port), linux)
	}
	// ::1 is no way to 127.0.0.1 anywhere: refused by the sandbox or by nobody listening.
	reach("omni's own port", "tcp6", net.JoinHostPort("::1", port), false)
	reach("omni's own port over UDP", "udp", ownUDP, linux)
	// Nor can it take the port over on the addresses omni didn't bind, which Linux
	// refuses of itself while omni listens.
	for _, addr := range []string{"0.0.0.0:" + port, "[::]:" + port} {
		reach("binding omni's own port", "bind", addr, false)
	}
	if !linux {
		reach("binding omni's own port for UDP", "bind-udp", "0.0.0.0:"+port, false)
	}
	// The session's egress proxy is omni's own as well.
	reach("the session's egress proxy", "tcp", b.sb.proxy.Addr(), linux)

	// Each command gets the list as it is when it starts.
	release()
	reach("a port omni let go of", "tcp", own, true)
}

func portOf(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
}

// A list of omni's own ports that can't be read refuses full on macOS, where it would
// shut them, rather than let a command reach them. Linux shuts none, so it goes on.
func TestFullWithNoListOfOmnisPorts(t *testing.T) {
	t.Parallel()
	linux := runtime.GOOS == "linux"
	b := newBox(t)
	// The session's egress proxy has noted its port there already.
	if err := os.RemoveAll(ownports.Dir(b.omniHome)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownports.Dir(b.omniHome), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.sb.plan(tools.EscalateFull); (err == nil) != linux {
		t.Fatalf("full with a list that can't be read: %v", err)
	}
	// Short of full nothing is reached on loopback, so the list isn't needed.
	if _, err := b.sb.plan(tools.EscalateNetwork); err != nil {
		t.Fatalf("network: %v", err)
	}
}

// escapeScript forks twice and calls setsid, as a daemon does: what runs then has left
// the command's group and session, and its parent has gone, so the process table says
// nothing of where it came from. It runs body, and the command waits until it has.
func escapeScript(body string) string {
	return `perl -e 'exit if fork; use POSIX; POSIX::setsid(); exit if fork; exec "/bin/sh", "-c", $ARGV[0]' '` + body + `' </dev/null >/dev/null 2>&1
		while [ ! -e started ]; do sleep 0.01; done`
}

// newToken is a word no process but the test's own has in its command line, so that
// finding and cleaning up by it touches nothing else.
func newToken(t *testing.T) string {
	t.Helper()
	return "omnitest-" + strings.ToLower(rand.Text())
}

// sleeper is a script body that marks it has started and sleeps with token in its
// command line.
func sleeper(token string) string {
	return `touch started; exec perl -e "sleep 300" ` + token
}

// runningNow lists the live processes whose command line has token in it.
func runningNow(token string) []int {
	out, err := exec.Command("pgrep", "-f", token).Output()
	if err != nil {
		return nil
	}
	var pids []int
	for _, field := range strings.Fields(string(out)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid == os.Getpid() {
			continue
		}
		// A zombie has ended, and only waits for its new parent to reap it.
		if state, err := exec.Command("ps", "-o", "stat=", "-p", field).Output(); err == nil && !strings.HasPrefix(strings.TrimSpace(string(state)), "Z") {
			pids = append(pids, pid)
		}
	}
	return pids
}

// killLeftAtEnd cleans up what the code under test should have ended, by pid, and
// only what has token, which only the test's own processes have.
func killLeftAtEnd(t *testing.T, token string) {
	if !strings.HasPrefix(token, "omnitest-") || len(token) < 20 {
		t.Fatalf("%q could name something else", token)
	}
	t.Cleanup(func() {
		for _, pid := range runningNow(token) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

// A command that daemonizes something has nothing in the process table tying it to
// what it started, which keeps the sandbox, and whatever the call was let reach, for
// as long as it likes. It still ends when the call does, before the call returns.
func TestADaemonizedChildEndsWithItsCall(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	token := newToken(t)
	killLeftAtEnd(t, token)
	out := runBash(t, context.Background(), newBashTool(t), b.env(), escapeScript(sleeper(token)))
	if left := runningNow(token); len(left) > 0 {
		t.Fatalf("still running once the call returned: %v (%v)", left, out)
	}
}

// Full access is approved for one command. A daemon it started keeps the network
// only as long as that command, and not a moment past the call.
func TestAnEscapedChildOfFullAccessLosesTheNetwork(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan time.Time, 1024)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
			select {
			case accepted <- time.Now():
			default:
			}
		}
	}()
	token := newToken(t)
	killLeftAtEnd(t, token)
	port := ln.Addr().(*net.TCPAddr).Port
	body := fmt.Sprintf(`exec perl -MIO::Socket::INET -e "while (1) { if (IO::Socket::INET->new(PeerAddr => q(127.0.0.1:%d))) { open(F, q(>started)); close(F) } select(undef, undef, undef, 0.02) }" %s`, port, token)
	cmd := tools.Command{Argv: []string{"/bin/bash", "-c", escapeScript(body)}, Env: os.Environ(), Dir: b.rw, Escalation: tools.EscalateFull}
	s, err := tools.StartService(b.env(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop(time.Second)
	if err := s.CloseStdin(); err != nil {
		t.Fatal(err)
	}
	// Its output closes once it has ended and been cleaned up after.
	if _, err := io.Copy(io.Discard, s); err != nil {
		t.Fatal(err)
	}
	ended := time.Now()
	if left := runningNow(token); len(left) > 0 {
		t.Fatalf("still running once the command ended: %v", left)
	}
	// What connected while the command ran is fine; nothing may connect after.
	// sleep: a stretch the escapee, which connects every 20ms, would fill
	timeout := time.After(500 * time.Millisecond)
	for {
		select {
		case at := <-accepted:
			if at.After(ended) {
				t.Fatalf("a connection %v after the command ended", at.Sub(ended))
			}
		case <-timeout:
			return
		}
	}
}

// A background command runs on by design, and what it daemonized runs with it: until
// the command finishes, it's stopped, or its session stops, and not past any of them.
func TestADaemonizedChildOfABackgroundCommandEndsWithIt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		after string // what the command does once its child has daemonized
		end   func(t *testing.T, bt *tools.Bash, b *box, id any)
	}{
		{"finish", "; while [ ! -e finish ]; do sleep 0.01; done", func(t *testing.T, bt *tools.Bash, b *box, id any) {
			write(t, filepath.Join(b.rw, "finish"), "")
			taskCall(t, bt, b.env(), "c2", map[string]any{"task": id, "timeout_ms": 30000})
		}},
		{"stop", "; sleep 300", func(t *testing.T, bt *tools.Bash, b *box, id any) {
			taskCall(t, bt, b.env(), "c2", map[string]any{"task": id, "signal": "kill"})
		}},
		{"session", "; sleep 300", func(t *testing.T, bt *tools.Bash, _ *box, _ any) {
			if err := bt.Processes.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			b := newBox(t)
			bt := newBashTool(t)
			token := newToken(t)
			killLeftAtEnd(t, token)
			out := taskCall(t, bt, b.env(), "c1", map[string]any{"command": escapeScript(sleeper(token)) + test.after, "background": true})
			waitStarted(t, filepath.Join(b.rw, "started"))
			if len(runningNow(token)) == 0 {
				t.Fatal("the daemonized child isn't running, so this proves nothing")
			}
			test.end(t, bt, b, out["taskId"])
			if left := runningNow(token); len(left) > 0 {
				t.Fatalf("still running: %v", left)
			}
		})
	}
}
