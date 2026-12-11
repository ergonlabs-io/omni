package project

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
)

// An old record, from before project settings, keeps working: its Defaults become
// settings when read, the file is left alone until a change, and the old field still
// reads the same.
func TestOldRecordMigrates(t *testing.T) {
	s := newStore(t)
	dir := tempDir(t)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"id":"prj_OLD","name":"shop","aliases":[],"folders":[{"path":"` + dir + `","access":"rw"}],` +
		`"defaults":{"model":"claude-sonnet-5","policy":"strict","budget":"5usd","bridge":true,"nudge":true},"createdAtMs":1}`
	path := filepath.Join(s.dir, "prj_OLD.json")
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := s.Get("prj_OLD")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := config.ParseProjectSettings(p.Settings)
	if err != nil {
		t.Fatalf("%v\n%s", err, p.Settings)
	}
	if ps.Model() != "claude-sonnet-5" || !ps.Bridge() || !ps.Nudge() {
		t.Errorf("migrated settings = %q", p.Settings)
	}
	if p.Defaults != (Defaults{Model: "claude-sonnet-5", Policy: "strict", Budget: "5usd", Bridge: true, Nudge: true}) {
		t.Errorf("defaults = %+v", p.Defaults)
	}
	if data, _ := os.ReadFile(path); string(data) != old {
		t.Error("reading rewrote the record")
	}

	// The old field still writes: turning nudging off takes the key out.
	d := p.Defaults
	d.Nudge = false
	p, err = s.Update(p.ID, Update{Defaults: &d})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.Settings, "nudge") || !strings.Contains(p.Settings, "bridge") || p.SettingsRev != 1 {
		t.Errorf("settings after update = %q, rev %d", p.Settings, p.SettingsRev)
	}
	again, err := s.Get(p.ID)
	if err != nil || again.Settings != p.Settings || again.Defaults.Policy != "strict" {
		t.Errorf("re-read = %+v, %v", again, err)
	}
}

func TestSetSettings(t *testing.T) {
	s := newStore(t)
	p, err := s.Create("c1", "shop", []event.Folder{rw(tempDir(t))})
	if err != nil {
		t.Fatal(err)
	}
	if p.Settings != "" || p.SettingsRev != 0 {
		t.Fatalf("new project = %+v", p)
	}
	p, err = s.SetSettings(p.ID, "[native]\nmodel = \"m\"\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.SettingsRev != 1 || p.Defaults.Model != "m" {
		t.Errorf("after set = %+v", p)
	}
	if _, err := s.SetSettings(p.ID, "bridge = true\n", 0); !errors.Is(err, ErrSettingsChanged) {
		t.Errorf("stale write: %v", err)
	}
	if _, err := s.SetSettings(p.ID, "[backends.x]\nbase_url = \"http://x\"\n", -1); !errors.Is(err, ErrSettings) {
		t.Errorf("global key: %v", err)
	}
	path := filepath.Join(s.dir, string(p.ID)+".json")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode: %v, %v", fi.Mode(), err)
	}
}

// A project can't make the home folder, the root or omni's own home writable.
func TestWritableRefusesTheFloor(t *testing.T) {
	s := newStore(t)
	config := mkdir(t, filepath.Join(s.home, "Library"))
	for _, path := range []string{"/", s.home, config, filepath.Dir(s.dir), filepath.Join(filepath.Dir(s.dir), "sessions")} {
		text := "[sandbox]\nwritable = [\"" + path + "\"]\n"
		if err := s.CheckSettings(text); !errors.Is(err, ErrSettings) {
			t.Errorf("%s: %v", path, err)
		}
	}
	ok := tempDir(t)
	if err := s.CheckSettings("[sandbox]\nwritable = [\"" + ok + "\"]\n"); err != nil {
		t.Errorf("%s: %v", ok, err)
	}
}

func TestSettingsLog(t *testing.T) {
	s := newStore(t)
	p, err := s.Create("c1", "shop", []event.Folder{rw(tempDir(t))})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LogChange(p.ID, Change{By: "cli", Method: "project.config.set", Rev: 1, Loosened: []config.Loosening{{Path: "bridge", From: "false", To: "true"}}, Confirmed: true}); err != nil {
		t.Fatal(err)
	}
	got, err := s.History(p.ID)
	if err != nil || len(got) != 1 || got[0].Loosened[0].Path != "bridge" || got[0].AtMs == 0 {
		t.Fatalf("history = %+v, %v", got, err)
	}
	// The log isn't a record.
	if all, err := s.List(); err != nil || len(all) != 1 {
		t.Errorf("list = %v, %v", all, err)
	}
	if err := s.Remove(p.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.History(p.ID); len(got) != 0 {
		t.Errorf("the log outlived its project: %v", got)
	}
}

// A project's read_only adds to a repo's and takes nothing away from it, and a rule
// that leads out of a folder is ignored.
func TestNarrowProject(t *testing.T) {
	dir := tempDir(t)
	mkdir(t, filepath.Join(dir, "vendor"))
	mkdir(t, filepath.Join(dir, "docs"))
	if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte("read_only = [\"vendor\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	folders, _, err := Narrow([]event.Folder{rw(dir)})
	if err != nil {
		t.Fatal(err)
	}
	got, notice, err := NarrowProject(folders, []event.Folder{rw(dir)}, []string{"docs", filepath.Join(dir, "vendor"), "../outside"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, ro(filepath.Join(dir, "vendor"))) || !slices.Contains(got, ro(filepath.Join(dir, "docs"))) {
		t.Errorf("folders = %v", got)
	}
	if !strings.Contains(notice, "../outside") {
		t.Errorf("notice = %q", notice)
	}

	g, _, err := NarrowGrantProject(event.FolderGrant{Path: dir, Access: event.AccessRW}, []event.Folder{rw(dir)}, []string{"docs"})
	if err != nil || !slices.Contains(g.ReadOnly, filepath.Join(dir, "docs")) {
		t.Errorf("grant = %+v, %v", g, err)
	}
}
