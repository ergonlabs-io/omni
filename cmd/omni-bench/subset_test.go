package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOnlyExpandsANamedSubsetFromItsListFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	list := "# why\n\na-one   # reason\nb-two\n   # only a comment\n"
	if err := os.WriteFile(filepath.Join(dir, "mine.subset"), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := expandOnly(dir, "z,@mine")
	if want := []string{"z", "a-one", "b-two"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
	for _, bad := range []string{"@nope", "@../x", "@"} {
		if _, err := expandOnly(dir, bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// The shipped subset has to name tasks that exist, each with a reason.
func TestTheFreeTierSubsetNamesRealTasks(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "benchharness", "repotasks-public")
	ids, err := expandOnly(dir, "@free-tier")
	if err != nil || len(ids) < 7 || len(ids) > 9 {
		t.Fatalf("%v, %v", ids, err)
	}
	for _, id := range ids {
		if !fileExists(filepath.Join(dir, id, "task.toml")) {
			t.Errorf("%s isn't a task", id)
		}
	}
}
