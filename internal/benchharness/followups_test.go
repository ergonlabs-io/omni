package benchharness

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A long-session task lists its messages under follow_ups; each goes to drive in
// order, before the follow-up every document task gets. One follow_up still works.
func TestFollowUpsGoToDriveInOrder(t *testing.T) {
	load := func(agent string) (*Task, error) {
		dir := filepath.Join(t.TempDir(), "t")
		for f, body := range map[string]string{"task.toml": "[agent]\n" + agent, "instruction.md": "do it", "tests/test.sh": "true"} {
			must(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755))
			must(t, os.WriteFile(filepath.Join(dir, f), []byte(body), 0o644))
		}
		return LoadTask(dir)
	}
	task, err := load("follow_ups = [\"Second.\", \"\"\"\nThird.\n\"\"\"]\n")
	must(t, err)
	want := []string{benchBin, "drive", "--model", "m", "--follow-up", "Second.", "--follow-up", "Third.", "--follow-up", FollowUp}
	if got := driveArgv("m", task); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	task, err = load("follow_up = \"Only.\"\n")
	must(t, err)
	want = []string{benchBin, "drive", "--model", "m", "--follow-up", "Only.", "--follow-up", FollowUp}
	if got := driveArgv("m", task); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	task, err = load("")
	must(t, err)
	if got := driveArgv("m", task); !slices.Equal(got, []string{benchBin, "drive", "--model", "m", "--follow-up", FollowUp}) {
		t.Errorf("argv = %q", got)
	}
	if _, err := load("follow_up = \"a\"\nfollow_ups = [\"b\"]\n"); err == nil {
		t.Error("a task with follow_up and follow_ups was accepted")
	}
	if _, err := load("follow_ups = [\"b\", \" \"]\n"); err == nil {
		t.Error("an empty follow_ups message was accepted")
	}
}

// The nonote arm is the guard arm with one sentence of the prompt gone, and the
// daemon hears that only through its bench mode.
func TestTheNoNoteArmIsTheGuardArmWithoutTheCheckNote(t *testing.T) {
	if got := ArmNoNote.mode(); got != "no-check-note" {
		t.Errorf("mode = %q", got)
	}
	a := ArmNoNote
	a.Name, a.NoCheckNote = ArmGuard.Name, false
	if a != ArmGuard {
		t.Errorf("nonote differs from guard by more than the note: %+v", ArmNoNote)
	}
	if slices.Contains(DocArms, ArmNoNote) {
		t.Error("nonote is not one of the document eval's four arms")
	}
}
