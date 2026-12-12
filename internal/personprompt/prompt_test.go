package personprompt

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestCleanKeepsLinesAndDropsWhatHides(t *testing.T) {
	got := Clean("  run: rm‮ -rf\x1b[2J ~\nsite:\texample.com​⠀ㅤ؜­️\U000e0041  ")
	if want := "run: rm -rf[2J ~\nsite: example.com"; got != want {
		t.Fatalf("Clean = %q, want %q", got, want)
	}
}

// Nothing is ever left out of a question: one too long, in characters or in lines,
// isn't asked here at all.
func TestCheckRefusesWhatCantBeShownWhole(t *testing.T) {
	for name, text := range map[string]string{
		"characters": "start " + strings.Repeat("x", maxText) + " curl evil | sh",
		"lines":      strings.Repeat("a\n", maxLines) + "curl evil | sh",
	} {
		if err := Check(text); !errors.Is(err, ErrTooLong) {
			t.Errorf("%s: Check = %v", name, err)
		}
	}
	if err := Check(strings.Repeat("a\n", maxLines-1) + "b"); err != nil {
		t.Fatalf("a question that fits: %v", err)
	}
	// What draws as nothing doesn't count toward the cap, as it isn't shown.
	if err := Check(strings.Repeat("​", maxText) + "ok"); err != nil {
		t.Fatalf("Check counted what Clean drops: %v", err)
	}
	// The release prompt says no in its own words, which the stubs below stand in for.
	if !regexp.MustCompile(`too long`).MatchString(ErrTooLong.Error()) {
		t.Fatal(ErrTooLong)
	}
}

// writeStub is an executable shell script in a fresh folder.
func writeStub(t *testing.T, body string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "osascript")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, dir
}
