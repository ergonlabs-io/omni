package project

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// On a volume that folds names a spelling that differs from the disk's goes through
// the whole listing, and each one costs that again.
func TestALookupCountsWhatItComparesOnAFoldingVolume(t *testing.T) {
	dir := t.TempDir()
	manyFiles(t, dir, 100)
	if _, err := os.Stat(filepath.Join(dir, "F0")); err != nil {
		t.Skip("this volume tells case apart")
	}
	l := NewLookup(350)
	for i := range 2 {
		name := fmt.Sprintf("F%d", i)
		if got, err := l.Spelled(dir, name); err != nil || got != strings.ToLower(name) {
			t.Fatalf("%q, %v", got, err)
		}
	}
	if _, err := l.Spelled(dir, "F2"); !errors.Is(err, ErrTooManyNames) {
		t.Fatalf("err = %v", err)
	}
}
