package daemon

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestAuditIsOffUnlessOmniConfTurnsItOn(t *testing.T) {
	m := modelsIn(t, "")
	hook, stop := startAudit(context.Background(), m.Home, m, tools.NewSecrets(nil), sessionlog.NewStore(t.TempDir()), log.New(io.Discard, "", 0))
	defer stop()
	if hook != nil {
		t.Error("the audit tap runs with no [audit] table")
	}
}

func TestAuditStreamsASessionsLogToTheConfiguredDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "trail")
	m := modelsIn(t, "[audit]\nenabled = true\njsonl_dir = \""+dir+"\"\n")
	if err := os.WriteFile(filepath.Join(m.Home, "device"), []byte("priya-mac\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Audit(); !got.Enabled || got.JSONLDir != dir {
		t.Fatalf("Audit() = %+v", got)
	}
	store := sessionlog.NewStore(filepath.Join(m.Home, "sessions"))
	hook, stop := startAudit(context.Background(), m.Home, m, tools.NewSecrets(nil), store, log.New(io.Discard, "", 0))
	if hook == nil {
		t.Fatal("no tap with the export on")
	}
	l, lease, err := store.Create(context.Background(), event.SessionMeta{ID: "ses_1", Kind: "native", ProjectID: "prj_x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(context.Background(), lease.Epoch(), event.Item{ID: "t1", Version: event.Version,
		Body: event.Taint{Reason: "words that stay home", Source: "peer:x", By: event.TaintPeer}}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	hook("ses_1")
	// sleep: unconverted (C0-42 phase 2): the tap loses a touch if stop lands first (its kick path reads with the cancelled ctx), and it has no "read" hook
	time.Sleep(300 * time.Millisecond)
	stop() // flushes
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("files %v, %v", entries, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	text := string(b)
	if !strings.Contains(text, `"kind":"session.tainted"`) || !strings.Contains(text, `"device":"priya-mac"`) || !strings.Contains(text, `"project":"prj_x"`) {
		t.Errorf("file = %s", text)
	}
	if strings.Contains(text, "words that stay home") {
		t.Errorf("content left with include_content off: %s", text)
	}
	if _, err := os.Stat(filepath.Join(m.Home, auditState)); err != nil {
		t.Errorf("the tap kept no place: %v", err)
	}
}

func TestADaemonThatCantReadItsConfigExportsNothing(t *testing.T) {
	m := modelsIn(t, "[audit\nenabled = true\n")
	if a := m.Audit(); a.Enabled {
		t.Errorf("Audit() = %+v from a file that can't be read", a)
	}
}
