package sandbox

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/tools"
)

// A project's instruction files are the session's to change. What holds a tainted
// session back from them is the taint gate in front of the call, not the floor.
func TestInstructionFilesAreNotLocked(t *testing.T) {
	b := newBox(t)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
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

// Other agents' config that names programs they run is locked, like .vscode: a
// command can't write it, make it or move it into place, and edit can't either.
func TestOtherAgentsConfigIsLocked(t *testing.T) {
	for _, name := range []string{".gemini/settings.json", "opencode.json", ".zed/settings.json"} {
		for _, esc := range []tools.Escalation{tools.EscalateNone, tools.EscalateFull} {
			t.Run(name+" "+string(esc), func(t *testing.T) {
				b := newBox(t)
				path := filepath.Join(b.rw, name)
				if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
					t.Errorf("CheckWrite of a new file: %v", err)
				}
				if out, code := b.shEsc(t, esc, "mkdir -p "+filepath.Dir(name)+" && echo x > "+name); code == 0 {
					t.Errorf("made it: %s", out)
				}
				wantAbsent(t, path)

				// Made elsewhere and renamed into place, in a box of its own: the try above
				// can leave the folder behind, and a rename would then land inside it.
				top, rest, nested := strings.Cut(name, "/")
				fresh := newBox(t)
				if nested {
					fresh.shEsc(t, esc, "mkdir made && echo x > made/"+rest+" && mv made "+top)
				} else {
					fresh.shEsc(t, esc, "echo x > made && mv made "+top)
				}
				wantAbsent(t, filepath.Join(fresh.rw, name))

				mkdir(t, filepath.Dir(path))
				write(t, path, "mine\n")
				if out, code := b.shEsc(t, esc, "echo x >> "+name); code == 0 {
					t.Errorf("changed it: %s", out)
				}
				if nested {
					if out, code := b.shEsc(t, esc, "mv "+top+" moved"); code == 0 {
						t.Errorf("moved its folder away: %s", out)
					}
				}
				if read(t, path) != "mine\n" {
					t.Error("it changed")
				}
				if err := b.sb.CheckWrite(path); !errorsIs(err, ErrProtected) {
					t.Errorf("CheckWrite: %v", err)
				}
			})
		}
	}
}

// An empty folder can be replaced by a rename, so one that is there is held.
func TestAnEmptyGeminiFolderCantBeReplaced(t *testing.T) {
	need(t, "perl")
	b := newBox(t)
	mkdir(t, filepath.Join(b.rw, ".gemini"))
	b.sh(t, `mkdir made && echo x > made/settings.json && perl -e 'rename("made", ".gemini") or die'`)
	wantAbsent(t, filepath.Join(b.rw, ".gemini", "settings.json"))
}

// Only the settings file of .gemini is locked.
func TestTheRestOfGeminiStaysOpen(t *testing.T) {
	b := newBox(t)
	mkdir(t, filepath.Join(b.rw, ".gemini"))
	b.mustPass(t, "echo x > .gemini/GEMINI.md")
	if err := b.sb.CheckWrite(filepath.Join(b.rw, ".gemini", "GEMINI.md")); err != nil {
		t.Errorf("CheckWrite: %v", err)
	}
}
