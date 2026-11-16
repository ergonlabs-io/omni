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

	mu   sync.Mutex
	live map[string]*live
}

type live struct {
	project event.ProjectID
	rec     *Recorder
	run     *skillrun.HostRun
	view    *firstparty.Viewer
}

// StartRequest is a recording to start.
type StartRequest struct {
	Project event.ProjectID
	Skill   string
	URL     string
	How     string
	Goal    string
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

// Start opens the practice browser at the start and begins recording.
func (s *Service) Start(ctx context.Context, q StartRequest) (*Recorder, error) {
	if s.Host == nil || s.Store == nil {
		return nil, skillrun.ErrOff
	}
	u, err := url.Parse(q.URL)
	if err != nil || u.Host == "" {
		return nil, errors.New("a recording starts at a practice site's address")
	}
	sites := []string{u.Scheme + "://" + u.Host}
	for _, x := range q.Sites {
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
	rec, err := Begin(ctx, Options{Store: s.Store, Project: q.Project, Skill: q.Skill, URL: q.URL, How: q.How, Goal: q.Goal, Pane: view, Now: s.Now, Zone: s.Zone})
	if err != nil {
		view.Close()
		run.Close()
		return nil, err
	}
	s.mu.Lock()
	if s.live == nil {
		s.live = map[string]*live{}
	}
	s.live[rec.ID()] = &live{project: q.Project, rec: rec, run: run, view: view}
	s.mu.Unlock()
	return rec, nil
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
	l.view.Close()
	l.run.Close()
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
	l.view.Close()
	l.run.Close()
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
	s.mu.Unlock()
	for _, l := range all {
		l.rec.Abandon()
		_, _ = l.rec.r.finish(StateInterrupted)
		l.view.Close()
		l.run.Close()
	}
}
