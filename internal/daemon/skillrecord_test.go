package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/skillrec"
)

// Removing a project purges its recordings and its skills' identity keys, and leaves
// another project's (decision 4).
func TestRemovingAProjectPurgesItsRecordings(t *testing.T) {
	s, home := newProjects(t)
	p, err := s.CreateProject("c/1", "shop", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject("c/2", "other", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	store := skillrec.NewStore(home)
	kc := keychaintest.New()
	for _, id := range []event.ProjectID{p.ID, other.ID} {
		dir, _ := store.Dir(id)
		if err := os.MkdirAll(filepath.Join(dir, "rec_0123456789abcdef"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "rec_0123456789abcdef", "meta.json"), []byte(`{"trace_schema":1,"id":"rec_0123456789abcdef","skill":"read-portfolio","state":"recorded"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := kc.Put(string(id)+"/read-portfolio", "00"); err != nil {
			t.Fatal(err)
		}
	}
	r := &Recordings{Store: store, Keys: kc}
	s.Purge = r.Purge
	if err := s.RemoveProject(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	gone, _ := store.Dir(p.ID)
	kept, _ := store.Dir(other.ID)
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Error("the removed project's recordings stayed")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error("another project's recordings went")
	}
	items := kc.Items()
	if _, ok := items[string(p.ID)+"/read-portfolio"]; ok {
		t.Error("the removed project's identity key stayed")
	}
	if _, ok := items[string(other.ID)+"/read-portfolio"]; !ok {
		t.Error("another project's identity key went")
	}
}
