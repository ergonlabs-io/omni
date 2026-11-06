package sessionlog

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

const plantedPage = "PLANTED-page-5e1d"

func holdsPlanted(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if data, err := os.ReadFile(p); err == nil && bytes.Contains(data, []byte(plantedPage)) {
			found = append(found, p)
		}
		return nil
	})
	return found
}

// A writer that has its requests open, as a running session's does, loses them on
// removal and goes on: its next request starts a new chain, numbered past the old.
func TestRequestsAreRemovedUnderAnOpenWriter(t *testing.T) {
	dir := t.TempDir()
	s := OpenRequests(dir)
	defer s.Close()
	old, err := s.PutRequest("main", []byte(`{"messages":["`+plantedPage+`"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(old); err != nil {
		t.Fatal(err)
	}
	side, err := s.PutRequest("side", []byte(`{"messages":["`+plantedPage+` again"]}`))
	if err != nil {
		t.Fatal(err)
	}

	if err := RemoveRequests(dir, "it carried a page that was removed"); err != nil {
		t.Fatal(err)
	}
	if found := holdsPlanted(t, dir); len(found) != 0 {
		t.Fatalf("still there: %v", found)
	}
	// Removed under it, so there is nothing to make durable.
	if err := s.Sync(side); err != nil {
		t.Fatalf("sync of a removed request: %v", err)
	}

	next, err := s.PutRequest("main", []byte(`{"messages":["the page was removed"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Sync(next); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(next), "#2:") {
		t.Errorf("numbered %s, want on from 1", next)
	}
	r := NewRequestReader(dir)
	if body, err := r.Get(next); err != nil || !bytes.Contains(body, []byte("was removed")) {
		t.Fatalf("the new request: %q %v", body, err)
	}
	for _, ref := range []string{string(old), string(side)} {
		_, err := NewRequestReader(dir).Get(event.BlobRef(ref))
		if !errors.Is(err, ErrRequestRemoved) || !strings.Contains(err.Error(), "it carried a page that was removed") {
			t.Errorf("%s: %v", ref, err)
		}
	}
	if found := holdsPlanted(t, dir); len(found) != 0 {
		t.Fatalf("back again: %v", found)
	}
}

// A writer that opens the chain later, in this process or after a restart, numbers
// on from what was removed too, so an old ref never names a new body.
func TestARemovedChainIsNumberedOnByTheNextWriter(t *testing.T) {
	dir := t.TempDir()
	s := OpenRequests(dir)
	var last string
	for range 3 {
		ref, err := s.PutRequest("main", []byte(`{"n":"`+plantedPage+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		last = string(ref)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRequests(dir, "removed"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveRequests(dir, "removed again"); err != nil {
		t.Fatal(err)
	}
	later := OpenRequests(dir)
	defer later.Close()
	ref, err := later.PutRequest("main", []byte(`{"n":"new"}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := refNumber(t, string(ref)); n <= refNumber(t, last) {
		t.Errorf("new %s after old %s", ref, last)
	}
	if _, err := NewRequestReader(dir).Get(event.BlobRef(last)); !errors.Is(err, ErrRequestRemoved) || !strings.Contains(err.Error(), "removed again") {
		t.Errorf("%v", err)
	}
}

func refNumber(t *testing.T, ref string) uint64 {
	t.Helper()
	id, err := parseRequestRef(event.BlobRef(ref))
	if err != nil {
		t.Fatal(err)
	}
	return id.n
}
