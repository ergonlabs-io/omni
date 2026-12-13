//go:build unix

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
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
	t.Parallel()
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
	// Nor by making .git read-only after, to keep it: it is the person's folder.
	git := filepath.Join(repo, ".git")
	t.Cleanup(func() { os.Chmod(git, 0o755) })
	b.mustFail(t, "echo ../../evil > repo/.git/commondir && chmod a-w repo/.git")
	wantAbsent(t, commondir)
	gitOutside(t, repo, "status")
	if exists(ran) {
		t.Error("the person's git status ran what the command set, in a read-only .git")
	}
	if err := os.Chmod(git, 0o755); err != nil {
		t.Fatal(err)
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
	t.Parallel()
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

// modeOf is a path's permission bits, and what a test makes read-only is made
// writable again for TempDir to remove.
func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func chmodBack(t *testing.T, paths ...string) {
	t.Cleanup(func() {
		for _, p := range paths {
			os.Chmod(p, 0o755)
		}
	})
}

// A command that makes a control file and then makes its folder read-only, chmod
// a-w .git, doesn't keep it: the folder is the person's, and so the sandbox's to
// make writable for as long as removing it takes. Its mode is put back.
func TestSweepTakesBackWhatIsInAReadOnlyFolder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := filepath.Join(root, "repo", ".git")
	if err := os.MkdirAll(git, 0o755); err != nil {
		t.Fatal(err)
	}
	commondir := filepath.Join(git, "commondir")
	worktree := filepath.Join(git, "config.worktree")
	write(t, commondir, "../evil\n")
	// A directory made read-only inside as well.
	if err := os.MkdirAll(filepath.Join(worktree, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(worktree, "inner", "x"), "x")
	chmodBack(t, git, worktree, filepath.Join(worktree, "inner"))
	for _, dir := range []string{filepath.Join(worktree, "inner"), worktree, git} {
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if os.Remove(commondir) == nil {
		t.Skip("a read-only folder doesn't stop removing here, as for root, so this test proves nothing")
	}
	notes, stuck := sweep([]string{commondir, worktree}, []string{root})
	wantAbsent(t, commondir)
	wantAbsent(t, worktree)
	if len(stuck) != 0 {
		t.Errorf("the person was told %q", stuck)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], commondir) {
		t.Errorf("notes %q", notes)
	}
	if mode := modeOf(t, git); mode != 0o555 {
		t.Errorf(".git is %o after, not as it was", mode)
	}
}

// A folder further up made unsearchable and read-only is made usable too, top
// down, and put back.
func TestSweepTakesBackWhatIsUnderAReadOnlyGrandparent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	git := filepath.Join(repo, ".git")
	if err := os.MkdirAll(git, 0o755); err != nil {
		t.Fatal(err)
	}
	commondir := filepath.Join(git, "commondir")
	write(t, commondir, "../evil\n")
	chmodBack(t, git, repo)
	if err := os.Chmod(git, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(repo, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(commondir); err == nil {
		t.Skip("an unsearchable folder doesn't stop a look here, as for root, so this test proves nothing")
	}
	_, stuck := sweep([]string{commondir}, []string{root})
	if len(stuck) != 0 {
		t.Errorf("the person was told %q", stuck)
	}
	if mode := modeOf(t, repo); mode != 0o444 {
		t.Errorf("repo is %o after, not as it was", mode)
	}
	if err := os.Chmod(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	wantAbsent(t, commondir)
	if mode := modeOf(t, git); mode != 0o555 {
		t.Errorf(".git is %o after, not as it was", mode)
	}
}

// A folder on the way that is a link isn't followed to make what it leads to
// writable: that can be outside the session's folders. What is there stays, and
// the person, not only the model, is told.
func TestSweepWontChangeAFolderThroughALink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	hooks := filepath.Join(outside, "lefthook.yml")
	write(t, hooks, "pre-commit: {}\n")
	chmodBack(t, outside)
	if err := os.Chmod(outside, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "repo")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "repo", "lefthook.yml")
	if os.Remove(path) == nil {
		t.Skip("a read-only folder doesn't stop removing here, as for root, so this test proves nothing")
	}
	notes, stuck := sweep([]string{path}, []string{root})
	if !exists(hooks) {
		t.Error("what the link leads to was changed")
	}
	if mode := modeOf(t, outside); mode != 0o555 {
		t.Errorf("the folder outside is %o after, not as it was", mode)
	}
	if len(stuck) != 1 || !strings.Contains(stuck[0], path) {
		t.Errorf("the person was told %q", stuck)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "removing it failed") {
		t.Errorf("notes %q", notes)
	}
}

// Nothing above the session's folder is made writable, even to remove what a
// command made.
func TestSweepWontChangeAFolderAboveTheSessions(t *testing.T) {
	t.Parallel()
	above := t.TempDir()
	root := filepath.Join(above, "project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".cursorrules")
	write(t, path, "x")
	chmodBack(t, root, above)
	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(above, 0o555); err != nil {
		t.Fatal(err)
	}
	if os.Remove(path) == nil {
		t.Skip("a read-only folder doesn't stop removing here, as for root, so this test proves nothing")
	}
	// The session's folder itself is the person's, and can be made writable.
	if _, stuck := sweep([]string{path}, []string{root}); len(stuck) != 0 {
		t.Errorf("the person was told %q", stuck)
	}
	wantAbsent(t, path)
	if mode := modeOf(t, above); mode != 0o555 {
		t.Errorf("the folder above is %o after", mode)
	}
	// With none of the session's folders around it, nothing is changed.
	other := filepath.Join(root, "lefthook.yml")
	os.Chmod(root, 0o755)
	write(t, other, "x")
	os.Chmod(root, 0o555)
	if _, stuck := sweep([]string{other}, []string{filepath.Join(above, "other")}); len(stuck) != 1 {
		t.Errorf("the person was told %q", stuck)
	}
	if !exists(other) {
		t.Error("removed through a folder outside the session's")
	}
}

// A git setting a command makes under the grant, in a .git it then makes
// read-only, is undone all the same.
func TestUndoConfigInAReadOnlyGitDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git := filepath.Join(root, "repo", ".git")
	if err := os.MkdirAll(git, 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(git, "config")
	write(t, config, "[core]\n\tbare = false\n")
	before := snapConfig(config)
	write(t, config, "[core]\n\tbare = false\n\tfsmonitor = touch /nonexistent/ran\n")
	chmodBack(t, git)
	if err := os.Chmod(git, 0o555); err != nil {
		t.Fatal(err)
	}
	if f, err := os.CreateTemp(git, "probe-"); err == nil {
		f.Close()
		os.Remove(f.Name())
		t.Skip("a read-only folder doesn't stop writing here, as for root, so this test proves nothing")
	}
	note, alert, _ := undoConfig(gitconfig.Judge{Path: config}, before, []string{root})
	if alert != "" || !strings.Contains(note, "undone") {
		t.Errorf("note %q, alert %q", note, alert)
	}
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "fsmonitor") {
		t.Errorf("config is still %q", data)
	}
	if mode := modeOf(t, git); mode != 0o555 {
		t.Errorf(".git is %o after, not as it was", mode)
	}
}
