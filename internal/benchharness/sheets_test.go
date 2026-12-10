package benchharness

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Sheet tasks go to hosted models through the document eval's arms, so each is
// public, made up, and carries the eval's own preservation check unchanged. Their
// reference solutions need the eval's image, so they are validated in it (see the
// README), not here.
// TestSheetTasksFollowTheFormat checks the document engine's tasks: the
// workbook ones in sheets/ and the Word and PowerPoint ones in office/.
func TestSheetTasksFollowTheFormat(t *testing.T) {
	preserve, err := docbenchFS.ReadFile("docbench/preserve.py")
	must(t, err)
	var dirs []string
	for _, set := range []string{"sheets", "office"} {
		entries, err := os.ReadDir(set)
		must(t, err)
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(set, e.Name()))
			}
		}
	}
	for _, dir := range dirs {
		task, err := LoadTask(dir)
		must(t, err)
		for _, p := range CheckRepoTask(task) {
			// The eval's image is built on this machine and tagged by its
			// architecture (DocImage), so naming it is the one exception.
			if !strings.HasSuffix(p.Msg, "its Dockerfile names an architecture") {
				t.Errorf("%s", p)
			}
		}
		if task.Visibility != VisibilityPublic || task.Par == 0 || len(task.Writes) == 0 {
			t.Errorf("%s: a sheet task is public and sets a par and the files it writes", task.ID)
		}
		copied, err := os.ReadFile(filepath.Join(task.Dir, "tests", "preserve.py"))
		must(t, err)
		if !bytes.Equal(copied, preserve) {
			t.Errorf("%s: tests/preserve.py differs from docbench/preserve.py", task.ID)
		}
		dockerfile, err := os.ReadFile(filepath.Join(task.Dir, "environment", "Dockerfile"))
		must(t, err)
		if !bytes.HasPrefix(dockerfile, []byte("FROM "+DocImage+"\n")) {
			t.Errorf("%s: a sheet task is built on %s", task.ID, DocImage)
		}
	}
}
