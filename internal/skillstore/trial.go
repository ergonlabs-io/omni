package skillstore

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// ZeroRetentionTrial is how long a trial's outputs live when capture retention is
// zero: long enough for the person to confirm them right after the trial, never
// beyond a daemon restart.
const ZeroRetentionTrial = 2 * time.Hour

// Trial is a trial's or run's record. MAC covers the rest of it under a key derived
// from the skill's identity key, which only the daemon reads from the keychain: a
// process that can write omni's home still can't forge a passed, confirmed trial.
type Trial struct {
	Confirmed   bool            `json:"confirmed"`
	PlanHash    string          `json:"plan_hash"`
	State       string          `json:"state"`
	Session     event.SessionID `json:"session"`
	StartedAt   time.Time       `json:"started_at"`
	EndedAt     time.Time       `json:"ended_at,omitzero"`
	ExpiresAt   time.Time       `json:"expires_at,omitzero"`
	Steps       []TrialStep     `json:"steps,omitempty"`
	CaptureHash string          `json:"capture_hash,omitempty"`
	MAC         string          `json:"mac,omitempty"`
}

// trialMAC binds a record to its workspace and skill. The record carries the capture
// hash, so the capture bytes are covered too.
func trialMAC(key []byte, project event.ProjectID, name string, t Trial) string {
	t.MAC = ""
	b, _ := json.Marshal(t)
	sub := hmac.New(sha256.New, key)
	sub.Write([]byte("omni recorded-skill trial record v1"))
	m := hmac.New(sha256.New, sub.Sum(nil))
	m.Write([]byte(string(project) + "\x00" + name + "\x00"))
	m.Write(b)
	return hex.EncodeToString(m.Sum(nil))
}

// sealed is a record whose MAC checks under the skill's identity key.
func (s *Store) sealed(project event.ProjectID, name string, t *Trial) bool {
	if t == nil || t.MAC == "" {
		return false
	}
	key, err := skillrec.IdentityKey(s.Keys, project, name, false)
	if err != nil {
		return false
	}
	defer clear(key)
	want := trialMAC(key, project, name, *t)
	return hmac.Equal([]byte(want), []byte(t.MAC))
}

type TrialStep struct {
	StepID  string           `json:"step_id"`
	Outcome skillrun.Outcome `json:"outcome"`
}
type Evidence struct {
	Params  map[string]string           `json:"params"`
	Outputs map[string]*skillrun.Output `json:"outputs"`
}

func (s *Store) evidence(path string, t *Trial) bool {
	if t.CaptureHash == "" || !s.now().Before(t.ExpiresAt) {
		return false
	}
	p := filepath.Join(path, "captures", "trial.json")
	var e Evidence
	if read(p, &e) != nil {
		return false
	}
	b, err := os.ReadFile(p)
	return err == nil && digest(b) == t.CaptureHash
}
func (s *Store) passed(project event.ProjectID, path string, v *View) bool {
	return v.Trial != nil && v.Trial.Confirmed && s.verifiedTrial(project, path, v)
}
func (s *Store) verifiedTrial(project event.ProjectID, path string, v *View) bool {
	t := v.Trial
	if t == nil || t.State != skillrun.Passed || t.PlanHash != v.Meta.PlanHash || !s.sealed(project, v.Name, t) || !s.evidence(path, t) || len(t.Steps) != len(v.Plan.Steps) {
		return false
	}
	for i, step := range t.Steps {
		if step.StepID != v.Plan.Steps[i].StepID || step.Outcome != skillrun.ConfirmedExecuted {
			return false
		}
	}
	var e Evidence
	if read(filepath.Join(path, "captures", "trial.json"), &e) != nil {
		return false
	}
	for _, step := range v.Plan.Steps {
		if step.Output != "" {
			o := e.Outputs[step.Output]
			if o == nil || (o.Status != skillrun.StatusOK && o.Status != skillrun.StatusEmpty) {
				return false
			}
		}
	}
	return s.now().Before(t.ExpiresAt)
}

// RunLease holds a skill's interprocess run lock until Finish or Close. Evidence is
// written only by the daemon's interpreter, never accepted from a client.
type RunLease struct {
	Store   *Store
	View    *View
	Key     []byte
	Given   map[string]string
	Project event.ProjectID
	Trial   bool
	Session event.SessionID
	started time.Time
	release func()
	once    sync.Once
}

func (s *Store) BeginRun(project event.ProjectID, name, ref, hash string, trial bool, session event.SessionID, given map[string]string) (*RunLease, error) {
	if err := s.Available(); err != nil {
		return nil, err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	release, err := s.runLock(project, name)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			release()
		}
	}()
	v, err := s.load(project, name, ref)
	if err != nil {
		return nil, err
	}
	if hash == "" || hash != v.Meta.PlanHash {
		return nil, ErrChanged
	}
	if trial {
		if v.Ref != "pending" || v.Meta.State != "pending" {
			return nil, errors.New("try needs a pending version")
		}
	} else if v.Ref != v.Active || v.Meta.State != "accepted" {
		return nil, errors.New("run needs this workspace's active accepted version")
	}
	key, err := skillrec.IdentityKey(s.Keys, project, name, false)
	if err != nil {
		return nil, err
	}
	params := map[string]string{}
	// Reuse inputs only while evidence of this very plan lives; otherwise the CLI
	// prompts. Outputs are never treated as new input parameters.
	if v.Trial != nil && v.Trial.PlanHash == hash && s.sealed(project, name, v.Trial) && s.evidence(filepath.Join(s.Home, "projects", string(project), "skills", name, v.Ref), v.Trial) {
		var e Evidence
		if read(filepath.Join(s.Home, "projects", string(project), "skills", name, v.Ref, "captures", "trial.json"), &e) == nil {
			params = e.Params
		}
	}
	for k, x := range given {
		if _, ok := v.Plan.Params[k]; !ok {
			return nil, fmt.Errorf("unknown input %s", k)
		}
		params[k] = x
	}
	for k, p := range v.Plan.Params {
		if p.Value == "" && p.Derive == "" {
			if _, ok := params[k]; !ok {
				return nil, fmt.Errorf("try needs a value for %s: its capture is gone or none was given", k)
			}
		}
	}
	dir, _ := s.dir(project, name)
	machine := "run"
	if trial {
		machine = "trial"
	}
	if err = s.journal(dir, machine, "running", hash); err != nil {
		return nil, err
	}
	r := &RunLease{Store: s, View: v, Key: key, Given: params, Project: project, Trial: trial, Session: session, started: s.now(), release: release}
	record := Trial{PlanHash: hash, State: "running", Session: session, StartedAt: r.started}
	if err = write(filepath.Join(dir, v.Ref, machine+".json"), record); err != nil {
		return nil, err
	}
	ok = true
	return r, nil
}
func (r *RunLease) Close() {
	r.once.Do(func() {
		r.release()
		for i := range r.Key {
			r.Key[i] = 0
		}
	})
}
func (r *RunLease) Finish(res *skillrun.Result, captureDays int) error {
	defer r.Close()
	s := r.Store
	// Finalization waits for readers/publication: polling for results must never
	// strand a finished interpreter in the persisted running state.
	unlock, err := s.lockMode(r.Project, true)
	if err != nil {
		return err
	}
	defer unlock()
	dir, _ := s.dir(r.Project, r.View.Name)
	path := filepath.Join(dir, r.View.Ref)
	v, err := s.load(r.Project, r.View.Name, r.View.Ref)
	if err != nil {
		return err
	}
	if v.Meta.PlanHash != r.View.Meta.PlanHash {
		return ErrChanged
	}
	t := Trial{PlanHash: v.Meta.PlanHash, Session: r.Session, StartedAt: r.started, EndedAt: s.now(), State: skillrun.Failed}
	if res != nil {
		t.State = res.Outcome
		for _, st := range res.Steps {
			t.Steps = append(t.Steps, TrialStep{st.StepID, st.Outcome})
		}
		// The host's result is checked independently before a passed trial is stored.
		if t.State == skillrun.Passed {
			if len(t.Steps) != len(v.Plan.Steps) {
				t.State = skillrun.Incomplete
			}
			for i, st := range t.Steps {
				if i >= len(v.Plan.Steps) || st.StepID != v.Plan.Steps[i].StepID || st.Outcome != skillrun.ConfirmedExecuted {
					t.State = skillrun.Incomplete
				}
			}
			for _, st := range v.Plan.Steps {
				if st.Output != "" {
					o := res.Outputs[st.Output]
					if o == nil || (o.Status != skillrun.StatusOK && o.Status != skillrun.StatusEmpty) {
						t.State = skillrun.Incomplete
					}
				}
			}
		}
		// Zero retention keeps a trial's confirmed outputs only until accept, reject
		// or the next daemon restart; without them accept could never pass.
		if captureDays > 0 || r.Trial {
			t.ExpiresAt = r.started.Add(ZeroRetentionTrial)
			if captureDays > 0 {
				t.ExpiresAt = r.started.Add(time.Duration(captureDays) * 24 * time.Hour)
			}
			b, _ := json.Marshal(Evidence{res.Params, res.Outputs})
			if err = os.MkdirAll(filepath.Join(path, "captures"), 0700); err != nil {
				return err
			}
			if err = writeBytes(filepath.Join(path, "captures", "trial.json"), b); err != nil {
				return err
			}
			t.CaptureHash = digest(b)
		}
	}
	if captureDays == 0 && r.Trial {
		if err = s.dropRecordingEvidence(r.Project, v); err != nil {
			return err
		}
	}
	machine := "run"
	if r.Trial {
		machine = "trial"
	}
	if err = s.journal(dir, machine, t.State, t.PlanHash); err != nil {
		return err
	}
	t.MAC = trialMAC(r.Key, r.Project, r.View.Name, t)
	return write(filepath.Join(path, machine+".json"), t)
}

// Sweep drops evidence independently of plans. Restart also removes zero-retention
// evidence and degrades interrupted runs/trials. Expiry and accept share a lock.
func (s *Store) Sweep(captureDays int, restart bool) error {
	projects, err := os.ReadDir(filepath.Join(s.Home, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// One project's trouble, a busy lock included, doesn't stop the others: the
	// errors are returned together for the daemon to log, and the next sweep retries.
	var errs []error
	for _, p := range projects {
		if !p.IsDir() || !projectRE.MatchString(p.Name()) {
			continue
		}
		project := event.ProjectID(p.Name())
		root, err := s.root(project)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err = os.Lstat(root); errors.Is(err, os.ErrNotExist) {
			continue
		}
		unlock, err := s.lock(project)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", project, err))
			continue
		}
		err = s.repairAccepts(project)
		if err == nil {
			err = s.sweepProject(project, captureDays, restart)
		}
		unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", project, err))
		}
	}
	return errors.Join(errs...)
}

// repairAccepts finishes an accept a crash interrupted after the pending version's
// metadata said accepted: the version is moved into place and made active, as the
// person asked. The accept had already passed every check.
func (s *Store) repairAccepts(project event.ProjectID) error {
	root, _ := s.root(project)
	ents, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || !nameRE.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		var m VersionMeta
		if err = read(filepath.Join(dir, "pending", "meta.json"), &m); err != nil {
			continue
		}
		if m.State != "accepted" || m.Version < 1 {
			continue
		}
		target := fmt.Sprintf("v%d", m.Version)
		if _, err = os.Lstat(filepath.Join(dir, target)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("recorded skill %s: an interrupted accept can't be finished: %s exists", e.Name(), target)
		}
		if err = os.Rename(filepath.Join(dir, "pending"), filepath.Join(dir, target)); err != nil {
			return err
		}
		if err = writeBytes(filepath.Join(dir, "active"), []byte(target+"\n")); err != nil {
			return err
		}
		if err = s.journal(dir, "version", "active", m.PlanHash); err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) sweepProject(project event.ProjectID, days int, restart bool) error {
	root, _ := s.root(project)
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return errors.New("skill path is a symlink")
		}
		if d.Name() != "meta.json" {
			return nil
		}
		var m VersionMeta
		if err = read(path, &m); err != nil {
			return err
		}
		dir := filepath.Dir(path)
		// A version directory is one below a skill, or below superseded/rejected.
		rel, _ := filepath.Rel(root, dir)
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) < 2 {
			return errors.New("invalid skill metadata path")
		}
		skillDir := filepath.Join(root, parts[0])
		if m.State == "pending" && !s.now().Before(m.CreatedAt.Add(PendingLifetime)) {
			if err = s.journal(skillDir, "version", "expired", m.PlanHash); err != nil {
				return err
			}
			m.State = "expired"
			if err = write(path, m); err != nil {
				return err
			}
		}
		// A version no longer pending keeps no trial evidence. An accepted one keeps
		// only the captures of its latest run, until they expire like any capture.
		switch m.State {
		case "pending":
		case "accepted":
			var run Trial
			b, rerr := readBytes(filepath.Join(dir, "captures", "trial.json"))
			if rerr == nil && (read(filepath.Join(dir, "run.json"), &run) != nil || run.CaptureHash != digest(b)) {
				if err = os.RemoveAll(filepath.Join(dir, "captures")); err != nil {
					return err
				}
			}
		default:
			if err = os.RemoveAll(filepath.Join(dir, "captures")); err != nil {
				return err
			}
		}
		// Retried here when the accept, reject or archive that dropped them failed to.
		if (m.State == "accepted" || m.State == "rejected" || m.State == "archived") && s.Recordings != nil {
			for _, id := range m.Source.Recordings {
				if err := s.Recordings.DropCaptures(project, id); err != nil {
					s.warnf("recorded skill %s: dropping recording %s's captures: %v", parts[0], id, err)
				}
			}
		}
		for _, machine := range []string{"trial", "run"} {
			f := filepath.Join(dir, machine+".json")
			var t Trial
			if err = read(f, &t); errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if restart && t.State == "running" {
				t.State = skillrun.Incomplete
				t.MAC = ""
				if err = s.journal(skillDir, machine, t.State, t.PlanHash); err != nil {
					return err
				}
				if err = write(f, t); err != nil {
					return err
				}
			}
			aged := days > 0 && !s.now().Before(t.StartedAt.Add(time.Duration(days)*24*time.Hour))
			if !s.now().Before(t.ExpiresAt) || aged || (restart && days == 0) {
				if err = os.RemoveAll(filepath.Join(dir, "captures")); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Review changes input chips and records the person's answers as plan notes. A
// change makes a new hash; old trials can no longer authorize acceptance.
func (s *Store) Review(project event.ProjectID, name, hash string, chips map[string]skillrun.Param, answers []string) (*View, error) {
	if err := s.Available(); err != nil {
		return nil, err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return nil, err
	}
	defer unlock()
	release, err := s.runLock(project, name)
	if err != nil {
		return nil, err
	}
	defer release()
	v, err := s.load(project, name, "pending")
	if err != nil {
		return nil, err
	}
	if v.Meta.PlanHash != hash || hash == "" {
		return nil, ErrChanged
	}
	if v.Meta.State != "pending" {
		return nil, errors.New("review needs a pending version")
	}
	for k, p := range chips {
		old, ok := v.Plan.Params[k]
		if !ok || old.Type != p.Type || (p.Value != "" && p.Derive != "") {
			return nil, errors.New("invalid input chip")
		}
		v.Plan.Params[k] = p
	}
	if len(answers) != len(v.Questions) {
		return nil, errors.New("answer each review question")
	}
	for i, a := range answers {
		if strings.TrimSpace(a) == "" || len(a) > 2000 {
			return nil, errors.New("a review answer is required (at most 2000 characters)")
		}
		v.Plan.Notes = append(v.Plan.Notes, skillrun.Note{StepID: v.Questions[i].StepID, By: "person", Text: a})
	}
	if err = skillrun.Validate(v.Plan); err != nil {
		return nil, err
	}
	dir, _ := s.dir(project, name)
	path := filepath.Join(dir, "pending")
	// Stage a whole replacement so a crash cannot leave a new plan with old metadata.
	stage, err := os.MkdirTemp(dir, ".review-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	v.Meta.PlanHash = skillgen.PlanHash(v.Plan)
	v.SkillMD = skillgen.SkillMD(v.Plan, &skillrec.Trace{})
	if err = write(filepath.Join(stage, "plan.json"), v.Plan); err != nil {
		return nil, err
	}
	if err = write(filepath.Join(stage, "meta.json"), v.Meta); err != nil {
		return nil, err
	}
	if err = writeBytes(filepath.Join(stage, "SKILL.md"), []byte(v.SkillMD)); err != nil {
		return nil, err
	}
	if err = write(filepath.Join(stage, "questions.json"), []skillgen.Question{}); err != nil {
		return nil, err
	}
	old := filepath.Join(dir, "superseded", s.now().Format("20060102T150405.000000000Z"))
	if err = os.MkdirAll(filepath.Dir(old), 0700); err != nil {
		return nil, err
	}
	if err = s.journal(dir, "version", "superseded", hash); err != nil {
		return nil, err
	}
	oldMeta := v.Meta
	oldMeta.PlanHash = hash
	oldMeta.State = "superseded"
	if err = write(filepath.Join(path, "meta.json"), oldMeta); err != nil {
		return nil, err
	}
	// A superseded version keeps no trial evidence.
	if err = os.RemoveAll(filepath.Join(path, "captures")); err != nil {
		return nil, err
	}
	if err = os.Rename(path, old); err != nil {
		return nil, err
	}
	if err = os.Rename(stage, path); err != nil {
		return nil, err
	}
	if err = s.journal(dir, "version", "pending", v.Meta.PlanHash); err != nil {
		return nil, err
	}
	return s.load(project, name, "pending")
}

// Result returns captures only to the person-only API, for this exact run/session.
func (s *Store) Result(project event.ProjectID, name, ref string, session event.SessionID) (Trial, *Evidence, error) {
	unlock, err := s.lock(project)
	if err != nil {
		return Trial{}, nil, err
	}
	defer unlock()
	v, err := s.load(project, name, ref)
	if err != nil {
		return Trial{}, nil, err
	}
	dir, _ := s.dir(project, name)
	path := filepath.Join(dir, v.Ref)
	for _, machine := range []string{"trial", "run"} {
		var t Trial
		if read(filepath.Join(path, machine+".json"), &t) != nil || t.Session != session {
			continue
		}
		if !s.evidence(path, &t) {
			return t, nil, nil
		}
		var e Evidence
		if err = read(filepath.Join(path, "captures", "trial.json"), &e); err != nil {
			return t, nil, err
		}
		return t, &e, nil
	}
	return Trial{}, nil, errors.New("no such skill run in this workspace")
}

// ConfirmTrial binds the person's output review to the capture bytes that were
// shown, not just the plan. Capture expiry races are serialized with acceptance.
func (s *Store) ConfirmTrial(project event.ProjectID, name, ref, hash, captureHash string, session event.SessionID) error {
	if err := s.Available(); err != nil {
		return err
	}
	unlock, err := s.lock(project)
	if err != nil {
		return err
	}
	defer unlock()
	release, err := s.runLock(project, name)
	if err != nil {
		return err
	}
	defer release()
	v, err := s.load(project, name, ref)
	if err != nil {
		return err
	}
	dir, _ := s.dir(project, name)
	path := filepath.Join(dir, v.Ref)
	if v.Ref != "pending" || v.Meta.State != "pending" || v.Meta.PlanHash != hash || v.Trial == nil || v.Trial.Session != session || v.Trial.CaptureHash != captureHash || !s.verifiedTrial(project, path, v) {
		return ErrTrial
	}
	key, err := skillrec.IdentityKey(s.Keys, project, name, false)
	if err != nil {
		return err
	}
	defer clear(key)
	if err = s.journal(dir, "trial", "confirmed", hash); err != nil {
		return err
	}
	v.Trial.Confirmed = true
	v.Trial.MAC = trialMAC(key, project, name, *v.Trial)
	return write(filepath.Join(path, "trial.json"), v.Trial)
}
