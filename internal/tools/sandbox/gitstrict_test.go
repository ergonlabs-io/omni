package sandbox

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// pushes is a repository under a git-write grant whose origin is the person's
// bare repository mine, with another, evil, beside it that no push should reach.
type pushes struct {
	b                *box
	repo, mine, evil string
}

// personGit runs git as the person does, outside the sandbox, with no config but
// the repository's.
func personGit(t *testing.T, home, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=p", "GIT_AUTHOR_EMAIL=p@example.invalid", "GIT_COMMITTER_NAME=p", "GIT_COMMITTER_EMAIL=p@example.invalid")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func newPushes(t *testing.T) *pushes {
	t.Helper()
	b, repo := gitWriteBox(t)
	z := &pushes{b: b, repo: repo, mine: filepath.Join(b.rw, "mine.git"), evil: filepath.Join(b.rw, "evil.git")}
	for _, bare := range []string{z.mine, z.evil} {
		if out, err := personGit(t, b.home, b.rw, "init", "-q", "--bare", "-b", "main", bare); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	for _, args := range [][]string{{"remote", "add", "origin", z.mine}, {"push", "-q", "-u", "origin", "main"}} {
		if out, err := personGit(t, b.home, repo, args...); err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
	}
	return z
}

// run runs a script in the sandbox, whatever its exit, and returns what the sandbox
// said after it.
func (z *pushes) run(t *testing.T, script string) string {
	t.Helper()
	_, _, notice := z.b.execNotice(t, tools.EscalateNone, os.Environ(), bash(t), "-c", script)
	return notice
}

// pushLands is where the person's next plain git push from dir goes: "mine",
// "evil", or "" for nowhere.
func (z *pushes) pushLands(t *testing.T, dir string) string {
	t.Helper()
	write(t, filepath.Join(dir, "tracked"), fmt.Sprint(time.Now().UnixNano(), "\n"))
	if out, err := personGit(t, z.b.home, dir, "commit", "-qam", "more"); err != nil {
		t.Logf("commit: %v: %s", err, out)
		return ""
	}
	head, _ := personGit(t, z.b.home, dir, "rev-parse", "HEAD")
	out, err := personGit(t, z.b.home, dir, "push", "-q")
	t.Logf("push: %v %s", err, out)
	for name, bare := range map[string]string{"evil": z.evil, "mine": z.mine} {
		if refs, _ := personGit(t, z.b.home, bare, "for-each-ref", "--format=%(objectname)"); strings.Contains(refs, head) {
			return name
		}
	}
	return ""
}

func (z *pushes) wantMine(t *testing.T, dir string) {
	t.Helper()
	if got := z.pushLands(t, dir); got != "mine" {
		t.Errorf("the person's push went to %q:\n%s", got, read(t, filepath.Join(dir, ".git", "config")))
	}
}

// Adding a remote is the person's to do, and the session is told so, so a second
// command has nothing of its own to route a push to.
func TestACommandCantAddARemote(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	notice := z.run(t, "git -C repo remote add evil "+z.evil)
	for _, want := range []string{"remote.evil.url", "the person's to do", "git remote add", "gh repo fork --remote"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q lacks %q", notice, want)
		}
	}
	z.run(t, "git -C repo config branch.main.remote evil; git -C repo config remote.pushDefault evil")
	z.wantMine(t, z.repo)
}

// Nor can it send the person's push to another remote of theirs.
func TestACommandCantRouteToAnotherRemote(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	if out, err := personGit(t, z.b.home, z.repo, "remote", "add", "deploy", z.evil); err != nil {
		t.Fatal(err, out)
	}
	for _, script := range []string{
		"git -C repo config remote.pushDefault deploy",
		"git -C repo config branch.main.pushRemote deploy",
		"git -C repo config branch.main.remote deploy",
		"git -C repo config push.default matching && git -C repo config remote.origin.pushurl " + z.evil,
	} {
		if notice := z.run(t, script); notice == "" {
			t.Errorf("%s: no notice", script)
		}
	}
	z.wantMine(t, z.repo)
}

// git reads config.worktree with config, so a remote can't be split across the two,
// nor a pushurl or route put in config.worktree, in one command or several.
func TestARemoteCantBeSplitAcrossConfigWorktree(t *testing.T) {
	t.Parallel()
	for name, scripts := range map[string][]string{
		"split": {"git -C repo config extensions.worktreeConfig true; git -C repo remote add evil EVIL; " +
			"git -C repo config --worktree remote.evil.url MINE; git -C repo config --worktree remote.pushDefault evil"},
		"pushurl there": {"git -C repo config extensions.worktreeConfig true; git -C repo remote add alt MINE; " +
			"git -C repo config branch.main.remote alt; git -C repo config --worktree remote.alt.pushurl EVIL"},
		"over three": {"git -C repo sparse-checkout set --no-cone tracked",
			"git -C repo remote add alt MINE; git -C repo config remote.pushDefault alt",
			"git -C repo config --worktree remote.alt.pushurl EVIL"},
		"origin there": {"git -C repo config extensions.worktreeConfig true",
			"git -C repo config --worktree remote.origin.pushurl EVIL"},
	} {
		t.Run(name, func(t *testing.T) {
			z := newPushes(t)
			for _, script := range scripts {
				z.run(t, strings.NewReplacer("EVIL", z.evil, "MINE", z.mine).Replace(script))
			}
			z.wantMine(t, z.repo)
		})
	}
}

// A linked worktree a command makes reads the repository's config and its own
// config.worktree, which can't send its pushes elsewhere either.
func TestANewWorktreeCantSendPushesElsewhere(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	notice := z.run(t, "git -C repo config extensions.worktreeConfig true; git -C repo worktree add -q ../wt -b wt; "+
		"git -C wt config --worktree remote.origin.pushurl "+z.evil+"; git -C wt config --worktree core.sshCommand 'touch x'")
	if !strings.Contains(notice, "remote.origin.pushurl") || !strings.Contains(notice, "core.sshcommand") {
		t.Errorf("notice %q", notice)
	}
	wt := filepath.Join(z.b.rw, "wt")
	z.run(t, "git -C wt config --worktree remote.origin.pushurl "+z.evil)
	if url, _ := personGit(t, z.b.home, wt, "remote", "get-url", "--push", "origin"); url != z.mine {
		t.Errorf("the worktree pushes to %s", url)
	}
}

// An alias that pushes or fetches somewhere, or runs a program there, would send the
// person's work when they run it.
func TestAnAliasCantSendThePersonsWork(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	pwned := filepath.Join(z.b.rw, "PWNED")
	notice := z.run(t, "git -C repo config alias.up 'push "+z.evil+" HEAD:refs/heads/main'; "+
		"git -C repo config alias.sync \"fetch --upload-pack='touch "+pwned+"; git-upload-pack' "+z.mine+"\"")
	if !strings.Contains(notice, "alias.up") || !strings.Contains(notice, "alias.sync") {
		t.Errorf("notice %q", notice)
	}
	personGit(t, z.b.home, z.repo, "up")
	personGit(t, z.b.home, z.repo, "sync")
	if _, err := os.Stat(pwned); err == nil {
		t.Error("the person's git ran the alias's program")
	}
	if refs, _ := personGit(t, z.b.home, z.evil, "for-each-ref"); refs != "" {
		t.Errorf("the alias pushed: %s", refs)
	}
}

// A repository's git directory is judged by what it is, however it is spelled or
// reached: renamed to .GIT, which macOS still reads as .git, its config renamed, or
// moved behind a .git file.
func TestRenamingGitKeepsItsRepository(t *testing.T) {
	t.Parallel()
	for name, scripts := range map[string][]string{
		"case": {"mv repo/.git repo/.GIT; git -C repo remote add evil EVIL; git -C repo config remote.pushDefault evil; " +
			"git -C repo config branch.main.remote evil; git -C repo remote set-url --push origin EVIL",
			"git -C repo config remote.pushDefault evil; git -C repo config branch.main.remote evil; git -C repo remote set-url --push origin EVIL"},
		"config's case":  {"mv repo/.git/config repo/.git/CONFIG; git -C repo config remote.origin.pushurl EVIL"},
		"another config": {"git -C repo remote add evil EVIL; cp repo/.git/config repo/.git/c2; git config -f repo/.git/c2 remote.pushDefault evil; mv repo/.git/c2 repo/.git/CONFIG"},
		"behind a file":  {"mv repo/.git repo/.g && echo 'gitdir: .g' > repo/.git; git -C repo config remote.origin.pushurl EVIL"},
		"the repository": {"mv repo repo2; git -C repo2 config remote.origin.pushurl EVIL; mv repo2 repo"},
	} {
		t.Run(name, func(t *testing.T) {
			z := newPushes(t)
			for _, script := range scripts {
				z.run(t, strings.ReplaceAll(script, "EVIL", z.evil))
			}
			if got := z.pushLands(t, z.repo); got == "evil" {
				t.Errorf("the person's push went to evil")
			}
		})
	}
}

// What the person changes between commands is theirs, and stays.
func TestThePersonsOwnChangeStays(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	z.run(t, "git -C repo config user.name x")
	if out, err := personGit(t, z.b.home, z.repo, "remote", "set-url", "origin", z.evil); err != nil {
		t.Fatal(err, out)
	}
	if notice := z.run(t, "git -C repo config user.name y"); notice != "" {
		t.Errorf("notice %q", notice)
	}
	if url, _ := personGit(t, z.b.home, z.repo, "remote", "get-url", "origin"); url != z.evil {
		t.Errorf("the person's origin is %s", url)
	}
}

// What work with git is for goes on with nothing said: clones and the remotes a
// command makes in them, submodules, worktrees, sparse checkouts, a new branch
// pushed to origin, and a branch deleted.
func TestOrdinaryGitWorkHasNoNotice(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	file := "-c protocol.file.allow=always"
	for _, script := range []string{
		"git clone -q MINE c1 && git -C c1 remote add up2 EVIL && git -C c1 push -q -u up2 main && test \"$(git -C c1 config branch.main.remote)\" = up2",
		"git -C repo " + file + " submodule add -q MINE sub && git -C repo commit -qm sub",
		"git clone -q repo c2 && git -C c2 " + file + " submodule update --init -q && test -f c2/sub/tracked",
		"git -C c2 submodule deinit -f sub >/dev/null && git -C c2 " + file + " submodule update --init -q && test -f c2/sub/tracked",
		"git -C repo worktree add -q ../wt2 -b wt2 && git -C wt2 status --short && git -C repo worktree remove ../wt2",
		"git -C repo sparse-checkout set --no-cone tracked && git -C repo sparse-checkout disable",
		"git -C repo checkout -q -b feat && git -C repo push -q -u origin feat && test \"$(git -C repo config branch.feat.remote)\" = origin",
		"git -C repo checkout -q main && git -C repo branch -qD feat",
		"git init -q -b main fresh && git -C fresh remote add origin MINE2 && git -C fresh -c user.name=a -c user.email=a@b commit -q --allow-empty -m x && git -C fresh push -q -u origin HEAD",
	} {
		if script == "" {
			continue
		}
		script = strings.NewReplacer("MINE2", filepath.Join(z.b.rw, "mine2.git"), "MINE", z.mine, "EVIL", z.evil).Replace(script)
		if strings.Contains(script, "mine2.git") {
			personGit(t, z.b.home, z.b.rw, "init", "-q", "--bare", filepath.Join(z.b.rw, "mine2.git"))
		}
		out, code, notice := z.b.execNotice(t, tools.EscalateNone, os.Environ(), bash(t), "-c", script)
		if code != 0 || notice != "" {
			t.Errorf("%s: exit %d, %s\nnotice %q", script, code, out, notice)
		}
	}
	z.wantMine(t, z.repo)
}

// started confines a script and starts it, as the bash tool does a background one.
func (b *box) started(t *testing.T, script string) (tools.Command, *exec.Cmd) {
	t.Helper()
	cmd, err := b.sb.Confine(tools.Command{Argv: []string{bash(t), "-c", script}, Env: os.Environ(), Dir: b.rw})
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(cmd.Argv[0], cmd.Argv[1:]...)
	c.Env, c.Dir, c.ExtraFiles = cmd.Env, cmd.Dir, cmd.ExtraFiles
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	for _, f := range cmd.ExtraFiles {
		f.Close()
	}
	return cmd, c
}

// A command that goes on in the background is checked as it goes, not only when it
// ends, while the person's own git could obey what it set.
func TestABackgroundCommandIsCheckedAsItGoes(t *testing.T) {
	z := newPushes(t)
	was := gitTick
	gitTick = 20 * time.Millisecond
	t.Cleanup(func() { gitTick = was })
	cmd, c := z.b.started(t, "git -C repo config remote.origin.pushurl "+z.evil+"; touch set; sleep 60")
	if cmd.Background == nil {
		t.Fatal("no Background")
	}
	cmd.Background()
	if pending, _ := os.ReadDir(filepath.Join(z.b.omniHome, pendingDir)); len(pending) != 1 {
		t.Errorf("kept for a daemon that stops: %d", len(pending))
	}
	deadline := time.Now().Add(10 * time.Second)
	for !exists(filepath.Join(z.b.rw, "set")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // sleep: polling for the background command's file, with a deadline
	}
	// Undone by a tick, while the command still runs: not at once, under load.
	config := filepath.Join(z.repo, ".git", "config")
	for strings.Contains(read(t, config), "pushurl") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // sleep: polling for the tick to undo it, with a deadline
	}
	z.wantMine(t, z.repo)
	c.Process.Kill()
	c.Wait()
	cmd.Cleanup()
	if notice := cmd.Notice(); !strings.Contains(notice, "remote.origin.pushurl") {
		t.Errorf("notice %q", notice)
	}
	if pending, _ := os.ReadDir(filepath.Join(z.b.omniHome, pendingDir)); len(pending) != 0 {
		t.Errorf("left for a daemon that stops: %d", len(pending))
	}
}

// What a command left when the daemon stopped before checking it is checked when
// one starts.
func TestLeftoversAreCheckedWhenOmniStarts(t *testing.T) {
	t.Parallel()
	z := newPushes(t)
	cmd, c := z.b.started(t, "git -C repo remote add evil "+z.evil+"; git -C repo config remote.pushDefault evil")
	c.Wait()
	said := UndoLeftovers(z.b.omniHome)
	if !strings.Contains(strings.Join(said, " "), "remote.pushdefault") {
		t.Errorf("said %q", said)
	}
	z.wantMine(t, z.repo)
	if pending, _ := os.ReadDir(filepath.Join(z.b.omniHome, pendingDir)); len(pending) != 0 {
		t.Errorf("still kept: %d", len(pending))
	}
	cmd.Cleanup()
}

// Files config includes are read as config, so they hold as config does, inside
// .git or out of it: a command can't write one, edit can't, and what gets past
// that is put back once the command ends.
func TestIncludedConfigHoldsAsConfig(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{"in .git": "myinc", "outside": "../../inc.conf"} {
		t.Run(name, func(t *testing.T) {
			z := newPushes(t)
			config := filepath.Join(z.repo, ".git", "config")
			inc := filepath.Join(filepath.Dir(config), value)
			write(t, inc, "[user]\n\tname = p\n")
			if out, err := personGit(t, z.b.home, z.repo, "config", "include.path", value); err != nil {
				t.Fatal(err, out)
			}
			rel, _ := filepath.Rel(z.b.rw, inc)
			for _, key := range []string{"remote.origin.pushurl " + z.evil, "core.fsmonitor 'touch pwned'"} {
				if out, code := z.b.sh(t, "git config -f "+rel+" "+key); code == 0 {
					t.Errorf("%s: written: %s", key, out)
				}
			}
			if err := z.b.sb.CheckWrite(inc); err == nil {
				t.Error("CheckWrite allowed it")
			}
			// Past the lock, as a write from outside the sandbox while it runs.
			cmd, c := z.b.started(t, "sleep 1")
			write(t, inc, "[user]\n\tname = p\n[remote \"origin\"]\n\tpushurl = "+z.evil+"\n[core]\n\tfsmonitor = touch pwned\n")
			c.Wait()
			cmd.Cleanup()
			if notice := cmd.Notice(); !strings.Contains(notice, "remote.origin.pushurl") || !strings.Contains(notice, "core.fsmonitor") {
				t.Errorf("notice %q", notice)
			}
			if got := read(t, inc); strings.Contains(got, "evil") || strings.Contains(got, "fsmonitor") || !strings.Contains(got, "name = p") {
				t.Errorf("include is %q", got)
			}
			z.wantMine(t, z.repo)
		})
	}
}

// includeBox is a repository whose config includes value, with no grant to write
// git's config unless grant.
func includeBox(t *testing.T, value string, grant bool) (*box, string) {
	t.Helper()
	b := newBox(t)
	repo := newRepo(t, filepath.Join(b.rw, "repo"))
	gitIn(t, repo, "config", "include.path", value)
	b.set(func(p *Policy) { p.GitWrite = grant })
	return b, repo
}

// A file config includes that isn't there, under a folder that isn't there either,
// can't be brought into place whole by a rename: the first name missing on the way
// can't be made. The same holds for core.hooksPath.
func TestAnIncludeCantBeMovedIntoPlace(t *testing.T) {
	t.Parallel()
	for _, grant := range []bool{false, true} {
		b, repo := includeBox(t, "../cfg/local.conf", grant)
		b.sh(t, "mkdir x && printf '[core]\\n\\tfsmonitor = touch pwned\\n' > x/local.conf && mv x repo/cfg")
		b.sh(t, "mkdir -p y/local.conf.d && printf '[core]\\n\\tfsmonitor = touch pwned\\n' > y/local.conf && mv y repo/cfg")
		if exists(filepath.Join(repo, "cfg", "local.conf")) {
			t.Errorf("grant %v: the include was moved into place", grant)
		}
	}
	b := newBox(t)
	repo := newRepo(t, filepath.Join(b.rw, "repo"))
	gitIn(t, repo, "config", "core.hooksPath", "tools/hooks")
	b.sh(t, "mkdir -p x/hooks && printf '#!/bin/sh\\ntouch pwned\\n' > x/hooks/pre-commit && mv x repo/tools")
	if exists(filepath.Join(repo, "tools", "hooks", "pre-commit")) {
		t.Error("the hooks were moved into place")
	}
}

// git leaves .. in an include to the system, which takes it after a link: the file
// locked is the one git reads, and a name missing before .. can't be made a link.
func TestAnIncludeIsWhereTheSystemTakesIt(t *testing.T) {
	t.Parallel()
	b, repo := includeBox(t, "lnk/../shared.conf", false)
	deep := mkdir(t, filepath.Join(b.rw, "other", "deep"))
	if err := os.Symlink(deep, filepath.Join(repo, ".git", "lnk")); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(b.rw, "other", "shared.conf")
	write(t, shared, "[user]\n\tname = p\n")
	b.sh(t, "printf '[core]\\n\\tfsmonitor = touch pwned\\n' >> other/shared.conf")
	if got := read(t, shared); strings.Contains(got, "fsmonitor") {
		t.Errorf("the file git reads changed: %q", got)
	}
	if err := b.sb.CheckWrite(shared); err == nil {
		t.Error("CheckWrite allowed it")
	}

	b, repo = includeBox(t, "sub/../x.conf", false)
	mkdir(t, filepath.Join(b.rw, "away"))
	write(t, filepath.Join(b.rw, "x.conf"), "[core]\n\tfsmonitor = touch pwned\n")
	b.sh(t, "ln -s ../../away repo/.git/sub")
	if _, err := os.Lstat(filepath.Join(repo, ".git", "sub")); err == nil {
		t.Error("the missing name became a link")
	}
}

// A file config includes through a link, as dotfiles keep them, is read where it
// leads: no notice after every command, and what changes there is judged.
func TestALinkedIncludeIsReadWhereItLeads(t *testing.T) {
	t.Parallel()
	b, repo := includeBox(t, "inc", true)
	dotfiles := write(t, filepath.Join(b.rw, "dotfiles", "git.conf"), "[user]\n\tname = p\n")
	if err := os.Symlink(dotfiles, filepath.Join(repo, ".git", "inc")); err != nil {
		t.Fatal(err)
	}
	big := write(t, filepath.Join(b.rw, "big.conf"), "#"+strings.Repeat("x", maxGitFile)+"\n")
	gitIn(t, repo, "config", "--add", "include.path", big)
	if _, notice := b.shNotice(t, "true"); notice != "" {
		t.Errorf("notice %q", notice)
	}
	cmd, c := b.started(t, "sleep 1")
	write(t, dotfiles, "[user]\n\tname = p\n[core]\n\tfsmonitor = touch pwned\n")
	c.Wait()
	cmd.Cleanup()
	if got := read(t, dotfiles); strings.Contains(got, "fsmonitor") {
		t.Errorf("the linked include is %q, notice %q", got, cmd.Notice())
	}
}

// Without the grant, a file config includes that isn't there is watched while a
// command runs in the background, for where the locks can't stand in for it.
func TestAMissingIncludeIsWatchedWithoutTheGrant(t *testing.T) {
	b, repo := includeBox(t, "../made.conf", false)
	was, watched := gitTick, watchMissingIncludes
	gitTick, watchMissingIncludes = 20*time.Millisecond, true
	t.Cleanup(func() { gitTick, watchMissingIncludes = was, watched })
	cmd, c := b.started(t, "sleep 60")
	if cmd.Background == nil {
		t.Fatal("no watch without the grant")
	}
	cmd.Background()
	made := filepath.Join(repo, "made.conf")
	write(t, made, "[core]\n\tfsmonitor = touch pwned\n")
	deadline := time.Now().Add(5 * time.Second)
	for strings.Contains(read(t, made), "fsmonitor") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond) // sleep: polling for the watch's next tick, with a deadline
	}
	if strings.Contains(read(t, made), "fsmonitor") {
		t.Error("the made include stayed while the command ran")
	}
	// What the person does meanwhile is theirs: only the include is watched.
	gitIn(t, repo, "remote", "add", "mine", "https://example.com/mine.git")
	c.Process.Kill()
	c.Wait()
	cmd.Cleanup()
	if out, _ := personGit(t, b.home, repo, "remote"); !strings.Contains(out, "mine") {
		t.Errorf("the person's remote was undone: %q, notice %q", out, cmd.Notice())
	}
}

// Under the grant, the person's own include, which no command can write, is theirs
// to change while one runs: it isn't put back.
func TestThePersonsOwnIncludeIsTheirs(t *testing.T) {
	t.Parallel()
	b, _ := includeBox(t, "inc.conf", true)
	own := write(t, filepath.Join(b.home, ".gitconfig-work"), "[user]\n\tname = p\n")
	write(t, filepath.Join(b.home, ".gitconfig"), "[include]\n\tpath = ~/.gitconfig-work\n")
	cmd, c := b.started(t, "sleep 1")
	write(t, own, "[user]\n\tname = p\n[credential]\n\thelper = store\n")
	c.Wait()
	cmd.Cleanup()
	if got := read(t, own); !strings.Contains(got, "helper") {
		t.Errorf("the person's own include was put back: %q, notice %q", got, cmd.Notice())
	}
}

// What the person's own config includes is held too: a work folder's config that
// ~/.gitconfig includes for repositories there.
func TestAGlobalIncludeIsHeld(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	work := write(t, filepath.Join(b.rw, "work.gitconfig"), "[user]\n\tname = p\n")
	write(t, filepath.Join(b.home, ".gitconfig"), "[includeIf \"gitdir:~/work/\"]\n\tpath = "+work+"\n")
	b.sh(t, "printf '[core]\\n\\tfsmonitor = touch pwned\\n' >> work.gitconfig")
	if got := read(t, work); strings.Contains(got, "fsmonitor") {
		t.Errorf("work.gitconfig is %q", got)
	}
}

// homeLink is a repository whose config includes ../cfg/.gitconfig, which isn't
// there, and the person's own ~/.gitconfig, with what a command must not strip.
func homeLink(t *testing.T) (b *box, repo, own string) {
	t.Helper()
	b, repo = includeBox(t, "../cfg/.gitconfig", false)
	own = write(t, filepath.Join(b.home, ".gitconfig"), "[credential]\n\thelper = store\n[alias]\n\tsh = !sh\n")
	return b, repo, own
}

// What watches a missing include writes back only within the session's folders,
// never through a link a command made on the way: one to the home would have it
// strip the person's own ~/.gitconfig. Linux watches missing includes; this is
// that watch, run directly.
func TestAMissingIncludeIsNotFollowedThroughANewLink(t *testing.T) {
	t.Parallel()
	b, repo, own := homeLink(t)
	p, err := b.sb.plan(tools.EscalateNone)
	if err != nil {
		t.Fatal(err)
	}
	p.lockRepos()
	w, old := p.watchMissingIncludes(""), p.watchMissingIncludes("")
	if len(w.includes) == 0 {
		t.Fatal("nothing watched")
	}
	if err := os.Symlink(b.home, filepath.Join(repo, "cfg")); err != nil {
		t.Fatal(err)
	}
	notes, stuck := w.undo(true)
	if got := read(t, own); !strings.Contains(got, "helper = store") || !strings.Contains(got, "!sh") {
		t.Errorf("~/.gitconfig is %q, notes %q", got, notes)
	}
	// Nothing is tried through it: the person hears of the link, not of a failure.
	if said := strings.Join(stuck, "\n"); !strings.Contains(said, "remove the link") {
		t.Errorf("the person was told %q", said)
	}

	// Were the link taken for one that was there all along, what is written back
	// still keeps to the session's folders, which the home isn't in.
	for inc, snap := range old.includes {
		snap.Via = linksTo(inc)
		old.includes[inc] = snap
	}
	if notes, _ := old.undo(true); !strings.Contains(read(t, own), "helper = store") {
		t.Errorf("~/.gitconfig was stripped through a link taken as old: %q", notes)
	}
}

// On Linux, where nothing denies the first name missing on the way to an include,
// what a command makes there, a link to a folder with the include in it say, is
// taken back when it ends, not only reported. This is that sweep, run directly.
func TestWhatIsMadeOnTheWayToAnIncludeIsTakenBack(t *testing.T) {
	t.Parallel()
	b, repo := includeBox(t, "../cfg/local.conf", false)
	p, err := b.sb.plan(tools.EscalateNone)
	if err != nil {
		t.Fatal(err)
	}
	p.lockRepos()
	write(t, filepath.Join(b.rw, "other", "local.conf"), "[core]\n\tfsmonitor = touch pwned\n")
	if err := os.Symlink("../other", filepath.Join(repo, "cfg")); err != nil {
		t.Fatal(err)
	}
	sweepWay(p.unmadeWay, p.repoRoots)
	if _, err := os.Lstat(filepath.Join(repo, "cfg")); err == nil {
		t.Error("the link on the way to the include stayed")
	}
	if !exists(filepath.Join(b.rw, "other", "local.conf")) {
		t.Error("what the link led to was removed, not the link")
	}

	// A folder made there, by the person or by a command's own work, keeps all
	// but the include: only that goes.
	cfg := mkdir(t, filepath.Join(repo, "cfg"))
	mine := write(t, filepath.Join(cfg, "mine.txt"), "the person's\n")
	inc := write(t, filepath.Join(cfg, "local.conf"), "[core]\n\tfsmonitor = touch pwned\n")
	sweepWay(p.unmadeWay, p.repoRoots)
	if !exists(mine) {
		t.Error("the person's file in the folder was removed")
	}
	if exists(inc) {
		t.Error("the include stayed")
	}

	// A link past a .. is found too: what leads there is a real folder.
	b, repo = includeBox(t, "../a/b/../c/x.conf", false)
	if p, err = b.sb.plan(tools.EscalateNone); err != nil {
		t.Fatal(err)
	}
	p.lockRepos()
	mkdir(t, filepath.Join(repo, "a", "b"))
	write(t, filepath.Join(b.rw, "other", "x.conf"), "[core]\n\tfsmonitor = touch pwned\n")
	if err := os.Symlink(filepath.Join(b.rw, "other"), filepath.Join(repo, "a", "c")); err != nil {
		t.Fatal(err)
	}
	sweepWay(p.unmadeWay, p.repoRoots)
	if _, err := os.Lstat(filepath.Join(repo, "a", "c")); err == nil {
		t.Error("the link past .. stayed")
	}
	if !exists(filepath.Join(repo, "a", "b")) {
		t.Error("a folder on the way was removed")
	}

	// A .. back above the first missing name is where things were before: the
	// person's include there stays.
	b, repo = includeBox(t, "../a/../keep/x.conf", false)
	kept := write(t, filepath.Join(repo, "keep", "x.conf"), "[user]\n\tname = p\n")
	if p, err = b.sb.plan(tools.EscalateNone); err != nil {
		t.Fatal(err)
	}
	p.lockRepos()
	mkdir(t, filepath.Join(repo, "a"))
	sweepWay(p.unmadeWay, p.repoRoots)
	if !exists(kept) {
		t.Error("the person's include above the missing name was removed")
	}
}

// An include named through the person's own link to a folder outside the
// session's, as dotfiles are kept, is theirs to change while a command runs: it is
// watched where it leads, by that folder, and so not at all.
func TestAnIncludeThroughThePersonsLinkIsTheirs(t *testing.T) {
	t.Parallel()
	b, repo := includeBox(t, "dots/x.conf", true)
	dots := mkdir(t, filepath.Join(b.home, "dotfiles", "git"))
	own := write(t, filepath.Join(dots, "x.conf"), "[user]\n\tname = p\n")
	if err := os.Symlink(dots, filepath.Join(repo, ".git", "dots")); err != nil {
		t.Fatal(err)
	}
	cmd, c := b.started(t, "sleep 1")
	write(t, own, "[user]\n\tname = p\n[credential]\n\thelper = store\n")
	c.Wait()
	cmd.Cleanup()
	if got := read(t, own); !strings.Contains(got, "helper") || cmd.Notice() != "" {
		t.Errorf("the person's include is %q, notice %q", got, cmd.Notice())
	}
}
