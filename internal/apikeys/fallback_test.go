package apikeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/keychain"
)

func TestWithNoKeyringAKeyGoesInAFileOnlyItsOwnerReads(t *testing.T) {
	home := t.TempDir()
	secrets := filepath.Join(home, SecretsFileName)
	s := &Store{Home: home, K: keychain.None(), Fallback: keychain.File(secrets)}
	const value = "sk-ant-api-FAKE-0123456789"
	e, _, err := s.Add(Anthropic, value, Scope{All: true})
	if err != nil || !e.InFile {
		t.Fatalf("%+v %v", e, err)
	}
	if info, err := os.Stat(secrets); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v", err)
	}
	list, err := os.ReadFile(filepath.Join(home, FileName))
	if err != nil || strings.Contains(string(list), value) {
		t.Fatalf("the list holds the key, or can't be read: %v", err)
	}
	if got, _, err := s.For(Anthropic, "p"); err != nil || got != value {
		t.Fatalf("%v", err)
	}
	if err := s.Remove(Anthropic); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(secrets); !os.IsNotExist(err) {
		t.Fatalf("the key is still there: %v", err)
	}
}

func TestWithNoFallbackNoKeyringRefuses(t *testing.T) {
	home := t.TempDir()
	s := New(home, nil)
	if _, _, err := s.Add(Anthropic, "sk-ant-api-FAKE-0123456789", Scope{All: true}); err == nil {
		t.Fatal("a test binary kept a key")
	}
	if _, err := os.Stat(filepath.Join(home, SecretsFileName)); !os.IsNotExist(err) {
		t.Fatalf("%v", err)
	}
}
