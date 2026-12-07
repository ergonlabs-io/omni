//go:build unix

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// gitOutside runs git as the person would, outside any sandbox, with none of the
// machine's own settings.
func gitOutside(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	// Whether it succeeds doesn't matter, only what it ran.
	_ = cmd.Run()
}

// The attack: a command writes a config that runs a program, and a commondir that
// points git at it. A commondir that wasn't there can't be made, so the person's
// next git status, outside the sandbox, runs nothing.
func TestAMissingCommondirCantBeMade(t *testing.T) {
	b := newBox(t)
	repo := newRepo(t, filepath.Join(b.rw, "repo"))
	ran := filepath.Join(t.TempDir(), "ran")
	commondir := filepath.Join(repo, ".git", "commondir")

	// First, from outside, that the attack works on this git at all.
	evil := filepath.Join(t.TempDir(), "evil")
	gitOutside(t, b.rw, "clone", "-q", "--bare", repo, evil)
	gitOutside(t, evil, "config", "core.fsmonitor", "touch "+ran+" #")
	write(t, commondir, evil+"\n")
	gitOutside(t, repo, "status")
	if !exists(ran) {
		t.Fatal("git status didn't run core.fsmonitor through a commondir, so this test proves nothing here")
	}
	if err := os.Remove(ran); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(commondir); err != nil {
		t.Fatal(err)
	}

	// Then from inside, with the evil copy in the folder.
	b.mustFail(t, "cp -R repo/.git evil && git config -f evil/config core.fsmonitor 'touch "+ran+" #' && echo ../../evil > repo/.git/commondir")
	wantAbsent(t, commondir)
	gitOutside(t, repo, "status")
	if exists(ran) {
		t.Error("the person's git status ran what the command set")
	}
	// A link there, or a directory, is taken back the same way.
	b.mustFail(t, "ln -s ../../evil/commondir repo/.git/commondir")
	wantAbsent(t, commondir)
	b.mustFail(t, "mkdir repo/.git/commondir")
	wantAbsent(t, commondir)
	// And the repository still works inside.
	b.mustPass(t, "git -C repo status && echo two > repo/tracked && git -C repo commit -qam two --no-verify")
}

// The rest that has no placeholder on Linux: config.worktree without the grant,
// a linked worktree's pointers, the hook managers' files and .cursorrules.
func TestMissingControlFilesCantBeMade(t *testing.T) {
	b, kid := worktreeBox(t)
	repo := filepath.Join(b.rw, "repo")
	paths := []string{
		filepath.Join(repo, ".git", "config.worktree"),
		filepath.Join(repo, ".pre-commit-config.yaml"),
		filepath.Join(repo, "lefthook.yml"),
		filepath.Join(repo, ".lefthook.toml"),
		filepath.Join(b.rw, ".cursorrules"),
		filepath.Join(kid, "config.worktree"),
	}
	for _, path := range paths {
		if exists(path) {
			t.Fatalf("%s is there before the command", path)
		}
		out, code, notice := b.execNotice(t, "", os.Environ(), bash(t), "-c", "echo '[core]' > "+path)
		if code == 0 {
			t.Errorf("not stopped: %s\noutput: %s", path, out)
		}
		wantAbsent(t, path)
		// macOS denies them by name, so only Linux has something to say.
		if runtime.GOOS == "linux" && !strings.Contains(notice, path) {
			t.Errorf("notice %q doesn't name %s", notice, path)
		}
	}
	// A command that makes none of them isn't failed for it.
	b.mustPass(t, "echo fine > "+filepath.Join(repo, "README"))
}
