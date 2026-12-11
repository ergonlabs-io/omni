package api

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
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
	noticeChildParked  = "child_waiting_for_approval"
	noticeRuleIgnored  = "repo_rule_ignored"
	noticeGrantLeft    = "grant_left_behind" // stands where a fork's source had a grant
	resultItem         = event.ItemID("result")
)

// TreeLimits bound a tree of nested sessions.
type TreeLimits struct {
	MaxDepth  int           // how many levels can be below the top session
	MaxTokens int64         // what the tree can spend, as loop.Spend counts it
	MaxWall   time.Duration // how long nested work can go on without a break
	MaxTasks  int           // how many child sessions and background commands can run at once
}

// DefaultTreeLimits are what a Server with nothing to say has.
func DefaultTreeLimits() TreeLimits {
	return TreeLimits{MaxDepth: 2, MaxTokens: 10_000_000, MaxWall: time.Hour, MaxTasks: 8}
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
	// background says no call of the parent's will wait for this, ever: spawn asked for
	// that, or a restart ended the call that was.
	background bool

	// All guarded by Server.mu.
	detached bool
	waiting  bool   // a call of the parent's is in await
	released bool   // the parent has heard a question, so its turn goes on without this
	asking   bool   // a question is waiting on a reply
	question string // the ID of the latest one
}

// runStop is how to end a run the hard way, and how to know it has ended.
type runStop struct {
	// asked counts who wanted this session driven while the run was going, which the
	// run may have been too far gone to see. The server's mu guards it.
	asked  int
	cancel context.CancelFunc
	done   chan struct{}
}

// admission is what a session is asking the limits on its tree for.
type admission int

const (
	admitCall    admission = iota // another model call
	admitSpawn                    // a child
	admitEvent                    // a turn that no person or parent asked for
	admitCommand                  // a command in the background
	// admitGenerate is the skill generator's one call: no session's, so it has no tree,
	// and only the day's limits, which every session's spending counts towards, can
	// have anything to count. meta carries the project and the model.
	admitGenerate
	// admitSwitch is a model a person is giving a session, before it is logged: only
	// whether a cap in dollars can be kept to on it. meta carries the new model.
	admitSwitch
)

// admit is every limit on a tree of sessions, in one place, so that nothing that
// starts a child or calls a model can get round one. A limit that can't be checked
// refuses: these are what stands between a bad loop and a large bill.
//
// A tree's limits never stop the top session's model calls. A person is talking to it,
// it is all a person has left to look into what went wrong, and the most it can do alone
// is bounded by Limits.MaxSteps. A turn it would start because of an event has no person
// behind it, so that does count. Its spending counts from its first child: a session
// that has been going for weeks hasn't spent any of its tree's budget by starting one.
//
// A budget does stop it, and counts all it has spent, as a person set one to say what
// they will pay for. A session's budget is its whole tree's, or starting children
// would be a way round it: everything below a top session is what starting it cost.
//
// A session stopped on a question isn't running as far as an event goes, or a tree full
// of them could never be answered: it is that turn they are all waiting for. A child
// is among those running already, so its own events add nothing, where the top is one more.
// One stopped on a person's approval is asking too, and its tree's limits end that
// request: see loop's treeGate.
//
// A tree's tasks are the sessions working below its top and the commands in the background
// of any session in it, the top's too, and a watch's check is one of those. A command
// spends nothing, so room is all it needs. A child that is asking holds no task: it does
// nothing until it is answered, and a tree whose children all wait on a person mustn't
// be kept from going on without them.
// It takes no part in whether an event can start a turn: a turn is a session's, and a tree
// full of commands has to be able to hear from them, or none could ever be dealt with.
func (s *Server) admit(ctx context.Context, meta event.SessionMeta, asked admission) error {
	if meta.Wake != nil && asked == admitCall {
		if err := s.wakeAdmit(ctx, meta); err != nil {
			return err
		}
	}

	budget, err := s.budget(meta.ProjectID)
	if err != nil {
		return err
	}
	// A switch is refused only for a model a dollar cap can't price; with no such cap,
	// or a priced model, there is nothing more to look at.
	if asked == admitSwitch && (budget.SessionDollars == 0 && budget.DayDollars == 0 || ledger.DefaultPrices().Priced(meta.Model, s.now())) {
		return nil
	}
	if asked == admitGenerate {
		if budget.DayDollars > 0 && !ledger.DefaultPrices().Priced(meta.Model, s.now()) {
			return unpricedModel(meta.Model, breaker.CapDayDollars, budget.DayDollars)
		}
		if budget.DayTokens > 0 || budget.DayDollars > 0 {
			today, err := s.dayUse(ctx)
			if err != nil {
				return err
			}
			return overBudget(scopeDay, today, budget.DayTokens, budget.DayDollars)
		}
		return nil
	}
	if asked == admitCall && meta.Parent == nil && budget == (Budget{}) && !s.sched.firingIn(meta.ID) {
		return nil
	}
	limits := DefaultTreeLimits()
	if s.cfg.TreeLimits != nil {
		limits = s.cfg.TreeLimits(meta.ProjectID)
	}
	if limits.MaxTasks == 0 {
		limits.MaxTasks = DefaultTreeLimits().MaxTasks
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
	if asked == admitSpawn && depth >= limits.MaxDepth {
		return &loop.LimitError{Limit: "depth", Text: fmt.Sprintf("this session is %d levels down, and sessions can only go %d: do this work yourself", depth, limits.MaxDepth)}
	}
	var use treeUse
	if asked != admitSwitch {
		if use, err = s.treeUse(ctx, root.ID); err != nil {
			return err
		}
	}
	if asked == admitCommand {
		if use.tasks() >= limits.MaxTasks {
			return &loop.LimitError{Limit: "tasks", Text: use.full() + ": wait for one to finish, stop one, or run this in the foreground"}
		}
		return nil
	}
	// What a person allowed past a trip, from the CLI, goes for the whole tree, as its
	// budget does. A child's trip is its top's.
	if s.cfg.Breakers != nil {
		clears, err := s.cfg.Breakers.Clearances(string(root.ID))
		if err != nil {
			return err
		}
		l := breaker.Limits{SessionTokens: budget.SessionTokens, SessionDollars: budget.SessionDollars, DayTokens: budget.DayTokens, DayDollars: budget.DayDollars}.With(clears)
		budget.SessionTokens, budget.SessionDollars, budget.DayTokens, budget.DayDollars = l.SessionTokens, l.SessionDollars, l.DayTokens, l.DayDollars
	}
	if (budget.SessionDollars > 0 || budget.DayDollars > 0) && !ledger.DefaultPrices().Priced(meta.Model, s.now()) {
		if budget.SessionDollars > 0 {
			return unpricedModel(meta.Model, breaker.CapSessionDollars, budget.SessionDollars)
		}
		return unpricedModel(meta.Model, breaker.CapDayDollars, budget.DayDollars)
	}
	if asked == admitSwitch {
		return nil
	}
	if err := overBudget(scopeSession, use.whole, budget.SessionTokens, budget.SessionDollars); err != nil {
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
	// A firing is what a person agreed to spend on it, and no more, whoever is calling.
	// Each firing's tree is its own or was there first, so its top is enough to find it.
	if f := s.sched.firingOf(root.ID); f != nil {
		used := use.whole.since(f.before)
		var text string
		switch {
		case used.Uncounted > 0:
			text = fmt.Sprintf("this firing made %d model calls that reported no tokens, so schedule %s's limits can't be kept to", used.Uncounted, f.id)
		case used.Tokens >= f.limits.FiringTokens:
			text = fmt.Sprintf("this firing has spent the %d tokens schedule %s may spend on one", f.limits.FiringTokens, f.id)
		case f.spent.Tokens+used.Tokens >= f.limits.TotalTokens:
			text = fmt.Sprintf("schedule %s has spent the %d tokens it may spend in all", f.id, f.limits.TotalTokens)
		}
		if text != "" {
			s.sched.overLimit(f, text)
			return &loop.LimitError{Limit: loop.LimitBudget, Text: text}
		}
	}
	if asked == admitCall && meta.Parent == nil {
		return nil
	}
	if use.spent >= limits.MaxTokens {
		return &loop.LimitError{Limit: "tokens", Text: fmt.Sprintf("this session tree has spent its budget of %d tokens: finish with what you have", limits.MaxTokens)}
	}
	if !use.oldest.IsZero() && time.Since(use.oldest) >= limits.MaxWall {
		return &loop.LimitError{Limit: "time", Text: fmt.Sprintf("nested sessions in this tree have been running for over %s: finish with what you have", limits.MaxWall)}
	}
	if asked == admitSpawn && use.tasks() >= limits.MaxTasks {
		return &loop.LimitError{Limit: "tasks", Text: use.full() + ": wait for one to finish, or do this work yourself"}
	}
	working := use.running - use.asking
	if meta.Parent == nil {
		working++
	}
	if asked == admitEvent && working > limits.MaxTasks {
		return &loop.LimitError{Limit: "tasks", Text: fmt.Sprintf("this session tree has %d child sessions running, the most it can", use.running-use.asking)}
	}
	return nil
}

// treeUse is how much of its limits a tree is using.
type treeUse struct {
	spent   int64     // what counts against the tree's limits
	whole   spending  // all the tree has ever spent, for its budget
	oldest  time.Time // when the oldest session still running below the top was started
	running int       // how many sessions are running below the top
	asking  int       // how many of those are stopped on a question
	// commands is how many commands are in the background of the tree's sessions. It is
	// what their tables hold now, not what their logs say: a command that has ended is
	// out of its table, and no table outlives its daemon.
	commands int
}

// tasks is how much of a tree's room for tasks is taken: its children that are working,
// and its commands.
func (u treeUse) tasks() int { return u.running - u.asking + u.commands }

// full says what a tree with no room left for another task has running.
func (u treeUse) full() string {
	return fmt.Sprintf("this session tree has %d child sessions and %d background commands running, the most it can", u.running-u.asking, u.commands)
}

// treeUse adds up a tree from its logs, which is why a restart costs a tree none of
// what it has spent, and why a detached child goes on counting.
func (s *Server) treeUse(ctx context.Context, root event.SessionID) (treeUse, error) {
	var use treeUse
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
			return treeUse{}, err
		}
		f := sum.fold
		for _, day := range f.days {
			use.whole.add(day)
		}
		s.mu.Lock()
		table := s.tasks[id]
		s.mu.Unlock()
		if table != nil {
			use.commands += table.Running()
		}
		use.commands += s.sched.checksIn(id)
		switch {
		case id != root:
			use.spent += f.spent
			s.mu.Lock()
			running := s.running[id]
			c := s.children[id]
			// Stopped on its parent's answer, or on a person's: the log has what a
			// person hasn't answered, wherever it was asked from.
			asking := c != nil && c.asking || len(f.pending) > 0
			s.mu.Unlock()
			if !running {
				break
			}
			use.running++
			if asking {
				use.asking++
			}
			if at := time.UnixMilli(sum.meta.CreatedAtMs); use.oldest.IsZero() || at.Before(use.oldest) {
				use.oldest = at
			}
		case f.spentAt != nil:
			use.spent += f.spent - *f.spentAt
		}
		for _, c := range f.children {
			queue = append(queue, c.id)
		}
	}
	return use, nil
}

// Admit implements loop.Nest.
func (n *nest) Admit(ctx context.Context) error {
	meta, err := n.s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return err
	}
	// A model a person chose since is the one the call is on, and the budget's.
	if sum, err := n.s.sums.latest(ctx, n.id); err == nil {
		meta.Model = sum.fold.model(meta)
	}
	if err := n.s.inherit(ctx, meta); err != nil {
		return err
	}
	err = n.s.admit(ctx, meta, admitCall)
	n.s.breakerSaw(ctx, meta, err)
	return err
}

// breakerSaw keeps a native tree's trip where the CLI finds it, under its top
// session. A budget's no is a trip; the next yes after one is a person having
// cleared it, which goes on the log of the session it lets go on.
func (s *Server) breakerSaw(ctx context.Context, meta event.SessionMeta, err error) {
	store := s.cfg.Breakers
	if store == nil || ctx.Err() != nil {
		return
	}
	root := string(s.treeOf(ctx, meta))
	var limit *loop.LimitError
	if errors.As(err, &limit) && limit.Breaker != nil {
		if cur, _ := store.Tripped(root); cur != nil && cur.Cap == limit.Breaker.Cap {
			return
		}
		b := limit.Breaker
		t := breaker.Trip{Session: root, Kind: breaker.KindNative, Cap: b.Cap, Unit: b.Unit, Limit: b.Limit, Value: b.Value,
			Text: limit.Text, At: s.now(), PID: os.Getpid()}
		if werr := store.Trip(t); werr != nil {
			s.logf("session %s: record its trip: %v", meta.ID, werr)
		}
		return
	}
	if err != nil {
		return
	}
	trip, terr := store.Tripped(root)
	if terr != nil || trip == nil {
		return
	}
	if werr := store.Untrip(root); werr != nil {
		s.logf("session %s: lift its trip: %v", meta.ID, werr)
		return
	}
	clears, _ := store.Clearances(root)
	notice := event.Notice{Level: "info", Code: event.NoticeBreakerCleared,
		Text:    fmt.Sprintf("%s has room again: raised in omni.conf, or a new day", trip.Cap),
		Breaker: &event.Breaker{Cap: trip.Cap, Unit: trip.Unit, Limit: trip.Limit, Value: trip.Value}}
	for i := len(clears) - 1; i >= 0; i-- {
		if clears[i].Cap == trip.Cap {
			notice = clears[i].Notice(*trip)
			break
		}
	}
	l, err := s.hub.use(ctx, meta.ID)
	if err != nil {
		s.logf("session %s: log its cleared trip: %v", meta.ID, err)
		return
	}
	defer s.hub.done(l)
	item := event.Item{ID: itemIDFor("breaker-cleared\x00" + root + "\x00" + trip.At.String()), Body: notice}
	if _, err := l.w.once(ctx, item, guardNone); err != nil {
		s.logf("session %s: log its cleared trip: %v", meta.ID, err)
	}
}

// Charged implements loop.Charger: a native call's spending goes in the day ledger,
// for wrapped agents' proxies to count.
func (n *nest) Charged(ctx context.Context, u event.Usage) {
	day := n.s.cfg.Spend
	if day == nil {
		return
	}
	now := n.s.now()
	spend := usageSpend(u, now)
	if spend == (spending{}) {
		return
	}
	peer := ""
	if meta, err := n.s.cfg.Sessions.Get(ctx, n.id); err == nil && meta.Wake != nil {
		peer = meta.Wake.PeerKey
	}
	if err := day.Add(breaker.Entry{At: now, Session: string(n.id), Peer: peer, Kind: breaker.KindNative, Spend: ledger.Spend(spend)}); err != nil {
		n.s.logf("session %s: add a call to the day's spending: %v", n.id, err)
	}
}

// Parked implements loop.Nest. The parent hears it once per request, in omni's words: a
// request's title can hold what a tainted child wrote, and this tells a person, not a
// model, so it says only where to answer. What it can't say is in the daemon's log.
func (n *nest) Parked(ctx context.Context, approval event.ApprovalID) error {
	s := n.s
	meta, err := s.cfg.Sessions.Get(ctx, n.id)
	if err != nil || meta.Parent == nil {
		return err
	}
	l, err := s.hub.use(ctx, meta.Parent.Session)
	if err != nil {
		s.logf("session %s: tell its parent it waits for a person: %v", n.id, err)
		return nil
	}
	defer s.hub.done(l)
	text := fmt.Sprintf("child session %s is waiting for a person to answer approval %s, and does nothing until someone does: "+
		"omni approve --session %s, from a terminal of your own. If nobody answers before its tree runs out of time, the request ends and the call doesn't happen",
		n.id, approval, n.id)
	item := event.Item{ID: itemIDFor("parked\x00" + string(n.id) + "\x00" + string(approval)), Body: event.Notice{Level: "warn", Code: noticeChildParked, Text: text}}
	if _, err := l.w.once(ctx, item, guardNone); err != nil {
		s.logf("session %s: tell its parent it waits for a person: %v", n.id, err)
	}
	return nil
}

// AdmitEvent implements loop.Nest.
func (n *nest) AdmitEvent(ctx context.Context) error {
	meta, err := n.s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return err
	}
	return n.s.admit(ctx, meta, admitEvent)
}

// AdmitCommand implements loop.Nest. It takes the same turn a spawn does, so that a
// tree's tasks can't all pass the limit at once, whichever kind they are.
func (n *nest) AdmitCommand(ctx context.Context) (func(), error) {
	meta, err := n.s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return nil, err
	}
	done, err := n.s.oneSpawn(ctx, n.s.treeOf(ctx, meta))
	if err != nil {
		return nil, err
	}
	if err := n.s.admit(ctx, meta, admitCommand); err != nil {
		done()
		return nil, err
	}
	return done, nil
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
	if slices.Contains(l.w.view().taintedBy, event.TaintPeer) {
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
			return taintFrom(ctx, l, event.TaintPeer, event.TaintViaParent, taintInheritedReason, taintInheritedSource)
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

// Spawn implements loop.Nest.
func (n *nest) Spawn(ctx context.Context, req loop.Spawn) (event.Result, error) {
	id, c, err := n.start(ctx, req)
	if err != nil {
		return event.Result{}, err
	}
	if c.background {
		return event.Result{SessionID: id, ToolCallID: req.Call, Status: event.ResultStatus(event.ChildRunning)}, nil
	}
	return n.s.await(ctx, id, c)
}

// oneSpawn holds a tree's spawns and background commands to one at a time from admit
// until the task is running, so that a tree's sessions can't all pass its limit at once.
func (s *Server) oneSpawn(ctx context.Context, tree event.SessionID) (func(), error) {
	return s.spawns.acquire(ctx, string(tree))
}

// start makes a child and sets it going. The order is what makes a crash safe. The
// child exists before its parent names it, but with nothing to do. Its parent names it,
// durably, before it is given anything to do, so there is never a running child that a
// cancel can't find. That link is refused once the parent has been cancelled, in one
// step with the cancel, which is what closes the gap between a cancel reading the
// session's children and a new one appearing.
func (n *nest) start(ctx context.Context, req loop.Spawn) (event.SessionID, *childRun, error) {
	s := n.s
	parent, err := s.cfg.Sessions.Get(ctx, n.id)
	if err != nil {
		return "", nil, err
	}
	done, err := s.oneSpawn(ctx, s.treeOf(ctx, parent))
	if err != nil {
		return "", nil, err
	}
	defer done()
	if err := s.admit(ctx, parent, admitSpawn); err != nil {
		return "", nil, err
	}
	pl, err := s.hub.use(ctx, n.id)
	if err != nil {
		return "", nil, err
	}
	defer s.hub.done(pl)
	// A wrapped parent's log is its launch process's to write, and what it is can't be
	// carried on by a native model or given a checkout of omni's: its child starts
	// fresh, where it already works, and is no browser of its own (see bridgespawn.go).
	if parent.Kind != nativeKind && (req.Fork || req.Worktree || req.Browser) {
		return "", nil, errors.New("a wrapped session's child starts fresh in its parent's folders: it can't be a fork, a worktree or a browser")
	}
	// A child needs the parent's grants and how far its mail has come, which the
	// parent's fold has. A fork copies its parent's history as well: a page at a
	// time, once it knows where its copy stops.
	var grants []event.Entry
	var hop int64
	pl.w.look(func(f *fold) { grants, hop = slices.Clone(f.grants), f.hop.hop })
	var cut *loop.ForkCut
	if req.Fork {
		cut = loop.NewForkCut(req.Call)
		err := eachEntry(ctx, pl.w, 1, func(e event.Entry) error {
			if cut.Add(e) {
				return errFound
			}
			return nil
		})
		if err != nil && !errors.Is(err, errFound) {
			return "", nil, err
		}
	}

	id := childID(n.id, req.Call)
	c := &childRun{done: make(chan event.Result, 1), asked: make(chan struct{}, 1), parent: n.id, call: req.Call, waiting: true, background: req.Wake != ""}
	meta := event.SessionMeta{
		ID:        id,
		Kind:      nativeKind,
		Parent:    &event.ParentRef{Session: n.id, ToolCallID: req.Call, Wake: req.Wake, Schedule: s.sched.scheduleOf(ctx, parent)},
		ProjectID: parent.ProjectID,
		Folders:   project.WithGrants(parent.Folders, grants),
		Inherited: project.Inherit(parent, grants),
		Name:      event.Excerpt(req.Task, titleLength),
		Model:     req.Model,
	}
	if req.Fork {
		meta.ForkOf = n.id
	}
	if req.Browser {
		meta.Role = event.RoleBrowser
	}
	// What is taken from a session in a wake fork is taken from everything it starts,
	// and a browser child is the one thing it can't ask for.
	if parent.Role == event.RoleWake {
		if req.Browser {
			return "", nil, errors.New("a session started by a wake has no browser, so it can't start a browser child")
		}
		meta.Role = event.RoleWake
	}
	s.sandboxMode(&meta)
	ignored := ""
	if req.Worktree {
		// Never the shared workspace instead: a caller that asked for isolation has
		// to be able to rely on having it, or know that it doesn't.
		pw, err := localWriter(ctx, pl.w)
		if err != nil {
			return "", nil, err
		}
		wt, err := s.cfg.Native.Worktree(ctx, s.nativeSession(ctx, parent, pw), id)
		if err != nil {
			return "", nil, fmt.Errorf("the child was not started: its worktree could not be made: %w", err)
		}
		meta.Folders, ignored = wt.Folders, wt.Ignored
		c.artifacts = []string{"worktree:" + wt.Path, "branch:" + wt.Branch}
	}

	log, lease, err := s.cfg.Sessions.Create(ctx, meta)
	if err != nil {
		return "", nil, err
	}
	s.startedExternal(meta)
	l, err := s.hub.adopt(ctx, id, log, lease)
	if err != nil {
		return "", nil, err
	}
	defer s.hub.done(l)

	s.mu.Lock()
	s.children[id] = c
	s.mu.Unlock()
	link := event.Item{ID: linkItem(req.Call), Body: event.ChildSession{SessionID: id, ToolCallID: req.Call, State: event.ChildRunning, Artifacts: c.artifacts}}
	if _, err := pl.w.once(ctx, link, guardOpen); err != nil {
		s.mu.Lock()
		delete(s.children, id)
		s.mu.Unlock()
		_, _ = l.w.once(s.runs, noticeItem("unlinked", noticeCancelled, "its parent ended before it could start"), guardNone)
		return "", nil, err
	}
	if err := s.startChild(ctx, l, pl.w, meta, req, cut, hop, ignored); err != nil {
		s.childEnded(l, meta, err)
		return "", nil, err
	}
	if c.background {
		s.mu.Lock()
		c.released, c.waiting = true, false
		s.mu.Unlock()
	}
	s.drive(l)
	return id, c, nil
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
	if !c.released || c.detached || c.background {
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
		if c.parent == n.id && c.released && !c.detached && !c.background {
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
func (s *Server) startChild(ctx context.Context, l *live, parent sessionWriter, meta event.SessionMeta, req loop.Spawn, cut *loop.ForkCut, hop int64, ignored string) error {
	w, err := localWriter(ctx, l.w)
	if err != nil {
		return err
	}
	task := req.Task
	if req.Fork {
		through := cut.Through()
		text := fmt.Sprintf("forked from %s at seq %d", meta.ForkOf, through)
		if err := copyHistory(ctx, w, parent, through, noticeItem("forked", noticeForked, text)); err != nil {
			return err
		}
		if end, open := cut.Close(); open {
			if _, err := l.w.once(ctx, end, guardNone); err != nil {
				return err
			}
		}
		task = loop.ForkedTask(task)
	}
	// After the copy, whose seqs have to come out the same.
	if r := req.Route; r != nil {
		// What the ledger reads to say what the route saved, and a person to see why
		// this child isn't on its parent's model.
		text := fmt.Sprintf("this child runs on %s instead of %s, by a route on %s", r.To, r.From, r.Receipt.Summary())
		route := &event.Route{Segment: string(r.Segment), From: r.From, To: r.To, Receipt: r.Receipt.ID, Evidence: r.Receipt.Summary()}
		notice := event.Item{ID: "routed", Body: event.Notice{Level: "info", Code: event.NoticeRouted, Text: text, Route: route}}
		if _, err := l.w.once(ctx, notice, guardNone); err != nil {
			return err
		}
	}
	if ignored != "" {
		notice := event.Item{ID: "ignored-rules", Body: event.Notice{Level: "warn", Code: noticeRuleIgnored, Text: ignored}}
		if _, err := l.w.once(ctx, notice, guardNone); err != nil {
			return err
		}
	}
	// Whatever tainted the parent can be what's asking for this child, so a fresh one
	// doesn't get to start clean. A fork has the parent's own marks already, by copying
	// them, and gets this one as well: its task is a tainted model's words, a peer's.
	// Every way in is logged, so a browser child of a tainted parent has both marks.
	if parent.view().tainted {
		if err := taintFrom(ctx, l, event.TaintPeer, event.TaintViaParent, taintInheritedReason, taintInheritedSource); err != nil {
			return err
		}
	}
	// A browser child reads pages, so what it sends back is read as a page would be,
	// from the first word: its result taints its parent whatever it turns out to have
	// seen. No result is exempt, not even one of fields the parent set in advance.
	if meta.Role == event.RoleBrowser {
		if err := taintFrom(ctx, l, event.TaintPage, event.TaintViaBrowser, taintBrowserReason, taintBrowserSource); err != nil {
			return err
		}
	}
	if err := s.prepare(ctx, l); err != nil {
		return err
	}
	input := event.Item{ID: "task", Body: event.UserMessage{
		Hop:     hop,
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
		out[i] = withoutGrant(e)
	}
	return out
}

// withoutGrant is withoutGrants of one entry.
func withoutGrant(e event.Entry) event.Entry {
	switch e.Item.Body.(type) {
	case event.FolderGrant, event.NetworkGrant, event.GitWriteGrant:
		e.Item.Body = event.Notice{Level: "info", Code: noticeGrantLeft, Text: "a grant made to the session this was forked from"}
	}
	return e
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
	if meta.Wake != nil {
		s.wakeEnded(l, meta, why)
	}
	if meta.Parent != nil {
		s.childEnded(l, meta, why)
	}
	s.detach(l, meta)
}

// childEnded writes a child's result: on its own log, then on its parent's, and then
// hands it to whatever is waiting, so a parent never hears of a result that a crash
// could lose. A session gets one result, for the task it was started with: anything it
// is asked afterwards isn't the parent's to hear about here. The link on the parent's
// log changes last: until it has, a restart finishes the job. See resumeChild.
func (s *Server) childEnded(l *live, meta event.SessionMeta, why error) {
	w, err := localWriter(s.runs, l.w)
	if err != nil {
		s.logf("session %s: %v", l.id, err)
		return
	}
	// The fold has read the log already: its result item, if any, and how it ended.
	var resulted bool
	var res event.Result
	w.look(func(f *fold) { resulted, res = f.resulted, f.ending.Result(why) })
	// Its children's results are on this log as well, under IDs of their own.
	if resulted {
		return
	}
	c := s.rejoin(s.runs, meta)
	res.SessionID, res.ToolCallID = meta.ID, meta.Parent.ToolCallID
	if c != nil {
		res.Artifacts = c.artifacts
	}
	if _, err := w.once(s.runs, event.Item{ID: resultItem, Body: res}, guardNone); err != nil {
		s.logf("session %s: write its result: %v", l.id, err)
	}
	s.report(w, meta, res, c)
}

// report passes a child's result on, from its log to its parent's. It can be repeated.
func (s *Server) report(w *writer, meta event.SessionMeta, res event.Result, c *childRun) {
	id := meta.ID
	s.mu.Lock()
	delete(s.children, id)
	unheard := c != nil && c.released && !c.waiting && !c.detached
	s.mu.Unlock()

	tainted := w.view().tainted
	if err := s.deliver(meta, res, tainted); err != nil {
		s.logf("session %s: deliver its result to %s: %v", id, meta.Parent.Session, err)
		if tainted {
			// A parent can't be marked for this, so a call waiting on it can't have it.
			res = event.Result{SessionID: res.SessionID, ToolCallID: res.ToolCallID, Status: event.ResultFailed,
				Summary: "the child session finished, but its result could not be passed on safely"}
		}
	}
	if unheard {
		if err := s.postResult(id, res); err != nil {
			s.logf("session %s: post its result to %s: %v", id, meta.Parent.Session, err)
		}
	}
	if err := s.reported(meta, res); err != nil {
		s.logf("session %s: mark its result as passed on to %s: %v", id, meta.Parent.Session, err)
	}
	if c != nil {
		c.done <- res
	}
}

// rejoin is a child's run as its parent's log has it, for a child that a restart took
// off the list. Nothing of the parent's is waiting for it after that, whatever spawn
// asked for: the call that was has been reported as unknown.
func (s *Server) rejoin(ctx context.Context, meta event.SessionMeta) *childRun {
	s.mu.Lock()
	c := s.children[meta.ID]
	s.mu.Unlock()
	if c != nil {
		return c
	}
	entries, err := s.cfg.Sessions.Peek(ctx, meta.Parent.Session, 0)
	if err != nil {
		s.logf("session %s: read its parent's log: %v", meta.ID, err)
		return nil
	}
	found := false
	c = &childRun{done: make(chan event.Result, 1), asked: make(chan struct{}, 1), parent: meta.Parent.Session, call: meta.Parent.ToolCallID, background: true, released: true}
	for _, e := range entries {
		if b, ok := e.Item.Body.(event.ChildSession); ok && b.SessionID == meta.ID {
			found = true
			c.detached = b.State == event.ChildDetached
			if len(b.Artifacts) > 0 {
				c.artifacts = b.Artifacts
			}
		}
	}
	if !found {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if have := s.children[meta.ID]; have != nil {
		return have
	}
	s.children[meta.ID] = c
	return c
}

// resumeChild picks up a child that a daemon stopped before its parent had its result.
// Its turn stays the one on its log, as a run resumes that, and a child that had nothing
// left to do gets its result that way too. One that got as far as a result only has to
// pass it on, and all of that is safe to repeat.
func (s *Server) resumeChild(meta event.SessionMeta) error {
	sum, err := s.sums.latest(s.runs, meta.Parent.Session)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	i := slices.IndexFunc(sum.fold.children, func(c childRef) bool { return c.id == meta.ID })
	if i < 0 || !childLive(sum.fold.children[i].state) {
		return nil
	}
	l, err := s.hub.use(s.runs, meta.ID)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	_, w := s.nativeWriter(s.runs, l)
	if w == nil {
		return nil
	}
	// A cancel that stopped partway. The same key finishes it, and the run says how it ended.
	if sum.fold.ended {
		if _, err := s.cancelTree(s.runs, meta.ID, "cancel\x00"+string(meta.ID)); err != nil {
			return err
		}
	}
	c := s.rejoin(s.runs, meta)
	var res *event.Result
	w.look(func(f *fold) { res = f.result })
	if res != nil {
		s.report(w, meta, *res, c)
		return nil
	}
	s.drive(l)
	return nil
}

// deliver puts a result on the parent's log, as a typed item, whatever became of the
// parent. One that has ended gets it all the same: its log is where its owner will look.
// It leaves the link as it was, for reported.
// A tainted child's result taints the parent first, like anything else it sends, and
// this is on the way to the spawn call as well as to the inbox.
func (s *Server) deliver(meta event.SessionMeta, res event.Result, tainted bool) error {
	l, err := s.hub.use(s.runs, meta.Parent.Session)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	if tainted {
		if err := taintFrom(s.runs, l, event.TaintPeer, event.TaintViaMessage, taintResultReason, string(meta.ID)); err != nil {
			return err
		}
	}
	item := event.Item{ID: event.ItemID("result:" + string(meta.ID)), Body: res}
	_, err = l.w.once(s.runs, item, guardNone)
	return err
}

// reported says on the parent's log that all there is to do for a child's result is done.
func (s *Server) reported(meta event.SessionMeta, res event.Result) error {
	l, err := s.hub.use(s.runs, meta.Parent.Session)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	return s.setChildState(l.w, meta.Parent.ToolCallID, meta.ID, event.ChildState(res.Status))
}

// setChildState moves a child's link along, on whichever process writes its parent.
func (s *Server) setChildState(w sessionWriter, call event.ToolCallID, child event.SessionID, state event.ChildState) error {
	body := event.ChildSession{SessionID: child, ToolCallID: call, State: state}
	_, err := w.once(s.runs, event.Item{ID: linkItem(call), Body: body}, guardUpdate)
	return err
}

// eachEntry calls fn on a session's entries from seq from on, oldest first, from
// whichever process writes it. It holds a page of the log at a time, not all of it.
func eachEntry(ctx context.Context, w sessionWriter, from uint64, fn func(event.Entry) error) error {
	if r, ok := w.(*remote); ok {
		return r.each(ctx, from, fn)
	}
	lw, err := localWriter(ctx, w)
	if err != nil {
		return err
	}
	// A page at a time, as loop.Stream reads. (Not that call: a call named Stream
	// outside the loop's send is taken for one to a model.)
	for from = max(from, 1); ; {
		page, err := lw.Read(ctx, from, logPage)
		if err != nil || len(page) == 0 {
			return err
		}
		for _, e := range page {
			if err := fn(e); err != nil {
				return err
			}
			from = e.Seq + 1
		}
	}
}

// logPage is how many entries eachEntry holds at once.
const logPage = 256

// errFound stops reading a log once what was looked for is found.
var errFound = errors.New("api: found")

// entryWithID is the first entry of a session's log under id. A session this daemon
// writes finds a client's item by the writer's index of them, and reads that one
// entry; anything else is looked for a page at a time.
func entryWithID(ctx context.Context, w sessionWriter, id event.ItemID) (event.Entry, bool, error) {
	if lw, err := localWriter(ctx, w); err == nil {
		if seq, ok := lw.seqOf(id); ok {
			entries, err := lw.Read(ctx, seq, 1)
			if err != nil {
				return event.Entry{}, false, err
			}
			if len(entries) == 1 && entries[0].Seq == seq && entries[0].Item.ID == id {
				return entries[0], true, nil
			}
		}
	}
	var found event.Entry
	err := eachEntry(ctx, w, 1, func(e event.Entry) error {
		if e.Item.ID == id {
			found = e
			return errFound
		}
		return nil
	})
	if errors.Is(err, errFound) {
		return found, true, nil
	}
	return event.Entry{}, false, err
}

// copyHistory copies the first through entries of a source's log into a fork, a
// page at a time, each grant left as a notice in its place (withoutGrants), and
// then done.
func copyHistory(ctx context.Context, to *writer, from sessionWriter, through uint64, done event.Item) error {
	read := func(at uint64, fn func(event.Entry) error) error {
		return eachEntry(ctx, from, at, func(e event.Entry) error { return fn(withoutGrant(e)) })
	}
	return to.copyFrom(ctx, through, read, nil, done)
}

// entriesAfter reads a session's log from seq from on, from whichever process
// writes it. A segment before from is never opened.
func entriesAfter(ctx context.Context, w sessionWriter, from uint64) ([]event.Entry, error) {
	if r, ok := w.(*remote); ok {
		var entries []event.Entry
		err := r.each(ctx, from, func(e event.Entry) error {
			entries = append(entries, e)
			return nil
		})
		return entries, err
	}
	lw, err := localWriter(ctx, w)
	if err != nil {
		return nil, err
	}
	return lw.Read(ctx, from, 0)
}

// ownEntries is what a wake fork has done itself: its log after the notice that
// copied its owner's history in, read from the fold's note of where that is.
func ownEntries(ctx context.Context, w sessionWriter) ([]event.Entry, error) {
	var at uint64
	w.look(func(f *fold) { at = f.forkedAt })
	if at == 0 {
		return nil, nil
	}
	return entriesAfter(ctx, w, at+1)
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
// cancelled session's children are stopped, not left. Nor is a top session's run ending,
// which is only that session being idle: its background children are what will start
// the next one. A child's run is the end of its task, and that does leave them.
func (s *Server) detach(l *live, meta event.SessionMeta) {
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
		first := c != nil && !c.detached && (meta.Parent != nil || !c.background)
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
