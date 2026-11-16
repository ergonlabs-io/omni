package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillstore"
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

func TestRemovingProjectPurgesVersionedSkillsAndKeys(t *testing.T) {
	s, home := newProjects(t)
	p, err := s.CreateProject("skill-purge", "workspace", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject("skill-keep", "other", []event.Folder{rw(folder(t))})
	if err != nil {
		t.Fatal(err)
	}
	kc := keychaintest.New()
	recordings := skillrec.NewStore(home)
	skills := skillstore.New(home, kc, recordings)
	for _, id := range []event.ProjectID{p.ID, other.ID} {
		dir := filepath.Join(home, "projects", string(id), "skills", "portfolio", "v1")
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "plan.json"), []byte(`{"fake":"plan"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err = kc.Put(string(id)+"/portfolio", "fake-key"); err != nil {
			t.Fatal(err)
		}
	}
	r := &Recordings{Store: recordings, Keys: kc, Skills: skills}
	s.Purge = r.Purge
	if err = s.RemoveProject(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(home, "projects", string(p.ID), "skills", "portfolio")); !os.IsNotExist(err) {
		t.Fatal("workspace kept its versioned skills", err)
	}
	if _, ok := kc.Items()[string(p.ID)+"/portfolio"]; ok {
		t.Fatal("workspace kept skill identity key")
	}
	if _, err = os.Stat(filepath.Join(home, "projects", string(other.ID), "skills", "portfolio", "v1", "plan.json")); err != nil {
		t.Fatal("another workspace was changed", err)
	}
	if _, ok := kc.Items()[string(other.ID)+"/portfolio"]; !ok {
		t.Fatal("another workspace lost its key")
	}
}
