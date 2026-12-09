package api

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// A key's turn is held by one at a time, and a key nobody holds or waits for is not
// kept: bridgeReads and spawns would otherwise grow by every session and tree seen.
func TestTurnsAreExclusiveAndForgotten(t *testing.T) {
	var ts turns
	first, err := ts.acquire(context.Background(), "a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := ts.acquire(ctx, "a"); err == nil {
		t.Fatal("a second holder got the turn")
	}
	other, err := ts.acquire(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	other()
	if n := ts.size(); n != 1 {
		t.Errorf("%d keys kept with one held", n)
	}
	first()
	for i := range 1000 {
		done, err := ts.acquire(context.Background(), fmt.Sprint("session-", i))
		if err != nil {
			t.Fatal(err)
		}
		done()
	}
	if n := ts.size(); n != 0 {
		t.Errorf("%d keys kept with none held", n)
	}
}

// The registry keeps the newest events and every client.
func TestSharingRegistryEventsAreBounded(t *testing.T) {
	s := NewSharingClients(filepath.Join(t.TempDir(), "clients.json"))
	f := sharingClientFile{Clients: map[string]sharingClientRecord{"client:a": {}}}
	for i := range 2*maxClientEvents + 5 {
		f.Events = append(f.Events, sharingClientEvent{AtMs: int64(i), Action: "register", Name: "client:a"})
	}
	if err := s.write(f); err != nil {
		t.Fatal(err)
	}
	got, err := s.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != maxClientEvents || got.Events[len(got.Events)-1].AtMs != int64(2*maxClientEvents+4) || len(got.Clients) != 1 {
		t.Errorf("kept %d events (last %d) and %d clients", len(got.Events), got.Events[len(got.Events)-1].AtMs, len(got.Clients))
	}
}
