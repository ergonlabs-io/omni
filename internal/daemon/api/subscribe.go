package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// node is one session a subscription follows.
type node struct {
	id      event.SessionID
	l       *live // nil if it is followed from its files
	sub     sessionlog.Subscription
	start   uint64 // the seq the entries begin at
	forked  uint64 // entries up to here were copied from another session
	started bool   // guarded by subscription.mu
	last    atomic.Uint64
	// watcher is who follows it, if that is shown: a scoped client.
	watcher *Watcher
}

// subscription is one call to session.subscribe: a session and, with tree, the
// sessions below it. Each session has its own pump in the log and its own
// goroutine here, so nothing orders one session against another, and the only
// order kept across them is the one the protocol promises: a child's entries wait
// for the parent's entry that announces it.
type subscription struct {
	id     string
	s      *Server
	c      *conn
	ctx    context.Context
	cancel context.CancelFunc
	tree   bool
	deltas bool

	// fromGiven and cursors decide where a child starts. See SubscribeParams.
	fromGiven bool
	cursors   map[event.SessionID]uint64

	mu      sync.Mutex
	claimed map[event.SessionID]bool  // sessions met, whether or not they could be followed
	nodes   map[event.SessionID]*node // sessions followed
	armed   bool                      // the snapshot has gone out, so entries may follow
	queued  []*node                   // waiting for that
	lost    []UnfollowedParams        // children to report, waiting for that too
	wg      sync.WaitGroup
	once    sync.Once
}

// add follows a session and whatever is below it, without delivering anything
// yet. states receives each session's snapshot, parents first. A child that can't
// be followed is left out and reported. late says the client can't have seen any of
// this session, so nor can it have seen what's below.
func (sub *subscription) add(id event.SessionID, from *uint64, states *[]SessionState, late bool) (*node, error) {
	if !sub.c.sessionMay(id, grantObserve) {
		return nil, fail(rpcServerError, CodeNotPermitted, "session not shared")
	}
	sub.mu.Lock()
	seen := sub.claimed[id]
	sub.claimed[id] = true
	sub.mu.Unlock()
	if seen {
		// Whoever claimed it starts it. This also ends a loop, should a log ever
		// make a session its own descendant.
		return nil, nil
	}
	meta, err := sub.s.cfg.Sessions.Get(sub.ctx, id)
	if err != nil {
		return nil, err
	}
	if sub.c.scoped() {
		// Recorded beside the registry, never on the session's log: following a
		// session takes no lease and writes nothing a wrapped agent's process owns.
		if err := sub.s.cfg.SharingClients.attach(sub.c.watcher().audit(), id, sub.s.now()); err != nil {
			sub.s.logf("api: %v", err)
			return nil, fail(rpcServerError, CodeNotPermitted, "session not shared")
		}
	}
	var (
		l      *live
		view   *fold
		stream sessionlog.Subscription
		start  uint64
	)
	if meta.Kind == nativeKind {
		l, view, stream, start, err = sub.drivenSession(id, from)
	} else {
		l, view, stream, start, err = sub.wrappedSession(meta, from)
	}
	if err != nil {
		return nil, err
	}
	n := &node{id: id, l: l, sub: stream, start: start, forked: view.forkedAt}
	if sub.c.scoped() {
		n.watcher = sub.c.watcher()
		sub.s.watching.add(id, *n.watcher)
	}
	sub.mu.Lock()
	sub.nodes[id] = n
	sub.mu.Unlock()
	if states != nil {
		var w sessionWriter
		epoch := meta.Epoch
		if l != nil {
			w, epoch = l.w, l.w.epoch()
		}
		alive := sub.s.alive(meta, w)
		if l == nil && !alive {
			view.abandon()
		}
		state := view.state(meta, alive, epoch, dayOf(sub.s.now()))
		state.Session = sub.c.shownSession(sub.s.named(state.Session))
		*states = append(*states, state)
	}
	if sub.tree {
		sub.addChildren(n, view, states, late)
	}
	return n, nil
}

// drivenSession opens a session this daemon runs, which only it writes, so holding
// the lease costs nobody anything.
func (sub *subscription) drivenSession(id event.SessionID, from *uint64) (*live, *fold, sessionlog.Subscription, uint64, error) {
	l, err := sub.s.hub.use(sub.ctx, id)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	view, stream, start, err := l.w.snapshot(sub.ctx, from)
	if err != nil {
		sub.s.hub.done(l)
		return nil, nil, nil, 0, err
	}
	return l, view, stream, start, nil
}

// wrappedSession follows a session whose writer is a launch process. Watching it
// must not get in that process's way, now or when one comes along, so this never
// takes the lease: it goes through the writer if one answers, and otherwise reads the
// files, which show whatever comes to write them. A refusal from the writer stands.
// One that can't be reached is just a writer that isn't answering.
func (sub *subscription) wrappedSession(meta event.SessionMeta, from *uint64) (*live, *fold, sessionlog.Subscription, uint64, error) {
	if l := sub.s.hub.writerLine(sub.ctx, meta.ID); l != nil {
		view, stream, start, err := l.w.snapshot(sub.ctx, from)
		if err == nil {
			return l, view, stream, start, nil
		}
		sub.s.hub.done(l)
		var refused *Error
		if errors.As(err, &refused) {
			return nil, nil, nil, 0, err
		}
		sub.s.logf("api: follow %s through its writer: %v", meta.ID, err)
	}
	view, stream, start, err := watchSession(sub.ctx, sub.s.cfg.Sessions, meta.ID, from)
	return nil, view, stream, start, err
}

// addChildren follows the children a session had when it was snapshotted. A child
// announced before the parent's entries begin goes straight away, as the client
// has seen or skipped the announcement. Any other waits for its announcement to
// come through.
func (sub *subscription) addChildren(parent *node, view *fold, states *[]SessionState, late bool) {
	for _, child := range view.children {
		n, err := sub.add(child.id, sub.childFrom(child.id, late), states, late)
		if err != nil {
			if !sub.c.scoped() {
				sub.unfollowed(child.id, err)
			}
			continue
		}
		if n != nil && child.seq < parent.start {
			sub.start(n)
		}
	}
}

func (sub *subscription) childFrom(id event.SessionID, late bool) *uint64 {
	if seq, ok := sub.cursors[id]; ok {
		return &seq
	}
	if sub.fromGiven || late {
		zero := uint64(0)
		return &zero
	}
	return nil
}

// unfollowed tells the client about a child it won't get entries from. Without this
// a client whose cursor has gone stale would just stop hearing from the child.
func (sub *subscription) unfollowed(id event.SessionID, err error) {
	sub.s.logf("api: follow child %s: %v", id, err)
	wire := sub.c.toWire(err)
	p := UnfollowedParams{SubscriptionID: sub.id, SessionID: id, Code: wire.Data.Code, Message: wire.Message}
	sub.mu.Lock()
	armed := sub.armed
	if !armed {
		sub.lost = append(sub.lost, p)
	}
	sub.mu.Unlock()
	if armed {
		sub.c.notify(NotifyUnfollowed, p)
	}
}

// arm lets entries flow. It runs once the snapshot is on its way, because a client
// has to get that first.
func (sub *subscription) arm() {
	sub.mu.Lock()
	queued, lost := sub.queued, sub.lost
	sub.armed, sub.queued, sub.lost = true, nil, nil
	sub.mu.Unlock()
	for _, p := range lost {
		sub.c.notify(NotifyUnfollowed, p)
	}
	for _, n := range queued {
		sub.start(n)
	}
}

// start delivers a node's entries, or queues it until arm.
func (sub *subscription) start(n *node) {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if !sub.armed {
		sub.queued = append(sub.queued, n)
		return
	}
	if n.started || sub.ctx.Err() != nil {
		return
	}
	n.started = true
	if n.l != nil {
		sub.s.hub.mu.Lock()
		n.l.subs[sub] = struct{}{}
		sub.s.hub.mu.Unlock()
	}
	sub.wg.Add(1)
	go sub.forward(n)
}

func (sub *subscription) forward(n *node) {
	defer sub.wg.Done()
	for e := range n.sub.Entries() {
		if !sub.c.sessionMay(n.id, grantObserve) {
			sub.c.cancel()
			return
		}
		if !sub.c.notifyEntry(sub.id, e) {
			return
		}
		n.last.Store(e.Seq)
		if child, ok := e.Item.Body.(event.ChildSession); ok && sub.tree && e.Seq > n.forked {
			// The entry is queued, so the child's can only go out after it.
			sub.announce(child.SessionID)
		}
	}
	if sub.ctx.Err() != nil {
		return
	}
	// The log cut this reader off or closed. Either way this subscription can't
	// go on, and the client's cursor says where the next one starts.
	sub.s.logf("api: subscription %s on %s ended: %v", sub.id, n.id, n.sub.Err())
	last := n.last.Load()
	if last == 0 && n.start > 0 {
		last = n.start - 1
	}
	sub.c.notify(NotifyGap, GapParams{SubscriptionID: sub.id, SessionID: n.id, LastSeq: last})
	// stop waits for this goroutine, so it can't run on it. The connection still
	// lists the subscription while it runs, so hanging up waits for it too.
	go func() {
		sub.stop()
		sub.c.takeSub(sub.id)
	}()
}

// announce starts a child whose announcement has just gone out. One this
// subscription hasn't met appeared after the snapshot.
func (sub *subscription) announce(id event.SessionID) {
	sub.mu.Lock()
	n := sub.nodes[id]
	sub.mu.Unlock()
	if n != nil {
		sub.start(n)
		return
	}
	n, err := sub.addLate(id)
	if err != nil {
		if !sub.c.scoped() {
			sub.unfollowed(id, err)
		}
		return
	}
	if n != nil {
		sub.start(n)
	}
}

// addLate follows a child announced after the snapshot, and what's below it, from
// the beginning unless a cursor says otherwise, because the client can't have seen
// any of it.
func (sub *subscription) addLate(id event.SessionID) (*node, error) {
	return sub.add(id, sub.childFrom(id, true), nil, true)
}

// stop ends the subscription and lets go of its sessions. It runs once, and
// returns when nothing of it is left.
func (sub *subscription) stop() {
	sub.once.Do(func() {
		sub.cancel()
		sub.wg.Wait()
		for _, n := range sub.nodes {
			if n.watcher != nil {
				sub.s.watching.remove(n.id, *n.watcher)
			}
			if n.l == nil {
				continue
			}
			sub.s.hub.mu.Lock()
			delete(n.l.subs, sub)
			sub.s.hub.mu.Unlock()
			sub.s.hub.done(n.l)
		}
	})
}
