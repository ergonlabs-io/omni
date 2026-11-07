package benchharness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func msg(role, text string) message {
	b, _ := json.Marshal([]map[string]string{{"type": "text", "text": text}})
	return message{Role: role, Content: b}
}

func TestReactiveFollowsItsStepsThenHearsTheCheck(t *testing.T) {
	r := &Reactive{Steps: []Step{{Bash: "one"}, {Bash: "two"}}, Repair: []Step{{Bash: "fix"}}, Done: "done"}
	if _, s := r.choose([]message{msg("user", "task")}); s.Bash != "one" {
		t.Fatalf("first step = %+v", s)
	}
	if _, s := r.choose([]message{msg("user", "task"), msg("assistant", "x"), msg("user", "r")}); s.Bash != "two" {
		t.Fatalf("second step = %+v", s)
	}
	turn1 := []message{msg("user", "task"), msg("assistant", "x"), msg("assistant", "y")}
	if _, s := r.choose(turn1); s.Text != "done" {
		t.Fatalf("after its steps it should finish, got %+v", s)
	}
	// The follow-up comes with no check in it: nothing to repair.
	quiet := append(append([]message{}, turn1...), msg("user", FollowUp))
	if _, s := r.choose(quiet); s.Text != "done" {
		t.Fatalf("no check, got %+v", s)
	}
	// With the check in it, it repairs once, then finishes.
	told := append(append([]message{}, turn1...), msg("user", documentCheckMark+" and found problems"), msg("user", FollowUp))
	if _, s := r.choose(told); s.Bash != "fix" {
		t.Fatalf("with a check, got %+v", s)
	}
	after := append(append([]message{}, told...), msg("assistant", "x"), msg("user", "result"))
	if _, s := r.choose(after); s.Text != "done" {
		t.Fatalf("after the repair, got %+v", s)
	}
	if r.Heard.Load() != 2 {
		t.Fatalf("heard = %d", r.Heard.Load())
	}
}

func TestReactiveIgnoresACheckFromBeforeTheTurn(t *testing.T) {
	// A check that arrived in the first turn (before an earlier assistant message)
	// is not news at the follow-up.
	r := &Reactive{Steps: []Step{{Bash: "one"}}, Repair: []Step{{Bash: "fix"}}, Done: "done"}
	old := []message{msg("user", "task"), msg("user", documentCheckMark), msg("assistant", "x"), msg("user", FollowUp)}
	if _, s := r.choose(old); s.Text != "done" {
		t.Fatalf("got %+v", s)
	}
}

func TestEveryCatalogTaskHasAPolicyForEachPersona(t *testing.T) {
	if len(DocCatalog) == 0 {
		t.Fatal("no tasks")
	}
	for _, task := range DocCatalog {
		for _, persona := range []string{"shell", "python", "omni"} {
			p, err := LoadPolicy(task.Key, persona)
			if err != nil {
				t.Errorf("%s/%s: %v", task.Key, persona, err)
				continue
			}
			for _, s := range p.Steps {
				if strings.Contains(s.Bash, "/root") {
					t.Errorf("%s/%s works in /root, but the task lives in %s", task.Key, persona, DocWorkDir)
				}
			}
		}
	}
}

func TestMakeDocTaskMovesTheTaskOutOfRoot(t *testing.T) {
	docops := t.TempDir()
	src := filepath.Join(docops, "tasks", "atomic__x")
	for _, d := range []string{"environment", "tests"} {
		if err := os.MkdirAll(filepath.Join(src, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, text string) {
		if err := os.WriteFile(filepath.Join(src, rel), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("instruction.md", "Read `/root/x.docx`, write `/root/submission/x.docx`.")
	write("environment/x.docx", "zip")
	write("tests/test_outputs.py", "pass")
	write("tests/test.sh", "their script")
	write("tests/task_metadata.json", `{"input_path":"/root/x.docx"}`)
	dir, err := MakeDocTask(docops, DocTask{Key: "x", Dir: "atomic__x", File: "x.docx", Allow: []string{"slides", "shapes"}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("instruction.md"); strings.Contains(got, "/root") || !strings.Contains(got, "/work/submission/x.docx") {
		t.Errorf("instruction = %q", got)
	}
	if got := read("tests/task_metadata.json"); strings.Contains(got, "/root") {
		t.Errorf("metadata = %q", got)
	}
	if got := read("tests/test.sh"); strings.Contains(got, "their script") || !strings.Contains(got, "--allow \"slides,shapes\"") {
		t.Errorf("test.sh = %q", got)
	}
	if _, err := LoadTask(dir); err != nil {
		t.Errorf("not a task the runner can load: %v", err)
	}
}

func TestArmsSetWhatTheDaemonOffers(t *testing.T) {
	want := map[string]string{"shell": "off", "python": "off", "doc": "no-guard", "guard": ""}
	for _, a := range DocArms {
		if got := a.mode(); got != want[a.Name] {
			t.Errorf("%s mode = %q, want %q", a.Name, got, want[a.Name])
		}
	}
	if ArmShell.Python || !ArmPython.Python {
		t.Error("only the shell arm lacks the Python libraries")
	}
}
