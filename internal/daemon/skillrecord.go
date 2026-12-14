package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/keychain"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/skillgen"
	"github.com/ergonlabs-io/omni/internal/skillrec"
	"github.com/ergonlabs-io/omni/internal/skillrun"
	"github.com/ergonlabs-io/omni/internal/skillstore"
)

// Recordings is the daemon's recorder for omni skill record, behind
// native.recorded_skills: with it off, every call refuses with skillrun.ErrOff's
// sentence. A recording's browser reaches only practice sites omni itself started,
// which Fixtures holds. omni ships one (practicesite): a recording at its practice
// address, practice://portfolio/..., starts it on loopback for that recording alone,
// and a run of a skill recorded there starts it again for that run; each stops when
// its recording or run ends. With recorded skills off, no site starts.
type Recordings struct {
	On       func() bool
	Service  *skillrec.Service
	Store    *skillrec.Store
	Keys     keychain.Keychain
	Fixtures *skillrun.Fixtures
	// Home is omni's home, where a skill's pending version goes.
	Home   string
	Skills *skillstore.Store
	// ModelFor is the skill generator's model for a project. Nil has none.
	ModelFor func(event.ProjectID) (skillgen.Model, error)
	// ImageLongEdge is what a recording's pictures are scaled down to before the
	// generator's model sees them. Nil is the default.
	ImageLongEdge func(event.ProjectID) int
	SkillPolicy   func(context.Context, event.SessionID, event.ProjectID) (policy.Engine, error)
	// Site is the handler of a shipped practice site by name. Nil is the site as
	// practicesite ships it; a test serves a variant of it.
	Site func(name string) (http.Handler, error)
	// Headless keeps runs' browsers out of sight, as tests run them. The daemon
	// shows them in a window, as omni skill record does.
	Headless bool
	// Now and Zone are a run's clock and the person's zone, for a derived date. Nil
	// is the system's; a test fixes them, with the practice site's and the recorder's.
	Now  func() time.Time
	Zone *time.Location

	genMu      sync.Mutex
	generating map[event.ProjectID]bool // one generation per project at a time

	stopSweep func()
}

// sweepEvery is how often retention runs while the daemon is up, as well as at start.
const sweepEvery = time.Hour

var _ api.Recordings = (*Recordings)(nil)

// skillKeys is where recorded skills' identity keys are: the OS keychain. A test
// binary gets no keychain from keychain.OS, and puts a fake one here.
var skillKeys = func() keychain.Keychain { return keychain.OS(skillrec.IdentityService) }

// newRecordings is the recorder for a daemon at home: its runs' folders under the
// daemon's own run directory, the browser driver this build has, and every recording
// left in the middle by a daemon that stopped marked interrupted.
func newRecordings(home, runDir string, models Models, drv driver.Bundle, rules func() (policy.Layers, error), logf func(string, ...any)) *Recordings {
	store := skillrec.NewStore(home)
	fixtures := &skillrun.Fixtures{Home: home}
	if err := os.MkdirAll(filepath.Join(runDir, "skills"), 0o700); err != nil {
		logf("a folder for recordings' browsers: %v", err)
	}
	host := skillrun.NewHost(skillrun.HostOptions{Enabled: models.RecordedSkills, Dir: filepath.Join(runDir, "skills"), Temp: PathsFor(home).Temp, Logf: logf, Root: filepath.Join(home, shippedServers), Driver: drv, Fixtures: fixtures, Rules: rules})
	r := &Recordings{On: models.RecordedSkills, Store: store, Fixtures: fixtures, Keys: skillKeys(), Home: home, ModelFor: generatorModel(models), ImageLongEdge: models.ImageLongEdge,
		Service: &skillrec.Service{Store: store, Host: host, Headed: true, Now: time.Now, Zone: time.Local}}
	r.Service.Practice = r.startPractice
	r.Skills = skillstore.New(home, r.Keys, store)
	r.Skills.Enabled = models.RecordedSkills
	r.Skills.Logf = logf
	days := int(models.CaptureRetention() / (24 * time.Hour))
	if err := store.Recover(days); err != nil {
		logf("recordings left by a daemon that stopped: %v", err)
	}
	if err := r.Skills.Sweep(days, true); err != nil {
		logf("recovering recorded skills: %v", err)
	}
	sweep := func() {
		days := int(models.CaptureRetention() / (24 * time.Hour))
		if err := r.Skills.Sweep(days, false); err != nil {
			logf("removing expired skill evidence: %v", err)
		}
		if err := store.Sweep(days, r.Skills.Cited); err != nil {
			logf("removing old recordings and their captures: %v", err)
		}
	}
	sweep()
	t := time.NewTicker(sweepEvery)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-t.C:
				sweep()
			}
		}
	}()
	r.stopSweep = func() { t.Stop(); close(done) }
	return r
}

func (r *Recordings) on() error {
	if r == nil || r.On == nil || !r.On() {
		return skillrun.ErrOff
	}
	if r.Keys == nil {
		return skillrec.ErrNoKeychain
	}
	if _, err := r.Keys.Get("probe"); err != nil && !errors.Is(err, keychain.ErrNoItem) {
		if errors.Is(err, keychain.ErrNoKeychain) {
			return skillrec.ErrNoKeychain
		}
		return err
	}
	return nil
}

// startPractice serves a shipped practice site on loopback, on a port of its own, for
// one recording or run: its origin, and how to stop it. With recorded skills off it
// starts nothing.
func (r *Recordings) startPractice(name string) (string, func(), error) {
	if err := r.on(); err != nil {
		return "", nil, err
	}
	if r.Fixtures == nil {
		return "", nil, errors.New("this omni serves no practice sites")
	}
	var h http.Handler
	if r.Site != nil {
		var err error
		if h, err = r.Site(name); err != nil {
			return "", nil, err
		}
	} else {
		s, err := practicesite.New(name)
		if err != nil {
			return "", nil, err
		}
		h = s
	}
	x, err := r.Fixtures.Start(h)
	if err != nil {
		return "", nil, err
	}
	return x.Origin(), func() { _ = x.Close() }, nil
}

func status(s skillrec.Status, seq int) api.SkillRecordStatus {
	return api.SkillRecordStatus{RecordingID: s.ID, Steps: s.Steps, WriteSteps: s.WriteSteps, LastSeq: s.LastSeq, Paused: s.Paused, Signin: s.Signin, Seq: seq}
}

// Start begins a recording in project.
func (r *Recordings) Start(ctx context.Context, project event.ProjectID, p api.SkillRecordStartParams) (api.SkillRecordStatus, error) {
	if err := r.on(); err != nil {
		return api.SkillRecordStatus{}, err
	}
	// No keychain, no recorded skills: a skill's identity key has nowhere else to go.
	if _, err := r.Keys.Get("probe"); errors.Is(err, keychain.ErrNoKeychain) {
		return api.SkillRecordStatus{}, skillrec.ErrNoKeychain
	}
	rec, err := r.Service.Start(ctx, skillrec.StartRequest{Project: project, Skill: p.Name, URL: p.URL, How: p.How, Goal: p.Goal, Sites: p.Sites})
	if err != nil {
		return api.SkillRecordStatus{}, err
	}
	s, err := rec.Drain(ctx)
	if err != nil {
		// A recording that can't take its first steps would run on with nobody
		// reading it: it stops here.
		_ = r.Service.Abort(context.WithoutCancel(ctx), project, rec.ID())
		return api.SkillRecordStatus{}, err
	}
	return status(s, 0), nil
}

// Abort stops a recording whose client went: it ends interrupted.
func (r *Recordings) Abort(ctx context.Context, project event.ProjectID, id string) error {
	if r == nil || r.Service == nil {
		return nil
	}
	return r.Service.Abort(ctx, project, id)
}

// Control is one of the person's keys during a recording.
func (r *Recordings) Control(ctx context.Context, project event.ProjectID, p api.SkillRecordControlParams) (api.SkillRecordStatus, error) {
	if err := r.on(); err != nil {
		return api.SkillRecordStatus{}, err
	}
	rec, err := r.Service.Recording(project, p.RecordingID)
	if err != nil {
		return api.SkillRecordStatus{}, err
	}
	seq := 0
	switch p.Op {
	case "note":
		if _, err := rec.Drain(ctx); err != nil {
			return api.SkillRecordStatus{}, err
		}
		err = rec.Note(p.Text)
	case "output":
		seq, err = rec.Output(ctx, p.Name)
	case "mistake":
		if _, err := rec.Drain(ctx); err != nil {
			return api.SkillRecordStatus{}, err
		}
		seq, err = rec.Mistake()
	case "pause":
		err = rec.Pause(ctx)
	case "resume":
		err = rec.Resume(ctx)
	case "status":
	default:
		return api.SkillRecordStatus{}, errors.New("a recording's controls are note, output, mistake, pause, resume and status")
	}
	if err != nil {
		return api.SkillRecordStatus{}, err
	}
	s, err := rec.Drain(ctx)
	return status(s, seq), err
}

// Stop ends a recording and says what it holds.
func (r *Recordings) Stop(ctx context.Context, project event.ProjectID, id string) (api.SkillRecordSummary, error) {
	if err := r.on(); err != nil {
		return api.SkillRecordSummary{}, err
	}
	t, err := r.Service.Stop(ctx, project, id)
	if t == nil {
		return api.SkillRecordSummary{}, err
	}
	return Summary(t), err
}

// Summary is what omni skill record says of a trace when it stops.
func Summary(t *skillrec.Trace) api.SkillRecordSummary {
	out := api.SkillRecordSummary{RecordingID: t.ID, State: t.State, WriteSteps: t.WriteSteps}
	for _, e := range t.Events {
		switch e.Kind {
		case skillrec.KindSignin:
			out.Signins++
		case skillrec.KindMarkOutput:
			out.Outputs = append(out.Outputs, e.Output)
		default:
			out.Steps++
			if e.Target != nil && e.Target.MatchesAtRecord > 1 {
				out.Ambiguous = append(out.Ambiguous, e.Seq)
			}
			if e.FrameRef != "" {
				out.Frames++
			}
		}
	}
	for _, m := range t.Marks {
		if m.By == "person" && !slices.Contains(out.Mistakes, m.Seq) {
			out.Mistakes = append(out.Mistakes, m.Seq)
		} else if m.By == "code" && !slices.Contains(out.Proposed, m.Seq) {
			out.Proposed = append(out.Proposed, m.Seq)
		}
	}
	if t.Identity != nil {
		out.IdentityShown = t.Identity.ShownAs
		out.IdentitySource = t.Identity.Source.Kind
	}
	return out
}

// Close leaves every recording in progress interrupted, and stops the sweeps.
func (r *Recordings) Close() {
	if r == nil {
		return
	}
	if r.stopSweep != nil {
		r.stopSweep()
	}
	if r.Service != nil {
		r.Service.Close()
	}
}

// Purge is a project going: its recordings and its skills' identity keys go with it.
func (r *Recordings) Purge(project event.ProjectID) error {
	if r == nil || r.Store == nil {
		return nil
	}
	if r.Service != nil {
		r.Service.AbortProject(context.Background(), project)
	}
	if r.Skills != nil {
		return r.Skills.PurgeProject(project)
	}
	return r.Store.PurgeProject(project, r.Keys)
}

// PurgeContext repeats the legacy API's empty-skill check under the publication
// lock. Trusted workspace lifecycle callers still cascade through Purge.
func (r *Recordings) PurgeContext(ctx context.Context, project event.ProjectID) error {
	if r != nil && r.Skills != nil && skillstore.IsEmptyRemoval(ctx) {
		if r.Service != nil {
			r.Service.AbortProject(context.Background(), project)
		}
		return r.Skills.PurgeEmptyProject(project)
	}
	return r.Purge(project)
}
