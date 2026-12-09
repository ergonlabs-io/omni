package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// One project file that won't parse doesn't fail every project call: reads skip it and
// say which file, and a change that could hand its folders to another project is
// refused, with how to repair it.
func TestABadProjectFileDoesNotFailEveryCall(t *testing.T) {
	s := NewStore(t.TempDir())
	var said []string
	s.Warn = func(f string, a ...any) { said = append(said, strings.TrimSpace(f)) }
	dir := tempDir(t)
	p, err := s.Create("", "good", []event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(s.dir, "prj_broken.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := s.List()
	if err != nil || len(got) != 1 || got[0].ID != p.ID {
		t.Fatalf("List: %v, %v", got, err)
	}
	if _, err := s.Named("good"); err != nil {
		t.Errorf("Named: %v", err)
	}
	if _, ok, err := s.Resolve(dir); err != nil || !ok {
		t.Errorf("Resolve: %v, %v", ok, err)
	}
	if len(said) != 1 {
		t.Errorf("said %d times: %v", len(said), said)
	}

	_, err = s.Create("", "other", []event.Folder{rw(tempDir(t))})
	if err == nil || !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "move it out") {
		t.Errorf("Create: %v", err)
	}
}
