package skillrec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/practicesite"
	"github.com/ergonlabs-io/omni/internal/skillrun"
)

// Service is the daemon's recorder: each recording gets a skillrun host of its own,
// with the practice browser in record mode, in a window, held by the person. A
// recording takes no agent steps, so its host asks nothing: its session log is the
// recording's own, and its gate says no to anything that would ask.
type Service struct {
	Store *Store
	Host  *skillrun.Host
	// Headed shows the browser in a window, as omni skill record does. Tests run it
	// headless.
	Headed bool
	Now    func() time.Time
	Zone   *time.Location
	// Practice starts a practice site omni ships, by name, for one recording: its
	// loopback origin, and how to stop it, which the recording's end does whichever
	// way it ends. Nil starts none, and a practice address is refused.
	Practice func(name string) (origin string, stop func(), err error)

	mu   sync.Mutex
	live map[string]*live
	// closed is the daemon stopping: a recording still starting is closed again,
	// browser and practice site, rather than left running with nobody to stop it.
	closed bool
}

type live struct {
	project event.ProjectID
	rec     *Recorder
	run     *skillrun.HostRun
	view    *firstparty.Viewer
	// sites stops the practice sites started for this recording.
	sites func()
}

// close shuts a recording's browser, then the practice sites it was on.
func (l *live) close() {
	l.view.Close()
	l.run.Close()
	l.sites()
}

// StartRequest is a recording to start.
type StartRequest struct {
	Project event.ProjectID
	Skill   string
	// URL is where it starts: a practice address, practice://<site>/<path>, whose
	// site is started for this recording alone, or a practice site already running.
	URL  string
	How  string
	Goal string
	// Sites are further practice sites the workflow reaches, as a frame's.
	Sites []string
}

// discard is a recording host's log: a recording takes no step that asks.
type discard struct{}

func (discard) Emit(event.Item) error { return nil }
func (discard) EmitDelta(event.Delta) {}

// noGate refuses every question: nothing in a recording is the agent's to ask about.
type noGate struct{}

func (noGate) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: event.RejectOnce}, nil
}

// Start opens the practice browser at the start and begins recording. A practice
// address's site is started first, on loopback, and stops when the recording ends.
func (s *Service) Start(ctx context.Context, q StartRequest) (_ *Recorder, err error) {
	if s.Host == nil || s.Store == nil {
		return nil, skillrun.ErrOff
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, errors.New("omni is stopping, so the recording didn't start")
	}
	var stops []func()
	stopSites := func() {
		for _, stop := range slices.Backward(stops) {
			stop()
		}
	}
	defer func() {
		if err != nil {
			stopSites()
		}
	}()
	// practice turns a practice address into the address of its site, started now.
	practice := func(raw string) (string, string, error) {
		name, path, ok, err := practicesite.Parse(raw)
		if !ok || err != nil {
			return raw, "", err
		}
		if s.Practice == nil {
			return "", "", errors.New("this omni serves no practice sites")
		}
		origin, stop, err := s.Practice(name)
		if err != nil {
			return "", "", err
		}
		stops = append(stops, stop)
		return origin + path, name, nil
	}
	start, site, err := practice(q.URL)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(start)
	if err != nil || u.Host == "" {
		return nil, errors.New("a recording starts at a practice site's address, such as " + practicesite.Address(practicesite.Portfolio))
	}
	sites := []string{u.Scheme + "://" + u.Host}
	for _, x := range q.Sites {
		// A further site is one already running, such as a frame's: a shipped practice
		// site is only ever a recording's start, which the trace names and a run starts
		// again.
		if _, _, ok, _ := practicesite.Parse(x); ok {
			return nil, errors.New("--site takes a practice site that is already running; a practice address such as " + practicesite.Address(practicesite.Portfolio) + " is only where a recording starts")
		}
		if v, err := url.Parse(x); err == nil && v.Host != "" && !slices.Contains(sites, v.Scheme+"://"+v.Host) {
			sites = append(sites, v.Scheme+"://"+v.Host)
		}
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	id := "rec-" + hex.EncodeToString(b[:])
	run, err := s.Host.Start(ctx, skillrun.RunOptions{ID: id, Session: event.SessionID("skillrec-" + id), Sink: discard{}, Gate: noGate{}, Sites: sites, Record: true, Headed: s.Headed})
	if err != nil {
		return nil, err
	}
	view, err := run.View()
	if err != nil {
		run.Close()
		return nil, err
	}
	rec, err := Begin(ctx, Options{Store: s.Store, Project: q.Project, Skill: q.Skill, URL: start, Site: site, How: q.How, Goal: q.Goal, Pane: view, Now: s.Now, Zone: s.Zone})
	if err != nil {
		view.Close()
		run.Close()
		return nil, err
	}
	l := &live{project: q.Project, rec: rec, run: run, view: view, sites: stopSites}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		// Close ran while this was starting, and couldn't see it: it ends here, as
		// Close would have ended it, and its site with it.
		rec.Abandon()
		_, _ = rec.r.finish(StateInterrupted)
		view.Close()
		run.Close()
		return nil, errors.New("omni is stopping, so the recording didn't start")
	}
	if s.live == nil {
		s.live = map[string]*live{}
	}
	s.live[rec.ID()] = l
	s.mu.Unlock()
	return rec, nil
}

// View is a recording's browser as the person's pane has it: their own clicks and
// keys go to it there, as a window's would.
func (s *Service) View(project event.ProjectID, id string) (*firstparty.Viewer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.live[id]
	if l == nil || l.project != project {
		return nil, fmt.Errorf("%w in progress: %s", ErrNotFound, id)
	}
	return l.view, nil
}

// Recording is a recording in progress in a project. One in another project isn't
// found, as it isn't there.
func (s *Service) Recording(project event.ProjectID, id string) (*Recorder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.live[id]
	if l == nil || l.project != project {
		return nil, fmt.Errorf("%w in progress: %s", ErrNotFound, id)
	}
	return l.rec, nil
}

// Stop ends a recording and closes its browser, profile and all.
func (s *Service) Stop(ctx context.Context, project event.ProjectID, id string) (*Trace, error) {
	s.mu.Lock()
	l := s.live[id]
	if l == nil || l.project != project {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w in progress: %s", ErrNotFound, id)
	}
	delete(s.live, id)
	s.mu.Unlock()
	t, err := l.rec.Stop(ctx)
	l.close()
	return t, err
}

// Abort stops a recording whose person went, as when their terminal closed: it ends
// interrupted, with what it had, and its browser closes.
func (s *Service) Abort(ctx context.Context, project event.ProjectID, id string) error {
	s.mu.Lock()
	l := s.live[id]
	if l == nil || l.project != project {
		s.mu.Unlock()
		return fmt.Errorf("%w in progress: %s", ErrNotFound, id)
	}
	delete(s.live, id)
	s.mu.Unlock()
	l.rec.mu.Lock()
	l.rec.abort = true
	l.rec.mu.Unlock()
	_, err := l.rec.Stop(ctx)
	l.close()
	return err
}

// AbortProject stops every recording in progress in a project, as it is going.
func (s *Service) AbortProject(ctx context.Context, project event.ProjectID) {
	s.mu.Lock()
	var ids []string
	for id, l := range s.live {
		if l.project == project {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		_ = s.Abort(ctx, project, id)
	}
}

// Close is the daemon stopping: every recording in progress is left interrupted, up
// to its last whole step, and its browser closed.
func (s *Service) Close() {
	s.mu.Lock()
	all := s.live
	s.live = nil
	s.closed = true
	s.mu.Unlock()
	for _, l := range all {
		l.rec.Abandon()
		_, _ = l.rec.r.finish(StateInterrupted)
		l.close()
	}
}
