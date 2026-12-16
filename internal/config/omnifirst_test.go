package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOmniFirst(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	exe := func(dir, name string) string {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	own := exe("app/bin", "omni")
	stale := exe("stale", "omni")
	notOmni := exe("other", "omni.test")
	ownDir, staleDir := filepath.Dir(own), filepath.Dir(stale)
	for _, tc := range []struct {
		name, path, omni, want string
	}{
		{"an older omni first", staleDir + ":/usr/bin:" + ownDir, own, ownDir + ":" + staleDir + ":/usr/bin:" + ownDir},
		{"none on PATH", "/usr/bin:/bin", own, ownDir + ":/usr/bin:/bin"},
		{"already first", "/usr/bin:" + ownDir + ":" + staleDir, own, "/usr/bin:" + ownDir + ":" + staleDir},
		{"a relative entry first", "app/bin:" + ownDir, own, ownDir + ":app/bin:" + ownDir},
		{"an empty entry first", ":" + ownDir, own, ownDir + "::" + ownDir},
		{"a colon in the folder", "/usr/bin", "/a:b/omni", "/usr/bin"},
		{"no omni known", "/usr/bin", "", "/usr/bin"},
		{"not named omni", "/usr/bin", notOmni, "/usr/bin"},
		{"relative omni", "/usr/bin", "bin/omni", "/usr/bin"},
		{"no PATH", "", own, ""},
	} {
		if got := OmniFirst(tc.path, tc.omni); got != tc.want {
			t.Errorf("%s: OmniFirst(%q) = %q, want %q", tc.name, tc.path, got, tc.want)
		}
	}
}
