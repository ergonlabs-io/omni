package convo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAConversationCarriesWhatOtherSessionsLeft(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "conversations"))
	if p, err := s.Look("claude", "c1", "s1"); err != nil || p != (Past{}) {
		t.Fatalf("a conversation nobody wrote down: %+v %v", p, err)
	}
	if err := s.Tie("claude", "c1", "s1"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Look("claude", "c1", "s2"); p != (Past{Seen: true}) {
		t.Fatalf("held clean: %+v", p)
	}
	// A session's own lines aren't an earlier session's.
	if p, _ := s.Look("claude", "c1", "s1"); p != (Past{}) {
		t.Fatalf("%+v", p)
	}
	if err := s.Taint("claude", "c1", "s1"); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Look("claude", "c1", "s2"); p != (Past{Seen: true, Tainted: true}) {
		t.Fatalf("held tainted: %+v", p)
	}
	// The same ID is another conversation for another agent.
	if p, _ := s.Look("codex", "c1", "s2"); p != (Past{}) {
		t.Fatalf("%+v", p)
	}
	if p, _ := s.Look("claude", "c2", "s2"); p != (Past{}) {
		t.Fatalf("%+v", p)
	}
}

// Nothing wrong with a file makes a conversation cleaner than it was.
func TestAFileThatCantBeReadIsTainted(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	if err := s.Tie("claude", "c1", "s1"); err != nil {
		t.Fatal(err)
	}
	path, _ := s.path("claude", "c1")
	for name, content := range map[string]string{
		"cut short": `{"session":"s1","event":"tied"}` + "\n" + `{"session":"s1","ev`,
		"unknown":   `{"session":"s1","event":"something new"}` + "\n",
		"no owner":  `{"event":"tied"}` + "\n",
		"too long":  strings.Repeat("x", maxFile+1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if p, _ := s.Look("claude", "c1", "s2"); !p.Tainted {
				t.Fatalf("%+v", p)
			}
		})
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if p, err := s.Look("claude", "c1", "s2"); err == nil || !p.Tainted {
			t.Fatalf("a file that can't be opened: %+v %v", p, err)
		}
	}
}

func TestStoreRefusesWhatIsntAName(t *testing.T) {
	s := Open(t.TempDir())
	for _, agent := range []string{"", "../x", "a/b", "Claude"} {
		if err := s.Tie(agent, "c", "s"); err == nil {
			t.Errorf("%q", agent)
		}
	}
	if err := s.Tie("claude", "", "s"); err == nil {
		t.Error("no conversation")
	}
	if err := s.Tie("claude", "c", ""); err == nil {
		t.Error("no session")
	}
	// The agent's ID is never a path.
	if err := s.Tie("claude", "../../escape", "s"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.dir, "claude"))
	if len(entries) != 1 || len(entries[0].Name()) != 64 {
		t.Fatalf("%v", entries)
	}
}

// A file past maxFile counts as tainted, whatever it holds.
func TestAFileTooLongIsTainted(t *testing.T) {
	s := Open(t.TempDir())
	if err := s.Tie("claude", "c1", "s1"); err != nil {
		t.Fatal(err)
	}
	path, _ := s.path("claude", "c1")
	line := `{"session":"s1","event":"tied"}` + "\n"
	if err := os.WriteFile(path, []byte(strings.Repeat(line, maxFile/len(line)+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Look("claude", "c1", "s2"); err == nil || !p.Tainted {
		t.Fatalf("%+v %v", p, err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat(line, maxFile/len(line))), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Look("claude", "c1", "s2"); err != nil || p.Tainted {
		t.Fatalf("a file just under the cap: %+v %v", p, err)
	}
}
