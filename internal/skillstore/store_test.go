package skillstore

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/keychain/keychaintest"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

const testProject event.ProjectID = "prj_A"

func fixture(t *testing.T) (*Store, *View, *keychaintest.Fake) {
	t.Helper()
	home := t.TempDir()
	kc := keychaintest.New()
	s := New(home, kc, skillrec.NewStore(home))
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	key, err := skillrec.IdentityKey(kc, testProject, "portfolio", true)
	if err != nil {
		t.Fatal(err)
	}
	p := &skillrun.Plan{IRSchema: skillrun.IRSchema, Name: "portfolio", Origins: []string{"https://example.test"}, Params: map[string]skillrun.Param{"date": {Type: "date"}}, Identity: &skillrun.Identity{Account: &skillrun.Account{Source: skillrun.Source{StepID: "s1", Kind: "path", Pattern: "/accounts/{account}"}, IDHMAC: skillrun.IdentityHMAC(key, "https://example.test", string(testProject), "fake-account"), ShownAs: "Fake ••12", ConfirmedBy: "person"}, Bootstrap: []string{"s1"}}, Steps: []skillrun.Step{{StepID: "s1", Op: skillrun.OpNavigate, Path: "/accounts", Class: "navigate"}, {StepID: "s2", Op: skillrun.OpExtractValue, Label: "Total", Output: "total", Type: "money"}}}
	if err = skillrun.Validate(p); err != nil {
		t.Fatal(err)
	}
	dir, _ := s.dir(testProject, p.Name)
	path := filepath.Join(dir, "pending")
	if err = os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	m := VersionMeta{}
	m.State = "pending"
	m.CreatedAt = now
	m.PlanHash = skillgen.PlanHash(p)
	m.Source.TraceSchema = skillrec.TraceSchema
	m.Source.Recordings = []string{"rec_0123456789abcdef"}
	for name, v := range map[string]any{"plan.json": p, "meta.json": m, "questions.json": []skillgen.Question{}} {
		if err = write(filepath.Join(path, name), v); err != nil {
			t.Fatal(err)
		}
	}
	if err = writeBytes(filepath.Join(path, "SKILL.md"), []byte(skillgen.SkillMD(p, &skillrec.Trace{}))); err != nil {
		t.Fatal(err)
	}
	v, err := s.Show(testProject, p.Name, "pending")
	if err != nil {
		t.Fatal(err)
	}
	return s, v, kc
}
func result(v *View, state string) *skillrun.Result {
	r := &skillrun.Result{Outcome: state, Params: map[string]string{"date": "2026-11-16"}, Outputs: map[string]*skillrun.Output{"total": {Name: "total", Value: "$42.00", Status: skillrun.StatusOK}}}
	for _, st := range v.Plan.Steps {
		r.Steps = append(r.Steps, skillrun.StepResult{StepID: st.StepID, Outcome: skillrun.ConfirmedExecuted})
	}
	return r
}
func trial(t *testing.T, s *Store, v *View, state string) {
	t.Helper()
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_trial", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Finish(result(v, state), 7); err != nil {
		t.Fatal(err)
	}
	if state == skillrun.Passed {
		got, err := s.Show(testProject, v.Name, "pending")
		if err != nil {
			t.Fatal(err)
		}
		if err = s.ConfirmTrial(testProject, v.Name, "pending", v.Meta.PlanHash, got.Trial.CaptureHash, "ses_trial"); err != nil {
			t.Fatal(err)
		}
	}
}
func accept(s *Store, v *View) error {
	return s.Mutate(testProject, v.Name, "pending", v.Meta.PlanHash, "accept", "")
}
func TestAcceptRequiresCurrentPassedTrial(t *testing.T) {
	for _, state := range []string{"none", skillrun.Failed, skillrun.Incomplete, skillrun.Passed} {
		t.Run(state, func(t *testing.T) {
			s, v, _ := fixture(t)
			if state != "none" {
				trial(t, s, v, state)
			}
			err := accept(s, v)
			if state == skillrun.Passed {
				if err != nil {
					t.Fatal(err)
				}
				got, err := s.Show(testProject, v.Name, "active")
				if err != nil || got.Ref != "v1" || got.Meta.AcceptedBy != "person" {
					t.Fatalf("%+v %v", got, err)
				}
				if _, err = os.Stat(filepath.Join(s.Home, "projects", string(testProject), "skills", v.Name, "v1", "captures")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("accept retained trial evidence")
				}
			} else {
				if !errors.Is(err, ErrTrial) {
					t.Fatal(err)
				}
				got, err := s.Show(testProject, v.Name, "pending")
				if err != nil || got.Meta.State != "pending" || got.Active != "" {
					t.Fatalf("refused accept changed state: %+v %v", got, err)
				}
			}
		})
	}
}
func TestHashChangesAndChipsInvalidateTrial(t *testing.T) {
	s, v, _ := fixture(t)
	trial(t, s, v, skillrun.Passed)
	if err := s.Mutate(testProject, v.Name, "pending", strings.Repeat("0", 64), "accept", ""); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	changed, err := s.Review(testProject, v.Name, v.Meta.PlanHash, map[string]skillrun.Param{"date": {Type: "date", Derive: "today", TZ: "person"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Meta.PlanHash == v.Meta.PlanHash {
		t.Fatal("chip edit did not change hash")
	}
	if err = accept(s, changed); !errors.Is(err, ErrTrial) {
		t.Fatal(err)
	}
	// Even a valid older record copied to this proposal cannot authorize it.
	old, _ := filepath.Glob(filepath.Join(s.Home, "projects", string(testProject), "skills", v.Name, "superseded", "*"))
	if len(old) != 1 {
		t.Fatal(old)
	}
	var tr Trial
	if err = read(filepath.Join(old[0], "trial.json"), &tr); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Home, "projects", string(testProject), "skills", v.Name, "pending")
	if err = write(filepath.Join(path, "trial.json"), tr); err != nil {
		t.Fatal(err)
	}
	if err = accept(s, changed); !errors.Is(err, ErrTrial) {
		t.Fatal(err)
	}
	var meta VersionMeta
	if err = read(filepath.Join(old[0], "meta.json"), &meta); err != nil || meta.State != "superseded" {
		t.Fatalf("%+v %v", meta, err)
	}
}
func TestCaptureExpiryDegradesPendingAndRefusesRacingAccept(t *testing.T) {
	s, v, _ := fixture(t)
	trial(t, s, v, skillrun.Passed)
	base := s.now()
	s.Now = func() time.Time { return base.Add(8 * 24 * time.Hour) }
	if err := accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatal(err)
	}
	if err := s.Sweep(7, false); err != nil {
		t.Fatal(err)
	}
	got, err := s.Show(testProject, v.Name, "pending")
	if err != nil || got.Meta.State != "pending" || !got.NeedsParams {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err = s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_retry", nil); err == nil || !strings.Contains(err.Error(), "needs a value") {
		t.Fatal(err)
	}
	s.Now = func() time.Time { return base.Add(PendingLifetime) }
	got, err = s.Show(testProject, v.Name, "pending")
	if err != nil || got.Meta.State != "expired" {
		t.Fatalf("%+v %v", got, err)
	}
	// Expiry between accept's first evidence check and its final one: the final
	// check refuses, and no publication file changes, the listing, the active
	// pointer and the journal included.
	s, v, _ = fixture(t)
	trial(t, s, v, skillrun.Passed)
	base = s.now()
	s.Now = func() time.Time { return base }
	jumped := false
	s.beforeFinalCheck = func() {
		jumped = true
		s.Now = func() time.Time { return base.Add(8 * 24 * time.Hour) }
	}
	dir := filepath.Join(s.Home, "projects", string(testProject), "skills", v.Name)
	before := snapshot(t, dir)
	listed, _ := s.List(testProject)
	if err = accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatal(err)
	}
	if !jumped {
		t.Fatal("the clock never moved between the two checks")
	}
	if after := snapshot(t, dir); !maps.Equal(before, after) {
		t.Fatalf("racing expiry changed publication files:\n%v\n%v", before, after)
	}
	s.Now = func() time.Time { return base }
	if again, _ := s.List(testProject); !slices.Equal(listed, again) {
		t.Fatalf("racing expiry changed the listing: %v %v", listed, again)
	}
}
func TestRunLockWorkspaceAndMissingKey(t *testing.T) {
	s, v, kc := fixture(t)
	other := New(s.Home, kc, s.Recordings)
	rows, err := other.List("prj_B")
	if err != nil || len(rows) != 0 {
		t.Fatalf("%+v %v", rows, err)
	}
	if _, err = other.Show("prj_B", v.Name, "pending"); err == nil {
		t.Fatal("show crossed workspace")
	}
	if _, err = other.BeginRun("prj_B", v.Name, "pending", v.Meta.PlanHash, true, "ses_b", nil); err == nil {
		t.Fatal("run crossed workspace")
	}
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_1", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_2", nil); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	if err = other.PurgeProject(testProject); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	r.Close()
	if err = kc.Delete(string(testProject) + "/" + v.Name); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_3", nil); !errors.Is(err, skillrec.ErrRebind) {
		t.Fatal(err)
	}
	if len(kc.Items()) != 0 {
		t.Fatal("missing key was silently recreated")
	}
	s.Keys = keychain.None()
	if _, err = s.Show(testProject, v.Name, "pending"); !errors.Is(err, skillrec.ErrNoKeychain) {
		t.Fatal(err)
	}
	s.Keys = kc
	if _, err = skillrec.IdentityKey(kc, testProject, v.Name, true); err != nil {
		t.Fatal(err)
	}
	if err = s.PurgeProject(testProject); err != nil {
		t.Fatal(err)
	}
	if len(kc.Items()) != 0 {
		t.Fatal("workspace purge retained keys")
	}
	rows, err = s.List(testProject)
	if err != nil || len(rows) != 0 {
		t.Fatalf("%+v %v", rows, err)
	}
}
func TestRestartAndEvidenceDeletionPreservePlan(t *testing.T) {
	s, v, _ := fixture(t)
	trial(t, s, v, skillrun.Passed)
	path := filepath.Join(s.Home, "projects", string(testProject), "skills", v.Name, "pending")
	before, _ := os.ReadFile(filepath.Join(path, "plan.json"))
	if err := s.Sweep(0, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.Show(testProject, v.Name, "pending")
	if err != nil || !got.NeedsParams || got.Meta.State != "pending" {
		t.Fatalf("%+v %v", got, err)
	}
	after, _ := os.ReadFile(filepath.Join(path, "plan.json"))
	if string(before) != string(after) {
		t.Fatal("evidence deletion changed plan")
	}
	if err = accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatal(err)
	}
}
func TestArchiveRollbackAndPurge(t *testing.T) {
	s, v, kc := fixture(t)
	trial(t, s, v, skillrun.Passed)
	if err := accept(s, v); err != nil {
		t.Fatal(err)
	}
	if err := s.Mutate(testProject, v.Name, "v1", v.Meta.PlanHash, "rollback", "v2"); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if err := s.Mutate(testProject, v.Name, "v1", v.Meta.PlanHash, "rollback", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Mutate(testProject, v.Name, "v1", v.Meta.PlanHash, "archive", "v1"); err != nil {
		t.Fatal(err)
	}
	archived, err := s.Show(testProject, v.Name, "v1")
	if err != nil || archived.Meta.State != "archived" || archived.Active != "" {
		t.Fatalf("%+v %v", archived, err)
	}
	if _, err = s.BeginRun(testProject, v.Name, "v1", v.Meta.PlanHash, false, "ses_no", nil); err == nil {
		t.Fatal("ran archived version")
	}
	if err = s.Purge(testProject, v.Name, ""); !errors.Is(err, ErrChanged) {
		t.Fatal("purged without the shown inventory", err)
	}
	shown, err := s.Show(testProject, v.Name, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Purge(testProject, v.Name, shown.Inventory); err != nil {
		t.Fatal(err)
	}
	if len(kc.Items()) != 0 {
		t.Fatal("purge retained identity key")
	}
}
func TestUnsafePathsAndNewerSchemasRefuse(t *testing.T) {
	s, v, _ := fixture(t)
	for _, p := range []event.ProjectID{"/tmp", "../prj_A", "prj_A/../../escape", "prj_A\\escape", ""} {
		if _, err := s.List(p); err == nil {
			t.Fatalf("accepted project %q", p)
		}
	}
	for _, name := range []string{"../portfolio", "/tmp", "a/b", "a\\b"} {
		if _, err := s.Show(testProject, name, "pending"); err == nil {
			t.Fatalf("accepted name %q", name)
		}
	}
	dir, _ := s.dir(testProject, v.Name)
	p := filepath.Join(dir, "pending", "plan.json")
	v.Plan.IRSchema++
	if err := write(p, v.Plan); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Show(testProject, v.Name, "pending"); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatal(err)
	}
	s, v, _ = fixture(t)
	dir, _ = s.dir(testProject, v.Name)
	if err := os.Rename(filepath.Join(dir, "pending"), filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(dir, "pending")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Show(testProject, v.Name, "pending"); err == nil {
		t.Fatal("followed pending symlink")
	}
}

func TestTrialNeedsPersonConfirmationOfLiveOutputs(t *testing.T) {
	s, v, _ := fixture(t)
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_trial", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Finish(result(v, skillrun.Passed), 7); err != nil {
		t.Fatal(err)
	}
	if err = accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatal("accepted outputs nobody confirmed", err)
	}
	got, err := s.Show(testProject, v.Name, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfirmTrial(testProject, v.Name, "pending", v.Meta.PlanHash, "wrong-output-hash", "ses_trial"); !errors.Is(err, ErrTrial) {
		t.Fatal(err)
	}
	base := s.now()
	s.Now = func() time.Time { return base.Add(8 * 24 * time.Hour) }
	if err = s.ConfirmTrial(testProject, v.Name, "pending", v.Meta.PlanHash, got.Trial.CaptureHash, "ses_trial"); !errors.Is(err, ErrTrial) {
		t.Fatal("confirmed expired evidence", err)
	}
}
func TestSessionScrubTombstonesVersion(t *testing.T) {
	s, v, _ := fixture(t)
	trial(t, s, v, skillrun.Passed)
	if err := accept(s, v); err != nil {
		t.Fatal(err)
	}
	targets, err := s.PrepareScrub(testProject, "Total")
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Scrub(testProject, "ses_trial", "Total", targets...)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	dir, _ := s.dir(testProject, v.Name)
	var m VersionMeta
	if err = read(filepath.Join(dir, "v1", "meta.json"), &m); err != nil || m.Tombstone != "session.scrub" {
		t.Fatalf("%+v %v", m, err)
	}
	tombstone, err := s.Show(testProject, v.Name, "v1")
	if err != nil || tombstone.Plan != nil || tombstone.Meta.Tombstone == "" {
		t.Fatalf("invalid tombstone: %+v %v", tombstone, err)
	}
	if active(dir) != "" {
		t.Fatal("scrubbed version still active")
	}
	if _, err = os.Stat(filepath.Join(dir, "v1", "plan.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("scrubbed plan retained")
	}
}

func TestDisabledStoreRefusesPersonOperations(t *testing.T) {
	s, v, _ := fixture(t)
	s.Enabled = func() bool { return false }
	if _, err := s.List(testProject); !errors.Is(err, skillrun.ErrOff) {
		t.Fatal(err)
	}
	if _, err := s.Show(testProject, v.Name, "pending"); !errors.Is(err, skillrun.ErrOff) {
		t.Fatal(err)
	}
	if err := accept(s, v); !errors.Is(err, skillrun.ErrOff) {
		t.Fatal(err)
	}
}

func TestLegacyWorkspaceRemovalCannotRaceIntoSkillPurge(t *testing.T) {
	s, v, kc := fixture(t)
	if err := s.PurgeEmptyProject(testProject); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if _, err := s.Show(testProject, v.Name, "pending"); err != nil {
		t.Fatal("legacy removal changed a skill", err)
	}
	if len(kc.Items()) != 1 {
		t.Fatal("legacy removal deleted an identity key")
	}
}

func TestTwoActiveRunsCannotOverlap(t *testing.T) {
	s, v, _ := fixture(t)
	trial(t, s, v, skillrun.Passed)
	if err := accept(s, v); err != nil {
		t.Fatal(err)
	}
	r, err := s.BeginRun(testProject, v.Name, "v1", v.Meta.PlanHash, false, "ses_run1", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	another := New(s.Home, s.Keys, s.Recordings)
	if _, err = another.BeginRun(testProject, v.Name, "v1", v.Meta.PlanHash, false, "ses_run2", map[string]string{"date": "2026-11-16"}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}

func TestZeroRetentionKeepsTrialOutputsUntilRestart(t *testing.T) {
	s, v, _ := fixture(t)
	r, err := s.BeginRun(testProject, v.Name, "pending", v.Meta.PlanHash, true, "ses_zero", map[string]string{"date": "2026-11-16"})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Finish(result(v, skillrun.Passed), 0); err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(0, false); err != nil {
		t.Fatal(err)
	}
	got, err := s.Show(testProject, v.Name, "pending")
	if err != nil || got.Trial == nil || got.Trial.CaptureHash == "" || got.NeedsParams {
		t.Fatalf("zero retention dropped the outputs before the person could confirm: %+v %v", got, err)
	}
	if err = s.ConfirmTrial(testProject, v.Name, "pending", v.Meta.PlanHash, got.Trial.CaptureHash, "ses_zero"); err != nil {
		t.Fatal(err)
	}
	if err = s.Sweep(0, true); err != nil {
		t.Fatal(err)
	}
	if err = accept(s, v); !errors.Is(err, ErrTrial) {
		t.Fatalf("a restart must drop zero-retention outputs: %v", err)
	}
	got, err = s.Show(testProject, v.Name, "pending")
	if err != nil || got.Meta.State != "pending" || !got.NeedsParams {
		t.Fatalf("%+v %v", got, err)
	}
}
