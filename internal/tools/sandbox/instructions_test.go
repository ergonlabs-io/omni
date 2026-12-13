package sandbox

import (
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// A project's instruction files and other agents' config are the session's to
// change. What holds a tainted session back from them is the taint gate in front of
// the call, not the floor.
func TestInstructionFilesAreNotLocked(t *testing.T) {
	b := newBox(t)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md", ".gemini/settings.json", "opencode.json", ".zed/settings.json"} {
		path := filepath.Join(b.rw, name)
		mkdir(t, filepath.Dir(path))
		if err := b.sb.CheckWrite(path); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if out, code := b.sh(t, "echo x > "+path); code != 0 {
			t.Errorf("%s: %d: %s", name, code, out)
		}
	}
}

// What the approval for full access says of the floor: the locks in a folder hold
// in the session's own folders and in no other, and the home's hold either way.
func TestFullAccessLocksFoldersOnlyWhereTheSessionWrites(t *testing.T) {
	b := newBox(t)
	other := mkdir(t, filepath.Join(b.outside, "other"))
	for _, dir := range []string{b.rw, other} {
		mkdir(t, filepath.Join(dir, ".git", "hooks"))
		mkdir(t, filepath.Join(dir, ".vscode"))
	}
	for _, name := range []string{".git/hooks/pre-commit", ".vscode/tasks.json"} {
		if out, code := b.shEsc(t, tools.EscalateFull, "echo x > "+filepath.Join(b.rw, name)); code == 0 {
			t.Errorf("wrote %s in the session's folder: %s", name, out)
		}
		if out, code := b.shEsc(t, tools.EscalateFull, "echo x > "+filepath.Join(other, name)); code != 0 {
			t.Errorf("%s in another project: %d: %s", name, code, out)
		}
	}
	if out, code := b.shEsc(t, tools.EscalateFull, "echo x > "+filepath.Join(b.home, ".zshrc")); code == 0 {
		t.Errorf("wrote a startup file: %s", out)
	}
}
