package record

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func TestPresenceLeavesNothingIfNothingCame(t *testing.T) {
	base := t.TempDir()
	p, err := NewPresence(base, "claude", WithSessionMeta(func(m *event.SessionMeta) { m.Address = "here/" + string(m.ID) }))
	if err != nil {
		t.Fatal(err)
	}
	meta, err := sessionlog.NewStore(base).Get(context.Background(), event.SessionID(filepath.Base(p.Dir())))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Kind != "wrapped:claude" || meta.Address != "here/"+string(meta.ID) {
		t.Errorf("meta %+v", meta)
	}
	if meta.Holder == nil {
		t.Error("nothing holds the lease")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("still there: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Errorf("second close: %v", err)
	}
}

func TestPresenceKeepsWhatCame(t *testing.T) {
	base := t.TempDir()
	var log sessionlog.Log
	var lease sessionlog.Lease
	p, err := NewPresence(base, "claude", WithLogHost(func(_ event.SessionID, l sessionlog.Log, h sessionlog.Lease) sessionlog.Log {
		log, lease = l, h
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	item := event.Item{ID: "itm_1", Body: event.Notice{Level: "info", Code: "test", Text: "from elsewhere"}}
	if _, err := log.Append(context.Background(), lease.Epoch(), item); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	store := sessionlog.NewStore(base)
	id := event.SessionID(filepath.Base(p.Dir()))
	if _, err := store.Get(context.Background(), id); err != nil {
		t.Fatalf("gone: %v", err)
	}
	if _, err := store.Holder(context.Background(), id); !errors.Is(err, sessionlog.ErrNoHolder) {
		t.Errorf("lease after close: %v", err)
	}
}

func TestRecorderTakesSessionMeta(t *testing.T) {
	base := t.TempDir()
	r, err := New(base, "codex", "test", WithSessionMeta(func(m *event.SessionMeta) { m.Name = "named" }))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	meta, err := sessionlog.NewStore(base).Get(context.Background(), event.SessionID(filepath.Base(r.Dir())))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Name != "named" || meta.Kind != "wrapped:codex" {
		t.Errorf("meta %+v", meta)
	}
}
