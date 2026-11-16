package api

import (
	"context"
	"errors"
	"slices"

	"github.com/ergonlabs-io/omni/internal/skillrec"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Recording a skill (TEACH-03): omni skill record opens the practice browser in a
// window, the person shows the workflow, and the daemon writes the trace for the
// project. A recording holds what the person typed and what pages showed, as captures,
// so a remote client never gets this grant, nor anything a recording holds: a paired
// device sees no recordings. Starting one is a person's, with the token only a client
// at a terminal of its own holds.

// grantRecord is recording a skill by demonstration, and controlling it.
const grantRecord = "skill.record"

// CodeRecordingOff is recorded skills turned off, in the daemon's own sentence.
const CodeRecordingOff = "recorded_skills_off"

// Recordings is the daemon's recorder. It is an interface because the daemon imports
// this package.
type Recordings interface {
	Start(ctx context.Context, project event.ProjectID, p SkillRecordStartParams) (SkillRecordStatus, error)
	Control(ctx context.Context, project event.ProjectID, p SkillRecordControlParams) (SkillRecordStatus, error)
	Stop(ctx context.Context, project event.ProjectID, id string) (SkillRecordSummary, error)
	// Abort stops a recording whose client went, interrupted.
	Abort(ctx context.Context, project event.ProjectID, id string) error
}

type (
	// SkillRecordStartParams is skill.record.start.
	SkillRecordStartParams struct {
		ProjectID event.ProjectID `json:"projectId,omitempty"`
		Path      string          `json:"path,omitempty"`
		Name      string          `json:"name"`
		URL       string          `json:"url"`
		// How is how the person reached the start: typed, link_from_outside or
		// bookmark.
		How  string `json:"how,omitempty"`
		Goal string `json:"goal,omitempty"`
		// Sites are other practice sites the workflow reaches, such as a frame's.
		Sites []string `json:"sites,omitempty"`
		Token string   `json:"token"`
	}
	// SkillRecordRef names a recording in progress.
	SkillRecordRef struct {
		ProjectID   event.ProjectID `json:"projectId,omitempty"`
		Path        string          `json:"path,omitempty"`
		RecordingID string          `json:"recordingId"`
		Token       string          `json:"token"`
	}
	// SkillRecordControlParams is skill.record.control: note, output, mistake, pause,
	// resume or status.
	SkillRecordControlParams struct {
		SkillRecordRef
		Op   string `json:"op"`
		Text string `json:"text,omitempty"`
		Name string `json:"name,omitempty"`
	}
	// SkillRecordStatus is a recording in progress.
	SkillRecordStatus struct {
		RecordingID string `json:"recordingId"`
		Steps       int    `json:"steps"`
		WriteSteps  []int  `json:"writeSteps,omitempty"`
		LastSeq     int    `json:"lastSeq"`
		Paused      bool   `json:"paused"`
		Signin      bool   `json:"signin"`
		// Seq is the step a control acted on, when it did.
		Seq int `json:"seq,omitempty"`
	}
	// SkillRecordSummary is a stopped recording, as omni skill record says it.
	SkillRecordSummary struct {
		RecordingID    string   `json:"recordingId"`
		State          string   `json:"state"`
		Steps          int      `json:"steps"`
		WriteSteps     []int    `json:"writeSteps,omitempty"`
		Mistakes       []int    `json:"mistakes,omitempty"`
		Proposed       []int    `json:"proposedMistakes,omitempty"`
		Ambiguous      []int    `json:"ambiguous,omitempty"`
		Outputs        []string `json:"outputs,omitempty"`
		Signins        int      `json:"signins,omitempty"`
		Frames         int      `json:"frames,omitempty"`
		IdentityShown  string   `json:"identityShownAs,omitempty"`
		IdentitySource string   `json:"identitySource,omitempty"`
	}
)

func skillRecordMethods() []method {
	return []method{
		def("skill.record.start", grantRecord, (*call).skillRecordStart),
		def("skill.record.control", grantRecord, (*call).skillRecordControl),
		def("skill.record.stop", grantRecord, (*call).skillRecordStop),
	}
}

func (c *call) recordings() (Recordings, error) {
	if c.s.cfg.Recordings == nil {
		return nil, fail(rpcServerError, CodeRecordingOff, "recorded skills aren't available in this daemon")
	}
	return c.s.cfg.Recordings, nil
}

// recordProject finds the project a recording is in, by ID or by a folder of it.
func (c *call) recordProject(id event.ProjectID, path string) (event.ProjectID, error) {
	got, _, err := c.memoryScope(MemoryRef{ProjectID: id, Path: path})
	return got, err
}

func (c *call) skillRecordStart(p SkillRecordStartParams) (SkillRecordStatus, error) {
	r, err := c.recordings()
	if err != nil {
		return SkillRecordStatus{}, err
	}
	// A process in a session can reach the socket: a recording is the person's.
	if err := c.recordPerson(p.Token); err != nil {
		return SkillRecordStatus{}, err
	}
	project, err := c.recordProject(p.ProjectID, p.Path)
	if err != nil {
		return SkillRecordStatus{}, err
	}
	p.Token = ""
	st, err := r.Start(c.ctx, project, p)
	if err == nil {
		// The recording is this connection's: if it goes, so does the recording.
		c.c.mu.Lock()
		c.c.recordings = append(c.c.recordings, recordingLease{project: project, id: st.RecordingID})
		c.c.mu.Unlock()
	}
	return st, err
}

// recordingLease is a recording a connection started.
type recordingLease struct {
	project event.ProjectID
	id      string
}

// person refuses a recording's call with no person's token.
func (c *call) recordPerson(token string) error {
	if token == "" || !c.holdsToken(token) {
		return fail(rpcServerError, CodeNotPermitted,
			"recording a skill is a person's, from a terminal of their own: run omni skill record, which asks the daemon for a token. A process a session started can't")
	}
	return nil
}

// dropRecordings stops, interrupted, every recording a connection that has gone
// started: a terminal closed or killed leaves no recording running unread.
func (s *Server) dropRecordings(c *conn) {
	c.mu.Lock()
	left := c.recordings
	c.recordings = nil
	c.mu.Unlock()
	if s.cfg.Recordings == nil {
		return
	}
	for _, l := range left {
		if err := s.cfg.Recordings.Abort(context.Background(), l.project, l.id); err != nil && !errors.Is(err, skillrec.ErrNotFound) {
			s.logf("api: stopping a recording whose client went: %v", err)
		}
	}
}

func (c *call) skillRecordControl(p SkillRecordControlParams) (SkillRecordStatus, error) {
	r, err := c.recordings()
	if err != nil {
		return SkillRecordStatus{}, err
	}
	if err := c.recordPerson(p.Token); err != nil {
		return SkillRecordStatus{}, err
	}
	project, err := c.recordProject(p.ProjectID, p.Path)
	if err != nil {
		return SkillRecordStatus{}, err
	}
	p.Token = ""
	return r.Control(c.ctx, project, p)
}

func (c *call) skillRecordStop(p SkillRecordRef) (SkillRecordSummary, error) {
	r, err := c.recordings()
	if err != nil {
		return SkillRecordSummary{}, err
	}
	if err := c.recordPerson(p.Token); err != nil {
		return SkillRecordSummary{}, err
	}
	project, err := c.recordProject(p.ProjectID, p.Path)
	if err != nil {
		return SkillRecordSummary{}, err
	}
	sum, err := r.Stop(c.ctx, project, p.RecordingID)
	c.c.mu.Lock()
	c.c.recordings = slices.DeleteFunc(c.c.recordings, func(l recordingLease) bool { return l.project == project && l.id == p.RecordingID })
	c.c.mu.Unlock()
	return sum, err
}
