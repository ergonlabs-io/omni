package acp

import (
	"context"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Exercise the production Backend against the real daemon API over a private
// Unix socket. A recorded wrapped log needs no model, launcher or credentials.
func TestDaemonBackend(t *testing.T) {
	home, err := os.MkdirTemp("", "acp-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("OMNI_HOME", home)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store := sessionlog.NewStore(filepath.Join(home, "sessions"))
	l, lease, err := store.Create(ctx, event.SessionMeta{ID: "s", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range fixture(t) {
		if _, err = l.Append(ctx, lease.Epoch(), e.Item); err != nil {
			t.Fatal(err)
		}
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	if err = lease.Release(); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(home, "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := api.New(api.Config{Sessions: store, Logger: log.New(io.Discard, "", 0)})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close(); <-done })
	d := &Daemon{Socket: socket, Hello: api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "acp-test", ID: "fake-client"}}}
	var got api.SessionResult
	if err = d.Call(ctx, "session.get", api.SessionRef{SessionID: "s"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Session.Kind != "wrapped:claude" {
		t.Fatal(got)
	}
	first, err := d.Subscribe(ctx, "s", 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.Snapshot().HeadSeq != uint64(len(fixture(t))) {
		t.Fatal(first.Snapshot())
	}
	entry, err := first.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Seq != 1 {
		t.Fatal(entry)
	}
	first.Close()
	again, err := d.Subscribe(ctx, "s", entry.Seq+1)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	entry, err = again.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Seq != 2 {
		t.Fatal("subscription replayed cursor", entry)
	}
	var read api.ReadResult
	if err = d.Call(ctx, "session.read", api.ReadParams{SessionID: "s", From: entry.Seq, Limit: 1}, &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Entries) != 1 || read.Entries[0].Seq != entry.Seq {
		t.Fatal(read)
	}
}
