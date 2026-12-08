package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// endCheckWait bounds the look at a session after a notice. The reply comes in
// behind the entries already queued, so it can't be waited for without limit.
const endCheckWait = 2 * time.Second

// follower prints a session's entries. Its only state is a cursor: however a
// subscription ends, the next starts just past the last entry shown, so a gap and
// a lost connection take one path, and nothing is shown twice or skipped.
type follower struct {
	d    *daemonConn
	id   event.SessionID
	out  io.Writer
	json bool
	verb string // the command that is following, for the way back in

	watch func(event.Entry) // sees each entry first, for a command after one thing in it

	from *uint64 // where the next subscription starts; nil skips history
	last uint64  // the last entry shown, or what came before the first

	ready chan struct{} // closed once the first subscription has answered
	once  sync.Once
	head  uint64 // the log's end at that point

	native bool // the daemon runs this session, so it says when a turn is over

	todo      *event.Todo                 // the latest list seen
	tasks     map[event.TaskID]event.Task // what's known of its linked tasks
	kids      map[event.SessionID]bool    // its child sessions, whose approvals it shows
	told      map[event.ApprovalID]bool   // the child approvals already shown
	todoShown string                      // the list as last printed

	ended    bool         // the session has ended; read once run has returned
	stop     atomic.Int64 // leave after this seq; negative means don't
	await    atomic.Bool  // and not before a turn has ended after it
	answered atomic.Int64 // the last notice that a turn was over
	refused  atomic.Bool  // the session said it can't run, and nothing since says otherwise
	wake     chan struct{}
}

func newFollower(d *daemonConn, id event.SessionID, verb string, a followArgs) *follower {
	f := &follower{d: d, id: id, out: a.out, json: a.json, verb: verb, from: a.from,
		ready: make(chan struct{}), wake: make(chan struct{}, 1), tasks: map[event.TaskID]event.Task{},
		kids: map[event.SessionID]bool{}, told: map[event.ApprovalID]bool{}}
	f.stop.Store(-1)
	if a.from != nil && *a.from > 0 {
		f.last = *a.from - 1
	}
	return f
}

// finishAt says to leave once seq has been shown.
func (f *follower) finishAt(seq uint64) {
	f.stop.Store(int64(seq))
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// leaveAfter says to leave once seq has been shown and, for a native session that
// was sent something, once it has answered: its reply is what chat is there for.
func (f *follower) leaveAfter(seq uint64, sent bool) {
	f.await.Store(sent && f.native)
	f.finishAt(seq)
}

func (f *follower) finished() bool {
	stop := f.stop.Load()
	if stop < 0 || f.last < uint64(stop) {
		return false
	}
	return !f.await.Load() || f.answered.Load() > stop
}

// run follows the session until there is nothing left to wait for. A refusal
// from the daemon is returned as it is, and so is ctx ending.
func (f *follower) run(ctx context.Context) error {
	var lostAt time.Time
	for {
		c, err := f.d.reconnect(ctx)
		if err != nil {
			return f.lost(ctx, err)
		}
		var snap api.SubscribeResult
		err = c.Call(ctx, "session.subscribe", api.SubscribeParams{SessionID: f.id, From: f.from}, &snap)
		if err == nil {
			lostAt = time.Time{}
			skipped := f.from == nil
			if skipped {
				f.last = snap.HeadSeq
			}
			f.settle(snap)
			if err := f.catchUp(snap, skipped); err != nil {
				return err
			}
			again, err := f.pump(ctx, c, snap.HeadSeq)
			if !again {
				return err
			}
			next := f.last + 1
			f.from = &next
		} else {
			var refused *api.Error
			if errors.As(err, &refused) || ctx.Err() != nil {
				return err
			}
			if lostAt.IsZero() {
				lostAt = time.Now()
			} else if time.Since(lostAt) > reconnectWait {
				return f.lost(ctx, err)
			}
		}
		f.d.drop(c)
	}
}

func (f *follower) lost(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &failure{code: exitUnavailable, msg: fmt.Sprintf("lost the daemon: %v", err), hints: []string{
		fmt.Sprintf("it didn't come back within %s; the session itself isn't affected", reconnectWait),
		fmt.Sprintf("pick up where this left off: omni %s %s --from %d", f.verb, f.id, f.last+1),
	}}
}

// settle takes in what a subscription's snapshot says.
func (f *follower) settle(snap api.SubscribeResult) {
	if snap.Session.State == api.StateEnded {
		f.ended = true
		f.await.Store(false)
		f.finishAt(snap.HeadSeq)
	}
	f.once.Do(func() {
		f.head, f.native = snap.HeadSeq, snap.Session.Kind == api.NativeKind
		close(f.ready)
	})
}

// catchUp takes in what a snapshot knows of tasks, and shows the list as it stands
// to a client that skipped the history that would have shown it. --json is the log's
// own entries, so it adds nothing.
func (f *follower) catchUp(snap api.SubscribeResult, skipped bool) error {
	for _, t := range snap.Tasks {
		f.tasks[t.TaskID] = t
	}
	for _, k := range snap.Tree {
		f.kids[k.Session.ID] = true
	}
	if !skipped || snap.Todo == nil || f.json {
		return nil
	}
	f.todo = snap.Todo
	return f.showTodo()
}

// showTodo prints the list if that would say anything new: a model can send the same
// list twice, and a linked task can move on with the list otherwise as it was.
func (f *follower) showTodo() error {
	steps := slices.Clone(f.todo.Steps)
	for i, s := range steps {
		if t, ok := f.tasks[s.TaskID]; ok {
			steps[i].Text += " (" + string(t.TaskID) + ": " + string(t.State) + ")"
			steps[i].TaskID = ""
		}
	}
	row := event.Item{Body: event.Todo{Steps: steps}}.Text()
	if row == f.todoShown {
		return nil
	}
	f.todoShown = row
	_, err := fmt.Fprintln(f.out, row)
	return err
}

// approvalPoll is how often a session with children is asked what they are waiting on.
const approvalPoll = time.Second

// showTaskApprovals says, once each, what the session's background children are
// waiting on, so a person typing here hears of it. A child's request is on its own
// log, not this one, and the task it names is the daemon's word: omni tags it. It
// can't be answered from here: omni approve takes it, so a tainted one stays with
// a terminal of the person's own. An error from the daemon only means a look missed.
func (f *follower) showTaskApprovals(ctx context.Context, c *api.Client) error {
	if f.json || len(f.kids) == 0 {
		return nil
	}
	var got api.ListApprovalsResult
	if err := c.Call(ctx, "approval.list", api.ListApprovalsParams{}, &got); err != nil {
		return nil
	}
	for _, p := range got.Approvals {
		r := p.Request
		if r.TaskID == "" || !f.kids[p.SessionID] || f.told[r.ApprovalID] {
			continue
		}
		f.told[r.ApprovalID] = true
		row := event.Item{Body: r}.Text()
		if _, err := fmt.Fprintf(f.out, "task %s: %s\nto answer: omni approve %s\n", cell(string(r.TaskID)), row, cell(string(r.ApprovalID))); err != nil {
			return err
		}
	}
	return nil
}

// pump shows what arrives on one subscription. It returns true if the
// subscription ended and another should take over.
func (f *follower) pump(ctx context.Context, c *api.Client, head uint64) (bool, error) {
	notes := c.Notifications()
	poll := time.NewTicker(approvalPoll)
	defer poll.Stop()
	for !f.finished() {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-f.wake:
		case <-poll.C:
			if err := f.showTaskApprovals(ctx, c); err != nil {
				return false, err
			}
		case n, ok := <-notes:
			if !ok {
				return true, nil
			}
			switch n.Method {
			case api.NotifyEntry:
				if err := f.entry(ctx, c, n.Params, head); err != nil {
					return false, err
				}
			case api.NotifyGap:
				return true, nil
			case api.NotifyRemoteClosed:
				var closed api.RemoteClosedParams
				if json.Unmarshal(n.Params, &closed) == nil && closed.Message != "" {
					errorf("%s", closed.Message)
				}
			}
		}
	}
	return false, nil
}

// entry prints one entry. --json is the daemon's bytes, so a field or a kind this
// build doesn't know comes through whole.
func (f *follower) entry(ctx context.Context, c *api.Client, params json.RawMessage, head uint64) error {
	var p struct {
		Entry json.RawMessage `json:"entry"`
	}
	var seen struct {
		Seq  uint64 `json:"seq"`
		Item struct {
			Kind event.Kind `json:"kind"`
			Code string     `json:"code"`
		} `json:"item"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return f.malformed(err)
	}
	if err := json.Unmarshal(p.Entry, &seen); err != nil {
		return f.malformed(err)
	}
	var err error
	if f.json {
		_, err = fmt.Fprintf(f.out, "%s\n", p.Entry)
	} else {
		var e event.Entry
		if err := json.Unmarshal(p.Entry, &e); err != nil {
			return f.malformed(err)
		}
		if f.watch != nil {
			f.watch(e)
		}
		switch b := e.Item.Body.(type) {
		case event.Todo:
			f.todo = &b
			err = f.showTodo()
		case event.ChildSession:
			f.kids[b.SessionID] = true
			_, err = fmt.Fprintln(f.out, e.Item.Text())
		case event.Task:
			f.tasks[b.TaskID] = b
			if _, err = fmt.Fprintln(f.out, e.Item.Text()); err == nil && f.todo != nil {
				err = f.showTodo()
			}
		default:
			_, err = fmt.Fprintln(f.out, e.Item.Text())
		}
	}
	if err != nil {
		return err
	}
	f.last = seen.Seq
	// The snapshot covers everything up to head, so only a later notice can be
	// news. Which notices end a session is the daemon's to say, not the client's.
	if seen.Item.Kind == event.KindNotice && seen.Seq > head {
		if api.TurnOver(seen.Item.Code) {
			f.refused.Store(api.CannotRun(seen.Item.Code))
			f.answered.Store(int64(seen.Seq))
		}
		f.checkEnded(ctx, c)
	}
	return nil
}

func (f *follower) malformed(err error) error {
	return &failure{code: exitSoftware, msg: fmt.Sprintf("session %s, after entry %d: malformed entry: %v", f.id, f.last, err),
		hints: []string{"omni attach --json shows it as the daemon sent it"}}
}

// checkEnded asks the daemon whether the session is over. Not finding out only
// means following on.
func (f *follower) checkEnded(ctx context.Context, c *api.Client) {
	ctx, cancel := context.WithTimeout(ctx, endCheckWait)
	defer cancel()
	var got api.SessionResult
	if c.Call(ctx, "session.get", api.SessionRef{SessionID: f.id}, &got) == nil && got.Session.State == api.StateEnded {
		f.ended = true
		f.await.Store(false)
		f.finishAt(got.Session.LastSeq)
	}
}

// followArgs is the command line attach and chat share.
type followArgs struct {
	session string
	from    *uint64 // nil skips history
	json    bool
	out     io.Writer
	create  bool   // start a native session rather than name one
	model   string // what to start it with
	attach  []string
	files   []event.Part // attach, uploaded
	// readOnly says attach to a task sends it nothing.
	readOnly bool
}

// parseFollow reads the arguments of attach or chat. A nil result means it has
// dealt with them, and the command should return the code.
func parseFollow(verb, help string, args []string) (*followArgs, int) {
	zero := uint64(0)
	a := &followArgs{from: &zero, out: os.Stdout}
	tail, from := false, false
	setFrom := func(v string) bool {
		seq, err := strconv.ParseUint(v, 10, 64)
		a.from, from = &seq, true
		return err == nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(os.Stdout, help)
			return nil, exitOK
		case arg == "--json":
			a.json = true
		case verb == "attach" && arg == "--read-only":
			a.readOnly = true
		case verb == "chat" && arg == "--new":
			a.create = true
		case verb == "chat" && arg == "--model":
			i++
			if i == len(args) {
				return nil, usageErr(help, "flag --model requires a value")
			}
			a.model = args[i]
		case verb == "chat" && strings.HasPrefix(arg, "--model="):
			a.model = strings.TrimPrefix(arg, "--model=")
		case verb == "chat" && arg == "--attach":
			i++
			if i == len(args) {
				return nil, usageErr(help, "flag --attach requires a file")
			}
			a.attach = append(a.attach, args[i])
		case verb == "chat" && strings.HasPrefix(arg, "--attach="):
			a.attach = append(a.attach, strings.TrimPrefix(arg, "--attach="))
		case arg == "--tail":
			tail = true
		case arg == "--from":
			i++
			if i == len(args) {
				return nil, usageErr(help, "flag --from requires a value")
			}
			if !setFrom(args[i]) {
				return nil, usageErr(help, "--from needs an entry's seq, not %q", args[i])
			}
		case strings.HasPrefix(arg, "--from="):
			if v := strings.TrimPrefix(arg, "--from="); !setFrom(v) {
				return nil, usageErr(help, "--from needs an entry's seq, not %q", v)
			}
		case strings.HasPrefix(arg, "-"):
			return nil, usageErr(help, "unknown %s argument %q", verb, arg)
		case a.session != "":
			return nil, usageErr(help, "%s takes one session, and got %q and %q", verb, a.session, arg)
		default:
			a.session = arg
		}
	}
	switch {
	case a.create && a.session != "":
		return nil, usageErr(help, "--new starts a session, and got %q too", a.session)
	case a.create && (tail || from):
		return nil, usageErr(help, "a new session has no history to start from")
	case a.model != "" && !a.create:
		return nil, usageErr(help, "--model goes with --new: an existing session keeps its model")
	case a.create:
		return a, exitOK
	case a.session == "" && verb == "chat":
		return nil, usageErr(help, "chat requires a session, or --new to start one")
	case a.session == "":
		return nil, usageErr(help, "%s requires a session", verb)
	}
	if tail && from {
		return nil, usageErr(help, "--tail and --from each say where to start; give one")
	}
	if tail {
		a.from = nil
	}
	return a, exitOK
}

// busyHint explains the one refusal a follower can do something about.
func busyHint(err error) error {
	var refused *api.Error
	if errors.As(err, &refused) && refused.Data.Code == api.CodeSessionBusy {
		return &failure{code: exitUnavailable, msg: refused.Message, hints: []string{
			"another process has this session, and the daemon can't reach it",
			"run this again once the agent has exited",
		}}
	}
	return err
}

// startFollowing connects and works out which session is meant.
func startFollowing(ctx context.Context, verb string, a *followArgs) (*daemonConn, *follower, error) {
	d, err := connectFor(ctx, &a.session)
	if err != nil {
		return nil, nil, err
	}
	// Files go first, so that one the daemon refuses leaves no session behind.
	var id event.SessionID
	if a.create {
		if a.files, err = uploadFiles(ctx, d, "", a.model, a.attach); err == nil {
			id, err = newSession(ctx, d, a.model)
		}
	} else if id, err = resolveSession(ctx, d, a.session); err == nil {
		a.files, err = uploadFiles(ctx, d, id, "", a.attach)
	}
	if err != nil {
		d.close()
		return nil, nil, err
	}
	return d, newFollower(d, id, verb, *a), nil
}

// newSession starts a native session here. Its ID goes to stderr, as stdout is the
// session, and it is how to get back to it.
func newSession(ctx context.Context, d *daemonConn, model string) (event.SessionID, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", &failure{code: exitSoftware, msg: fmt.Sprintf("can't tell where this is: %v", err)}
	}
	var got api.SessionResult
	err = d.call(ctx, "session.create", api.CreateSessionParams{ClientMsgID: rand.Text(), Path: dir, Model: model}, &got)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(os.Stderr, "session %s, model %s\n", cell(string(got.Session.ID)), cell(got.Session.Model))
	return got.Session.ID, nil
}

// leave turns how a command ended into an exit code. A cancelled context is the
// user leaving, which isn't a failure.
func leave(err error) int {
	if err == nil || errors.Is(err, context.Canceled) {
		return exitOK
	}
	return report(err)
}
