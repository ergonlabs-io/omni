//go:build unix

package sandbox

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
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
	}
	if runtime.GOOS != "linux" {
		// Linux locks these only once they exist, grant or not: see the package comment.
		scripts = append(scripts, "echo /elsewhere > repo/.git/commondir", "echo 'repos: []' > repo/.pre-commit-config.yaml")
	}
	for _, script := range scripts {
		b.mustFail(t, script)
	}
	if got := read(t, hook); got != userHook {
		t.Errorf("hook changed: %q", got)
	}
	wantAbsent(t, filepath.Join(repo, ".git", "hooks", "post-checkout"))
	if runtime.GOOS != "linux" {
		wantAbsent(t, filepath.Join(repo, ".git", "commondir"))
	}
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
