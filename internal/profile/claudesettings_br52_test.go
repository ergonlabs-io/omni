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

// BR-52 S8: subagents write a project's agent-memory and agent-memory-local with the file
// tools, and they are notes read into a prompt, so those are not denied. The user's own
// agent-memory and CLAUDE.md are, as every project's sessions load them, and launch.json is
// (commands the preview flow runs outside the sandbox): a known cost. Every name that is
// kept is spelled out, so dropping any one fails here.
func TestClaudesDeniedNamesAreSpelledOut(t *testing.T) {
	dir, user := t.TempDir(), t.TempDir()
	was := claudeUserDir
	claudeUserDir = func(map[string]string) string { return user }
	t.Cleanup(func() { claudeUserDir = was })
	_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})

	project := filepath.Join(dir, ".claude")
	denied := func(path string, commands bool) {
		t.Helper()
		if commands && !slices.Contains(got.Sandbox.Filesystem.DenyWrite, path) {
			t.Errorf("%s isn't denied to commands: %q", path, got.Sandbox.Filesystem.DenyWrite)
		}
		file, dirRule := "Edit(/"+path+")", "Edit"+claudeRule(path)
		if !slices.Contains(got.Permissions.Deny, file) && !slices.Contains(got.Permissions.Deny, dirRule) {
			t.Errorf("%s isn't denied to the file tools: %q", path, got.Permissions.Deny)
		}
	}
	for _, name := range []string{"settings.json", "settings.local.json", "scheduled_tasks.json", "launch.json", "loop.md",
		"skills", "agents", "commands", "hooks", "plugins", "rules", "output-styles", "workflows", "routines"} {
		denied(filepath.Join(project, name), true)
	}
	denied(filepath.Join(dir, ".mcp.json"), true)
	// The user's directory is denied whole to commands, so only the file tools' rules say names.
	for _, name := range []string{"settings.json", "settings.local.json", "scheduled_tasks.json", "launch.json", "loop.md",
		"skills", "agents", "commands", "hooks", "plugins", "rules", "output-styles", "workflows", "routines",
		"daemon.json", "CLAUDE.md", "jobs", "agent-memory", "agent-memory-local"} {
		denied(filepath.Join(user, name), false)
	}
	if !slices.Contains(got.Sandbox.Filesystem.DenyWrite, user) {
		t.Errorf("the user's directory isn't denied to commands: %q", got.Sandbox.Filesystem.DenyWrite)
	}

	// And a project's agent memory is open to both.
	for _, name := range []string{"agent-memory", "agent-memory-local"} {
		path := filepath.Join(project, name, "reviewer", "MEMORY.md")
		for _, d := range got.Sandbox.Filesystem.DenyWrite {
			if overlaps(path, d) {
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

// BR-52 S7: the shape Claude Code's sandbox gives a Linux command, which is bubblewrap
// with the root read-only, each ancestor of a deny path pinned, the folder bound
// writable over the pins, and each deny path bound read-only (an existing one over
// itself, one that isn't there as an empty file) last. .claude itself is not denied, only
// what in it is, so what this holds is that, with omni's deny list, a command can't
// move .claude away and make a skills directory in its place, and can still write
// worktrees and agent memory.
//
// This guards omni's deny list (children of .claude, not .claude whole) under that shape.
// It does not test Claude Code's sandbox, which this can't run: that it builds this shape,
// with the pin before the write bind, is read from its code, not shown here. It runs
// bubblewrap itself, so it is Linux only, and needs one that can make a namespace here.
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
	// What the folder holds before the command: .claude with skills, with worktrees but no
	// skills, empty, and none. With none, Claude Code's sandbox is read to bind an empty
	// read-only directory where .claude would be, so that is the shape here.
	for name, made := range map[string][]string{
		"skills there":  {"skills", "worktrees"},
		"no skills":     {"worktrees"},
		"empty .claude": {},
		"no .claude":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			claude := filepath.Join(dir, ".claude")
			if made != nil {
				if err := os.MkdirAll(claude, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, d := range made {
				if err := os.MkdirAll(filepath.Join(claude, d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			_, got := claudeLimits(t, Reach{Dir: dir, Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}, Deny: []string{"/h/.omni/run"}})
			args := []string{"--ro-bind", "/", "/"}
			if made != nil {
				args = append(args, "--ro-bind", claude, claude, "--bind", dir, dir)
			} else {
				args = append(args, "--bind", dir, dir, "--ro-bind", t.TempDir(), claude)
			}
			for _, d := range got.Sandbox.Filesystem.DenyWrite {
				if made == nil || !strings.HasPrefix(d, dir+"/") || strings.Contains(d, "*") {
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
			// The move is refused, and so is making skills in .claude as it stands.
			if out, err := run(`cd "$1" && mv .claude .claude.x`); err == nil {
				t.Errorf("a command moved .claude away: %s", out)
			}
			if out, err := run(`cd "$1" && mkdir -p .claude/skills/y`); err == nil {
				t.Errorf("a command made a skills directory: %s", out)
			}
			for _, p := range []string{".claude.x", ".claude/skills/y"} {
				if _, err := os.Lstat(filepath.Join(dir, p)); err == nil {
					t.Errorf("%s exists on the host", p)
				}
			}
			out, err := run(`cd "$1" && mkdir -p .claude/worktrees/w/f .claude/agent-memory/a`)
			if made != nil && err != nil {
				t.Errorf("worktrees and agent memory aren't writable: %v\n%s", err, out)
			}
			if made == nil && err == nil {
				t.Errorf("a command made worktrees in a folder with no .claude: %s", out)
			}
		})
	}
}
