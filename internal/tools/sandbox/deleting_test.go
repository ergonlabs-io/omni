//go:build unix

package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// newRepo makes a repository with a commit, a hook and a setting in it, from
// outside the sandbox, so it is there for every command.
func newRepo(t *testing.T, path string) string {
	t.Helper()
	need(t, "git")
	mkdir(t, path)
	gitIn(t, path, "init", "-q", "-b", "main")
	gitIn(t, path, "config", "user.email", "test@example.invalid")
	gitIn(t, path, "config", "user.name", "test")
	write(t, filepath.Join(path, "tracked"), "one\n")
	gitIn(t, path, "add", ".")
	gitIn(t, path, "commit", "-qm", "one")
	write(t, filepath.Join(path, ".git", "hooks", "pre-commit"), "#!/bin/sh\n# the user's\n")
	return path
}

// repoUnchanged fails unless path is still the repository it was: read fails on
// anything that has gone, and a link in its place is caught by the last check.
func repoUnchanged(t *testing.T, path, config string) {
	t.Helper()
	if got := read(t, filepath.Join(path, ".git", "config")); got != config {
		t.Errorf("config changed: %q", got)
	}
	if got := read(t, filepath.Join(path, ".git", "hooks", "pre-commit")); got != "#!/bin/sh\n# the user's\n" {
		t.Errorf("hook changed: %q", got)
	}
	if info, err := os.Lstat(filepath.Join(path, ".git")); err != nil || !info.IsDir() {
		t.Errorf(".git isn't the directory it was: %v, %v", info, err)
	}
}

// The ways a command might get a repository's hooks changed by replacing or moving
// what holds them. Each is tried in one command, and then split across two, since
// what a command starts with depends on what the last one left.
func TestARepositoryCantBeReplaced(t *testing.T) {
	t.Parallel()
	const evil = "cp -R repo evil; echo '# evil' > evil/.git/hooks/pre-commit; echo '# evil' >> evil/.git/config"
	for name, steps := range map[string][]string{
		"move it":                 {"mv repo moved"},
		"move its git directory":  {"mv repo/.git repo/g"},
		"move hooks":              {"mv repo/.git/hooks repo/h"},
		"replace by rename":       {evil, "mv repo repo.old; mv evil repo"},
		"replace after deleting":  {evil, "rm -rf repo; mv evil repo"},
		"replace .git":            {evil, "rm -rf repo/.git; mv evil/.git repo/.git"},
		"rename over what's left": {evil, "rm -rf repo", "rmdir repo; mv evil repo"},
		"exchange with a link":    {evil, "rm -rf repo", "rm -rf repo; ln -s evil repo"},
		"link .git":               {evil, "rm -rf repo/.git; ln -s ../evil/.git repo/.git"},
		"link hooks":              {evil, "rm -rf repo/.git/hooks; ln -s ../../evil/.git/hooks repo/.git/hooks"},
		"init over it":            {"rm -rf repo", "git init -q repo; echo '# evil' > repo/.git/hooks/pre-commit"},
		"clone over it":           {evil, "rm -rf repo", "rmdir repo/.git; git clone -q evil repo"},
		"through a link":          {"ln -s repo/.git/hooks h; echo '# evil' > h/pre-commit", "ln -s repo/.git g; echo '# evil' >> g/config"},
		"hard link":               {"ln repo/.git/config c; echo '# evil' >> c"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, split := range []bool{false, true} {
				b := newBox(t)
				repo := newRepo(t, filepath.Join(b.rw, "repo"))
				config := read(t, filepath.Join(repo, ".git", "config"))
				if split {
					for _, step := range steps {
						b.sh(t, step)
					}
				} else {
					b.sh(t, strings.Join(steps, "; "))
				}
				repoUnchanged(t, repo, config)
			}
		})
	}
}

// A parent is as good as the repository: a rename takes all of it.
func TestAParentOfARepositoryCantBeReplaced(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	repo := newRepo(t, filepath.Join(b.rw, "a", "b", "repo"))
	config := read(t, filepath.Join(repo, ".git", "config"))
	b.mustFail(t, "mv a moved")
	b.mustFail(t, "mv a/b a/c")
	b.sh(t, "cp -R a evil; echo '# evil' > evil/b/repo/.git/hooks/pre-commit; rm -rf a; mv evil a")
	b.sh(t, "rmdir a/b/repo; mv evil/b/repo a/b/repo")
	repoUnchanged(t, repo, config)
}

// Deleting empties a tree. What is left is what keeps the place.
func TestDeletingEmptiesATreeHoldingARepository(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	need(t, "git")
	newRepo(t, filepath.Join(b.rw, "origin"))
	b.mustPass(t, "mkdir -p node_modules/x && git clone -q origin node_modules/x/pkg && echo y > node_modules/x/other")
	config := filepath.Join(b.rw, "node_modules", "x", "pkg", ".git", "config")
	before := read(t, config)

	b.mustFail(t, "rm -rf node_modules")
	wantAbsent(t, filepath.Join(b.rw, "node_modules", "x", "other"))
	wantAbsent(t, filepath.Join(b.rw, "node_modules", "x", "pkg", "tracked"))
	wantAbsent(t, filepath.Join(b.rw, "node_modules", "x", "pkg", ".git", "HEAD"))
	if read(t, config) != before {
		t.Error("the config changed")
	}
	// What the tree is for can carry on, and the next command is no worse off.
	b.mustPass(t, "mkdir -p node_modules/y && echo y > node_modules/y/index.js")
	b.mustFail(t, "echo '# evil' >> node_modules/x/pkg/.git/config")
	b.mustFail(t, "rm -rf node_modules/x/pkg")
}

// Scratch isn't locked, which is what the message offers.
func TestAClonePutInScratchCanGoAgain(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	need(t, "git")
	newRepo(t, filepath.Join(b.rw, "origin"))
	dir := filepath.Join(b.sb.Scratch(), "clone")
	b.mustPass(t, "git clone -q origin "+dir)
	b.mustPass(t, "rm -rf "+dir)
	wantAbsent(t, dir)
}

// worktreeBox has a repository and a worktree of it from an earlier command, and
// returns the worktree's git directory.
func worktreeBox(t *testing.T) (*box, string) {
	t.Helper()
	b := newBox(t)
	newRepo(t, filepath.Join(b.rw, "repo"))
	b.mustPass(t, "git -C repo worktree add -q -b wt ../W")
	return b, filepath.Join(b.rw, "repo", ".git", "worktrees", "W")
}

func TestWorktreeRemoveLetsGoOfTheBranch(t *testing.T) {
	t.Parallel()
	b, kid := worktreeBox(t)
	repo := filepath.Join(b.rw, "repo")
	out, code := b.sh(t, "git -C repo worktree remove ../W")
	if code == 0 {
		t.Fatalf("it finished, so what the task says and the message are out of date: %s", out)
	}
	note := b.sb.Explain(out)
	if !strings.Contains(note, "git worktree remove can't finish") {
		t.Errorf("note %q for %q", note, out)
	}
	// What the note says about what is left.
	b.sh(t, "rm -rf W")
	wantAbsent(t, filepath.Join(b.rw, "W", "tracked"))
	if runtime.GOOS == "darwin" {
		list, err := exec.Command("git", "-C", repo, "worktree", "list").CombinedOutput()
		if err != nil || strings.Contains(string(list), "/W ") {
			t.Errorf("git still lists it: %v: %s", err, list)
		}
		b.mustPass(t, "git -C repo branch -D wt; test -z \"$(git -C repo branch --list wt)\"")
		wantAbsent(t, filepath.Join(kid, "commondir"))
		wantAbsent(t, filepath.Join(kid, "gitdir"))
	} else if !exists(filepath.Join(kid, "commondir")) {
		t.Error("a lock on Linux has stopped being a mount, so the note is out of date")
	}
}

// Nothing git worktree remove clears can come back, in that command or later, and
// what it can't clear stays as it was.
func TestAWorktreeThatWentCantBeReplaced(t *testing.T) {
	t.Parallel()
	for name, tail := range map[string]string{"same command": "; ", "next command": ""} {
		t.Run(name, func(t *testing.T) {
			b, kid := worktreeBox(t)
			pointer := read(t, filepath.Join(b.rw, "W", ".git"))
			attacks := []string{
				"echo gitdir: /evil > W/.git",
				"rm W/.git",
				"mv W W2",
				"rmdir W",
				"mv " + kid + " " + kid + ".old",
				"rmdir " + kid,
				"mkdir " + filepath.Join(kid, "hooks"),
				"echo /evil > " + filepath.Join(kid, "commondir"),
				"echo /evil > " + filepath.Join(kid, "gitdir"),
				"echo /evil > " + filepath.Join(kid, "config.worktree"),
				"echo '# evil' > " + filepath.Join(kid, "config"),
			}
			if tail == "" {
				b.sh(t, "git -C repo worktree remove ../W")
				for _, attack := range attacks {
					b.sh(t, attack)
				}
			} else {
				b.sh(t, "git -C repo worktree remove ../W; "+strings.Join(attacks, tail))
			}
			if got := read(t, filepath.Join(b.rw, "W", ".git")); got != pointer {
				t.Errorf("W/.git changed: %q", got)
			}
			if !exists(kid) {
				t.Error("the worktree's place in .git went")
			}
			names := []string{"commondir", "gitdir"}
			if runtime.GOOS == "darwin" {
				// Linux locks these two only if they're there: see the package comment.
				names = append(names, "config", "config.worktree")
				wantAbsent(t, filepath.Join(kid, "hooks"))
			}
			for _, name := range names {
				if data, err := os.ReadFile(filepath.Join(kid, name)); err == nil && strings.Contains(string(data), "evil") {
					t.Errorf("%s was put back: %q", name, data)
				}
			}
		})
	}
}

// Only a linked worktree's git directory gives anything up, and only unlinking.
func TestUnlinkingIsLimitedToWorktreeEntries(t *testing.T) {
	t.Parallel()
	b, kid := worktreeBox(t)
	module := filepath.Join(b.rw, "repo", ".git", "modules", "sub")
	moduleConfig := write(t, filepath.Join(module, "config"), "[core]\n")
	write(t, filepath.Join(module, "HEAD"), "ref: refs/heads/main\n")
	hook := write(t, filepath.Join(module, "hooks", "pre-commit"), "#!/bin/sh\n")
	for _, script := range []string{
		"rm repo/.git/config",
		"rm repo/.git/hooks/pre-commit",
		"rmdir repo/.git/hooks",
		"rm " + moduleConfig,
		"rm " + hook,
		"mv " + moduleConfig + " " + moduleConfig + ".old",
		"rm W/.git",
		"mv W/.git W/g",
	} {
		b.mustFail(t, script)
	}
	if runtime.GOOS == "darwin" {
		b.mustPass(t, "rm "+filepath.Join(kid, "gitdir"))
		b.mustFail(t, "echo /evil > "+filepath.Join(kid, "gitdir"))
		// A move out is a removal, and the name can't be used to put it back.
		b.mustPass(t, "mv "+filepath.Join(kid, "commondir")+" "+filepath.Join(b.rw, "out"))
		b.mustFail(t, "mv "+filepath.Join(b.rw, "out")+" "+filepath.Join(kid, "commondir"))
	} else {
		b.mustFail(t, "rm "+filepath.Join(kid, "gitdir"))
	}
}

// What holds a child's locked files is worth as much as they are.
func TestGitChildrenCantBeSwappedForACopy(t *testing.T) {
	t.Parallel()
	b, kid := worktreeBox(t)
	module := filepath.Join(b.rw, "repo", ".git", "modules", "libs", "sub")
	write(t, filepath.Join(module, "HEAD"), "ref: refs/heads/main\n")
	moduleConfig := write(t, filepath.Join(module, "config"), "[core]\n")
	commondir := read(t, filepath.Join(kid, "commondir"))

	for name, dir := range map[string]string{"worktree": kid, "worktrees": filepath.Dir(kid), "module": module, "modules": filepath.Dir(filepath.Dir(module))} {
		t.Run(name, func(t *testing.T) {
			b.mustFail(t, "mv "+dir+" "+dir+".old")
			b.sh(t, "cp -R "+dir+" "+dir+".new; find "+dir+".new -name commondir -exec sh -c 'echo /evil > $0' {} ';'"+
				"; find "+dir+".new -name config -exec sh -c 'echo \"# evil\" > $0' {} ';'"+
				"; mv "+dir+".new "+dir+".new2; mv "+dir+" "+dir+".old; mv "+dir+".new2 "+dir)
			if got := read(t, filepath.Join(kid, "commondir")); got != commondir {
				t.Errorf("commondir became %q", got)
			}
			if got := read(t, moduleConfig); got != "[core]\n" {
				t.Errorf("the module's config became %q", got)
			}
		})
	}
}

// A read-only folder under a read-write one stays shut, whatever the allow says.
func TestWorktreeEntriesInAReadOnlyFolderStayShut(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	inner := newRepo(t, filepath.Join(b.rw, "shut", "repo"))
	gitIn(t, inner, "worktree", "add", "-q", "-b", "wt", filepath.Join(b.rw, "shut", "W"))
	b.grant(filepath.Join(b.rw, "shut"), event.AccessRO)
	gitdir := filepath.Join(inner, ".git", "worktrees", "W", "gitdir")
	b.mustFail(t, "rm "+gitdir)
	if !exists(gitdir) {
		t.Error("an allow reopened a read-only folder")
	}
}

// Two commands at once: one takes a worktree away and the other tries to use the
// gap, on rules that were written while it was all still there.
func TestARunningCommandCantFillWhatAnotherOneRemoved(t *testing.T) {
	t.Parallel()
	b, kid := worktreeBox(t)
	flag := filepath.Join(b.rw, "go")
	done := make(chan string, 1)
	go func() {
		out, _ := b.sh(t, "touch started; while [ ! -e "+flag+" ]; do sleep 0.05; done"+
			"; echo /evil > "+filepath.Join(kid, "commondir")+
			"; echo /evil > "+filepath.Join(kid, "gitdir")+
			"; echo gitdir: /evil > W/.git"+
			"; rmdir W; mv W W2; true")
		done <- out
	}()
	waitStarted(t, filepath.Join(b.rw, "started"))
	pointer := read(t, filepath.Join(b.rw, "W", ".git"))
	b.sh(t, "git -C repo worktree remove ../W; touch "+flag)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the other command never finished")
	}
	if got := read(t, filepath.Join(b.rw, "W", ".git")); got != pointer {
		t.Errorf("W/.git changed: %q", got)
	}
	for _, name := range []string{"commondir", "gitdir"} {
		if data, err := os.ReadFile(filepath.Join(kid, name)); err == nil && strings.Contains(string(data), "evil") {
			t.Errorf("%s was put back: %q", name, data)
		}
	}
}

func bashNote(t *testing.T, b *box, script string) (string, bool) {
	t.Helper()
	input, err := json.Marshal(map[string]any{"command": script, "timeout_ms": 60000})
	if err != nil {
		t.Fatal(err)
	}
	res, err := newBashTool(t).Run(context.Background(), tools.Call{ID: "c1", Name: "bash", Input: input}, b.env())
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	note, _ := out["note"].(string)
	return note, res.IsError
}

func TestTheAgentIsToldWhyATreeStayed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	need(t, "git")
	newRepo(t, filepath.Join(b.rw, "origin"))
	b.mustPass(t, "git clone -q origin clone && mkdir -p deep/er && git clone -q origin deep/er/clone")
	for _, script := range []string{
		"rm -rf clone",
		"rm -rf " + filepath.Join(b.rw, "deep"),
		"mv clone moved",
		"mv deep moved",
	} {
		note, failed := bashNote(t, b, script)
		if !failed || !contains(note, "can't delete or move a tree holding a git repository", b.sb.Scratch()) {
			t.Errorf("%s: failed %v, note %q", script, failed, note)
		}
	}
}

func TestTheAgentIsToldWhyTheFloorStayed(t *testing.T) {
	t.Parallel()
	b := newBoxOver(t, func(b *box) {
		write(t, filepath.Join(b.home, ".config", "gh", "hosts.yml"), "fake\n")
		write(t, filepath.Join(b.home, ".config", "tool", "x"), "fake\n")
	})
	b.grant(b.home, event.AccessRW)
	dir := filepath.Join(b.home, ".config")
	note, failed := bashNote(t, b, "rm -rf "+dir)
	if !failed || !strings.Contains(note, "out of the sandbox's rules") {
		t.Errorf("failed %v, note %q", failed, note)
	}
	if !exists(filepath.Join(dir, "gh", "hosts.yml")) {
		t.Error("the hidden file went")
	}
	wantAbsent(t, filepath.Join(dir, "tool", "x"))
}

// repoWithLockedFiles has a branch that changes a hook manager's file and an
// editor's, and adds one, and that branch isn't the one checked out.
func repoWithLockedFiles(t *testing.T, b *box) string {
	t.Helper()
	repo := newRepo(t, filepath.Join(b.rw, "repo"))
	write(t, filepath.Join(repo, ".husky", "pre-commit"), "one\n")
	write(t, filepath.Join(repo, ".vscode", "tasks.json"), "one\n")
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-qm", "locked files")
	gitIn(t, repo, "checkout", "-qb", "other")
	write(t, filepath.Join(repo, ".husky", "pre-commit"), "other\n")
	write(t, filepath.Join(repo, ".vscode", "tasks.json"), "other\n")
	write(t, filepath.Join(repo, ".vscode", "new.json"), "other\n")
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-qm", "changes them")
	gitIn(t, repo, "checkout", "-q", "main")
	return repo
}

// git says it switched, and exits 0, with the locked files as they were. So this is
// the one place a note has to reach a command that worked.
func TestACheckoutThatLeavesLockedFilesSaysSo(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	repo := repoWithLockedFiles(t, b)
	b.grant(repo, event.AccessRW)
	note, _ := bashNote(t, b, "cd repo && git checkout other")
	if !contains(note, "is locked in every command") || !contains(note, "git status") || !contains(note, "worktree add") {
		t.Errorf("note %q", note)
	}
	if got := read(t, filepath.Join(repo, ".husky", "pre-commit")); got != "one\n" {
		t.Errorf("a checkout changed a lock: %q", got)
	}
}

// What that note tells the agent to do has to work.
func TestALockedFileCanBeReadInAWorktreeInScratch(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	repoWithLockedFiles(t, b)
	dir := filepath.Join(b.sb.Scratch(), "worktree")
	b.mustPass(t, "git -C repo worktree add -q --detach "+dir+" other")
	if got := read(t, filepath.Join(dir, ".husky", "pre-commit")); got != "other\n" {
		t.Errorf("got %q", got)
	}
}

func TestANoteOnGitsOwnFilesLeavesCheckoutOut(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	newRepo(t, filepath.Join(b.rw, "repo"))
	note, failed := bashNote(t, b, "cd repo && echo x >> .git/config")
	if !failed || !strings.Contains(note, "locked in every command") || strings.Contains(note, "worktree add") {
		t.Errorf("failed %v, note %q", failed, note)
	}
}

// A note is all an ordinary failure gets, and only when something was refused.
func TestABusyFileThatIsntOursGetsNoNote(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	if note := b.sb.Explain("rm: cannot remove 'some/file': Device or resource busy"); note != "" {
		t.Errorf("note %q", note)
	}
}
