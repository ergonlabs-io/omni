package api

import (
	"maps"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/project"
)

// Notice codes that carry a command. A command is an item like any other, so the
// log says what was asked and when, and whatever runs the session reads it from
// there, the same as input.
const (
	noticeInterrupt = loop.NoticeInterrupt
	noticeCancelled = loop.NoticeCancelled
	noticeResumed   = loop.NoticeResumed
	noticeForked    = "session_forked"
)

// finishedTask reports whether a task state means it is over. States are open, so
// anything else counts as still live.
func finishedTask(state string) bool {
	return state == "completed" || state == "failed" || state == "cancelled"
}

// childRef is a child session and where its parent announced it.
type childRef struct {
	id  event.SessionID
	seq uint64
}

// fold is what a session's log adds up to: everything a client can be told
// without reading the log itself. It is a pure function of the entries, so a
// writer keeps one up to date and anyone else can build one from the files.
type fold struct {
	lastSeq  uint64
	tainted  bool
	ended    bool
	running  bool // the log is inside a turn, which needs a process to mean anything
	pending  []event.ApprovalRequest
	decided  map[event.ApprovalID]event.ApprovalDecision
	todo     *event.Todo
	tasks    []event.Task
	children []childRef
	grants   []event.Entry
	context  *int64 // the latest usage's context size, if any said
}

func foldOf(entries []event.Entry) *fold {
	f := &fold{decided: map[event.ApprovalID]event.ApprovalDecision{}}
	for _, e := range entries {
		f.apply(e)
	}
	return f
}

func (f *fold) apply(e event.Entry) {
	f.lastSeq = e.Seq
	switch b := e.Item.Body.(type) {
	case event.ApprovalRequest:
		if _, done := f.decided[b.ApprovalID]; done {
			return
		}
		i := slices.IndexFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
		if i < 0 {
			f.pending = append(f.pending, b)
		} else {
			f.pending[i] = b
		}
	case event.ApprovalDecision:
		f.pending = slices.DeleteFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
		if _, done := f.decided[b.ApprovalID]; !done {
			f.decided[b.ApprovalID] = b // the first decision is the one that counts
		}
	case event.Todo:
		f.todo = &b
	case event.Task:
		i := slices.IndexFunc(f.tasks, func(t event.Task) bool { return t.TaskID == b.TaskID })
		if i < 0 {
			f.tasks = append(f.tasks, b)
		} else {
			f.tasks[i] = b
		}
	case event.ChildSession:
		if !slices.ContainsFunc(f.children, func(c childRef) bool { return c.id == b.SessionID }) {
			f.children = append(f.children, childRef{b.SessionID, e.Seq})
		}
	case event.Taint:
		f.tainted = true
	case event.FolderGrant:
		f.grants = append(f.grants, e)
	case event.Usage:
		if b.Context != nil && b.Context.Used != nil {
			f.context = b.Context.Used
		}
	case event.Notice:
		switch b.Code {
		case noticeCancelled:
			f.ended = true
		case noticeResumed:
			f.ended = false
		case noticeForked:
			// A fork starts live whatever its history says, and nothing is
			// waiting for an answer to a question asked in another session.
			f.ended = false
			f.pending = nil
		case loop.NoticeTurnStarted:
			f.running = true
		case loop.NoticeTurnCompleted, loop.NoticeTurnInterrupted, loop.NoticeTurnFailed:
			f.running = false
		}
	}
}

// view is a copy of a fold that outlives the writer's lock.
func (f *fold) view() *fold {
	v := *f
	v.decided = maps.Clone(f.decided)
	v.pending = slices.Clone(f.pending)
	v.tasks = slices.Clone(f.tasks)
	v.children = slices.Clone(f.children)
	v.grants = slices.Clone(f.grants)
	return &v
}

// session is the client's view of a session. live says this daemon has its log
// open.
func (f *fold) session(meta event.SessionMeta, live bool) Session {
	state := StateIdle
	switch {
	case f.ended:
		state = StateEnded
	case len(f.pending) > 0:
		state = StateRequiresAction
	case f.running && live:
		state = StateRunning
	case meta.Kind != nativeKind && !live:
		// A wrapped session's writer is its launch process, which this daemon
		// has no line to yet.
		state = StateUnknown
	}
	folders := project.WithGrants(meta.Folders, f.grants)
	if folders == nil {
		folders = []event.Folder{}
	}
	return Session{
		ID:      meta.ID,
		Address: meta.Address,
		Name:    meta.Name,

		ProjectID:         meta.ProjectID,
		Folders:           folders,
		FolderEnforcement: folderEnforcement(meta.Kind),
		Kind:              meta.Kind,
		State:             state,
		Parent:            meta.Parent,
		Model:             meta.Model,
		Tainted:           f.tainted,
		CreatedAtMs:       meta.CreatedAtMs,
		LastSeq:           f.lastSeq,
	}
}

// folderEnforcement says how far a session's folder list can be trusted. A
// native session's tools refuse to run without a sandbox, so its list is a hard
// boundary. A wrapped agent's isn't, and saying so is what stops a client
// showing one as if it were.
func folderEnforcement(kind event.SessionKind) string {
	if kind == nativeKind {
		return EnforcedBySandbox
	}
	return EnforcedByAgent
}

func (f *fold) state(meta event.SessionMeta, live bool, epoch uint64) SessionState {
	pending := f.pending
	if pending == nil {
		pending = []event.ApprovalRequest{}
	}
	tasks := f.tasks
	if tasks == nil {
		tasks = []event.Task{}
	}
	return SessionState{
		Session:          f.session(meta, live),
		PendingApprovals: pending,
		Todo:             f.todo,
		Tasks:            tasks,
		HeadSeq:          f.lastSeq,
		WriterEpoch:      epoch,
	}
}
