package scratch

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// deadPid is the pid of a process that has ended.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.Pid()
}

func TestAFolderIsNamedForItsProcess(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, err := MkdirTemp(Doc)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("omni-doc-%d-", os.Getpid()); !strings.HasPrefix(filepath.Base(dir), want) || !names.MatchString(filepath.Base(dir)) {
		t.Fatalf("%s isn't named %s<random>", dir, want)
	}
}

func TestRemoveStaleTakesOnlyWhatAStoppedProcessLeft(t *testing.T) {
	tmp := t.TempDir()
	dead, live := deadPid(t), os.Getppid()
	long := time.Now().Add(-2 * oldAge)
	mk := func(name string, old bool) string {
		p := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(p, "copy"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "copy", "report.docx"), []byte("a person's document"), 0o600); err != nil {
			t.Fatal(err)
		}
		if old {
			if err := os.Chtimes(p, long, long); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	gone := []string{
		mk(fmt.Sprintf("omni-doc-%d-1", dead), false),
		mk(fmt.Sprintf("omni-doc-diff-%d-2", dead), false),
		mk(fmt.Sprintf("omni-doc-render-%d-3", dead), false),
		mk(fmt.Sprintf("omni-guard-%d-4", dead), false),
		mk(fmt.Sprintf("omni-script-%d-5", dead), false),
		mk("omni-doc-123456", true), // an older build's, a day old
	}
	kept := []string{
		mk(fmt.Sprintf("omni-doc-%d-6", os.Getpid()), false),
		mk(fmt.Sprintf("omni-guard-%d-7", live), false),
		mk("omni-script-654321", false), // an older build's, maybe still working
		mk("omni-tasks-1", true),        // not a document's
		mk(fmt.Sprintf("other-%d-8", dead), true),
	}
	if err := RemoveStale(tmp); err != nil {
		t.Fatal(err)
	}
	for _, p := range gone {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was left: %v", filepath.Base(p), err)
		}
	}
	for _, p := range kept {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(p), err)
		}
	}
}
