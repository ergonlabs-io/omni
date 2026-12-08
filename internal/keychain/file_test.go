package keychain_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/keychain"
)

func TestFileKeepsValuesForItsOwnerAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", "provider-keys.secret")
	k := keychain.File(path)
	if _, err := k.Get("a"); !errors.Is(err, keychain.ErrNoItem) {
		t.Fatalf("%v", err)
	}
	if err := k.Put("a", fakeValue); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info.Mode(), err)
	}
	if got, err := keychain.File(path).Get("a"); err != nil || got != fakeValue {
		t.Fatalf("%q, %v", got, err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{k.Put("b", "x"), k.Delete("a"), func() error { _, err := k.Get("a"); return err }()} {
		if err == nil || !strings.Contains(err.Error(), "chmod 0600") || strings.Contains(err.Error(), fakeValue) {
			t.Fatalf("a file others can read was used: %v", err)
		}
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := k.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an empty file was left: %v", err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), path); err != nil {
		t.Fatal(err)
	}
	if err := k.Put("a", fakeValue); err == nil {
		t.Fatal("a link was followed")
	}
}

func TestNoSecretServiceIsNoKeychain(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "secret-tool")
	body := "#!/bin/sh\necho 'secret-tool: The name org.freedesktop.secrets was not provided by any .service files' >&2\nexit 1\n"
	if err := os.WriteFile(tool, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	k := keychain.SecretService(tool, service)
	_, getErr := k.Get("x")
	for _, err := range []error{getErr, k.Put("x", fakeValue), k.Delete("x")} {
		if !errors.Is(err, keychain.ErrNoKeychain) {
			t.Fatalf("%v", err)
		}
	}
}
