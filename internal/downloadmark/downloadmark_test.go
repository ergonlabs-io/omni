//go:build darwin || linux

package downloadmark_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/downloadmark"
	"github.com/ergonlabs-io/omni/internal/downloadmark/marktest"
	"golang.org/x/sys/unix"
)

func TestAMarkIsSeenOnTheOpenFile(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "own.csv")
	marked := filepath.Join(dir, "statement.csv")
	for _, p := range []string{plain, marked} {
		if err := os.WriteFile(p, []byte("date,amount\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marktest.Mark(t, marked)
	if marktest.Marked(t, plain) || !marktest.Marked(t, marked) {
		t.Fatal("marks read wrong")
	}

	// Asked of the file that was opened: a plain file moved over the name since
	// doesn't change the answer.
	f, err := os.Open(marked)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(plain, marked); err != nil {
		t.Fatal(err)
	}
	if has, err := downloadmark.File(f); err != nil || !has {
		t.Fatalf("the open file: %v %v", has, err)
	}
	if marktest.Marked(t, marked) {
		t.Fatal("the plain file at the name now reads as marked")
	}

	// Read and Write carry a mark to another file.
	to, err := os.Create(filepath.Join(dir, "copy.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if err := downloadmark.Write(to, downloadmark.Read(f)); err != nil {
		t.Fatal(err)
	}
	if has, err := downloadmark.File(to); err != nil || !has {
		t.Fatalf("the copy: %v %v", has, err)
	}
}

func TestAFIFOIsNoFile(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	if _, err := downloadmark.Path(fifo); err == nil {
		t.Fatal("a FIFO was asked as a file")
	}
}
