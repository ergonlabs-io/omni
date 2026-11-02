package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

const (
	// cancelGrace is how long a cancelled session has to stop by itself. A session
	// gives its tools seven seconds and takes seven more to shut down, so past this
	// it isn't going to.
	cancelGrace = 20 * time.Second

	noticeCancelForced = "cancel_forced"  // a cancelled session used up its grace
	noticeDetached     = "child_detached" // the session ended, and left a child running
	noticeRuleIgnored  = "repo_rule_ignored"
	noticeGrantLeft    = "grant_left_behind" // stands where a fork's source had a grant
	resultItem         = event.ItemID("result")
)

// TreeLimits bound a tree of nested sessions.
type TreeLimits struct {
	MaxDepth  int           // how many levels can be below the top session
	MaxTokens int64         // what the tree can spend, as loop.Spend counts it
	MaxWall   time.Duration // how long nested work can go on without a break
}

// DefaultTreeLimits are what a Server with nothing to say has.
func DefaultTreeLimits() TreeLimits {
	return TreeLimits{MaxDepth: 2, MaxTokens: 10_000_000, MaxWall: time.Hour}
}

// Worktree is a child's own checkout: the folders it runs in instead of its
// parent's, what to tell whoever merges it back, and what its checkout's rules
// ignored, if anything, for the child's log.
type Worktree struct {
	Folders []event.Folder
	Path    string
	Branch  string
	Ignored string
}

// nest is a session's way to its tree, as the loop sees it.
type nest struct {
	s  *Server
	id event.SessionID
}

var _ loop.Nest = (*nest)(nil)

// childRun is a child this daemon started, until it has a result.
type childRun struct {
	done      chan event.Result // holds the result, for a parent that is waiting
	asked     chan struct{}     // holds a signal that it has asked its parent something
	parent    event.SessionID
	call      event.ToolCallID
	artifacts []string

	// All guarded by Server.mu.
	detached bool
	waiting  bool   // a call of the parent's is in await
	released bool   // the parent has heard a question, so its turn goes on without this
	asking   bool   // a question is waiting on a reply
	question string // the ID of the latest one
}

// runStop is how to end a run the hard way, and how to know it has ended.
type runStop struct {
	// asked says someone wanted this session driven while the run was going, which
	// the run may have been too far gone to see. The server's mu guards it.
	asked  bool
	cancel context.CancelFunc
	done   chan struct{}
}

// admit is every limit on a tree of sessions, in one place, so that nothing that
// starts a child or calls a model can get round one. It says whether a session can
// have a child, if spawning, or can make another model call. A limit that can't be
// checked refuses: these are what stands between a bad loop and a large bill.
//
// A tree's limits never stop the top session. A person is talking to it, it is all a
// person has left to look into what went wrong, and the most it can do alone is
// bounded by Limits.MaxSteps. Its spending counts from its first child: a session that
// has been going for weeks hasn't spent any of its tree's budget by starting one.
//
// A budget does stop it, and counts all it has spent, as a person set one to say what
// they will pay for. A session's budget is its whole tree's, or starting children
// would be a way round it: everything below a top session is what starting it cost.
func (s *Server) admit(ctx context.Context, meta event.SessionMeta, spawning bool) error {
	budget, err := s.budget()
	if err != nil {
		return err
	}
	if !spawning && meta.Parent == nil && budget == (Budget{}) {
		return nil
	}
	limits := DefaultTreeLimits()
	if s.cfg.TreeLimits != nil {
		limits = s.cfg.TreeLimits()
	}
	depth, root := 0, meta
	seen := map[event.SessionID]bool{meta.ID: true}
	for root.Parent != nil {
		if seen[root.Parent.Session] {
			return fmt.Errorf("api: session %s is its own ancestor", root.ID)
		}
		parent, err := s.cfg.Sessions.Get(ctx, root.Parent.Session)
		if err != nil {
			return fmt.Errorf("api: read session %s's tree: %w", meta.ID, err)
		}
		seen[parent.ID] = true
		depth++
		root = parent
	}
	if spawning && depth >= limits.MaxDepth {
		return &loop.LimitError{Limit: "depth", Text: fmt.Sprintf("this session is %d levels down, and sessions can only go %d: do this work yourself", depth, limits.MaxDepth)}
	}
	spent, whole, oldest, err := s.treeUse(ctx, root.ID)
	if err != nil {
		return err
	}
	if (budget.SessionDollars > 0 || budget.DayDollars > 0) && !ledger.DefaultPrices().Priced(meta.Model, s.now()) {
		return unpricedModel(meta.Model)
	}
	if err := overBudget(scopeSession, whole, budget.SessionTokens, budget.SessionDollars); err != nil {
		return err
	}
	if budget.DayTokens > 0 || budget.DayDollars > 0 {
		today, err := s.dayUse(ctx)
		if err != nil {
			return err
		}
		if err := overBudget(scopeDay, today, budget.DayTokens, budget.DayDollars); err != nil {
			return err
		}
	}
	if !spawning && meta.Parent == nil {
		return nil
	}
	if spent >= limits.MaxTokens {
		return &loop.LimitError{Limit: "tokens", Text: fmt.Sprintf("this session tree has spent its budget of %d tokens: finish with what you have", limits.MaxTokens)}
	}
	if !oldest.IsZero() && time.Since(oldest) >= limits.MaxWall {
		return &loop.LimitError{Limit: "time", Text: fmt.Sprintf("nested sessions in this tree have been running for over %s: finish with what you have", limits.MaxWall)}
	}
	return nil
}

// treeUse adds up a tree from its logs, which is why a restart costs a tree none of
// what it has spent, and why a detached child goes on counting. spent is what counts
// against the tree's limits, and whole all the tree has ever spent, for its budget. It
// also finds when the oldest session still running below the top was started, if one is.
func (s *Server) treeUse(ctx context.Context, root event.SessionID) (spent int64, whole spending, oldest time.Time, err error) {
	seen := map[event.SessionID]bool{}
	queue := []event.SessionID{root}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		sum, err := s.sums.latest(ctx, id)
		if errors.Is(err, sessionlog.ErrNotFound) {
			continue // a child that has been deleted spends nothing more
		}
		if err != nil {
			return 0, spending{}, time.Time{}, err
		}
		f := sum.fold
		for _, day := range f.days {
			whole.add(day)
		}
		switch {
		case id != root:
			spent += f.spent
			s.mu.Lock()
			running := s.running[id]
			s.mu.Unlock()
			if at := time.UnixMilli(sum.meta.CreatedAtMs); running && (oldest.IsZero() || at.Before(oldest)) {
				oldest = at
			}
		case f.spentAt != nil:
			spent += f.spent - *f.spentAt
		}
		for _, c := range f.children {
			queue = append(queue, c.id)
		}
	}
	return spent, whole, oldest, nil
}

// Admit implements loop.Nest.
func (n *nest) Admit(ctx context.Context) error {
	meta, err := n.s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return err
	}
	if err := n.s.inherit(ctx, meta); err != nil {
		return err
	}
	return n.s.admit(ctx, meta, false)
}

// inherit taints a session if anything above it has become tainted since it started.
// A child hears nothing of that by itself, so it looks, every time it is about to ask
// a model for something to do. It goes by the logs, so a crash or a restart can't lose
// the mark, and a parent that has ended passes it on all the same. Fails closed, as
// admit does: nothing should run on a tree that can't be read.
func (s *Server) inherit(ctx context.Context, meta event.SessionMeta) error {
	if meta.Parent == nil {
		return nil
	}
	l, err := s.hub.use(ctx, meta.ID)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	if l.w.view().tainted {
		return nil
	}
	seen := map[event.SessionID]bool{meta.ID: true}
	for at := meta.Parent; at != nil && !seen[at.Session]; {
		seen[at.Session] = true
		sum, err := s.sums.latest(ctx, at.Session)
		if err != nil {
			return fmt.Errorf("api: read session %s's tree: %w", meta.ID, err)
		}
		if sum.fold.tainted {
			return taintFrom(ctx, l, taintInheritedReason, taintInheritedSource)
		}
		at = sum.meta.Parent
	}
	return nil
}

// childID is the session a call starts. A call runs once, so this only matters to
// whatever has to find that session later with nothing but the call.
func childID(parent event.SessionID, call event.ToolCallID) event.SessionID {
	return sessionIDFor("spawn\x00" + string(parent) + "\x00" + string(call))
}

func linkItem(call event.ToolCallID) event.ItemID { return event.ItemID("child:" + string(call)) }

// Spawn implements loop.Nest. The order is what makes a crash safe. The child exists
// before its parent names it, but with nothing to do. Its parent names it, durably,
// before it is given anything to do, so there is never a running child that a cancel
// can't find. That link is refused once the parent has been cancelled, in one step
// with the cancel, which is what closes the gap between a cancel reading the
// session's children and a new one appearing.
func (n *nest) Spawn(ctx context.Context, req loop.Spawn) (event.Result, error) {
	s := n.s
	parent, err := s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return event.Result{}, err
	}
	if err := s.admit(ctx, parent, true); err != nil {
		return event.Result{}, err
	}
	pl, err := s.hub.use(ctx, n.id)
	if err != nil {
		return event.Result{}, err
	}
	defer s.hub.done(pl)
	pw, err := localWriter(ctx, pl.w)
	if err != nil {
		return event.Result{}, err
	}
	history, err := pw.Read(ctx, 0, 0)
	if err != nil {
		return event.Result{}, err
	}

	id := childID(n.id, req.Call)
	c := &childRun{done: make(chan event.Result, 1), asked: make(chan struct{}, 1), parent: n.id, call: req.Call, waiting: true}
	meta := event.SessionMeta{
		ID:        id,
		Kind:      nativeKind,
		Parent:    &event.ParentRef{Session: n.id, ToolCallID: req.Call},
		ProjectID: parent.ProjectID,
		Folders:   project.WithGrants(parent.Folders, history),
		Inherited: project.Inherit(parent, history),
		Name:      event.Excerpt(req.Task, titleLength),
		Model:     req.Model,
	}
	if req.Fork {
		meta.ForkOf = n.id
	}
	ignored := ""
	if req.Worktree {
		// Never the shared workspace instead: a caller that asked for isolation has
		// to be able to rely on having it, or know that it doesn't.
		wt, err := s.cfg.Native.Worktree(ctx, s.nativeSession(ctx, parent, pw), id)
		if err != nil {
			return event.Result{}, fmt.Errorf("the child was not started: its worktree could not be made: %w", err)
		}
		meta.Folders, ignored = wt.Folders, wt.Ignored
		c.artifacts = []string{"worktree:" + wt.Path, "branch:" + wt.Branch}
	}

	log, lease, err := s.cfg.Sessions.Create(ctx, meta)
	if err != nil {
		return event.Result{}, err
	}
	l, err := s.hub.adopt(ctx, id, log, lease)
	if err != nil {
		return event.Result{}, err
	}
	defer s.hub.done(l)

	s.mu.Lock()
	s.children[id] = c
	s.mu.Unlock()
	link := event.Item{ID: linkItem(req.Call), Body: event.ChildSession{SessionID: id, ToolCallID: req.Call, State: event.ChildRunning}}
	if _, err := pl.w.once(ctx, link, guardOpen); err != nil {
		s.mu.Lock()
		delete(s.children, id)
		s.mu.Unlock()
		_, _ = l.w.once(s.runs, noticeItem("unlinked", noticeCancelled, "its parent ended before it could start"), guardNone)
		return event.Result{}, err
	}
	if err := s.startChild(ctx, l, pw, meta, req, history, ignored); err != nil {
		s.childEnded(l, meta, err)
		return event.Result{}, err
	}
	s.drive(l)
	return s.await(ctx, id, c)
}

// await is a parent's call waiting for a child. The call has to end for its model to
// hear a question, so it does, and the child is released: if nothing has gone back to
// waiting by the time it ends, its result goes to the inbox, which childEnded decides
// in one step with taking the child off the list, as await does here.
func (s *Server) await(ctx context.Context, id event.SessionID, c *childRun) (event.Result, error) {
	select {
	case res := <-c.done:
		return res, nil
	case <-ctx.Done():
		s.mu.Lock()
		c.waiting = false
		s.mu.Unlock()
		return event.Result{}, ctx.Err()
	case <-c.asked:
	}
	s.mu.Lock()
	over := s.children[id] != c
	if !over {
		c.released, c.waiting = true, false
	}
	s.mu.Unlock()
	if !over {
		return event.Result{SessionID: id, Status: loop.ResultAsked}, nil
	}
	select {
	case res := <-c.done:
		return res, nil
	case <-ctx.Done():
		return event.Result{}, ctx.Err()
	}
}

// Await implements loop.Nest.
func (n *nest) Await(ctx context.Context, call event.ToolCallID) (event.Result, error) {
	s, id := n.s, childID(n.id, call)
	s.mu.Lock()
	c := s.children[id]
	if c != nil {
		c.waiting = true
	}
	s.mu.Unlock()
	if c == nil {
		return event.Result{}, nil
	}
	return s.await(ctx, id, c)
}

// childAsked notes a question on its way to the parent, and wakes a call waiting for
// that child. One signal is enough: the question itself is on the log.
func (s *Server) childAsked(id event.SessionID, question string) {
	s.mu.Lock()
	c := s.children[id]
	if c != nil {
		c.asking, c.question = true, question
	}
	s.mu.Unlock()
	if c != nil {
		select {
		case c.asked <- struct{}{}:
		default:
		}
	}
}

// childAnswered notes a reply to a child, and says which spawn call it picks up from,
// if its parent's turn had gone on without it. A child whose parent's run ended
// isn't waited for by anything, and an answer to some earlier question leaves it
// waiting on the one it is stopped at.
func (s *Server) childAnswered(id event.SessionID, reply inbox.Metadata) event.ToolCallID {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.children[id]
	if c == nil || !c.asking || (reply.Type == inbox.Answer && reply.ReplyTo != c.question) {
		return ""
	}
	c.asking = false
	if !c.released || c.detached {
		return ""
	}
	return c.call
}

// TurnStopped implements loop.Nest.
func (n *nest) TurnStopped(ctx context.Context) error {
	s := n.s
	var waiting []event.SessionID
	s.mu.Lock()
	for id, c := range s.children {
		if c.parent == n.id && c.released && !c.detached {
			waiting = append(waiting, id)
		}
	}
	s.mu.Unlock()
	var failed []error
	for _, id := range waiting {
		if _, err := s.cancelTree(ctx, id, "abandon\x00"+string(id)); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// startChild gives a linked child its context and its task.
func (s *Server) startChild(ctx context.Context, l *live, parent *writer, meta event.SessionMeta, req loop.Spawn, history []event.Entry, ignored string) error {
	w, err := localWriter(ctx, l.w)
	if err != nil {
		return err
	}
	task := req.Task
	if req.Fork {
		kept := history[:loop.ForkPoint(history, req.Call)]
		text := fmt.Sprintf("forked from %s at seq %d", parent.id, len(kept))
		if err := w.copyIn(ctx, withoutGrants(kept), nil, noticeItem("forked", noticeForked, text)); err != nil {
			return err
		}
		if end, open := loop.CloseForkedTurn(kept); open {
			if _, err := l.w.once(ctx, end, guardNone); err != nil {
				return err
			}
		}
		task = loop.ForkedTask(task)
	}
	// After the copy, whose seqs have to come out the same.
	if ignored != "" {
		notice := event.Item{ID: "ignored-rules", Body: event.Notice{Level: "warn", Code: noticeRuleIgnored, Text: ignored}}
		if _, err := l.w.once(ctx, notice, guardNone); err != nil {
			return err
		}
	}
	// Whatever tainted the parent can be what's asking for this child, so a fresh one
	// doesn't get to start clean. A fork has the entry already, by copying it.
	if parent.view().tainted && !w.view().tainted {
		if err := taintFrom(ctx, l, taintInheritedReason, taintInheritedSource); err != nil {
			return err
		}
	}
	if err := s.prepare(ctx, l); err != nil {
		return err
	}
	input := event.Item{ID: "task", Body: event.UserMessage{
		Content: []event.Part{{Type: event.PartText, Text: task}},
		Source:  event.SourceParent,
	}}
	_, err = l.w.once(ctx, input, guardOpen)
	return err
}

// withoutGrants is what a child forked from a call copies. Its folders are settled
// when it starts, and a sandbox goes by the grants on a session's own log, so a copied
// one would give back what a worktree took away, or what the parent gave up after the
// call's turn began. Each leaves a notice in its place, as seqs have to stay as they were.
func withoutGrants(entries []event.Entry) []event.Entry {
	out := slices.Clone(entries)
	for i, e := range out {
		if _, ok := e.Item.Body.(event.FolderGrant); ok {
			out[i].Item.Body = event.Notice{Level: "info", Code: noticeGrantLeft, Text: "a grant made to the session this was forked from"}
		}
	}
	return out
}

// Abandon implements loop.Nest.
func (n *nest) Abandon(ctx context.Context, call event.ToolCallID) error {
	id := childID(n.id, call)
	if _, err := n.s.cfg.Sessions.Get(ctx, id); err != nil {
		if errors.Is(err, sessionlog.ErrNotFound) {
			return nil // it never got that far
		}
		return err
	}
	_, err := n.s.cancelTree(ctx, id, "abandon\x00"+string(id))
	return err
}

// cancelTree ends a session and everything below it. It carries on past a session it
// can't reach, so one stuck child doesn't leave its siblings running, and then
// reports the failure. The same key again finishes the job. It only says what to do,
// which every run hears from its log, so nothing here waits for any of them, and a
// tree of any size hears at once. See forceStop.
func (s *Server) cancelTree(ctx context.Context, root event.SessionID, key string) ([]event.SessionID, error) {
	cancelled := []event.SessionID{}
	var failed []error
	seen := map[event.SessionID]bool{}
	queue := []event.SessionID{root}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		children, err := s.cancelOne(ctx, id, key)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		cancelled = append(cancelled, id)
		queue = append(queue, children...)
	}
	s.forceStop(cancelled)
	if len(failed) > 0 {
		return nil, failed[0]
	}
	return cancelled, nil
}

// cancelOne ends one session and says who its children are. It reads them after the
// cancel is on the log: from there no new one can be linked.
func (s *Server) cancelOne(ctx context.Context, id event.SessionID, key string) ([]event.SessionID, error) {
	l, err := s.hub.use(ctx, id)
	if err != nil {
		return nil, err
	}
	defer s.hub.done(l)
	if !l.w.view().ended {
		if _, err := l.w.once(ctx, noticeItem(itemIDFor(key), noticeCancelled, "session cancelled"), guardNone); err != nil {
			return nil, err
		}
	}
	view := l.w.view()
	children := make([]event.SessionID, len(view.children))
	for i, child := range view.children {
		children[i] = child.id
	}
	return children, nil
}

// forceStop gives cancelled sessions their grace period, and then ends whatever is
// still running the hard way and says so on its log. A cancel never waits for
// longer than this on any session, which no stuck child can change.
func (s *Server) forceStop(ids []event.SessionID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stops := map[event.SessionID]*runStop{}
	for _, id := range ids {
		if stop := s.stops[id]; stop != nil {
			stops[id] = stop
		}
	}
	if len(stops) == 0 || s.closed {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ctx, done := context.WithTimeout(s.runs, s.cancelGrace)
		defer done()
		for id, stop := range stops {
			select {
			case <-stop.done:
				continue
			case <-ctx.Done():
			}
			if s.runs.Err() != nil {
				return
			}
			select {
			case <-stop.done:
				continue
			default:
			}
			stop.cancel()
			s.logf("session %s: still running %s after it was cancelled: stopping it", id, s.cancelGrace)
			l, err := s.hub.use(s.runs, id)
			if err != nil {
				continue
			}
			text := fmt.Sprintf("still running %s after it was cancelled, so it was stopped", s.cancelGrace)
			_, _ = l.w.once(s.runs, noticeItem(event.ItemID("forced:"+strconv.FormatInt(time.Now().UnixNano(), 36)), noticeCancelForced, text), guardNone)
			s.hub.done(l)
		}
	}()
}

// runEnded is a run being over, for the sessions around it.
func (s *Server) runEnded(l *live, meta event.SessionMeta, why error) {
	if meta.Parent != nil {
		s.childEnded(l, meta, why)
	}
	s.detach(l)
}

// childEnded writes a child's result: on its own log, then on its parent's, and then
// hands it to whatever is waiting, so a parent never hears of a result that a crash
// could lose. A session gets one result, for the task it was started with: anything it
// is asked afterwards isn't the parent's to hear about here.
func (s *Server) childEnded(l *live, meta event.SessionMeta, why error) {
	w, err := localWriter(s.runs, l.w)
	if err != nil {
		s.logf("session %s: %v", l.id, err)
		return
	}
	entries, err := w.Read(s.runs, 0, 0)
	if err != nil {
		s.logf("session %s: %v", l.id, err)
		return
	}
	// Its children's results are on this log as well, under IDs of their own.
	if slices.ContainsFunc(entries, func(e event.Entry) bool { return e.Item.ID == resultItem }) {
		return
	}
	s.mu.Lock()
	c := s.children[l.id]
	delete(s.children, l.id)
	unheard := c != nil && c.released && !c.waiting && !c.detached
	s.mu.Unlock()

	res := loop.Outcome(entries, why)
	res.SessionID, res.ToolCallID = meta.ID, meta.Parent.ToolCallID
	if c != nil {
		res.Artifacts = c.artifacts
	}
	if _, err := w.once(s.runs, event.Item{ID: resultItem, Body: res}, guardNone); err != nil {
		s.logf("session %s: write its result: %v", l.id, err)
	}
	tainted := w.view().tainted
	if err := s.deliver(meta, res, tainted); err != nil {
		s.logf("session %s: deliver its result to %s: %v", l.id, meta.Parent.Session, err)
		if tainted {
			// A parent can't be marked for this, so a call waiting on it can't have it.
			res = event.Result{SessionID: res.SessionID, ToolCallID: res.ToolCallID, Status: event.ResultFailed,
				Summary: "the child session finished, but its result could not be passed on safely"}
		}
	}
	if unheard {
		if err := s.postResult(l.id, res); err != nil {
			s.logf("session %s: post its result to %s: %v", l.id, meta.Parent.Session, err)
		}
	}
	if c != nil {
		c.done <- res
	}
}

// deliver puts a result on the parent's log, as a typed item, whatever became of the
// parent. One that has ended gets it all the same: its log is where its owner will look.
// A tainted child's result taints the parent first, like anything else it sends, and
// this is on the way to the spawn call as well as to the inbox.
func (s *Server) deliver(meta event.SessionMeta, res event.Result, tainted bool) error {
	l, err := s.hub.use(s.runs, meta.Parent.Session)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	w, err := localWriter(s.runs, l.w)
	if err != nil {
		return err
	}
	if tainted {
		if err := taintFrom(s.runs, l, taintResultReason, string(meta.ID)); err != nil {
			return err
		}
	}
	item := event.Item{ID: event.ItemID("result:" + string(meta.ID)), Body: res}
	if _, err := w.once(s.runs, item, guardNone); err != nil {
		return err
	}
	return s.setChildState(w, meta.Parent.ToolCallID, meta.ID, res.Status)
}

func (s *Server) setChildState(w *writer, call event.ToolCallID, child event.SessionID, state string) error {
	body := event.ChildSession{SessionID: child, ToolCallID: call, State: state}
	_, err := w.Append(s.runs, 0, event.Item{ID: linkItem(call), Body: body})
	return err
}

// tellUnanswered lets a child go that was waiting on a question its parent heard and
// left. A question the parent never heard isn't that: it wakes the parent instead.
func (s *Server) tellUnanswered(id event.SessionID) {
	l, err := s.hub.use(s.runs, id)
	if err != nil {
		s.logf("session %s: tell it that it has no answer: %v", id, err)
		return
	}
	defer s.hub.done(l)
	item := noticeItem(itemIDFor("unanswered\x00"+string(id)), loop.NoticeAskUnanswered, "the parent session ended without answering")
	if _, err := l.w.once(s.runs, item, guardNone); err != nil {
		s.logf("session %s: tell it that it has no answer: %v", id, err)
	}
}

// detach reports the children a session has left running. They carry on, and their
// budget with them, since that goes by the tree. Cancelling isn't ending: a
// cancelled session's children are stopped, not left.
func (s *Server) detach(l *live) {
	view := l.w.view()
	if view.ended || len(view.children) == 0 {
		return
	}
	w, err := localWriter(s.runs, l.w)
	if err != nil {
		return
	}
	for _, child := range view.children {
		s.mu.Lock()
		c := s.children[child.id]
		first := c != nil && !c.detached
		unanswered := false
		if first {
			c.detached = true
			unanswered = c.asking && c.released
		}
		s.mu.Unlock()
		if !first {
			continue
		}
		if unanswered {
			s.tellUnanswered(child.id)
		}
		err := s.setChildState(w, c.call, child.id, event.ChildDetached)
		if err == nil {
			text := fmt.Sprintf("this session ended with child session %s still running; it carries on by itself, and its result will come here", child.id)
			item := event.Item{ID: event.ItemID("detached:" + string(child.id)), Body: event.Notice{Level: "warn", Code: noticeDetached, Text: text}}
			_, err = w.once(s.runs, item, guardNone)
		}
		if err != nil {
			s.logf("session %s: report child %s detached: %v", l.id, child.id, err)
		}
	}
}
