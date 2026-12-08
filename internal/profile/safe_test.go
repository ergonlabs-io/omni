package profile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeClaudeHome is a Claude Code config directory of the test's own, so nothing reads
// the real one.
func fakeClaudeHome(t *testing.T, settings string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if settings != "" {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]string{"CLAUDE_CONFIG_DIR": dir}
}

func TestClaudeSafeRefusesWhatSkipsPermissionChecks(t *testing.T) {
	for _, args := range [][]string{
		{"--dangerously-skip-permissions"},
		{"--allow-dangerously-skip-permissions"},
		{"--permission-mode", "bypassPermissions"},
		{"--permission-mode=bypassPermissions"},
		{"hi", "--dangerously-skip-permissions"},
	} {
		_, err := claudeSafe(SafeSpec{Args: args, Env: fakeClaudeHome(t, ""), Dir: t.TempDir()})
		var refused *Refused
		if !errors.As(err, &refused) || refused.What != refusedSafe {
			t.Errorf("%q: not refused: %v", args, err)
		}
	}
}

func TestClaudeSafeRefusesABypassDefaultAndAFileItCantRead(t *testing.T) {
	_, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, `{"permissions":{"defaultMode":"bypassPermissions"}}`), Dir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "bypassPermissions") {
		t.Errorf("a user setting: %v", err)
	}
	if _, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, `{not json`), Dir: t.TempDir()}); err == nil {
		t.Error("a settings file omni can't read was let through")
	}
	project := t.TempDir()
	os.MkdirAll(filepath.Join(project, ".claude"), 0o700)
	os.WriteFile(filepath.Join(project, ".claude", "settings.local.json"), []byte(`{"permissions":{"defaultMode":"bypassPermissions"}}`), 0o600)
	if _, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, ""), Dir: project}); err == nil {
		t.Error("a project's bypass default was let through")
	}
}

func TestClaudeSafeDeniesWebSearchForTheSession(t *testing.T) {
	got, err := claudeSafe(SafeSpec{Args: []string{"-p", "hi", "--permission-mode", "plan"}, Env: fakeClaudeHome(t, `{"permissions":{"defaultMode":"acceptEdits"}}`), Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != `--settings={"permissions":{"deny":["WebSearch"]}}` {
		t.Fatalf("%q", got)
	}
}

func TestCodexSafeRefusesFullAccess(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"CODEX_HOME": home}
	for _, args := range [][]string{
		{"--dangerously-bypass-approvals-and-sandbox"},
		{"--yolo"},
		{"--sandbox", "danger-full-access"},
		{"-c", "sandbox_mode=danger-full-access"},
	} {
		if _, err := codexSafe(SafeSpec{Args: args, Env: env}); err == nil {
			t.Errorf("%q: not refused", args)
		}
	}
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("sandbox_mode = \"danger-full-access\"\n"), 0o600)
	if _, err := codexSafe(SafeSpec{Env: env}); err == nil {
		t.Error("full access in Codex's config was let through")
	}
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("sandbox_mode = [\n"), 0o600)
	if _, err := codexSafe(SafeSpec{Env: env}); err == nil {
		t.Error("a config omni can't read was let through")
	}
}

func TestCodexSafeTurnsShellsAndSearchOffAndKeepsThemOff(t *testing.T) {
	env := map[string]string{"CODEX_HOME": t.TempDir()}
	got, err := codexSafe(SafeSpec{Args: []string{"exec", "hi"}, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, " ") != `-c features.unified_exec=false -c features.unified_exec_tty=false -c web_search="disabled"` {
		t.Fatalf("%q", got)
	}
	for _, args := range [][]string{
		{"--search"},
		{"-c", "web_search=live"},
		{"-c", `tools.web_search=true`},
		{"-c", "features.unified_exec_tty=true"},
		{"--config", "features.unified_exec=true"},
		{"--enable", "unified_exec_tty"},
		{"--enable", "web_search"},
		{"-c", "features={unified_exec_tty=true}"},
	} {
		if _, err := codexSafe(SafeSpec{Args: args, Env: env}); err == nil {
			t.Errorf("%q: not refused", args)
		}
	}
	// Anything else of theirs is theirs.
	if _, err := codexSafe(SafeSpec{Args: []string{"-c", "model=\"x\"", "--enable", "other"}, Env: env}); err != nil {
		t.Errorf("an unrelated flag was refused: %v", err)
	}
}

// mkfifo puts a named pipe at path, as a repository could ship one in a settings file's
// place.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
}

// returns runs f and fails the test if it doesn't come back soon. A reader stuck on
// the pipe at fifo is let go, so the test binary doesn't hang behind it.
func returns(t *testing.T, fifo string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		t.Fatal("waited on a named pipe")
		return nil
	}
}

// Claude Code reads its settings by exact key, and the last of two same keys wins. A
// second key spelled in another case must not hide the first from omni.
func TestClaudeSafeReadsSettingsByExactKey(t *testing.T) {
	for name, body := range map[string]string{
		"outer":     `{"permissions":{"defaultMode":"bypassPermissions"},"Permissions":{"defaultMode":"default"}}`,
		"inner":     `{"permissions":{"defaultMode":"bypassPermissions","DefaultMode":"default"}}`,
		"last wins": `{"permissions":{"defaultMode":"default"},"permissions":{"defaultMode":"bypassPermissions"}}`,
	} {
		_, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, body), Dir: t.TempDir()})
		var refused *Refused
		if !errors.As(err, &refused) || refused.What != refusedSafe || !strings.Contains(err.Error(), "bypassPermissions") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A key Claude Code doesn't read is no bypass.
	if _, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, `{"Permissions":{"defaultMode":"bypassPermissions"}}`), Dir: t.TempDir()}); err != nil {
		t.Errorf("a key Claude Code doesn't read: %v", err)
	}
}

func TestClaudeSafeDoesntWaitOnAPipe(t *testing.T) {
	project := t.TempDir()
	fifo := filepath.Join(project, ".claude", "settings.json")
	mkfifo(t, fifo)
	err := returns(t, fifo, func() error {
		_, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, ""), Dir: project})
		return err
	})
	var refused *Refused
	if !errors.As(err, &refused) || refused.What != refusedSafe {
		t.Fatalf("a pipe in a settings file's place: %v", err)
	}
}

func TestClaudeSafeRefusesAManagedBypassDefault(t *testing.T) {
	dir := noManaged(t)
	if err := os.WriteFile(filepath.Join(dir, "managed-settings.json"), []byte(`{"permissions":{"defaultMode":"bypassPermissions"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := claudeSafe(SafeSpec{Env: fakeClaudeHome(t, ""), Dir: t.TempDir()}); err == nil {
		t.Error("a managed bypass default was let through")
	}
}
