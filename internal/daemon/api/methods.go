package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// Grants, as a client holds them.
const (
	grantAll      = "*"
	grantObserve  = "session.observe"
	grantPrompt   = "session.prompt"
	grantManage   = "session.manage"
	grantApproval = "approval.decide"
	grantTask     = "task.manage"
)

const (
	defaultSessionPage = 100
	maxSessionPage     = 1000
)

// call is one request being handled.
type call struct {
	ctx   context.Context
	s     *Server
	c     *conn
	after []func() // run once the reply is on its way
}

// method is one entry of the protocol. params and result are what the schema is
// generated from, and they are the types call really uses, so the two can't
// disagree.
type method struct {
	name        string
	grant       string
	beforeHello bool
	params      reflect.Type
	result      reflect.Type
	call        func(*call, json.RawMessage) (any, error)
}

func def[P, R any](name, grant string, fn func(*call, P) (R, error)) method {
	return method{
		name:   name,
		grant:  grant,
		params: reflect.TypeFor[P](),
		result: reflect.TypeFor[R](),
		call: func(c *call, raw json.RawMessage) (any, error) {
			var p P
			if err := decodeParams(raw, &p); err != nil {
				return nil, err
			}
			return fn(c, p)
		},
	}
}

// decodeParams reads params, and refuses any that lack a field the schema calls
// required. The rule is the one the schema is built from: a field is required
// unless it is omitempty.
func decodeParams(raw json.RawMessage, p any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if err := json.Unmarshal(raw, p); err != nil {
		return invalidParams("%v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return invalidParams("params must be an object")
	}
	t := reflect.TypeOf(p).Elem()
	for i := range t.NumField() {
		name, options, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" || strings.Contains(options, "omitempty") {
			continue
		}
		if v, ok := fields[name]; !ok || string(v) == "null" {
			return invalidParams("%s is required", name)
		}
	}
	return nil
}

var methodTable = func() map[string]method {
	all := []method{
		hello(),
		version(),
		def("daemon.watch", grantObserve, (*call).daemonWatch),
		def("daemon.unwatch", grantObserve, (*call).daemonUnwatch),

		def("session.list", grantObserve, (*call).sessionList),
		def("session.get", grantObserve, (*call).sessionGet),
		def("session.create", grantManage, (*call).sessionCreate),
		def("session.resume", grantManage, (*call).sessionResume),
		def("session.fork", grantManage, (*call).sessionFork),
		def("session.subscribe", grantObserve, (*call).sessionSubscribe),
		def("session.unsubscribe", grantObserve, (*call).sessionUnsubscribe),
		def("session.submit", grantPrompt, (*call).sessionSubmit),
		def("session.interrupt", grantPrompt, (*call).sessionInterrupt),
		def("session.cancel", grantManage, (*call).sessionCancel),
		def("session.grantFolder", grantManage, (*call).sessionGrantFolder),
		def("session.killWriter", grantManage, (*call).sessionKillWriter),

		def("project.list", grantObserve, (*call).projectList),
		def("project.get", grantObserve, (*call).projectGet),
		def("project.resolve", grantObserve, (*call).projectResolve),
		def("project.create", grantManage, (*call).projectCreate),
		def("project.update", grantManage, (*call).projectUpdate),

		def("approval.list", grantApproval, (*call).approvalList),
		def("approval.decide", grantApproval, (*call).approvalDecide),

		def("task.list", grantObserve, (*call).taskList),
		def("task.get", grantObserve, (*call).taskGet),
		def("task.cancel", grantTask, (*call).taskCancel),
		def("task.write_stdin", grantTask, (*call).taskWriteStdin),
		def("task.read_output", grantObserve, (*call).taskReadOutput),
	}
	table := make(map[string]method, len(all))
	for _, m := range all {
		table[m.name] = m
	}
	return table
}()

func hello() method {
	m := def("daemon.hello", "", (*call).daemonHello)
	m.beforeHello = true
	return m
}

func version() method {
	m := def("daemon.version", "", (*call).daemonVersion)
	m.beforeHello = true
	return m
}

func (c *call) daemonHello(p HelloParams) (HelloResult, error) {
	if c.c.ready {
		return HelloResult{}, fail(rpcInvalidRequest, CodeInvalidRequest, "this connection has already said hello")
	}
	if p.Protocol != ProtocolVersion {
		err := fail(rpcServerError, CodeVersionMismatch,
			"this daemon speaks protocol %d, and the client speaks %d; update whichever is older", ProtocolVersion, p.Protocol)
		err.Data.Supported = []int{ProtocolVersion}
		return HelloResult{}, err
	}
	if p.Client.Name == "" {
		return HelloResult{}, invalidParams("client.name is required")
	}
	c.c.identity = p.Client.Name
	if p.Client.ID != "" {
		// Two different fields, so an ID can't pass for a name.
		c.c.identity = clientKey(p.Client.Name, p.Client.ID)
	}
	c.c.grants = c.s.grantsFor(p.Client)
	c.c.ready = true
	return HelloResult{
		Protocol:     ProtocolVersion,
		Daemon:       DaemonInfo{Version: c.s.cfg.Version, Device: c.s.cfg.Device},
		Capabilities: []string{"sessions", "approvals", "tasks", "roster"},
		Grants:       c.c.grants,
	}, nil
}

func (c *call) daemonVersion(Empty) (VersionResult, error) {
	return VersionResult{Protocol: ProtocolVersion, Version: c.s.cfg.Version}, nil
}

// look returns what a session adds up to now, from its writer if it has one here
// and otherwise from the files, which is the only way to see a session some other
// process is writing, and doesn't disturb one that nothing is.
func (c *call) look(meta event.SessionMeta) (*fold, bool, error) {
	if l := c.line(meta); l != nil {
		defer c.s.hub.done(l)
		return l.w.view(), c.s.alive(meta, l.w), nil
	}
	entries, err := c.s.cfg.Sessions.Peek(c.ctx, meta.ID, 0)
	if err != nil {
		return nil, false, err
	}
	f := foldOf(entries)
	alive := c.s.alive(meta, nil)
	if !alive {
		f.abandon()
	}
	return f, alive, nil
}

// alive says whether anything is writing a session, for a client to be told, given
// its writer if it has one here. Having it open here says nothing about a wrapped
// session, which this daemon only ever has open for a moment: what counts is whether
// its launch process exists, and looking at the session can't change that.
func (s *Server) alive(meta event.SessionMeta, w sessionWriter) bool {
	if s.hub.stuck(meta.ID) {
		return false
	}
	if meta.Kind == nativeKind {
		return w != nil
	}
	if _, ok := w.(*remote); ok {
		return true
	}
	return sessionlog.Writing(meta)
}

// line returns the session if there is a way to it, with a use the caller must
// end. A wrapped session the daemon hasn't met yet is reached here, so the sweep
// is never what a client is waiting for.
func (c *call) line(meta event.SessionMeta) *live {
	if l := c.s.hub.held(meta.ID); l != nil {
		return l
	}
	if meta.Kind == nativeKind {
		return nil
	}
	return c.s.hub.tap(c.ctx, meta.ID)
}

// history returns a session's entries, through the writer if another process has
// the session. A one-off look at the files of a session nothing is writing is fine.
func (c *call) history(meta event.SessionMeta) ([]event.Entry, error) {
	if l := c.line(meta); l != nil {
		defer c.s.hub.done(l)
		if r, ok := l.w.(*remote); ok {
			return r.entries(c.ctx)
		}
	}
	return c.s.cfg.Sessions.Peek(c.ctx, meta.ID, 0)
}

func (c *call) sessionOf(meta event.SessionMeta) (Session, error) {
	f, live, err := c.look(meta)
	if err != nil {
		return Session{}, err
	}
	s := f.session(meta, live)
	if c.s.hub.stuck(meta.ID) {
		s.StuckWriter = &StuckWriter{PID: holderPID(meta)}
	}
	return s, nil
}

func (c *call) sessionByID(id event.SessionID) (Session, error) {
	meta, err := c.s.cfg.Sessions.Get(c.ctx, id)
	if err != nil {
		return Session{}, err
	}
	return c.sessionOf(meta)
}

func (c *call) sessionList(p ListSessionsParams) (ListSessionsResult, error) {
	metas, err := c.s.cfg.Sessions.List(c.ctx, event.SessionFilter{ProjectID: p.ProjectID})
	if err != nil {
		return ListSessionsResult{}, err
	}
	if p.Cursor != "" {
		i := slices.IndexFunc(metas, func(m event.SessionMeta) bool { return string(m.ID) == p.Cursor })
		if i < 0 {
			return ListSessionsResult{}, invalidParams("unknown cursor %q", p.Cursor)
		}
		metas = metas[i+1:]
	}
	limit := p.Limit
	if limit <= 0 {
		limit = defaultSessionPage
	}
	limit = min(limit, maxSessionPage)

	out := ListSessionsResult{Sessions: []Session{}}
	for _, m := range metas {
		if p.Parent != "" && (m.Parent == nil || m.Parent.Session != p.Parent) {
			continue
		}
		s, err := c.sessionOf(m)
		if err != nil {
			return ListSessionsResult{}, err
		}
		if p.State != "" && s.State != p.State {
			continue
		}
		if len(out.Sessions) == limit {
			out.NextCursor = string(out.Sessions[limit-1].ID)
			break
		}
		out.Sessions = append(out.Sessions, s)
	}
	return out, nil
}

func (c *call) sessionGet(p SessionRef) (SessionResult, error) {
	s, err := c.sessionByID(p.SessionID)
	return SessionResult{s}, err
}

func checkInput(in Input) error {
	if len(in.Content) == 0 {
		return invalidParams("input has no content")
	}
	for _, part := range in.Content {
		// A request only carries text, so anything else would be accepted here and
		// then silently never reach the model.
		if part.Type != event.PartText {
			return invalidParams("input part has type %q: only text is supported", part.Type)
		}
		if part.Text == "" {
			return invalidParams("input has an empty text part")
		}
	}
	return nil
}

func userMessage(id event.ItemID, in Input) event.Item {
	return event.Item{ID: id, Body: event.UserMessage{Content: in.Content, Source: event.SourceHuman}}
}

// sessionCreate takes the new session's ID from the key, so a retry lands on the
// first attempt, even if that attempt died before it could add the input.
func (c *call) sessionCreate(p CreateSessionParams) (SessionResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return SessionResult{}, err
	}
	if p.ProjectID == "" && p.Path == "" {
		return SessionResult{}, invalidParams("projectId or path is required")
	}
	if p.Path != "" && !filepath.IsAbs(p.Path) {
		return SessionResult{}, invalidParams("path %q is not absolute", p.Path)
	}
	if p.Input != nil {
		if err := checkInput(*p.Input); err != nil {
			return SessionResult{}, err
		}
	}

	id := sessionIDFor(key)
	l, err := c.startOrFind(id, p)
	if err != nil {
		return SessionResult{}, err
	}
	defer c.s.hub.done(l)
	if err := c.s.prepare(c.ctx, l); err != nil {
		return SessionResult{}, err
	}
	if p.Input != nil {
		if _, err := l.w.once(c.ctx, userMessage(itemIDFor(key), *p.Input), guardNone); err != nil {
			return SessionResult{}, err
		}
		c.s.drive(l)
	}
	s, err := c.sessionByID(id)
	return SessionResult{s}, err
}

func (c *call) startOrFind(id event.SessionID, p CreateSessionParams) (*live, error) {
	if l, err := c.find(id); l != nil || err != nil {
		return l, err
	}
	// The plan reads the repo, which is the repo's to make slow. It can run twice
	// for a retry overlapping the first attempt; only one gets to start.
	meta := event.SessionMeta{ID: id, Kind: nativeKind, ProjectID: p.ProjectID, Model: p.Model, Name: p.Name}
	meta, ignored, err := c.s.cfg.Projects.PlanSession(meta, p.Path)
	if err != nil {
		return nil, err
	}

	c.s.createMu.Lock()
	defer c.s.createMu.Unlock()
	if l, err := c.findLocked(id); l != nil || err != nil {
		return l, err
	}
	log, lease, err := c.s.cfg.Projects.StartSession(c.ctx, meta, ignored)
	if err != nil {
		return nil, err
	}
	return c.s.hub.adopt(c.ctx, id, log, lease)
}

// find returns the session if it exists, or nil if it doesn't.
func (c *call) find(id event.SessionID) (*live, error) {
	c.s.createMu.Lock()
	defer c.s.createMu.Unlock()
	return c.findLocked(id)
}

func (c *call) findLocked(id event.SessionID) (*live, error) {
	if _, err := c.s.cfg.Sessions.Get(c.ctx, id); err == nil {
		return c.s.hub.use(c.ctx, id)
	} else if !errors.Is(err, sessionlog.ErrNotFound) {
		return nil, err
	}
	return nil, nil
}

func noticeItem(id event.ItemID, code, text string) event.Item {
	return event.Item{ID: id, Body: event.Notice{Level: "info", Code: code, Text: text}}
}

func (c *call) sessionResume(p ResumeParams) (SessionResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return SessionResult{}, err
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SessionResult{}, err
	}
	defer c.s.hub.done(l)
	if l.w.view().ended {
		item := noticeItem(itemIDFor(key), noticeResumed, "session resumed")
		if _, err := l.w.once(c.ctx, item, guardNone); err != nil {
			return SessionResult{}, err
		}
	}
	if c.s.hasWork(l) {
		c.s.drive(l)
	}
	s, err := c.sessionByID(p.SessionID)
	return SessionResult{s}, err
}

// sessionFork copies the log to a new session whose ID comes from the key. It
// doesn't go through PlanSession because a fork's project and folders are the
// source's, not whatever the project says now.
//
// The copy is resumable. The last thing written is the notice that says the fork
// is done, and a retry carries on from wherever the fork's log got to. Item IDs
// and seqs stay as they were. Request bodies stay with the source, so a copied
// model call's bodyRef only means something in the session the notice names.
func (c *call) sessionFork(p ForkParams) (ForkResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return ForkResult{}, err
	}
	source, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return ForkResult{}, err
	}
	entries, err := c.history(source)
	if err != nil {
		return ForkResult{}, err
	}
	if p.FromSeq != nil {
		if *p.FromSeq > uint64(len(entries)) {
			return ForkResult{}, invalidParams("fromSeq %d is past the end of the log", *p.FromSeq)
		}
		entries = entries[:*p.FromSeq]
	}

	id := sessionIDFor(key)
	l, err := c.forkTarget(id, source, p.Model)
	if err != nil {
		return ForkResult{}, err
	}
	defer c.s.hub.done(l)
	// A fork is native, so nothing but this daemon writes it.
	w, err := localWriter(c.ctx, l.w)
	if err != nil {
		return ForkResult{}, err
	}

	done := itemIDFor(key)
	if !w.has(done) {
		// A retry naming an earlier fromSeq can find more here than it asked for.
		copied := min(w.view().lastSeq, uint64(len(entries)))
		for _, e := range entries[copied:] {
			item := e.Item
			item.TurnID = e.TurnID
			if err := w.copied(c.ctx, item); err != nil {
				return ForkResult{}, err
			}
		}
	}
	text := fmt.Sprintf("forked from %s at seq %d", p.SessionID, len(entries))
	if !w.has(done) {
		if _, err := w.once(c.ctx, noticeItem(done, noticeForked, text), guardNone); err != nil {
			return ForkResult{}, err
		}
	}
	s, err := c.sessionByID(id)
	if err != nil {
		return ForkResult{}, err
	}
	return ForkResult{Session: s, Rebuild: RebuildEstimate{ContextTokens: foldOf(entries).context}}, nil
}

func (c *call) forkTarget(id event.SessionID, source event.SessionMeta, model string) (*live, error) {
	c.s.createMu.Lock()
	defer c.s.createMu.Unlock()
	if _, err := c.s.cfg.Sessions.Get(c.ctx, id); err == nil {
		return c.s.hub.use(c.ctx, id)
	} else if !errors.Is(err, sessionlog.ErrNotFound) {
		return nil, err
	}
	if model == "" {
		model = source.Model
	}
	meta := event.SessionMeta{
		ID:        id,
		Kind:      nativeKind,
		ProjectID: source.ProjectID,
		Folders:   source.Folders,
		Name:      source.Name,
		Model:     model,
	}
	log, lease, err := c.s.cfg.Sessions.Create(c.ctx, meta)
	if err != nil {
		return nil, err
	}
	return c.s.hub.adopt(c.ctx, id, log, lease)
}

func (c *call) sessionSubscribe(p SubscribeParams) (SubscribeResult, error) {
	ctx, cancel := context.WithCancel(c.c.ctx)
	sub := &subscription{
		id:        c.c.newSubID(),
		s:         c.s,
		c:         c.c,
		ctx:       ctx,
		cancel:    cancel,
		tree:      p.Tree,
		deltas:    p.Deltas,
		fromGiven: p.From != nil,
		cursors:   p.Cursors,
		claimed:   map[event.SessionID]bool{},
		nodes:     map[event.SessionID]*node{},
	}
	var states []SessionState
	root, err := sub.add(p.SessionID, p.From, &states)
	if err != nil {
		sub.stop()
		return SubscribeResult{}, err
	}
	c.c.addSub(sub)
	sub.start(root)
	c.after = append(c.after, sub.arm)
	return SubscribeResult{SubscriptionID: sub.id, SessionState: states[0], Tree: states[1:]}, nil
}

func (c *call) sessionUnsubscribe(p UnsubscribeParams) (Empty, error) {
	sub := c.c.takeSub(p.SubscriptionID)
	if sub == nil {
		return Empty{}, fail(rpcServerError, CodeNotFound, "no subscription %q", p.SubscriptionID)
	}
	sub.stop()
	return Empty{}, nil
}

func (c *call) sessionSubmit(p SubmitParams) (SubmitResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return SubmitResult{}, err
	}
	if err := checkInput(p.Input); err != nil {
		return SubmitResult{}, err
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SubmitResult{}, err
	}
	defer c.s.hub.done(l)
	seq, err := l.w.once(c.ctx, userMessage(itemIDFor(key), p.Input), guardOpen)
	if err != nil {
		return SubmitResult{}, err
	}
	c.s.drive(l)
	return SubmitResult{Accepted: true, Seq: seq}, nil
}

// sessionInterrupt puts the request in the log, where whatever runs the session
// finds it. It has no clientMsgId in the common case: interrupting twice is
// harmless, but one given is honoured.
func (c *call) sessionInterrupt(p InterruptParams) (Empty, error) {
	var id event.ItemID
	if p.ClientMsgID != "" {
		key, err := c.c.key(p.ClientMsgID)
		if err != nil {
			return Empty{}, err
		}
		id = itemIDFor(key)
	} else {
		var err error
		if id, err = randomItemID(); err != nil {
			return Empty{}, err
		}
	}
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return Empty{}, err
	}
	defer c.s.hub.done(l)
	text := "interrupt requested"
	if p.TurnID != "" {
		text += " for turn " + string(p.TurnID)
	}
	item := noticeItem(id, noticeInterrupt, text)
	item.TurnID = p.TurnID
	_, err = l.w.once(c.ctx, item, guardNone)
	return Empty{}, err
}

// sessionCancel ends a session and everything below it. It carries on past a
// child it can't reach, so one stuck child doesn't leave its siblings running, and
// then reports the failure. A retry with the same key finishes the job.
func (c *call) sessionCancel(p CancelParams) (CancelResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return CancelResult{}, err
	}
	if _, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID); err != nil {
		return CancelResult{}, err
	}
	out := CancelResult{Cancelled: []event.SessionID{}}
	var failed []error
	seen := map[event.SessionID]bool{}
	queue := []event.SessionID{p.SessionID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		children, err := c.cancelOne(id, key)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		out.Cancelled = append(out.Cancelled, id)
		queue = append(queue, children...)
	}
	if len(failed) > 0 {
		return CancelResult{}, failed[0]
	}
	return out, nil
}

func (c *call) cancelOne(id event.SessionID, key string) ([]event.SessionID, error) {
	l, err := c.s.hub.use(c.ctx, id)
	if err != nil {
		return nil, err
	}
	defer c.s.hub.done(l)
	view := l.w.view()
	if !view.ended {
		if _, err := l.w.once(c.ctx, noticeItem(itemIDFor(key), noticeCancelled, "session cancelled"), guardNone); err != nil {
			return nil, err
		}
	}
	children := make([]event.SessionID, len(view.children))
	for i, child := range view.children {
		children[i] = child.id
	}
	return children, nil
}

func (c *call) sessionGrantFolder(p GrantFolderParams) (SeqResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	// Holding the session here is what the live lookup behind GrantFolder finds,
	// so the grant goes through the writer and is ordered with everything else.
	l, err := c.s.hub.use(c.ctx, p.SessionID)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	seq, err := c.s.cfg.Projects.GrantFolder(c.ctx, p.SessionID, key, p.Path, p.Access)
	return SeqResult{seq}, err
}

func (c *call) projectList(p ListProjectsParams) (ListProjectsResult, error) {
	projects, next, err := c.s.cfg.Projects.ListProjects(p.Limit, p.Cursor)
	if err != nil {
		return ListProjectsResult{}, err
	}
	if projects == nil {
		projects = []project.Project{}
	}
	return ListProjectsResult{Projects: projects, NextCursor: next}, nil
}

func (c *call) projectGet(p ProjectRef) (ProjectResult, error) {
	found, err := c.s.cfg.Projects.GetProject(p.ProjectID)
	return ProjectResult{found}, err
}

func (c *call) projectResolve(p ResolveParams) (ResolveResult, error) {
	if !filepath.IsAbs(p.Path) {
		return ResolveResult{}, invalidParams("path %q is not absolute", p.Path)
	}
	found, err := c.s.cfg.Projects.ResolveProject(p.Path)
	return ResolveResult{found}, err
}

func (c *call) projectCreate(p CreateProjectParams) (ProjectResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return ProjectResult{}, err
	}
	made, err := c.s.cfg.Projects.CreateProject(key, p.Name, p.Folders)
	return ProjectResult{made}, err
}

func (c *call) projectUpdate(p UpdateProjectParams) (ProjectResult, error) {
	updated, err := c.s.cfg.Projects.UpdateProject(p.ProjectID, project.Update{
		Name:     p.Name,
		Folders:  p.Folders,
		Defaults: p.Defaults,
	})
	return ProjectResult{updated}, err
}

// eachSession calls fn on the sessions in scope until it returns true: one if id
// is set, or else all of them, with the ones open here first, because that's where
// anything current is. Sessions that have gone from disk since listing are skipped.
func (c *call) eachSession(id event.SessionID, fn func(event.SessionMeta, *fold) bool) error {
	if id != "" {
		meta, err := c.s.cfg.Sessions.Get(c.ctx, id)
		if err != nil {
			return err
		}
		f, _, err := c.look(meta)
		if err != nil {
			return err
		}
		fn(meta, f)
		return nil
	}
	metas, err := c.s.cfg.Sessions.List(c.ctx, event.SessionFilter{})
	if err != nil {
		return err
	}
	slices.SortStableFunc(metas, func(a, b event.SessionMeta) int {
		return c.openRank(a.ID) - c.openRank(b.ID)
	})
	for _, meta := range metas {
		f, _, err := c.look(meta)
		if err != nil {
			return err
		}
		if fn(meta, f) {
			return nil
		}
	}
	return nil
}

func (c *call) openRank(id event.SessionID) int {
	if c.s.hub.writerOf(id) != nil {
		return 0
	}
	return 1
}

func (c *call) approvalList(p ListApprovalsParams) (ListApprovalsResult, error) {
	out := ListApprovalsResult{Approvals: []PendingApproval{}}
	err := c.eachSession(p.SessionID, func(meta event.SessionMeta, f *fold) bool {
		for _, r := range f.pending {
			out.Approvals = append(out.Approvals, PendingApproval{SessionID: meta.ID, Request: r})
		}
		return false
	})
	return out, err
}

// approvalDecide lets the writer settle it: the check and the append are one step,
// so of any number of clients answering at once exactly one gets a seq.
func (c *call) approvalDecide(p DecideParams) (SeqResult, error) {
	key, err := c.c.key(p.ClientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	if p.Decision == "" {
		return SeqResult{}, invalidParams("decision is required")
	}
	var session event.SessionID
	err = c.eachSession(p.SessionID, func(meta event.SessionMeta, f *fold) bool {
		_, decided := f.decided[p.ApprovalID]
		if decided || slices.ContainsFunc(f.pending, func(r event.ApprovalRequest) bool { return r.ApprovalID == p.ApprovalID }) {
			session = meta.ID
			return true
		}
		return false
	})
	if err != nil {
		return SeqResult{}, err
	}
	if session == "" {
		return SeqResult{}, fail(rpcServerError, CodeNotFound, "no approval %q", p.ApprovalID)
	}
	l, err := c.s.hub.use(c.ctx, session)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	item := event.Item{ID: itemIDFor(key), Body: event.ApprovalDecision{
		ApprovalID: p.ApprovalID,
		Decision:   p.Decision,
		By:         c.c.identity,
	}}
	seq, err := l.w.once(c.ctx, item, guardDecision)
	if err != nil {
		return SeqResult{}, err
	}
	return SeqResult{seq}, nil
}

func (c *call) taskList(p ListTasksParams) (ListTasksResult, error) {
	out := ListTasksResult{Tasks: []event.Task{}}
	err := c.eachSession(p.SessionID, func(_ event.SessionMeta, f *fold) bool {
		for _, t := range f.tasks {
			if p.State == t.State || (p.State == "" && !event.TaskFinished(t.State)) {
				out.Tasks = append(out.Tasks, t)
			}
		}
		return false
	})
	return out, err
}

func (c *call) findTask(id event.TaskID) (event.Task, error) {
	var found *event.Task
	err := c.eachSession("", func(_ event.SessionMeta, f *fold) bool {
		i := slices.IndexFunc(f.tasks, func(t event.Task) bool { return t.TaskID == id })
		if i < 0 {
			return false
		}
		found = &f.tasks[i]
		return true
	})
	if err != nil {
		return event.Task{}, err
	}
	if found == nil {
		return event.Task{}, fail(rpcServerError, CodeNotFound, "no task %q", id)
	}
	return *found, nil
}

func (c *call) taskGet(p TaskRef) (TaskResult, error) {
	t, err := c.findTask(p.TaskID)
	return TaskResult{t}, err
}

// noProcess is every task command's answer for now: background tasks are known
// only from the log, and nothing in the daemon runs one, so there is no process
// to cancel, write to or read from.
func (c *call) noProcess(id event.TaskID) error {
	if _, err := c.findTask(id); err != nil {
		return err
	}
	return fail(rpcServerError, CodeNotFound, "task %q has no process on this daemon", id)
}

func (c *call) taskCancel(p TaskRef) (Empty, error) {
	return Empty{}, c.noProcess(p.TaskID)
}

func (c *call) taskWriteStdin(p WriteStdinParams) (Empty, error) {
	if _, err := c.c.key(p.ClientMsgID); err != nil {
		return Empty{}, err
	}
	return Empty{}, c.noProcess(p.TaskID)
}

func (c *call) taskReadOutput(p ReadOutputParams) (ReadOutputResult, error) {
	return ReadOutputResult{}, c.noProcess(p.TaskID)
}
