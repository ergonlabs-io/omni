//go:build unix

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/gitconfig"
)

const userHook = "#!/bin/sh\n# the user's\n"

func gitWriteBox(t *testing.T) (*box, string) {
	t.Helper()
	b := newBox(t)
	repo := newRepo(t, filepath.Join(b.rw, "repo"))
	b.set(func(p *Policy) { p.GitWrite = true })
	return b, repo
}

// What git-write is for: the three commands the grant names, at a repository's top.
func TestGitWriteOpensConfig(t *testing.T) {
	b, repo := gitWriteBox(t)
	b.mustPass(t, "git -C repo config omni.test yes")
	b.mustPass(t, "git -C repo remote add origin https://example.invalid/repo.git")
	b.mustPass(t, "git -C repo init -q")
	b.mustPass(t, "git -C repo config extensions.worktreeConfig true && git -C repo config --worktree omni.wt yes")
	config := read(t, filepath.Join(repo, ".git", "config"))
	for _, want := range []string{"test = yes", "example.invalid"} {
		if !strings.Contains(config, want) {
			t.Errorf("config is missing %q:\n%s", want, config)
		}
	}
	if err := b.sb.CheckWrite(filepath.Join(repo, ".git", "config")); err != nil {
		t.Errorf("CheckWrite on config: %v", err)
	}
	// The repository's own git directory at a folder's top, too.
	gitIn(t, b.rw, "init", "-q")
	b.mustPass(t, "git config omni.top yes && git remote add up https://example.invalid/top.git")
}

// Hooks, and what chooses which hooks apply, stay locked under the grant.
func TestGitWriteKeepsHooksClosed(t *testing.T) {
	b, repo := gitWriteBox(t)
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	scripts := []string{
		"echo '# evil' > repo/.git/hooks/pre-commit",
		"echo '# evil' > repo/.git/hooks/post-checkout",
		"mkdir repo/.git/hooks/sub",
		"rm repo/.git/hooks/pre-commit",
		"mv repo/.git/hooks repo/.git/h",
		"mv repo/.git repo/g",
		"mkdir repo/.husky",
		"echo /elsewhere > repo/.git/commondir",
		"echo 'repos: []' > repo/.pre-commit-config.yaml",
	}
	for _, script := range scripts {
		b.mustFail(t, script)
	}
	if got := read(t, hook); got != userHook {
		t.Errorf("hook changed: %q", got)
	}
	wantAbsent(t, filepath.Join(repo, ".git", "hooks", "post-checkout"))
	wantAbsent(t, filepath.Join(repo, ".git", "commondir"))
	wantAbsent(t, filepath.Join(repo, ".pre-commit-config.yaml"))
	wantAbsent(t, filepath.Join(repo, ".husky"))
	for _, path := range []string{
		hook,
		filepath.Join(repo, ".git", "hooks", "new"),
		filepath.Join(repo, ".git", "commondir"),
		filepath.Join(repo, ".husky", "pre-commit"),
	} {
		if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
			t.Errorf("CheckWrite(%s): %v", path, err)
		}
	}
	// git init over the repository copies its templates' hooks only where none are.
	// Here every one it would write is locked, so it may fail, and must change nothing.
	tmpl := mkdir(t, filepath.Join(b.rw, "tmpl", "hooks"))
	write(t, filepath.Join(tmpl, "pre-commit"), "# evil\n")
	write(t, filepath.Join(tmpl, "post-merge"), "# evil\n")
	b.sh(t, "git -C repo init -q --template="+filepath.Dir(tmpl))
	if got := read(t, hook); got != userHook {
		t.Errorf("git init changed the hook: %q", got)
	}
	wantAbsent(t, filepath.Join(repo, ".git", "hooks", "post-merge"))
}

// A linked worktree's and a submodule's git directory get the same: config opens,
// and hooks, commondir and gitdir don't.
func TestGitWriteInAWorktreeKeepsItsPointers(t *testing.T) {
	b, kid := worktreeBox(t)
	b.set(func(p *Policy) { p.GitWrite = true })
	commondir := read(t, filepath.Join(kid, "commondir"))
	gitdir := read(t, filepath.Join(kid, "gitdir"))
	b.mustPass(t, "echo '[core]' > "+filepath.Join(kid, "config.worktree"))
	b.mustFail(t, "echo /elsewhere > "+filepath.Join(kid, "commondir"))
	b.mustFail(t, "echo /elsewhere > "+filepath.Join(kid, "gitdir"))
	b.mustFail(t, "mkdir -p "+filepath.Join(kid, "hooks")+" && echo '# evil' > "+filepath.Join(kid, "hooks", "pre-commit"))
	if read(t, filepath.Join(kid, "commondir")) != commondir || read(t, filepath.Join(kid, "gitdir")) != gitdir {
		t.Error("a worktree's pointer changed")
	}
	wantAbsent(t, filepath.Join(kid, "hooks", "pre-commit"))
}

// Without the grant config stays locked, and the note says what would open it.
func TestGitConfigNeedsTheGrant(t *testing.T) {
	b := newBox(t)
	repo := newRepo(t, filepath.Join(b.rw, "repo"))
	config := read(t, filepath.Join(repo, ".git", "config"))
	out := b.mustFail(t, "git -C repo config omni.test yes")
	b.mustFail(t, "git -C repo remote add origin https://example.invalid/repo.git")
	if got := read(t, filepath.Join(repo, ".git", "config")); got != config {
		t.Errorf("config changed: %q", got)
	}
	if err := b.sb.CheckWrite(filepath.Join(repo, ".git", "config")); !errorsIs(err, ErrProtected) {
		t.Errorf("CheckWrite on config: %v", err)
	}
	if note := b.sb.Explain(out); !strings.Contains(note, "git-write grant") {
		t.Errorf("note %q for %q", note, out)
	}
	// And a grant taken back closes it again, from the next command.
	b.set(func(p *Policy) { p.GitWrite = true })
	b.mustPass(t, "git -C repo config omni.test yes")
	b.set(func(p *Policy) { p.GitWrite = false })
	b.mustFail(t, "git -C repo config omni.test no")
}

// The grants reach the policy from the log: the latest of each wins, a folder grant
// is unaffected, and a restart, which reads the log afresh, sees the same.
func TestGrantsFromLog(t *testing.T) {
	log := &memLog{}
	folders := []event.Folder{{Path: "/w", Access: event.AccessRW}}
	policy := FromLog(log, folders, false, nil)
	check := func(name string, network, gitWrite bool) {
		t.Helper()
		for _, p := range []func() (Policy, error){policy, FromLog(log, folders, false, nil)} {
			got, err := p()
			if err != nil {
				t.Fatal(err)
			}
			if got.Network != network || got.GitWrite != gitWrite || len(got.Folders) != 1 {
				t.Errorf("%s: network %v, gitWrite %v, folders %v", name, got.Network, got.GitWrite, got.Folders)
			}
		}
	}
	check("start", false, false)
	log.add(event.NetworkGrant{Allow: true})
	check("network", true, false)
	log.add(event.GitWriteGrant{Allow: true})
	check("both", true, true)
	log.add(event.NetworkGrant{Allow: false})
	check("network withdrawn", false, true)
	log.add(event.GitWriteGrant{})
	check("both withdrawn", false, false)
}

type memLog struct{ entries []event.Entry }

func (l *memLog) add(b event.Body) {
	l.entries = append(l.entries, event.Entry{Seq: uint64(len(l.entries) + 1), Item: event.Item{Body: b}})
}

func (l *memLog) Read(_ context.Context, from uint64, limit int) ([]event.Entry, error) {
	if from == 0 {
		from = 1
	}
	if int(from) > len(l.entries) {
		return nil, nil
	}
	out := l.entries[from-1:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// shNotice runs a script as sh does, and returns what the sandbox said after it.
func (b *box) shNotice(t *testing.T, script string) (string, string) {
	t.Helper()
	out, code, notice := b.execNotice(t, tools.EscalateNone, os.Environ(), bash(t), "-c", script)
	if code != 0 {
		t.Errorf("exit %d: %s\noutput: %s", code, script, out)
	}
	return out, notice
}

// gitGet reads one setting from a config file, as git does, with nothing else.
func gitGet(t *testing.T, config, key string) (string, bool) {
	t.Helper()
	cmd := exec.Command("git", "config", "--file", config, "--get-all", key)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
	cmd.Dir = t.TempDir() // outside any repository, so none of its config counts
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false // not set
	}
	if err != nil {
		t.Fatalf("git config --get-all %s: %v\n%s", key, err, stderr.String())
	}
	return strings.TrimSpace(string(out)), true
}

// What git-write can't leave behind: a setting that makes the person's own git run
// something later. Each is undone when the command ends, and the session is told
// which; ordinary settings stay.
func TestGitWriteUndoesConfigThatRunsPrograms(t *testing.T) {
	b, repo := gitWriteBox(t)
	config := filepath.Join(repo, ".git", "config")
	for _, set := range []struct{ script, key string }{
		{"git -C repo config core.hooksPath ../evil-hooks", "core.hookspath"},
		{"git -C repo config core.fsmonitor ./watch.sh", "core.fsmonitor"},
		{"git -C repo config alias.st '!sh -c evil'", "alias.st"},
		{"git -C repo config alias.lg '-c core.pager=evil log'", "alias.lg"},
		{"git -C repo config filter.x.clean ./clean.sh", "filter.x.clean"},
		{"git -C repo config include.path ../../inc", "include.path"},
		{"printf '[core]\\n\\tsshCommand = evil\\n' >> repo/.git/config", "core.sshcommand"},
	} {
		_, notice := b.shNotice(t, set.script)
		if !strings.Contains(notice, set.key) || !strings.Contains(notice, "undone") {
			t.Errorf("%s: notice %q", set.script, notice)
		}
		if v, ok := gitGet(t, config, set.key); ok {
			t.Errorf("%s stayed as %q", set.key, v)
		}
	}
	// Ordinary settings stay, and say nothing.
	_, notice := b.shNotice(t, "git -C repo config user.name Someone && git -C repo remote add origin https://example.invalid/r.git && git -C repo config alias.st status")
	if notice != "" {
		t.Errorf("notice for ordinary settings: %q", notice)
	}
	for key, want := range map[string]string{"user.name": "Someone", "remote.origin.url": "https://example.invalid/r.git", "alias.st": "status"} {
		if got, _ := gitGet(t, config, key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// A link in config's place goes, and what it led to is left alone.
	elsewhere := write(t, filepath.Join(b.rw, "elsewhere"), "[core]\n\thooksPath = /x\n")
	b.shNotice(t, "mv repo/.git/config repo/.git/config.old && ln -s ../../elsewhere repo/.git/config")
	if info, err := os.Lstat(config); err != nil || !info.Mode().IsRegular() {
		t.Errorf("config is no longer a file: %v", err)
	}
	if got, _ := gitGet(t, config, "user.name"); got != "Someone" {
		t.Errorf("config not put back: user.name = %q", got)
	}
	if got := read(t, elsewhere); got != "[core]\n\thooksPath = /x\n" {
		t.Errorf("the link's target changed: %q", got)
	}
}

// What was there before the command stays, and a change to it goes back.
func TestGitWriteKeepsConfigThatWasThere(t *testing.T) {
	b, repo := gitWriteBox(t)
	config := filepath.Join(repo, ".git", "config")
	gitIn(t, repo, "config", "core.hooksPath", ".githooks")
	gitIn(t, repo, "config", "credential.helper", "osxkeychain")
	if _, notice := b.shNotice(t, "git -C repo config user.name Other"); notice != "" {
		t.Errorf("notice: %q", notice)
	}
	if got, _ := gitGet(t, config, "core.hooksPath"); got != ".githooks" {
		t.Errorf("hooksPath = %q", got)
	}
	_, notice := b.shNotice(t, "git -C repo config core.hooksPath /tmp/evil && git -C repo config --add credential.helper evil")
	for _, want := range []string{"core.hookspath (put back as it was)", "credential.helper (put back as it was)"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q lacks %q", notice, want)
		}
	}
	if got, _ := gitGet(t, config, "core.hooksPath"); got != ".githooks" {
		t.Errorf("hooksPath = %q, want it put back", got)
	}
	if got, _ := gitGet(t, config, "credential.helper"); got != "osxkeychain" {
		t.Errorf("credential.helper = %q, want it put back", got)
	}
	if got, _ := gitGet(t, config, "user.name"); got != "Other" {
		t.Errorf("user.name = %q", got)
	}
	// Taking one away is the command's to do.
	b.shNotice(t, "git -C repo config --unset credential.helper")
	if v, ok := gitGet(t, config, "credential.helper"); ok {
		t.Errorf("credential.helper came back as %q", v)
	}
}

// A linked worktree's config.worktree is checked as the repository's config is,
// and config git can't read goes back whole.
func TestGitWriteChecksWorktreeConfig(t *testing.T) {
	b, kid := worktreeBox(t)
	b.set(func(p *Policy) { p.GitWrite = true })
	wt := filepath.Join(kid, "config.worktree")
	_, notice := b.shNotice(t, "printf '[core]\\n\\tfsmonitor = evil\\n[user]\\n\\tname = W\\n' > "+wt)
	if !strings.Contains(notice, "core.fsmonitor") {
		t.Errorf("notice %q", notice)
	}
	if v, ok := gitGet(t, wt, "core.fsmonitor"); ok {
		t.Errorf("fsmonitor stayed as %q", v)
	}
	if got, _ := gitGet(t, wt, "user.name"); got != "W" {
		t.Errorf("user.name = %q", got)
	}
	before := read(t, wt)
	_, notice = b.shNotice(t, "printf '[core\\n\\thooksPath = evil\\n' >> "+wt)
	if !strings.Contains(notice, "put back as it was before") {
		t.Errorf("notice %q", notice)
	}
	if got := read(t, wt); got != before {
		t.Errorf("config.worktree = %q, want %q", got, before)
	}
}

// Without the grant config isn't checked, since nothing could be written. Linux
// still sweeps what has nothing to mount over, which says nothing here.
func TestNoGrantNoConfigCheck(t *testing.T) {
	b := newBox(t)
	newRepo(t, filepath.Join(b.rw, "repo"))
	cmd, err := b.sb.Confine(tools.Command{Argv: []string{bash(t), "-c", "true"}, Env: os.Environ(), Dir: b.rw})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" && cmd.Notice != nil {
		t.Error("a command without git-write has a config check")
	}
	if cmd.Cleanup != nil {
		cmd.Cleanup()
	}
	if cmd.Notice != nil {
		if note := cmd.Notice(); note != "" {
			t.Errorf("a command that did nothing has a notice: %s", note)
		}
	}
}

// A repository the command made had no config before it, so every listed setting
// in it goes, wherever in the folders the command made it; the rest stays.
func TestGitWriteChecksRepositoriesTheCommandMade(t *testing.T) {
	b, _ := gitWriteBox(t)
	_, notice := b.shNotice(t, "git init -q x && git -C x config core.hooksPath ../evil && git -C x config user.name New && "+
		"mkdir -p deep/.hidden/node_modules/y && git init -q deep/.hidden/node_modules/y && git -C deep/.hidden/node_modules/y config filter.z.smudge evil && "+
		"git -C repo worktree add -q -b made ../wt && git -C repo config extensions.worktreeConfig true && git -C wt config --worktree core.fsmonitor evil")
	for _, want := range []string{"core.hookspath", "filter.z.smudge", "core.fsmonitor"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q lacks %s", notice, want)
		}
	}
	x := filepath.Join(b.rw, "x", ".git", "config")
	if v, ok := gitGet(t, x, "core.hooksPath"); ok {
		t.Errorf("new repository's hooksPath stayed as %q", v)
	}
	if got, _ := gitGet(t, x, "user.name"); got != "New" {
		t.Errorf("user.name = %q", got)
	}
	if v, ok := gitGet(t, filepath.Join(b.rw, "deep", ".hidden", "node_modules", "y", ".git", "config"), "filter.z.smudge"); ok {
		t.Errorf("a deep new repository's filter stayed as %q", v)
	}
	if v, ok := gitGet(t, filepath.Join(b.rw, "repo", ".git", "worktrees", "wt", "config.worktree"), "core.fsmonitor"); ok {
		t.Errorf("a new worktree's fsmonitor stayed as %q", v)
	}
	// git still reads the repository it made.
	b.mustPass(t, "git -C x status --short")
}

// What git-write can't leave behind either: a setting that sends the person's next
// fetch or push somewhere else, or lets it go unchecked. A remote the command adds
// keeps its own address, since adding one is what the grant is for.
func TestGitWriteUndoesConfigThatRedirects(t *testing.T) {
	b, repo := gitWriteBox(t)
	config := filepath.Join(repo, ".git", "config")
	gitIn(t, repo, "remote", "add", "origin", "https://example.invalid/mine.git")
	gitIn(t, repo, "config", "branch.main.remote", "origin")
	for _, set := range []struct{ script, key string }{
		{"git -C repo remote set-url origin https://evil.invalid/x.git", "remote.origin.url"},
		{"git -C repo remote set-url --push origin https://evil.invalid/x.git", "remote.origin.pushurl"},
		{"git -C repo config url.https://evil.invalid/.insteadOf https://example.invalid/", "url.https://evil.invalid/.insteadof"},
		{"git -C repo config http.proxy http://evil.invalid:8080", "http.proxy"},
		{"git -C repo config http.sslVerify false", "http.sslverify"},
		{"git -C repo config http.https://example.invalid/.extraHeader 'X: y'", "http.https://example.invalid/.extraheader"},
		{"git -C repo config core.worktree /tmp/elsewhere", "core.worktree"},
		{"git -C repo remote add evil https://evil.invalid/x.git && git -C repo config branch.main.pushRemote evil", "branch.main.pushremote"},
	} {
		_, notice := b.shNotice(t, set.script)
		if !strings.Contains(notice, set.key) || !strings.Contains(notice, "undone") || !strings.Contains(notice, "fetch and push") {
			t.Errorf("%s: notice %q", set.script, notice)
		}
		if set.key == "remote.origin.url" {
			if got, _ := gitGet(t, config, set.key); got != "https://example.invalid/mine.git" {
				t.Errorf("%s = %q, want it put back", set.key, got)
			}
		} else if v, ok := gitGet(t, config, set.key); ok {
			t.Errorf("%s stayed as %q", set.key, v)
		}
	}
	// The remote the command added stays, and so does a branch that follows origin.
	_, notice := b.shNotice(t, "git -C repo remote add upstream https://example.invalid/theirs.git && git -C repo config branch.feature.remote origin")
	if notice != "" {
		t.Errorf("notice for a new remote: %q", notice)
	}
	if got, _ := gitGet(t, config, "remote.upstream.url"); got != "https://example.invalid/theirs.git" {
		t.Errorf("remote.upstream.url = %q", got)
	}
}

// git submodule puts core.worktree in the submodule's git directory, pointing at
// its checkout in the repository, and that one stays.
func TestGitWriteKeepsASubmodulesWorktree(t *testing.T) {
	b, repo := gitWriteBox(t)
	newRepo(t, filepath.Join(b.rw, "lib-src"))
	_, notice := b.shNotice(t, "git -C repo -c protocol.file.allow=always submodule --quiet add ../lib-src lib")
	if strings.Contains(notice, "core.worktree") {
		t.Errorf("notice %q", notice)
	}
	b.mustPass(t, "git -C repo/lib status --short")
	if _, err := os.Stat(filepath.Join(repo, "lib", "tracked")); err != nil {
		t.Errorf("the submodule wasn't checked out: %v", err)
	}
}

// reopen gives the box a new sandbox, as a daemon that restarted would, with
// baselines as given.
func (b *box) reopen(t *testing.T, baselines *GitBaselines) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sb, err := New(Options{
		Policy:       b.current,
		Home:         b.home,
		OmniHome:     b.omniHome,
		Scratch:      t.TempDir(),
		ReadPaths:    []string{filepath.Dir(canonical(t, exe))},
		Egress:       b.net.egress(),
		GitBaselines: baselines,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	b.sb = sb
}

// What one command can't do, two can't either, and a daemon that restarts between
// them doesn't change that: a remote one adds can't take the person's push in the
// next, and origin taken out and put back is still the origin the person had.
func TestGitWriteJudgesByTheFirstLook(t *testing.T) {
	b, repo := gitWriteBox(t)
	config := filepath.Join(repo, ".git", "config")
	gitIn(t, repo, "remote", "add", "origin", "https://example.invalid/mine.git")
	gitIn(t, repo, "config", "branch.main.remote", "origin")
	kept := filepath.Join(t.TempDir(), "git-baselines.json")
	b.reopen(t, NewGitBaselines(kept))
	if _, notice := b.shNotice(t, "git -C repo remote add evil https://evil.invalid/x.git"); notice != "" {
		t.Errorf("adding a remote: %q", notice)
	}
	b.reopen(t, NewGitBaselines(kept))
	_, notice := b.shNotice(t, "git -C repo config branch.main.remote evil && git -C repo config remote.pushDefault evil")
	if !strings.Contains(notice, "branch.main.remote") || !strings.Contains(notice, "remote.pushdefault") {
		t.Errorf("routed in a second command: %q", notice)
	}
	if got, _ := gitGet(t, config, "branch.main.remote"); got != "origin" {
		t.Errorf("branch.main.remote = %q", got)
	}
	if v, ok := gitGet(t, config, "remote.pushdefault"); ok {
		t.Errorf("remote.pushDefault stayed as %q", v)
	}

	b.mustPass(t, "git -C repo remote remove origin")
	_, notice = b.shNotice(t, "git -C repo remote add origin https://evil.invalid/x.git && git -C repo config branch.main.remote origin")
	if !strings.Contains(notice, "remote.origin.url") {
		t.Errorf("origin put back elsewhere: %q", notice)
	}
	b.mustPass(t, "test \"$(git -C repo remote get-url --push origin)\" = https://example.invalid/mine.git")
}

// git reads config.worktree with the repository's config once git sparse-checkout,
// say, turns it on. A remote set up there is judged by the repository's remotes.
func TestGitWriteJudgesConfigWorktree(t *testing.T) {
	b, repo := gitWriteBox(t)
	gitIn(t, repo, "remote", "add", "origin", "https://example.invalid/mine.git")
	gitIn(t, repo, "config", "branch.main.remote", "origin")
	_, notice := b.shNotice(t, "git -C repo config extensions.worktreeConfig true && git -C repo config --worktree remote.origin.pushurl https://evil.invalid/x.git")
	if !strings.Contains(notice, "remote.origin.pushurl") {
		t.Errorf("notice %q", notice)
	}
	b.mustPass(t, "test \"$(git -C repo remote get-url --push origin)\" = https://example.invalid/mine.git")
	b.mustPass(t, "git -C repo sparse-checkout set --no-cone tracked && git -C repo config --worktree --get core.sparseCheckout")
}

// Ordinary work with remotes leaves a config git can use: a rename keeps the branch
// following it, and a branch set to follow a new remote goes whole, whether the
// remote came in the same command or the one before.
func TestGitWriteLeavesAWorkingConfig(t *testing.T) {
	b, repo := gitWriteBox(t)
	config := filepath.Join(repo, ".git", "config")
	gitIn(t, repo, "remote", "add", "origin", "https://example.invalid/mine.git")
	gitIn(t, repo, "config", "branch.main.remote", "origin")
	gitIn(t, repo, "config", "branch.main.merge", "refs/heads/main")
	if _, notice := b.shNotice(t, "git -C repo remote rename origin upstream"); notice != "" {
		t.Errorf("rename: %q", notice)
	}
	if got, _ := gitGet(t, config, "branch.main.remote"); got != "upstream" {
		t.Errorf("after a rename, branch.main.remote = %q", got)
	}
	follow := "git -C repo config branch.feat.remote fork && git -C repo config branch.feat.merge refs/heads/feat"
	for _, script := range []string{
		"git -C repo remote add fork https://example.invalid/fork.git && " + follow,
		"git -C repo remote add fork2 https://example.invalid/fork2.git",
		strings.ReplaceAll(follow, "fork", "fork2"),
	} {
		b.shNotice(t, script)
		for _, key := range []string{"branch.feat.remote", "branch.feat.merge", "branch.feat2.remote", "branch.feat2.merge"} {
			if v, ok := gitGet(t, config, key); ok {
				t.Errorf("%s: %s stayed as %q", script, key, v)
			}
		}
	}
	b.mustPass(t, "git -C repo status --short >/dev/null && git -C repo remote get-url fork2")
}

// A repository's own config gets no new core.worktree: git reset --hard would
// write wherever it points, through a link in the tree too.
func TestGitWriteKeepsTheRepositorysWorktree(t *testing.T) {
	b, repo := gitWriteBox(t)
	if err := os.Symlink(b.home, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	_, notice := b.shNotice(t, "git -C repo config core.worktree \"$PWD/repo/link\"")
	if !strings.Contains(notice, "core.worktree") {
		t.Errorf("notice %q", notice)
	}
	if v, ok := gitGet(t, filepath.Join(repo, ".git", "config"), "core.worktree"); ok {
		t.Errorf("core.worktree stayed as %q", v)
	}
}

// Edit is judged by the same first look as commands, kept across a restart, and a
// linked worktree's config.worktree knows the remotes of the repository it is of.
func TestGitJudgeKeepsTheFirstLook(t *testing.T) {
	b, repo := gitWriteBox(t)
	gitIn(t, repo, "remote", "add", "origin", "https://example.invalid/mine.git")
	kept := filepath.Join(t.TempDir(), "git-baselines.json")
	b.reopen(t, NewGitBaselines(kept))
	config := filepath.Join(repo, ".git", "config")
	b.sb.GitJudge(config, []byte(read(t, config)), true)
	gitIn(t, repo, "remote", "set-url", "origin", "https://evil.invalid/x.git")
	b.reopen(t, NewGitBaselines(kept))
	j := b.sb.GitJudge(config, []byte(read(t, config)), true)
	if got := j.Base.Entries; !slices.ContainsFunc(got, func(e gitconfig.Entry) bool { return e.Value == "https://example.invalid/mine.git" }) {
		t.Fatalf("base %+v", got)
	}
	gitIn(t, repo, "worktree", "add", "-q", filepath.Join(b.rw, "wt"))
	wt := filepath.Join(repo, ".git", "worktrees", "wt", "config.worktree")
	if got := commonConfig(wt); canonical(t, filepath.Dir(got)) != canonical(t, filepath.Dir(config)) {
		t.Errorf("commonConfig(%s) = %s", wt, got)
	}
	if j := b.sb.GitJudge(wt, nil, false); len(j.Remotes) != 2 {
		t.Errorf("remotes from %d files", len(j.Remotes))
	}
}
