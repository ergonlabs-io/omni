package api

import (
	"errors"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/memory"
)

// NotifyMemoryChanged is memory.changed: a note of a project changed. It is a hint to
// list again, and a client that is sent too many in a moment may miss some.
const NotifyMemoryChanged = "memory.changed"

type (
	// MemoryNote is one note of a project's memory, as a client shows it: who wrote it,
	// when, and, if it waits for a person, what tainted the session that wrote it and
	// which session it was.
	MemoryNote struct {
		ID    string `json:"id"`
		Title string `json:"title"`
		Hook  string `json:"hook"`
		Body  string `json:"body"`
		Type  string `json:"type"`
		// State is active, pending or archived.
		State string `json:"state"`
		// Version is what an update has to name to change the note.
		Version string `json:"version"`
		// Writer is model or person.
		Writer string `json:"writer"`
		// Session is the session that wrote it, if one did.
		Session string `json:"session,omitempty"`
		// Tainted says the writing session held outside content, and TaintKinds which.
		Tainted    bool     `json:"tainted"`
		TaintKinds []string `json:"taintKinds,omitempty"`
		// AcceptedBy is who accepted a note a tainted session wrote.
		AcceptedBy  string `json:"acceptedBy,omitempty"`
		CreatedAtMs int64  `json:"createdAtMs"`
		UpdatedAtMs int64  `json:"updatedAtMs"`
		// ExpiresAtMs is when a pending note is archived if nobody has decided on it.
		ExpiresAtMs int64 `json:"expiresAtMs,omitempty"`
	}
	// MemoryRef names a project's memory, by the project's ID or by an absolute path
	// it holds. It is the project's, and so every worktree of it shares it.
	MemoryRef struct {
		ProjectID event.ProjectID `json:"projectId,omitempty"`
		Path      string          `json:"path,omitempty"`
	}
	// ListMemoryParams is memory.list. States are active, pending and archived, and
	// all three if left out.
	ListMemoryParams struct {
		MemoryRef
		States []string `json:"states,omitempty"`
		Type   string   `json:"type,omitempty"`
	}
	// ListMemoryResult is a project's notes, newest first, and the files left out for
	// being something other than a good note.
	ListMemoryResult struct {
		ProjectID event.ProjectID `json:"projectId"`
		Notes     []MemoryNote    `json:"notes"`
		Problems  []string        `json:"problems"`
	}
	// GetMemoryParams is memory.get.
	GetMemoryParams struct {
		MemoryRef
		ID string `json:"id"`
	}
	// MemoryResult is one note. For a purge it is the note as it was.
	MemoryResult struct {
		Note MemoryNote `json:"note"`
	}
	// UpdateMemoryParams is memory.update: a person's change to a note, or a new one if
	// id is left out. Version is the one the note was read at, and is required to change
	// one. It takes a token, as accepting does, because it makes what is believed.
	UpdateMemoryParams struct {
		MemoryRef
		ID      string `json:"id,omitempty"`
		Title   string `json:"title"`
		Hook    string `json:"hook,omitempty"`
		Body    string `json:"body"`
		Type    string `json:"type,omitempty"`
		Version string `json:"version,omitempty"`
		Token   string `json:"token,omitempty"`
	}
	// ForgetMemoryParams is memory.forget: archive a note, which can be undone by
	// editing it back.
	ForgetMemoryParams struct {
		MemoryRef
		ID    string `json:"id"`
		Why   string `json:"why,omitempty"`
		Token string `json:"token,omitempty"`
	}
	// DecideMemoryParams is memory.decide: accept or reject a pending note, or purge one
	// for good. Only a person decides these, so each takes a token, which only a client
	// at a terminal of its own can have: a process inside a session can't accept what a
	// session wrote.
	DecideMemoryParams struct {
		MemoryRef
		ID     string `json:"id"`
		Action string `json:"action"` // accept, reject or purge
		Token  string `json:"token,omitempty"`
	}
	// WatchMemoryParams is memory.watch: this connection is sent memory.changed, for one
	// project if it names one, and all if not.
	WatchMemoryParams struct {
		MemoryRef
	}
	// MemoryChangedParams is memory.changed.
	MemoryChangedParams struct {
		ProjectID event.ProjectID `json:"projectId"`
		ID        string          `json:"id"`
		// Change is put, forget, accept, reject, purge or expire.
		Change string `json:"change"`
		// State is the note's now, and empty for a purge.
		State string `json:"state,omitempty"`
	}
)

// The actions of memory.decide.
const (
	MemoryAccept = "accept"
	MemoryReject = "reject"
	MemoryPurge  = "purge"
)

func (c *call) memoryStore() (*memory.Files, error) {
	if c.s.cfg.Memory == nil {
		return nil, fail(rpcServerError, CodeInternal, "this daemon keeps no memory")
	}
	return c.s.cfg.Memory, nil
}

// memoryScope finds the project a ref names.
func (c *call) memoryScope(ref MemoryRef) (event.ProjectID, memory.Scope, error) {
	if err := checkRef(ProjectConfigRef{ProjectID: ref.ProjectID, Path: ref.Path}); err != nil {
		return "", memory.Scope{}, err
	}
	id := ref.ProjectID
	if id == "" {
		p, err := c.s.cfg.Projects.ResolveProject(ref.Path)
		if err != nil {
			return "", memory.Scope{}, err
		}
		if p == nil {
			return "", memory.Scope{}, fail(rpcServerError, CodeNotFound, "no project holds %s", ref.Path)
		}
		id = p.ID
	} else if _, err := c.s.cfg.Projects.GetProject(id); err != nil {
		return "", memory.Scope{}, fail(rpcServerError, CodeNotFound, "no project %s", id)
	}
	return id, memory.Project(string(id)), nil
}

// memoryPerson says a change to a project's memory is a person's, with a token only a
// client at a terminal of its own holds. Anything running as this user can open the
// socket, so without it a process in a session could rewrite what every later session
// believes.
func (c *call) memoryPerson(token string) error {
	if token == "" || !c.holdsToken(token) {
		return fail(rpcServerError, CodeNotPermitted,
			"changing a project's memory is a person's, from a terminal of their own: run omni memory, which asks the daemon for a token. A process a session started can't")
	}
	return nil
}

func memoryNote(e memory.Entry) MemoryNote {
	n := MemoryNote{
		ID: e.ID, Title: e.Title, Hook: e.Hook, Body: e.Body, Type: e.Type, State: string(e.State), Version: e.Version,
		Writer: e.Origin.Writer, Session: e.Origin.Session, Tainted: e.Origin.Tainted, TaintKinds: e.Origin.TaintKinds,
		AcceptedBy: e.Origin.AcceptedBy, CreatedAtMs: e.Created.UnixMilli(), UpdatedAtMs: e.Updated.UnixMilli(),
	}
	if e.State == memory.Pending {
		n.ExpiresAtMs = e.Updated.Add(memory.PendingTTL).UnixMilli()
	}
	return n
}

// memoryFailure puts a store's refusal in the protocol's terms.
func memoryFailure(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, memory.ErrNotFound):
		return fail(rpcServerError, CodeNotFound, "%v", err)
	case errors.Is(err, memory.ErrConflict), errors.Is(err, memory.ErrInvalid), errors.Is(err, memory.ErrFull), errors.Is(err, memory.ErrTainted):
		return invalidParams("%v", err)
	}
	return err
}

func (c *call) memoryList(p ListMemoryParams) (ListMemoryResult, error) {
	st, err := c.memoryStore()
	if err != nil {
		return ListMemoryResult{}, err
	}
	id, scope, err := c.memoryScope(p.MemoryRef)
	if err != nil {
		return ListMemoryResult{}, err
	}
	_, _ = st.Sweep(c.ctx, scope)
	cat, err := st.Load(c.ctx, scope)
	if err != nil {
		return ListMemoryResult{}, err
	}
	out := ListMemoryResult{ProjectID: id, Notes: []MemoryNote{}, Problems: []string{}}
	if cat.Problems != nil {
		out.Problems = cat.Problems
	}
	for _, e := range cat.Entries {
		if (len(p.States) == 0 || slices.Contains(p.States, string(e.State))) && (p.Type == "" || p.Type == e.Type) {
			out.Notes = append(out.Notes, memoryNote(e))
		}
	}
	return out, nil
}

func (c *call) memoryGet(p GetMemoryParams) (MemoryResult, error) {
	st, err := c.memoryStore()
	if err != nil {
		return MemoryResult{}, err
	}
	_, scope, err := c.memoryScope(p.MemoryRef)
	if err != nil {
		return MemoryResult{}, err
	}
	e, err := st.Get(c.ctx, scope, p.ID)
	if err != nil {
		return MemoryResult{}, memoryFailure(err)
	}
	return MemoryResult{memoryNote(e)}, nil
}

func (c *call) memoryUpdate(p UpdateMemoryParams) (MemoryResult, error) {
	st, err := c.memoryStore()
	if err != nil {
		return MemoryResult{}, err
	}
	if err := c.memoryPerson(p.Token); err != nil {
		return MemoryResult{}, err
	}
	_, scope, err := c.memoryScope(p.MemoryRef)
	if err != nil {
		return MemoryResult{}, err
	}
	by := c.c.identity
	e := memory.Entry{
		ID: p.ID, Scope: scope, State: memory.Active, Version: p.Version,
		Origin: memory.Provenance{Writer: memory.WriterPerson},
	}
	if p.ID == "" {
		if p.Version != "" {
			return MemoryResult{}, invalidParams("version is for changing a note: leave id out for a new one")
		}
		if e.ID = memory.Slug(p.Title); e.ID == "" {
			e.ID = "note"
		}
		for i := 2; ; i++ {
			if _, err := st.Get(c.ctx, scope, e.ID); errors.Is(err, memory.ErrNotFound) {
				break
			} else if err != nil {
				return MemoryResult{}, err
			}
			e.ID = fmt.Sprintf("%s-%d", memory.Slug(p.Title), i)
			if i > 50 {
				return MemoryResult{}, invalidParams("no id is free for that title: give one")
			}
		}
	} else {
		old, err := st.Get(c.ctx, scope, p.ID)
		if err != nil {
			return MemoryResult{}, memoryFailure(err)
		}
		// What the note was stays with it. A person's edit of a note a tainted session
		// wrote counts as having read it, for a note that is already in use: one still
		// waiting is for memory.decide.
		e.State = old.State
		e.Origin.Tainted, e.Origin.TaintKinds, e.Origin.AcceptedBy = old.Origin.Tainted, old.Origin.TaintKinds, old.Origin.AcceptedBy
		if old.Origin.Tainted && old.State == memory.Active {
			e.Origin.AcceptedBy = by
		}
		e.Created = old.Created
	}
	e.Title, e.Hook, e.Body = memory.Clean(p.Title, true), memory.Clean(p.Hook, true), memory.Clean(p.Body, false)
	e.Type = p.Type
	if e.Type == "" {
		e.Type = "project"
	}
	saved, err := st.Put(c.ctx, e)
	if err != nil {
		return MemoryResult{}, memoryFailure(err)
	}
	return MemoryResult{memoryNote(saved)}, nil
}

func (c *call) memoryForget(p ForgetMemoryParams) (MemoryResult, error) {
	st, err := c.memoryStore()
	if err != nil {
		return MemoryResult{}, err
	}
	if err := c.memoryPerson(p.Token); err != nil {
		return MemoryResult{}, err
	}
	_, scope, err := c.memoryScope(p.MemoryRef)
	if err != nil {
		return MemoryResult{}, err
	}
	if err := st.Forget(c.ctx, scope, p.ID, memory.Clean(p.Why, true), c.c.identity); err != nil {
		return MemoryResult{}, memoryFailure(err)
	}
	e, err := st.Get(c.ctx, scope, p.ID)
	return MemoryResult{memoryNote(e)}, memoryFailure(err)
}

func (c *call) memoryDecide(p DecideMemoryParams) (MemoryResult, error) {
	st, err := c.memoryStore()
	if err != nil {
		return MemoryResult{}, err
	}
	switch p.Action {
	case MemoryAccept, MemoryReject, MemoryPurge:
	default:
		return MemoryResult{}, invalidParams("action is accept, reject or purge")
	}
	if err := c.memoryPerson(p.Token); err != nil {
		return MemoryResult{}, err
	}
	_, scope, err := c.memoryScope(p.MemoryRef)
	if err != nil {
		return MemoryResult{}, err
	}
	by := c.c.identity
	before, err := st.Get(c.ctx, scope, p.ID)
	if err != nil {
		return MemoryResult{}, memoryFailure(err)
	}
	switch p.Action {
	case MemoryAccept:
		if before.Expired(c.s.now()) {
			return MemoryResult{}, invalidParams("%s waited more than %d days and is archived: read it, and write it again if it is still wanted", p.ID, int(memory.PendingTTL.Hours()/24))
		}
		e, err := st.Accept(c.ctx, scope, p.ID, by)
		return MemoryResult{memoryNote(e)}, memoryFailure(err)
	case MemoryReject:
		err = st.Reject(c.ctx, scope, p.ID, by)
	case MemoryPurge:
		err = st.Purge(c.ctx, scope, p.ID, by)
		return MemoryResult{memoryNote(before)}, memoryFailure(err)
	}
	if err != nil {
		return MemoryResult{}, memoryFailure(err)
	}
	after, err := st.Get(c.ctx, scope, p.ID)
	return MemoryResult{memoryNote(after)}, memoryFailure(err)
}

// memoryWatchers are the connections sent memory.changed, by the project each wants,
// or all of them if it names none.
type memoryWatchers struct {
	c       *conn
	project event.ProjectID
}

func (c *call) memoryWatch(p WatchMemoryParams) (Empty, error) {
	if _, err := c.memoryStore(); err != nil {
		return Empty{}, err
	}
	var id event.ProjectID
	if p.ProjectID != "" || p.Path != "" {
		var err error
		if id, _, err = c.memoryScope(p.MemoryRef); err != nil {
			return Empty{}, err
		}
	}
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	c.s.memoryWatch[c.c] = id
	return Empty{}, nil
}

func (c *call) memoryUnwatch(Empty) (Empty, error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	delete(c.s.memoryWatch, c.c)
	return Empty{}, nil
}

// memoryChanged tells every connection that watches a project's memory that it
// changed. It never waits for one: a client whose queue is full misses this, and
// finds out at its next list.
func (s *Server) memoryChanged(ch memory.Change) {
	var to []*conn
	s.mu.Lock()
	for c, project := range s.memoryWatch {
		if project == "" || string(project) == ch.Scope.ID {
			to = append(to, c)
		}
	}
	s.mu.Unlock()
	if len(to) == 0 {
		return
	}
	data, err := encodeFrame(notification{JSONRPC: "2.0", Method: NotifyMemoryChanged, Params: MemoryChangedParams{
		ProjectID: event.ProjectID(ch.Scope.ID), ID: ch.ID, Change: ch.Op, State: string(ch.State),
	}})
	if err != nil {
		s.logf("api: encode %s: %v", NotifyMemoryChanged, err)
		return
	}
	for _, c := range to {
		select {
		case c.out <- data:
		default:
		}
	}
}
