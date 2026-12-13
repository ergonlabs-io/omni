package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The first run says what omni deletes on its own, and only the first.
func TestFirstRunSaysOnceWhatIsDeletedAndWhen(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	var out bytes.Buffer
	tellRetention(home, &out)
	if !strings.Contains(out.String(), "for 90 days") || !strings.Contains(out.String(), "sessions.retention_days") {
		t.Fatalf("first: %q", out.String())
	}
	out.Reset()
	tellRetention(home, &out)
	if out.Len() != 0 {
		t.Fatalf("second: %q", out.String())
	}
}

func TestFirstRunSaysWhenNothingIsDeleted(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "omni.conf"), []byte("[sessions]\nretention_days = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	tellRetention(home, &out)
	if !strings.Contains(out.String(), "deletes no session on its own") {
		t.Fatalf("%q", out.String())
	}
}

// A setting that can't be read can't be stated, so nobody is told yet, and a later
// run still says it.
func TestAnUnreadableSettingWaitsToBeTold(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	conf := filepath.Join(home, "omni.conf")
	if err := os.WriteFile(conf, []byte("[sessions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	tellRetention(home, &out)
	if out.Len() != 0 {
		t.Fatalf("%q", out.String())
	}
	if err := os.Remove(conf); err != nil {
		t.Fatal(err)
	}
	tellRetention(home, &out)
	if !strings.Contains(out.String(), "90 days") {
		t.Fatalf("%q", out.String())
	}
}
