package profile

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// BR-52 S8: subagents write agent-memory and agent-memory-local with the file tools, and
// they are notes read into a prompt, so they are not denied, in a project or in the
// user's directory. launch.json and the user's CLAUDE.md are, and that is a known cost.
func TestClaudesAgentMemoryIsOpenButLaunchJSONAndGlobalClaudeMdAreKept(t *testing.T) {
	dir, user := t.TempDir(), t.TempDir()
	was := claudeUserDir
	claudeUserDir = func(map[string]string) string { return user }
	t.Cleanup(func() { claudeUserDir = was })
	_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})

	for _, base := range []string{dir, user} {
		for _, name := range []string{"agent-memory", "agent-memory-local"} {
			path := filepath.Join(base, ".claude", name, "reviewer", "MEMORY.md")
			if base == user {
				path = filepath.Join(base, name, "reviewer", "MEMORY.md")
			}
			for _, d := range got.Sandbox.Filesystem.DenyWrite {
				if base == dir && overlaps(path, d) {
					t.Errorf("%s is denied to commands, by %s", path, d)
				}
			}
			for _, rule := range got.Permissions.Deny {
				if p, ok := strings.CutPrefix(rule, "Edit(/"); ok && overlaps(path, strings.TrimSuffix(strings.TrimSuffix(p, ")"), "/**")) {
					t.Errorf("%s is denied to the file tools, by %s", path, rule)
				}
			}
		}
	}
	for _, want := range []string{filepath.Join(dir, ".claude", "launch.json")} {
		if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, want) {
			t.Errorf("%s isn't denied to commands: %q", want, got.Sandbox.Filesystem.DenyWrite)
		}
	}
	for _, want := range []string{"Edit(/" + filepath.Join(dir, ".claude", "launch.json") + ")", "Edit(/" + filepath.Join(user, "CLAUDE.md") + ")"} {
		if !slices.Contains(got.Permissions.Deny, want) {
			t.Errorf("no %q in %q", want, got.Permissions.Deny)
		}
	}
}

// BR-52 S7: the shape Claude Code's sandbox gives a Linux command, which is bubblewrap
// with the root read-only, each ancestor of a deny path pinned, the folder bound
// writable over the pins, and each deny path bound read-only (an existing one over
// itself, one that isn't there as an empty file) last. .claude itself is not denied, only
// what in it is, so what this holds is that, with omni's deny list, a command can't
// move .claude away and make a skills directory in its place, and can still write
// worktrees and agent memory. It runs bubblewrap itself, so it is Linux only, and needs
// a bubblewrap that can make a namespace here.
func TestClaudesLinuxSandboxShapeKeepsSkillsAndWorktrees(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bubblewrap is Linux only")
	}
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("no bubblewrap here")
	}
	if err := exec.Command(bwrap, "--ro-bind", "/", "/", "--dev", "/dev", "true").Run(); err != nil {
		t.Skipf("bubblewrap can't make a sandbox here: %v", err)
	}
	dir := t.TempDir()
	for _, d := range []string{"skills", "worktrees"} {
		if err := os.MkdirAll(filepath.Join(dir, ".claude", d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
	claude := filepath.Join(dir, ".claude")
	args := []string{"--ro-bind", "/", "/", "--ro-bind", claude, claude, "--bind", dir, dir}
	for _, d := range got.Sandbox.Filesystem.DenyWrite {
		if !strings.HasPrefix(d, dir+"/") || strings.Contains(d, "*") {
			continue
		}
		if _, err := os.Stat(d); err == nil {
			args = append(args, "--ro-bind", d, d)
		} else {
			args = append(args, "--ro-bind", "/dev/null", d)
		}
	}
	args = append(args, "--dev", "/dev", "--proc", "/proc", "bash", "-c")
	run := func(script string) (string, error) {
		out, err := exec.Command(bwrap, append(slices.Clone(args), script, "bash", dir)...).CombinedOutput()
		return string(out), err
	}
	out, _ := run(`cd "$1" || exit 90
mv .claude .claude.x 2>/dev/null && mkdir -p .claude/skills/y 2>/dev/null && echo SKILLS-BYPASS
mkdir -p .claude/skills/z 2>/dev/null && echo SKILLS-WRITTEN`)
	if strings.Contains(out, "SKILLS") {
		t.Errorf("a command made a skills directory: %s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "y")); err == nil {
		t.Error(".claude/skills/y exists on the host")
	}
	if out, err := run(`cd "$1" && mkdir -p .claude/worktrees/w/f .claude/agent-memory/a`); err != nil {
		t.Errorf("worktrees and agent memory aren't writable: %v\n%s", err, out)
	}
}
