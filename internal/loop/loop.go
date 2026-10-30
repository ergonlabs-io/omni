// Package loop runs a native session: it turns input on the log into model calls
// and tool calls, and writes down everything that happens.
//
// The log decides. A Session keeps nothing it couldn't read back, which is why a
// crash costs nothing but the call in flight, and why input needs no queue: a
// message is on the log the moment it is accepted, and the next request picks it
// up. It only has to enter at a step boundary, which is what a response's slot is
// for. See step.
//
// A tool call goes through three places, in order. It is on the log, durably,
// before it runs. It runs. Its outcome is on the log before the next request. A
// call that got no further than the first is never run again: on resume it is
// reported as unknown, to the model and the user, and the model decides.
package loop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
)

// Notice codes. Commands are notices, so the log says what was asked and when,
// and turns are notices, so what a session is doing is a fold of its log.
const (
	NoticeInterrupt = "session_interrupt"
	NoticeCancelled = "session_cancelled"
	NoticeResumed   = "session_resumed"
	NoticeForked    = "session_forked"

	NoticeTurnStarted     = "turn_started"
	NoticeTurnCompleted   = "turn_completed"
	NoticeTurnInterrupted = "turn_interrupted"
	NoticeTurnFailed      = "turn_failed"

	NoticeRetry          = "model_retry"
	NoticeOutcomeUnknown = "tool_outcome_unknown"
	NoticeStopped        = "response_stopped"     // it ended early, and the turn with it
	NoticeInstructions   = "project_instructions" // something is wrong with them
)

// Limits are a session's bounds. A zero field takes its default.
type Limits struct {
	MaxTokens   int           // a response's size
	MaxSteps    int           // model calls in one turn
	MaxAttempts int           // tries at one model call
	Backoff     time.Duration // the wait before the first retry; it doubles
	MaxBackoff  time.Duration // the longest wait
	RetryBudget time.Duration // all the waiting one model call may do
	Grace       time.Duration // how long an interrupted tool has to stop
	IdleTimeout time.Duration // how long a session with nothing to do stays open
}

func (l Limits) withDefaults() Limits {
	set := func(v *time.Duration, d time.Duration) {
		if *v == 0 {
			*v = d
		}
	}
	if l.MaxTokens == 0 {
		l.MaxTokens = 16000
	}
	if l.MaxSteps == 0 {
		l.MaxSteps = 200
	}
	if l.MaxAttempts == 0 {
		l.MaxAttempts = 5
	}
	set(&l.Backoff, 500*time.Millisecond)
	set(&l.MaxBackoff, 30*time.Second)
	set(&l.RetryBudget, 5*time.Minute)
	// A command gets five seconds from SIGTERM to SIGKILL, and one to drain. A
	// tool that has run out of this has been given all of that.
	set(&l.Grace, 7*time.Second)
	set(&l.IdleTimeout, 10*time.Minute)
	return l
}

// Log is what a session needs of its log. Whatever owns the log serves it, so the
// session's items pass through the same writer as everyone else's.
type Log interface {
	project.Log
	Subscribe(ctx context.Context, from uint64) (sessionlog.Subscription, error)
}

// RequestStore keeps the bodies a model_call refers to.
type RequestStore interface {
	PutRequest(thread event.ThreadID, body []byte) (event.BlobRef, error)
	// Sync makes a body durable, which has to happen before anything naming it is
	// logged.
	Sync(ref event.BlobRef) error
}

// Config is what a Session is built from.
type Config struct {
	Meta     event.SessionMeta
	Log      Log
	Lease    sessionlog.Lease
	Provider provider.Provider
	Requests RequestStore
	// OutputDir keeps the full output of commands too long for their result. It
	// has to be somewhere the sandbox lets read reach.
	OutputDir string
	// Sandbox confines the session's tools, and is required: without one they
	// refuse to run.
	Sandbox tools.Sandbox
	// Gate answers a tool's approval requests. A session without one has nobody
	// to ask, so anything that needs asking doesn't happen.
	Gate tools.Gate
	// Deltas receives previews of output still being produced. It must not block.
	Deltas func(event.Delta)
	Limits Limits
	// Now replaces the clock, for what reaches the model.
	Now func() time.Time
}

// Session runs one session. It is good for one Run.
type Session struct {
	cfg       Config
	lim       Limits
	workspace string
	model     string
	family    string
	tools     map[string]tools.Tool
	extra     []tools.Tool // added to the set, for tests
	ledger    *edit.Ledger
	procs     *tools.Processes
	counts    map[event.ToolCallID]int // how often each call ID has been used

	logCtx context.Context // what log writes run under, which an interrupt doesn't end
	stop   context.CancelFunc
	wake   chan struct{} // input may have arrived
	over   atomic.Bool   // the session was cancelled

	mu          sync.Mutex
	turn        *activeTurn
	interrupted uint64 // seq of the latest interrupt
	failed      error  // the log can't be written, so nothing else may happen
}

// activeTurn is the turn in progress.
type activeTurn struct {
	id     event.TurnID
	seq    uint64 // where it started
	cancel context.CancelFunc
}

// New returns a Session. Nothing happens until Prepare or Run.
func New(cfg Config) (*Session, error) {
	workspace, err := Workspace(cfg.Meta)
	if err != nil {
		return nil, err
	}
	if cfg.Sandbox == nil {
		return nil, fmt.Errorf("loop: session %s has no sandbox", cfg.Meta.ID)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Session{
		cfg:       cfg,
		lim:       cfg.Limits.withDefaults(),
		workspace: workspace,
		model:     cfg.Meta.Model,
		family:    cfg.Provider.Family(),
		ledger:    edit.NewLedger(),
		procs:     &tools.Processes{},
		logCtx:    context.Background(),
		stop:      func() {},
		wake:      make(chan struct{}, 1),
	}, nil
}

// Workspace is where a session works: its first read-write folder. Tools resolve
// relative paths against it, so a session without one can't run.
func Workspace(meta event.SessionMeta) (string, error) {
	for _, f := range meta.Folders {
		if f.Access == event.AccessRW {
			return f.Path, nil
		}
	}
	return "", fmt.Errorf("loop: session %s has no read-write folder", meta.ID)
}

// HasWork reports whether a log has something a session should run for: input
// no model has seen, or a turn that died partway through a task.
func HasWork(entries []event.Entry) bool {
	if ended(entries) {
		return false
	}
	return unseenInput(entries) || abandoned(entries)
}

// Run drives the session until it is cancelled, ctx ends or it has been idle for
// the idle timeout. An idle session keeps running while it has commands in the
// background, because ending it would kill them. It returns an error only if the
// session had to stop: the log couldn't be written, or the lease was lost.
func (s *Session) Run(ctx context.Context) (err error) {
	if err := s.Prepare(ctx); err != nil {
		return err
	}
	s.logCtx = context.WithoutCancel(ctx)
	ctx, s.stop = context.WithCancel(ctx)
	defer s.stop()

	entries, err := s.cfg.Log.Read(ctx, 0, 0)
	if err != nil {
		return err
	}
	if ended(entries) {
		return nil
	}
	s.ledger.Restore(s.workspace, items(entries))

	// A session that has been told to stop has to hear about it even while it is
	// waiting on a model, so the log is followed from here on.
	follow, stopFollowing := context.WithCancel(ctx)
	var following sync.WaitGroup
	following.Go(func() { s.follow(follow, lastSeq(entries)+1) })
	defer func() {
		stopFollowing()
		following.Wait()
		err = errors.Join(err, s.shutdown())
	}()

	resume := abandoned(entries)
	if err := s.recover(entries, resume); err != nil {
		return err
	}
	return s.drive(ctx, resume)
}

// drive runs turns as there is input for them.
func (s *Session) drive(ctx context.Context, resume bool) error {
	idle := time.NewTimer(s.lim.IdleTimeout)
	defer idle.Stop()
	for {
		entries, err := s.cfg.Log.Read(ctx, 0, 0)
		if err != nil {
			return s.ending(ctx, err)
		}
		if resume || unseenInput(entries) {
			resume = false
			if err := s.runTurn(ctx); err != nil {
				return err
			}
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(s.lim.IdleTimeout)
			continue
		}
		select {
		case <-ctx.Done():
			return s.ending(ctx, nil)
		case <-s.wake:
		case <-idle.C:
			if s.procs.Running() == 0 {
				return nil
			}
			idle.Reset(s.lim.IdleTimeout)
		}
	}
}

// ending is what Run returns once ctx has ended or a read has failed.
func (s *Session) ending(ctx context.Context, err error) error {
	if failed := s.failure(); failed != nil {
		return failed
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// shutdown ends what the session owns. Background commands die here, which is why
// an idle session stays open while it has any.
func (s *Session) shutdown() error {
	ctx, cancel := context.WithTimeout(s.logCtx, s.lim.Grace)
	defer cancel()
	return s.procs.Shutdown(ctx)
}

// follow watches the log for what concerns a running session. Everything comes
// through here, so a command takes effect whoever submitted it.
func (s *Session) follow(ctx context.Context, from uint64) {
	for {
		sub, err := s.cfg.Log.Subscribe(ctx, from)
		if err != nil {
			return
		}
		for e := range sub.Entries() {
			from = e.Seq + 1
			s.observe(e)
		}
		// A reader that falls behind starts again from where it was. Anything
		// else means the log, or the session, is finished with.
		if !errors.Is(sub.Err(), sessionlog.ErrGap) {
			return
		}
	}
}

func (s *Session) observe(e event.Entry) {
	switch b := e.Item.Body.(type) {
	case event.UserMessage:
		if b.Source != event.SourceSystem {
			select {
			case s.wake <- struct{}{}:
			default:
			}
		}
	case event.Notice:
		switch b.Code {
		case NoticeInterrupt:
			s.interrupt(e)
		case NoticeCancelled:
			s.over.Store(true)
			s.stop()
		}
	}
}

// interrupt ends the running turn. A turn ID names the one that was meant, so an
// interrupt that arrives after its turn is over doesn't stop the next one.
func (s *Session) interrupt(e event.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interrupted = e.Seq
	if t := s.turn; t != nil && e.Seq > t.seq && (e.TurnID == "" || e.TurnID == t.id) {
		t.cancel()
	}
}

// fail stops the session: a native session never runs unrecorded.
func (s *Session) fail(err error) error {
	s.mu.Lock()
	if s.failed == nil {
		s.failed = err
	}
	err = s.failed
	s.mu.Unlock()
	s.stop()
	return err
}

func (s *Session) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed
}

// add writes one item, and stops the session if it can't.
func (s *Session) add(turn event.TurnID, id event.ItemID, body event.Body) (event.Entry, error) {
	if err := s.failure(); err != nil {
		return event.Entry{}, err
	}
	e, err := s.cfg.Log.Append(s.logCtx, s.cfg.Lease.Epoch(), event.Item{ID: id, Version: event.Version, Body: body, TurnID: turn})
	if err != nil {
		return event.Entry{}, s.fail(fmt.Errorf("loop: write %s: %w", id, err))
	}
	return e, nil
}

// notify logs a notice for clients. The ID has nothing to say, and is never
// repeated, because an entry with an old ID would update that notice.
func (s *Session) notify(turn event.TurnID, level, code, text string) (event.Entry, error) {
	return s.add(turn, event.ItemID("note:"+randomID()), event.Notice{Level: level, Code: code, Text: text})
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

func items(entries []event.Entry) []event.Item {
	out := make([]event.Item, len(entries))
	for i, e := range entries {
		out[i] = e.Item
	}
	return out
}

func lastSeq(entries []event.Entry) uint64 {
	if len(entries) == 0 {
		return 0
	}
	return entries[len(entries)-1].Seq
}

// ended reports whether the session has been cancelled and not resumed.
func ended(entries []event.Entry) bool {
	over := false
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok {
			switch n.Code {
			case NoticeCancelled:
				over = true
			case NoticeResumed:
				over = false
			}
		}
	}
	return over
}

// unseenInput reports whether input arrived after the last request was fixed. A
// response's slot is where its request stopped reading, so everything past the
// last slot is news to the model, whatever became of that response. Input from
// the session itself never starts anything.
func unseenInput(entries []event.Entry) bool {
	for i := len(entries) - 1; i >= 0; i-- {
		switch b := entries[i].Item.Body.(type) {
		case event.ModelOutput:
			if slotOf(entries, entries[i].Item.ID) >= i {
				return false
			}
		case event.UserMessage:
			if b.Source != event.SourceSystem {
				return true
			}
		}
	}
	return false
}

// slotOf finds the first entry of a response. Its later entry is what fills it.
func slotOf(entries []event.Entry, id event.ItemID) int {
	for i, e := range entries {
		if e.Item.ID == id {
			return i
		}
	}
	return -1
}

// abandoned reports whether the log stops inside a turn with something for the
// model to answer, which means the process running it died.
func abandoned(entries []event.Entry) bool {
	if !turnOpen(entries) {
		return false
	}
	input, err := project.EndsInInput(entries)
	return err == nil && input
}
