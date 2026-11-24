package skillstore

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

func skillDir(s *Store, name string) string {
	return filepath.Join(s.Home, "projects", string(testProject), "skills", name)
}

// snapshot is every file under dir, by path, with its bytes.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A rejected pending version with no accepted one leaves a skill none of whose
// versions loads. It is still listed and shown, and purged by its inventory, so it
// can't block the workspace's removal.
func TestStrandedSkillIsListedShownAndPurgedByInventory(t *testing.T) {
	s, v, kc := fixture(t)
	if err := s.Mutate(testProject, v.Name, "pending", v.Meta.PlanHash, "reject", ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.List(testProject)
	if err != nil || len(rows) != 1 || !rows[0].Stranded {
		t.Fatalf("the stranded skill isn't listed: %+v %v", rows, err)
	}
	shown, err := s.Show(testProject, v.Name, "")
	if err != nil || shown.Stranded == "" || shown.Inventory == "" || shown.Plan != nil {
		t.Fatalf("%+v %v", shown, err)
	}
	if _, err = s.Show(testProject, v.Name, "v1"); err == nil {
		t.Fatal("an explicit version that isn't there was shown")
	}
	// A purge bound to an inventory that has changed since is refused.
	other := filepath.Join(skillDir(s, v.Name), "rejected", "x")
	if err = os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err = write(filepath.Join(other, "meta.json"), VersionMeta{}); err != nil {
		t.Fatal(err)
	}
	if err = s.Purge(testProject, v.Name, shown.Inventory); !errors.Is(err, ErrChanged) {
		t.Fatalf("a changed inventory was purged: %v", err)
	}
	if shown, err = s.Show(testProject, v.Name, ""); err != nil {
		t.Fatal(err)
	}
	if err = s.Purge(testProject, v.Name, shown.Inventory); err != nil {
		t.Fatal(err)
	}
	if has, err := s.HasSkills(testProject); err != nil || has {
		t.Fatalf("the workspace still has skills: %v %v", has, err)
	}
	if len(kc.Items()) != 0 {
		t.Fatal("purge kept the identity key")
	}

	// A version whose plan no longer matches its hash is unloadable too.
	s, v, _ = fixture(t)
	path := filepath.Join(skillDir(s, v.Name), "pending", "plan.json")
	b, _ := os.ReadFile(path)
	if err = os.WriteFile(path, []byte(strings.Replace(string(b), "/accounts", "/elsewhere", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if shown, err = s.Show(testProject, v.Name, ""); err != nil || shown.Stranded == "" {
		t.Fatalf("%+v %v", shown, err)
	}
	if err = s.Purge(testProject, v.Name, shown.Inventory); err != nil {
		t.Fatal(err)
	}
}

// Zero-retention trial outputs last hours, not the pending version's life, and no
// superseded or rejected copy keeps any.
func TestZeroRetentionOutputsAreShortLivedAndNeverSuperseded(t *testing.T) {
	s, v, _ := fixture(t)
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_zero", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Finish(result(v, skillrun.Passed), 0); err != nil {
		t.Fatal(err)
	}
	captures := filepath.Join(skillDir(s, v.Name), "pending", "captures")
	base := s.now()
	s.Now = func() time.Time { return base.Add(ZeroRetentionTrial) }
	if err = s.Sweep(0, false); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(captures); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("zero-retention outputs outlived %v: %v", ZeroRetentionTrial, err)
	}

	// A review supersedes the pending version without its captures.
	s, v, _ = fixture(t)
	trial(t, s, v, skillrun.Passed)
	if _, err = s.Review(testProject, v.Name, v.Meta.PlanHash, map[string]skillrun.Param{"date": {Type: "date", Derive: "today", TZ: "person"}}, nil); err != nil {
		t.Fatal(err)
	}
	old, _ := filepath.Glob(filepath.Join(skillDir(s, v.Name), "superseded", "*", "captures"))
	if len(old) != 0 {
		t.Fatalf("a superseded version kept its trial captures: %v", old)
	}
	// An older superseded copy that still has some loses them at reject.
	stale := filepath.Join(skillDir(s, v.Name), "superseded", "old", "captures")
	if err = os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	changed, err := s.Show(testProject, v.Name, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Mutate(testProject, v.Name, "pending", changed.Meta.PlanHash, "reject", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reject left a superseded copy's captures")
	}
}

// holdLock takes a lock file the way another process would.
func holdLock(t *testing.T, path string) func() {
	t.Helper()
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return func() { syscall.Close(fd) }
}

// A generation holds its own lock across the model call, not the publication lock:
// the store reads and changes while it is out. A publication held briefly is waited
// for; one held longer than the wait is busy, and the sweep goes on to other
// projects past it.
func TestStoreLocksWaitAndNeverWaitOnAGeneration(t *testing.T) {
	s, v, _ := fixture(t)
	root := filepath.Join(s.Home, "projects", string(testProject), "skills")
	release := holdLock(t, filepath.Join(root, ".generate.lock"))
	if _, err := s.Show(testProject, v.Name, "pending"); err != nil {
		t.Fatalf("a generation's model call blocked the store: %v", err)
	}
	release()

	brief := holdLock(t, filepath.Join(root, skillgen.PublishLockName))
	go func() { time.Sleep(200 * time.Millisecond); brief() }() // sleep: the lock is held briefly so Show must wait for it
	if _, err := s.Show(testProject, v.Name, "pending"); err != nil {
		t.Fatalf("a brief publication wasn't waited for: %v", err)
	}

	s.LockWait = 50 * time.Millisecond
	release = holdLock(t, filepath.Join(root, skillgen.PublishLockName))
	defer release()
	if _, err := s.Show(testProject, v.Name, "pending"); !errors.Is(err, ErrBusy) {
		t.Fatalf("%v", err)
	}
	// Another project's expired captures still go while this one is busy.
	other := New(s.Home, s.Keys, s.Recordings)
	other.Now = s.Now
	b := filepath.Join(s.Home, "projects", "prj_B", "skills", "portfolio", "pending")
	if err := os.MkdirAll(filepath.Join(b, "captures"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := VersionMeta{}
	m.State = "rejected"
	if err := write(filepath.Join(b, "meta.json"), m); err != nil {
		t.Fatal(err)
	}
	other.LockWait = 50 * time.Millisecond
	if err := other.Sweep(7, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("the busy project wasn't reported: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b, "captures")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the sweep stopped at the busy project")
	}
}

// A scrub checks and locks the skill before any tombstone: a running skill or a
// changed set of versions leaves everything as it was.
func TestScrubLeaseLocksBeforeChanging(t *testing.T) {
	s, v, _ := fixture(t)
	secret := "fake-account"
	if err := writeBytes(filepath.Join(skillDir(s, v.Name), "pending", "SKILL.md"), []byte("mentions "+secret)); err != nil {
		t.Fatal(err)
	}
	shown, err := s.PrepareScrub(testProject, secret)
	if err != nil || len(shown) != 1 {
		t.Fatalf("%v %v", shown, err)
	}
	if _, err = s.BeginScrub(testProject, secret); !errors.Is(err, ErrChanged) {
		t.Fatalf("a scrub not shown the version went ahead: %v", err)
	}
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_busy", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	busy := snapshot(t, skillDir(s, v.Name))
	if _, err = s.BeginScrub(testProject, secret, shown...); !errors.Is(err, ErrBusy) {
		t.Fatalf("%v", err)
	}
	if after := snapshot(t, skillDir(s, v.Name)); !maps.Equal(after, busy) {
		t.Fatal("a refused scrub changed the skill")
	}
	r.Close()
	l, err := s.BeginScrub(testProject, secret, shown...)
	if err != nil {
		t.Fatal(err)
	}
	n, err := l.Apply()
	l.Close()
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
}

// A trial record written by anything but the daemon, with the identity key, isn't
// trusted: a forged confirmation can't authorise accept.
func TestForgedTrialRecordCannotAuthoriseAccept(t *testing.T) {
	s, v, _ := fixture(t)
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_forge", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Finish(result(v, skillrun.Passed), 7); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(skillDir(s, v.Name), "pending", "trial.json")
	var tr Trial
	if err = read(path, &tr); err != nil || tr.MAC == "" {
		t.Fatalf("the daemon's record isn't sealed: %+v %v", tr, err)
	}
	// Confirmed without the person: the record's MAC no longer checks.
	tr.Confirmed = true
	if err = write(path, tr); err != nil {
		t.Fatal(err)
	}
	if err = accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatalf("a forged confirmation was accepted: %v", err)
	}
	tr.MAC = ""
	if err = write(path, tr); err != nil {
		t.Fatal(err)
	}
	if err = accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatalf("an unsealed record was accepted: %v", err)
	}
}

// Once accept has made the version active, failing to clean up evidence doesn't
// make it report failure; the sweep retries. An accept a crash cut short after its
// metadata is finished by the sweep.
func TestAcceptCleanupIsRetriedAndInterruptedAcceptsFinish(t *testing.T) {
	s, v, _ := fixture(t)
	trial(t, s, v, skillrun.Passed)
	// A cited recording that can't lose its captures yet makes cleanup fail.
	dir, err := s.Recordings.Dir(testProject)
	if err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dir, v.Meta.Source.Recordings[0])
	if err = os.MkdirAll(rec, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(skillrec.Meta{TraceSchema: skillrec.TraceSchema, ID: v.Meta.Source.Recordings[0], Project: testProject, Skill: v.Name, State: skillrec.StateRecording})
	if err = os.WriteFile(filepath.Join(rec, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var warned []string
	s.Logf = func(f string, a ...any) { warned = append(warned, f) }
	if err = accept(s, v); err != nil {
		t.Fatalf("accept reported failure after activating: %v", err)
	}
	if active(skillDir(s, v.Name)) != "v1" || len(warned) == 0 {
		t.Fatalf("active %q, warnings %v", active(skillDir(s, v.Name)), warned)
	}

	// Interrupted after the pending metadata said accepted.
	s, v, _ = fixture(t)
	path := filepath.Join(skillDir(s, v.Name), "pending", "meta.json")
	var m VersionMeta
	if err = read(path, &m); err != nil {
		t.Fatal(err)
	}
	m.State, m.Version, m.AcceptedBy = "accepted", 1, "person"
	if err = write(path, m); err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(7, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.Show(testProject, v.Name, "active")
	if err != nil || got.Ref != "v1" || got.Meta.State != "accepted" {
		t.Fatalf("%+v %v", got, err)
	}
}
