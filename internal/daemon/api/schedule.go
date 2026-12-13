package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const (
	noticeSchedulePaused  = "schedule_paused"
	noticeScheduleSkipped = "schedule_skipped"
	noticeScheduleExpired = "schedule_expired"

	// scheduleWait is the longest the daemon goes without looking at the clock. A timer
	// may not count time asleep, so this is how soon a machine that wakes finds out.
	scheduleWait = 30 * time.Second
	// scheduleKeep is how long a finished schedule stays to be looked at.
	scheduleKeep = 30 * 24 * time.Hour

	// heldReason is what a client says of a schedule a restart held.
	heldReason = "the daemon restarted, so this waits for a person to resume it"
	// scheduleNote is what anyone relying on a schedule has to know.
	scheduleNote = "Schedules only fire while the daemon is running on an awake machine, and a daemon restart holds every one until a person resumes it."
	// taintedCheck is why a watch stops, and why a session can't start one.
	taintedCheck = "its session has taken in outside content, where a command waits for a person each time, and a check has nobody there: start a clean session to go on watching"
	// taintedFiring is why a schedule that fires in a session stops, and why a session
	// can't be given one.
	taintedFiring = "its session has taken in outside content, where a command waits for a person each time, and a firing has nobody there: start a clean session, or have the schedule start a new session each time"
	// widened is why a schedule stops when what it would run in can reach more than
	// when a person approved it.
	widened = "its session can reach more folders than when this was approved: resume it to approve them"
)

type (
	// CreateScheduleParams asks for a schedule. sessionId is the session it runs in, or
	// with newSession the one each new session copies its folders and model from.
	// Without one it runs in new sessions in a project, named or found from a path.
	CreateScheduleParams struct {
		ClientMsgID string          `json:"clientMsgId"`
		Spec        schedule.Spec   `json:"spec"`
		SessionID   event.SessionID `json:"sessionId,omitempty"`
		NewSession  bool            `json:"newSession,omitempty"`
		ProjectID   event.ProjectID `json:"projectId,omitempty"`
		Path        string          `json:"path,omitempty"`
	}
	// ListSchedulesParams narrows a list.
	ListSchedulesParams struct {
		SessionID event.SessionID `json:"sessionId,omitempty"`
		ProjectID event.ProjectID `json:"projectId,omitempty"`
	}
	// ListSchedulesResult is every schedule in scope, and what they all depend on.
	ListSchedulesResult struct {
		Schedules []schedule.Schedule `json:"schedules"`
		Note      string              `json:"note"`
	}
	// UpdateScheduleParams changes a schedule. action is pause, resume or extend, and
	// by says how much further to extend it, as a duration.
	UpdateScheduleParams struct {
		ScheduleID string `json:"scheduleId"`
		Action     string `json:"action"`
		By         string `json:"by,omitempty"`
	}
	// ScheduleRef names a schedule.
	ScheduleRef struct {
		ScheduleID string `json:"scheduleId"`
	}
	// ScheduleResult is one schedule.
	ScheduleResult struct {
		Schedule schedule.Schedule `json:"schedule"`
	}
)

// The actions of schedule.update.
const (
	schedulePause  = "pause"
	scheduleResume = "resume"
	scheduleExtend = "extend"
)

// scheduler is the daemon's clock. A firing is input on a session's log, so that
// everything after it is what happens to any input, and this only has to say when.
//
// An approval is held here, in memory, and nowhere else. That is what a restart holding
// every schedule comes down to: a new daemon has none, so there is no moment after a
// start when anything is approved, and nothing to get wrong on the way down.
//
// A firing survives a crash because of the order it goes in. What it's for is saved
// first, and its input has an ID that comes from its time, so doing it again lands on
// what's there: nothing fires twice, and load can tell a firing from one that never got
// to the log.
//
// A prompt only goes in while its firing is live, as that is what its limits hang on.
// One that hasn't gone in by the time its firing is over is taken back off the log, and
// so is one a crash left waiting, or something else could carry it in later.
type scheduler struct {
	s    *Server
	wake chan struct{}

	passing sync.Mutex // one look at the clock at a time
	saving  sync.Mutex // one save at a time, in order

	mu       sync.Mutex
	broken   error // the store can't be read, so it mustn't be written
	all      map[string]*schedule.Schedule
	approved map[string]bool
	// selfPaused is the schedules their own session paused since this daemon started,
	// the one pause that session may undo: a restart leaves them for a person.
	selfPaused map[string]bool
	firings    map[event.SessionID]*firing
	// interrupted is the sessions the last daemon stopped in the middle of a firing.
	interrupted map[event.SessionID]bool
	// checks is the watches with a check going, or one whose result no look has taken.
	checks map[string]*checkRun

	// betweenReads, for tests, runs in over between reading whether a firing's run
	// has stopped and reading its log, where a run can end.
	betweenReads func(*firing)
}

// checkRun is a watch's check. A check runs apart from the look that started it, as it
// can take minutes and every other schedule is waiting on that look. What it found
// waits here for the next one, so that all deciding stays in one place. Only mu guards
// its fields.
type checkRun struct {
	session event.SessionID // whose sandbox, and whose tree it counts in
	slot    time.Time
	late    bool
	cancel  context.CancelFunc
	over    bool // the command has ended
	dropped bool // nobody wants what it found
	found   tools.CheckResult
	err     error
}

// firing is one in progress. Only mu guards its fields.
type firing struct {
	id      string
	session event.SessionID
	item    event.ItemID
	from    uint64 // where the session's log was before it
	before  spending
	limits  schedule.Allowance
	spent   schedule.Spending    // what earlier firings spent
	over    string               // why admit stopped it
	stopped bool                 // the run is over, whatever it left behind
	why     string               // what it ended with
	check   *event.ScheduleCheck // what woke it, if a check did

	started time.Time
	limit   time.Duration
	own     bool      // the run started its session
	stopAt  time.Time // when its time limit's interrupt went in
	// timedOut is why its time limit stopped it.
	timedOut string
}

func newScheduler(s *Server) *scheduler {
	return &scheduler{
		s: s, wake: make(chan struct{}, 1),
		all: map[string]*schedule.Schedule{}, approved: map[string]bool{}, selfPaused: map[string]bool{}, firings: map[event.SessionID]*firing{},
		interrupted: map[event.SessionID]bool{}, checks: map[string]*checkRun{},
	}
}

func (e *scheduler) nudge() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// start reads what the last daemon left and starts the clock. Everything comes back
// with no approval, so nothing here can run. It all happens before any client can ask,
// or the first save would lose what's on disk, and before anything else in this start
// can drive a session, or a prompt a crash left waiting could go in.
func (e *scheduler) start() {
	s := e.s
	if s.cfg.Schedules == nil {
		return
	}
	e.load()
	for _, sch := range e.list() {
		if sch.Firing != nil {
			e.mu.Lock()
			e.interrupted[sch.Firing.Session] = true
			e.mu.Unlock()
			if err := e.recover(s.runs, sch); err != nil {
				s.logf("schedule %s: %v", sch.ID, err)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for s.runs.Err() == nil {
			timer := time.NewTimer(e.pass(s.runs))
			select {
			case <-timer.C:
			case <-e.wake:
				timer.Stop()
			case <-s.runs.Done():
				timer.Stop()
			}
		}
	}()
}

func (e *scheduler) load() {
	saved, err := e.s.cfg.Schedules.Load()
	if err != nil {
		e.mu.Lock()
		e.broken = err
		e.mu.Unlock()
		e.s.logf("schedules: %v", err)
		return
	}
	cutoff := e.s.now().Add(-scheduleKeep).UnixMilli()
	e.mu.Lock()
	for i := range saved {
		if saved[i].FinalAtMs == 0 || saved[i].FinalAtMs >= cutoff {
			e.all[saved[i].ID] = &saved[i]
		}
	}
	e.mu.Unlock()
}

// recover closes a firing the last daemon was in the middle of. If its input went in it
// happened, and what it spent counts. If not it never did, and it is taken back if it
// got as far as the log, so its time is still to come, under an ID of its own, and a
// person resuming the schedule sees it as a time missed. Anything that can't be read
// changes nothing: resuming the schedule looks again.
func (e *scheduler) recover(ctx context.Context, sch schedule.Schedule) error {
	f := sch.Firing
	item := firingItem(sch.ID, time.UnixMilli(f.SlotMs), sch.Retries)
	entries, err := e.s.cfg.Sessions.Peek(ctx, f.Session, 0)
	if err != nil && !errors.Is(err, sessionlog.ErrNotFound) {
		return fmt.Errorf("read session %s: %w", f.Session, err)
	}
	posted := slices.ContainsFunc(entries, func(e event.Entry) bool { return e.Item.ID == item })
	delivered := slices.ContainsFunc(entries, func(e event.Entry) bool { return e.Item.ID == inbox.DeliveryID(item) })
	var spent spending
	var report runReport
	if delivered {
		i := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.ID == inbox.DeliveryID(item) })
		report.read(entries[i:], true)
		use, err := e.s.treeUse(ctx, f.Session)
		if err != nil {
			return err
		}
		spent = use.whole.since(spending(f.Before))
	} else if posted {
		if err := e.withdraw(ctx, f.Session, item); err != nil {
			return err
		}
	}
	return e.update(sch.ID, func(c *schedule.Schedule) {
		closeFiring(c, delivered)
		if run, ok := c.Run(string(item)); ok {
			if delivered {
				failure := ""
				if !report.done && !report.stopped {
					failure = "omni stopped before this run finished"
				}
				c.Runs = c.WithRun(finished(run, report, "", "", failure, e.s.now()))
			} else {
				// It never began, and its time is still to come.
				c.Runs = slices.DeleteFunc(slices.Clone(c.Runs), func(r schedule.Run) bool { return r.ID == run.ID })
			}
		}
		switch {
		case !delivered:
			c.NextAtMs = f.SlotMs
			if posted {
				c.Retries++
			}
		case c.Recurring():
			addSpent(c, spent)
		default:
			addSpent(c, spent)
			finish(c, schedule.Done, e.s.now())
		}
	})
}

// withdraw takes a prompt back off a session's log.
func (e *scheduler) withdraw(ctx context.Context, id event.SessionID, item event.ItemID) error {
	l, err := e.s.hub.use(ctx, id)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer e.s.hub.done(l)
	body := event.Notice{Level: "info", Code: event.NoticeWithdrawn, Text: "a schedule's prompt was taken back before it went in"}
	_, err = l.w.once(ctx, event.Item{ID: inbox.WithdrawalID(item), Body: body}, guardNone)
	return err
}

// closeFiring ends a firing. What a check found is only news until the model has it, so
// one that never got there leaves the next check to find the same change.
func closeFiring(c *schedule.Schedule, delivered bool) {
	if delivered && c.Firing != nil && c.Firing.Check != nil {
		c.LastCheck = c.Firing.Check
	}
	c.Firing = nil
}

func addSpent(c *schedule.Schedule, more spending) {
	c.Spent.Tokens += more.Tokens
	c.Spent.Dollars += more.Dollars
	c.Spent.Unpriced += more.Unpriced
	c.Spent.Uncounted += more.Uncounted
}

func finish(c *schedule.Schedule, state string, now time.Time) {
	c.State, c.FinalAtMs, c.NextAtMs = state, now.UnixMilli(), 0
}

// list is every schedule, oldest first, as copies.
func (e *scheduler) list() []schedule.Schedule {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]schedule.Schedule, 0, len(e.all))
	for _, sch := range e.all {
		out = append(out, *sch)
	}
	slices.SortFunc(out, func(a, b schedule.Schedule) int {
		return cmp.Or(cmp.Compare(a.CreatedAtMs, b.CreatedAtMs), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// save writes what's in memory, which is the latest of anything that changed, so
// saves that overlap can only be in order.
func (e *scheduler) save() error {
	e.saving.Lock()
	defer e.saving.Unlock()
	e.mu.Lock()
	broken := e.broken
	e.mu.Unlock()
	if broken != nil {
		return broken
	}
	return e.s.cfg.Schedules.Save(e.list())
}

// update changes a schedule and saves it. One that has gone was deleted, and there's
// nothing to do.
func (e *scheduler) update(id string, change func(*schedule.Schedule)) error {
	e.mu.Lock()
	sch := e.all[id]
	if sch == nil {
		e.mu.Unlock()
		return nil
	}
	change(sch)
	e.mu.Unlock()
	return e.save()
}

// view is a schedule as anyone but this type sees it, which is where held comes from.
func (e *scheduler) view(sch schedule.Schedule) schedule.Schedule {
	e.mu.Lock()
	defer e.mu.Unlock()
	if sch.State == schedule.Active && !e.approved[sch.ID] {
		sch.State, sch.Reason = schedule.Held, heldReason
		// A time that has gone by while it was held didn't run, whatever comes next.
		if now := e.s.now(); sch.Overdue(now) {
			slot := time.UnixMilli(sch.NextAtMs)
			sch.Runs = sch.WithRun(schedule.Run{
				ID: "held:" + slotKey(slot), SlotMs: sch.NextAtMs, Status: schedule.RunMissed, Times: 1,
				Detail: "it is waiting for you to turn it on again",
			})
		}
	}
	return sch
}

// room says whether a project can have another schedule.
func (e *scheduler) room(project event.ProjectID) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, sch := range e.all {
		if sch.ProjectID == project && sch.FinalAtMs == 0 {
			n++
		}
	}
	if n >= schedule.MaxPerProject {
		return fail(rpcServerError, CodeNotPermitted, "this project has %d schedules, the most it can: delete one first", n)
	}
	return nil
}

// add keeps a new schedule, approved from now on. That the store has it comes first:
// a schedule that's approved and gone at the next start is one nobody can see or stop.
func (e *scheduler) add(sch schedule.Schedule) error {
	if err := e.room(sch.ProjectID); err != nil {
		return err
	}
	e.mu.Lock()
	e.all[sch.ID] = &sch
	e.mu.Unlock()
	if err := e.save(); err != nil {
		e.mu.Lock()
		delete(e.all, sch.ID)
		e.mu.Unlock()
		return err
	}
	e.mu.Lock()
	e.approved[sch.ID] = true
	e.mu.Unlock()
	e.nudge()
	return nil
}

// firingIn reports whether a firing has this session.
func (e *scheduler) firingIn(id event.SessionID) bool { return e.firingOf(id) != nil }

func (e *scheduler) firingOf(id event.SessionID) *firing {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.firings[id]
}

// wasFiring says the last daemon stopped this session in the middle of a firing, whose
// schedule this start has held.
func (e *scheduler) wasFiring(id event.SessionID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.interrupted[id]
}

// firingTree says a schedule's run is going on in this session's tree: in it, or in the
// session that started it, as a child a run started has nobody there either.
func (e *scheduler) firingTree(ctx context.Context, id event.SessionID) (bool, error) {
	if e.firingIn(id) {
		return true, nil
	}
	meta, err := e.s.cfg.Sessions.Get(ctx, id)
	if err != nil {
		return false, err
	}
	return e.scheduleOf(ctx, meta) != "", nil
}

// scheduleOf is the schedule a new child of this session belongs to, if any.
func (e *scheduler) scheduleOf(ctx context.Context, parent event.SessionMeta) string {
	if parent.Parent != nil && parent.Parent.Schedule != "" {
		return parent.Parent.Schedule
	}
	if f := e.firingOf(e.s.treeOf(ctx, parent)); f != nil {
		return f.id
	}
	return ""
}

// running reports whether a firing of a schedule is live.
func (e *scheduler) running(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, f := range e.firings {
		if f.id == id {
			return true
		}
	}
	return false
}

// current is a schedule as it is now, if it is free to run. A look at the clock can
// take a while, and anyone can pause one in the meantime.
func (e *scheduler) current(id string) (schedule.Schedule, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	sch := e.all[id]
	if sch == nil || sch.State != schedule.Active || !e.approved[id] {
		return schedule.Schedule{}, false
	}
	return *sch, true
}

// claim says a firing is going ahead and saves that first, which it can only do of a
// schedule that is still free to run. What it can't save it leaves as it was, so the
// next look tries the same time again.
func (e *scheduler) claim(id string, intent *schedule.Firing, next int64, run schedule.Run) (bool, error) {
	e.mu.Lock()
	sch := e.all[id]
	if sch == nil || sch.State != schedule.Active || !e.approved[id] {
		e.mu.Unlock()
		return false, nil
	}
	before := *sch
	sch.Firing, sch.NextAtMs, sch.LastAtMs = intent, next, intent.SlotMs
	sch.Runs = sch.WithRun(run)
	e.mu.Unlock()
	if err := e.save(); err != nil {
		e.mu.Lock()
		if sch := e.all[id]; sch != nil {
			*sch = before
		}
		e.mu.Unlock()
		return false, err
	}
	return true, nil
}

func (e *scheduler) overLimit(f *firing, why string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f.over = why
}

// touched hears that a session's log has grown. It costs nothing but a lookup for a
// session with no firing.
func (e *scheduler) touched(id event.SessionID) {
	e.mu.Lock()
	_, firing := e.firings[id]
	e.mu.Unlock()
	if firing {
		e.nudge()
	}
}

// runEnded hears that nothing is running a session, and isn't about to.
func (e *scheduler) runEnded(id event.SessionID, why error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if f := e.firings[id]; f != nil {
		f.stopped = true
		if why != nil {
			f.why = why.Error()
		}
		e.nudge()
	}
}

// pass is one look at the clock, and says when to look again.
func (e *scheduler) pass(ctx context.Context) time.Duration {
	e.passing.Lock()
	defer e.passing.Unlock()
	e.settle(ctx)
	wait := scheduleWait
	for _, listed := range e.list() {
		if sch, free := e.current(listed.ID); free {
			e.look(ctx, sch)
		}
	}
	now := e.s.now()
	for _, sch := range e.list() {
		e.mu.Lock()
		approved := e.approved[sch.ID]
		e.mu.Unlock()
		if at := sch.WaitUntil(); approved && sch.State == schedule.Active && !at.IsZero() {
			wait = min(wait, max(at.Sub(now), time.Second))
		}
	}
	e.mu.Lock()
	for _, f := range e.firings {
		at := f.started.Add(f.limit)
		if !f.stopAt.IsZero() {
			at = f.stopAt.Add(stopGrace)
		}
		wait = min(wait, max(at.Sub(now), time.Second))
	}
	e.mu.Unlock()
	return wait
}

// look decides about one schedule that is free to run.
func (e *scheduler) look(ctx context.Context, sch schedule.Schedule) {
	now := e.s.now()
	if sch.ExpiresAtMs != 0 && now.UnixMilli() >= sch.ExpiresAtMs {
		e.dropCheck(sch.ID)
		e.change(sch.ID, func(c *schedule.Schedule) { finish(c, schedule.Expired, now) })
		e.tell(ctx, sch, noticeScheduleExpired, "expired", fmt.Sprintf("schedule %s has expired, and won't fire again unless a person extends it", sch.ID))
		return
	}
	if run := e.takeCheck(sch.ID); run != nil {
		e.checked(ctx, sch, run)
		return
	}
	slot, late, due := sch.Due(now)
	if !due {
		return
	}
	next := nextMs(sch, slot)
	earlier := 0
	if late {
		earlier = sch.Missed(slot)
	}
	const away = "your Mac was asleep, omni wasn't running, or the schedule was off"
	skip := func(times int, why string) {
		e.change(sch.ID, func(c *schedule.Schedule) {
			c.NextAtMs = next
			missed(c, slot, times, why, now)
		})
	}
	switch {
	case e.checking(sch.ID):
		e.change(sch.ID, func(c *schedule.Schedule) { c.NextAtMs = next })
	case e.running(sch.ID):
		skip(earlier+1, "the last run was still going")
		e.tell(ctx, sch, noticeScheduleSkipped, "skip:"+slotKey(slot), fmt.Sprintf("schedule %s was due, and its last firing is still running, so this one was skipped", sch.ID))
	case late && sch.OnMissed == schedule.MissedSkip:
		skip(earlier+1, away)
		if !sch.Recurring() {
			e.change(sch.ID, func(c *schedule.Schedule) { finish(c, schedule.Done, now) })
		}
		e.tell(ctx, sch, noticeScheduleSkipped, "skip:"+slotKey(slot), fmt.Sprintf("schedule %s missed a time, and it says to skip those", sch.ID))
	case sch.Check != "":
		e.startCheck(ctx, sch, slot, late, next)
	default:
		if earlier > 0 {
			e.change(sch.ID, func(c *schedule.Schedule) { missed(c, time.UnixMilli(c.NextAtMs), earlier, away, now) })
		}
		e.fire(ctx, sch, slot, late, next, nil, nil)
	}
}

// nextMs is the time after a slot, and nothing for a schedule that has no more.
func nextMs(sch schedule.Schedule, slot time.Time) int64 {
	if next := sch.After(slot); !next.IsZero() {
		return next.UnixMilli()
	}
	return 0
}

func (e *scheduler) change(id string, change func(*schedule.Schedule)) {
	if err := e.update(id, change); err != nil {
		e.s.logf("schedule %s: %v", id, err)
	}
}

func slotKey(slot time.Time) string { return strconv.FormatInt(slot.UnixMilli(), 10) }

// firingItem is the ID of a firing's input, which is what stops it landing twice.
func firingItem(id string, slot time.Time, retries int) event.ItemID {
	return itemIDFor("schedule\x00" + id + "\x00" + slotKey(slot) + "\x00" + strconv.Itoa(retries))
}

// firingSession is the session a firing starts, for the same reason.
func firingSession(id string, slot time.Time) event.SessionID {
	return sessionIDFor("schedule\x00" + id + "\x00" + slotKey(slot))
}

// tell leaves a notice on the session a schedule is about, if it has one. It's the
// log a person will look at, and what it says is also on the schedule.
func (e *scheduler) tell(ctx context.Context, sch schedule.Schedule, code, key, text string) {
	id := sch.SessionID
	if sch.Firing != nil {
		id = sch.Firing.Session
	}
	if id == "" {
		e.s.logf("%s", text)
		return
	}
	l, err := e.s.hub.use(ctx, id)
	if err != nil {
		e.s.logf("schedule %s: session %s: %v", sch.ID, id, err)
		return
	}
	defer e.s.hub.done(l)
	item := event.Item{ID: itemIDFor("schedule\x00" + sch.ID + "\x00" + key), Body: event.Notice{Level: "warn", Code: code, Text: text}}
	if _, err := l.w.once(ctx, item, guardNone); err != nil {
		e.s.logf("schedule %s: session %s: %v", sch.ID, id, err)
	}
}

// pause stops a schedule that can't go on, and says why.
func (e *scheduler) pause(ctx context.Context, sch schedule.Schedule, why string) {
	e.dropCheck(sch.ID)
	e.change(sch.ID, func(c *schedule.Schedule) {
		if c.State == schedule.Active {
			c.State, c.Reason = schedule.Paused, why
		}
	})
	e.tell(ctx, sch, noticeSchedulePaused, "pause:"+strconv.FormatInt(e.s.now().UnixMilli(), 36), fmt.Sprintf("schedule %s has paused: %s", sch.ID, why))
}

// fire puts a schedule's prompt on a session's log. It goes in as a message, so it waits
// for a turn to end, has the tree's limits asked before it starts one, and goes through
// the same delivery as anything else nobody here asked for. What makes it safe to
// leave running is what it isn't: it isn't the user's words, and it brings no grant.
// A watch's firing has what its check found.
func (e *scheduler) fire(ctx context.Context, sch schedule.Schedule, slot time.Time, late bool, next int64, state *schedule.CheckState, check *event.ScheduleCheck) {
	s := e.s
	target := sch.SessionID
	var before spending
	if sch.NewSession {
		target = firingSession(sch.ID, slot)
	} else {
		if _, err := s.cfg.Sessions.Get(ctx, target); err != nil {
			e.pause(ctx, sch, "its session is gone")
			return
		}
		// Taint never clears, so this is for good: see mayRun.
		tainted, err := e.tainted(ctx, target)
		if err != nil {
			e.change(sch.ID, func(c *schedule.Schedule) { c.LastError = err.Error() })
			return
		}
		if tainted {
			e.pause(ctx, sch, taintedFiring)
			return
		}
		more, err := e.reachesMore(ctx, sch)
		if err != nil {
			e.change(sch.ID, func(c *schedule.Schedule) { c.LastError = err.Error() })
			return
		}
		if more {
			e.pause(ctx, sch, widened)
			return
		}
		use, err := s.treeUse(ctx, target)
		if err != nil {
			e.change(sch.ID, func(c *schedule.Schedule) { c.LastError = err.Error() })
			return
		}
		before = use.whole
	}
	if e.firingIn(target) {
		e.change(sch.ID, func(c *schedule.Schedule) {
			c.NextAtMs = next
			missed(c, slot, 1, "another scheduled run was still going in this session", s.now())
		})
		e.tell(ctx, sch, noticeScheduleSkipped, "skip:"+slotKey(slot), fmt.Sprintf("schedule %s was due, and another schedule's firing is still running in this session, so this one was skipped", sch.ID))
		return
	}
	// Before anything happens: from here, a crash leaves something to go on.
	intent := schedule.Firing{SlotMs: slot.UnixMilli(), Session: target, Before: schedule.Spending(before), Check: state}
	item := firingItem(sch.ID, slot, sch.Retries)
	started := s.now()
	run := schedule.Run{ID: string(item), SlotMs: slot.UnixMilli(), StartedAtMs: started.UnixMilli(), SessionID: target, Status: schedule.RunRunning}
	if late {
		run.LateMs = started.Sub(slot).Milliseconds()
	}
	claimed, err := e.claim(sch.ID, &intent, next, run)
	if err != nil {
		s.logf("schedule %s: not fired, as it can't be recorded: %v", sch.ID, err)
	}
	if !claimed {
		return
	}
	sch.Firing = &intent
	sch.Runs = sch.WithRun(run)
	f := &firing{id: sch.ID, session: target, item: item, before: before, limits: sch.Limits, spent: sch.Spent, check: check, started: started, limit: sch.TimeLimit(), own: sch.NewSession}
	e.mu.Lock()
	e.firings[target] = f
	e.mu.Unlock()
	if err := e.post(ctx, sch, f, slot, late); err != nil {
		e.end(ctx, sch, f, err.Error(), true)
	}
}

// post is a firing's input going on the log, with any taint its prompt carries.
func (e *scheduler) post(ctx context.Context, sch schedule.Schedule, f *firing, slot time.Time, late bool) error {
	s := e.s
	l, err := e.open(ctx, sch, f.session)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	view := l.w.view()
	if view.ended {
		return errors.New("its session has ended")
	}
	f.from = view.lastSeq
	writtenBy := sch.Author.Client
	authority := inbox.AuthorityPersonSchedule
	if sch.Author.Kind == schedule.AuthorAgent {
		writtenBy, authority = string(sch.Author.Session), inbox.AuthoritySchedule
	}
	body, err := json.Marshal(inbox.New(inbox.NewID(event.SessionID(sch.ID), event.ToolCallID(f.item)), sch.Prompt, inbox.Metadata{Type: inbox.Chat}))
	if err != nil {
		return err
	}
	firing := &event.ScheduleFiring{
		ID: sch.ID, SlotMs: slot.UnixMilli(), WrittenBy: writtenBy,
		WrittenByAgent: sch.Author.Kind == schedule.AuthorAgent, ApprovedBy: sch.ApprovedBy, Check: f.check,
	}
	if late {
		firing.LateMs = s.now().Sub(slot).Milliseconds()
	}
	message := event.PeerMessage{
		From: "schedule:" + sch.ID, Type: string(inbox.Chat), Body: body, Authority: authority,
		SenderTainted: sch.Author.Tainted, Schedule: firing,
	}
	if err := receive(ctx, l, f.item, message); err != nil {
		return err
	}
	s.drive(l)
	return nil
}

// checking reports whether a watch has a check going.
func (e *scheduler) checking(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.checks[id] != nil
}

// checksIn is how many checks are running in a session's sandbox.
func (e *scheduler) checksIn(id event.SessionID) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, run := range e.checks {
		if run.session == id && !run.over {
			n++
		}
	}
	return n
}

// takeCheck is a check that has ended, for a look to decide about.
func (e *scheduler) takeCheck(id string) *checkRun {
	e.mu.Lock()
	defer e.mu.Unlock()
	run := e.checks[id]
	if run == nil || !run.over {
		return nil
	}
	delete(e.checks, id)
	return run
}

// dropCheck stops a check nobody should act on, as what stopped a watch stops that too.
// One still running goes on counting until it has gone.
func (e *scheduler) dropCheck(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	run := e.checks[id]
	switch {
	case run == nil:
	case run.over:
		delete(e.checks, id)
	default:
		run.dropped = true
		run.cancel()
	}
}

// mayRun says whether a schedule could run where it would. A check runs with no session
// running and nobody there, so it has to have a session's sandbox to run in, and it
// can't be how a tainted session gets a standing yes for a command, when each of its
// commands needs a person. A firing in a tainted session would stop at its first
// command, with nobody there to answer, and hold that session until someone did, so
// that is refused too. One that starts a new session each time has none of the taint.
func (e *scheduler) mayRun(ctx context.Context, sch schedule.Schedule) error {
	if sch.Check != "" && sch.SessionID == "" {
		return invalidParams("a check runs in a session's sandbox, so a schedule with one needs sessionId")
	}
	if sch.SessionID == "" || (sch.Check == "" && sch.NewSession) {
		return nil
	}
	tainted, err := e.tainted(ctx, sch.SessionID)
	if err != nil {
		return err
	}
	switch {
	case tainted && sch.Check != "":
		return fail(rpcServerError, CodeNotPermitted, "this schedule's check won't run: %s", taintedCheck)
	case tainted:
		return fail(rpcServerError, CodeNotPermitted, "this schedule won't fire: %s", taintedFiring)
	}
	return nil
}

// markTaint records in a session that it holds outside content.
func (e *scheduler) markTaint(ctx context.Context, id event.SessionID, t event.Taint) error {
	s := e.s
	l, err := s.hub.use(ctx, id)
	if err != nil {
		return err
	}
	defer s.hub.done(l)
	return l.w.SetTaint(ctx, t)
}

// reach is the folders a schedule would have if it ran now: its session's, or for one
// with no session, what a new one in its project would start with.
func (e *scheduler) reach(ctx context.Context, sch schedule.Schedule) ([]event.Folder, error) {
	s := e.s
	if sch.SessionID == "" {
		meta, _, err := s.cfg.Projects.PlanSession(event.SessionMeta{ProjectID: sch.ProjectID}, sch.Folder)
		return meta.Folders, err
	}
	meta, err := s.cfg.Sessions.Get(ctx, sch.SessionID)
	if err != nil {
		return nil, err
	}
	entries, err := s.cfg.Sessions.Peek(ctx, sch.SessionID, 0)
	if err != nil {
		return nil, err
	}
	return project.WithGrants(meta.Folders, entries), nil
}

// reachesMore says a schedule's session can reach something it couldn't when the
// schedule was approved. A firing into a session, and a check, run with all of that
// session's folders, so there is no running them with less.
func (e *scheduler) reachesMore(ctx context.Context, sch schedule.Schedule) (bool, error) {
	now, err := e.reach(ctx, sch)
	if err != nil {
		return false, err
	}
	return !slices.Equal(project.AtMost(now, sch.Folders), slices.Concat([]event.Folder{}, now)), nil
}

// tainted says whether a session holds outside content as of now.
func (e *scheduler) tainted(ctx context.Context, id event.SessionID) (bool, error) {
	s := e.s
	meta, err := s.cfg.Sessions.Get(ctx, id)
	if err != nil {
		return false, err
	}
	if err := s.inherit(ctx, meta); err != nil {
		return false, err
	}
	l, err := s.hub.use(ctx, id)
	if err != nil {
		return false, err
	}
	defer s.hub.done(l)
	return l.w.view().tainted, nil
}

// checkFailed is a check that told us nothing, which counts as a firing that failed
// does. Its schedule's next time is the next try.
func (e *scheduler) checkFailed(ctx context.Context, sch schedule.Schedule, why string) {
	pause := ""
	e.change(sch.ID, func(c *schedule.Schedule) {
		c.Failures, c.LastError = c.Failures+1, why
		now := e.s.now()
		c.Runs = c.WithRun(schedule.Run{
			ID: "check:" + slotKey(now), SlotMs: now.UnixMilli(), EndedAtMs: now.UnixMilli(),
			Status: schedule.RunFailed, Detail: why,
		})
		if c.Failures >= schedule.MaxFailures {
			pause = fmt.Sprintf("it failed %d times in a row, most recently: %s", c.Failures, why)
		}
	})
	if pause != "" {
		e.pause(ctx, sch, pause)
	}
}

// startCheck sets a watch's check going, if it may. That is everything a command in
// that session is held to: taint, and room in its tree. It takes the same turn as
// anything else starting in the tree, and counts as running from before that ends.
// No budget comes into it, as it spends nothing. What it wakes spends as any firing
// does, and has that schedule's limits and the tree's asked first.
func (e *scheduler) startCheck(ctx context.Context, sch schedule.Schedule, slot time.Time, late bool, next int64) {
	s := e.s
	e.change(sch.ID, func(c *schedule.Schedule) { c.NextAtMs = next })
	if _, err := s.cfg.Sessions.Get(ctx, sch.SessionID); err != nil {
		e.pause(ctx, sch, "its session is gone")
		return
	}
	tainted, err := e.tainted(ctx, sch.SessionID)
	if err != nil {
		e.checkFailed(ctx, sch, "the check couldn't run: "+err.Error())
		return
	}
	if tainted {
		e.pause(ctx, sch, taintedCheck)
		return
	}
	more, err := e.reachesMore(ctx, sch)
	if err != nil {
		e.checkFailed(ctx, sch, "the check couldn't run: "+err.Error())
		return
	}
	if more {
		e.pause(ctx, sch, widened)
		return
	}
	native, ok := s.cfg.Native.(Checks)
	if !ok {
		e.checkFailed(ctx, sch, "this daemon can't run a check")
		return
	}
	n := nest{s: s, id: sch.SessionID}
	admitted, err := n.AdmitCommand(ctx)
	var limit *loop.LimitError
	if errors.As(err, &limit) {
		e.change(sch.ID, func(c *schedule.Schedule) { missed(c, slot, 1, "there was no room to run it: "+limit.Text, e.s.now()) })
		e.tell(ctx, sch, noticeScheduleSkipped, "skip:"+slotKey(slot), fmt.Sprintf("schedule %s was due, and its check found no room: %s", sch.ID, limit.Text))
		return
	}
	if err != nil {
		e.checkFailed(ctx, sch, "the check couldn't run: "+err.Error())
		return
	}
	defer admitted()
	l, err := s.hub.use(ctx, sch.SessionID)
	if err != nil {
		e.checkFailed(ctx, sch, "the check couldn't run: "+err.Error())
		return
	}
	meta, w := s.nativeWriter(ctx, l)
	if w == nil || (!sch.NewSession && w.view().ended) {
		s.hub.done(l)
		e.checkFailed(ctx, sch, "the check couldn't run: its session has ended")
		return
	}
	checkCtx, cancel := context.WithCancel(s.runs)
	run := &checkRun{session: sch.SessionID, slot: slot, late: late, cancel: cancel}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		s.hub.done(l)
		return
	}
	s.wg.Add(1)
	s.mu.Unlock()
	e.mu.Lock()
	e.checks[sch.ID] = run
	e.mu.Unlock()
	session := s.nativeSession(ctx, meta, w)
	go func() {
		defer s.wg.Done()
		defer s.hub.done(l)
		defer cancel()
		found, err := native.Check(checkCtx, session, sch.Check)
		e.mu.Lock()
		run.over, run.found, run.err = true, found, err
		if run.dropped {
			delete(e.checks, sch.ID)
		}
		e.mu.Unlock()
		e.nudge()
	}()
}

// checked decides about a check that has ended. Most find nothing, and that costs no
// model call. What one found stays with the schedule only once the model has it, so
// the first check of a schedule that compares has nothing to wake it with.
//
// Its output is judged as the same command's would be in the foreground: one that
// could read a person's folders beyond the project, or names a downloaded file, marks
// the session before anything of it is shown (tools.RunCheck), and a tainted session
// has no watches, so the watch stops there. Other output goes in as what it is: a
// command's output, in a fence of its own, with nobody's word for it.
func (e *scheduler) checked(ctx context.Context, sch schedule.Schedule, run *checkRun) {
	if run.err != nil {
		e.checkFailed(ctx, sch, run.err.Error())
		return
	}
	tainted, err := e.tainted(ctx, sch.SessionID)
	if err != nil {
		e.checkFailed(ctx, sch, "the check's session can't be read: "+err.Error())
		return
	}
	if tainted {
		e.pause(ctx, sch, taintedCheck)
		return
	}
	state := schedule.CheckState{ExitCode: run.found.ExitCode, OutputSum: run.found.Sum, AtMs: e.s.now().UnixMilli()}
	if !sch.Wakes(state) {
		e.change(sch.ID, func(c *schedule.Schedule) { c.LastCheck, c.Failures, c.LastError = &state, 0, "" })
		return
	}
	if run.found.Taint != nil {
		if err := e.markTaint(ctx, sch.SessionID, *run.found.Taint); err != nil {
			e.checkFailed(ctx, sch, "the check's session can't be marked: "+err.Error())
			return
		}
		e.pause(ctx, sch, taintedCheck)
		return
	}
	check := &event.ScheduleCheck{ExitCode: run.found.ExitCode, Output: run.found.Output, OutputBytes: run.found.OutputBytes}
	e.fire(ctx, sch, run.slot, run.late, sch.NextAtMs, &state, check)
}

// open is the session a firing goes to, made if it's a new one. It has what the session
// it came from has now: a firing never has more than that, and it has lost whatever
// that session has lost. If that session is gone there's nothing to say what it may have.
func (e *scheduler) open(ctx context.Context, sch schedule.Schedule, id event.SessionID) (*live, error) {
	s := e.s
	if !sch.NewSession {
		return s.hub.use(ctx, id)
	}
	if _, err := s.cfg.Sessions.Get(ctx, id); err == nil {
		return s.hub.use(ctx, id)
	} else if !errors.Is(err, sessionlog.ErrNotFound) {
		return nil, err
	}
	meta := event.SessionMeta{ID: id, Kind: nativeKind, ProjectID: sch.ProjectID, Name: event.Excerpt(sch.Prompt, titleLength)}
	ignored := ""
	if sch.SessionID != "" {
		source, err := s.cfg.Sessions.Get(ctx, sch.SessionID)
		if err != nil {
			return nil, fmt.Errorf("the session it takes its folders from is gone: %w", err)
		}
		entries, err := s.cfg.Sessions.Peek(ctx, sch.SessionID, 0)
		if err != nil {
			return nil, err
		}
		meta.Folders, meta.Inherited, meta.Model = project.WithGrants(source.Folders, entries), project.Inherit(source, entries), source.Model
		if to := loop.SwitchedIn(entries); to != "" {
			meta.Model = to // the model a person chose for it since, which it runs on now
		}
	} else {
		var err error
		if meta, ignored, err = s.cfg.Projects.PlanSession(meta, sch.Folder); err != nil {
			return nil, err
		}
	}
	meta.Folders = project.AtMost(meta.Folders, sch.Folders)
	s.sandboxMode(&meta)
	s.createMu.Lock()
	defer s.createMu.Unlock()
	if err := s.checkName(id, ""); err != nil {
		return nil, err
	}
	log, lease, err := s.cfg.Projects.StartSession(ctx, meta, ignored)
	if err != nil {
		return nil, err
	}
	s.startedExternal(meta)
	l, err := s.hub.adopt(ctx, id, log, lease)
	if err != nil {
		return nil, err
	}
	if err := s.prepare(ctx, l); err != nil {
		s.hub.done(l)
		return nil, err
	}
	return l, nil
}

// settle ends the firings that are over.
func (e *scheduler) settle(ctx context.Context) {
	e.mu.Lock()
	running := make([]*firing, 0, len(e.firings))
	for _, f := range e.firings {
		running = append(running, f)
	}
	e.mu.Unlock()
	for _, f := range running {
		over, failure, delivered := e.over(ctx, f)
		if !over {
			e.watchRun(ctx, f, delivered)
			continue
		}
		e.mu.Lock()
		sch := e.all[f.id]
		e.mu.Unlock()
		if sch == nil { // deleted: there's nothing left to tell
			if !delivered {
				if err := e.withdraw(ctx, f.session, f.item); err != nil {
					e.s.logf("schedule %s: take back its prompt: %v", f.id, err)
				}
			}
			e.mu.Lock()
			delete(e.firings, f.session)
			e.mu.Unlock()
			continue
		}
		e.end(ctx, *sch, f, failure, delivered)
	}
}

// over reads how a firing has gone, from the log: its input went in and the turns since
// are done, or the session refused to start one. What it set going is part of it, so
// its limits and the rule against one firing following another hold until its tree has
// gone quiet. A person stopping it is no fault of the schedule's, and nor is a person
// cancelling the session.
func (e *scheduler) over(ctx context.Context, f *firing) (over bool, failure string, delivered bool) {
	s := e.s
	l, err := s.hub.use(ctx, f.session)
	if errors.Is(err, sessionlog.ErrNotFound) {
		return true, "its session is gone", true
	}
	if err != nil {
		return false, "", false
	}
	defer s.hub.done(l)
	w, err := localWriter(ctx, l.w)
	if err != nil {
		return false, "", false
	}
	// Whether the run has stopped is read before the log. A run writes how its turn
	// went and only then says it has stopped, so a stop seen here has its turn's end
	// in what is read next. The other way round, a run ending between the two reads
	// looked like one that stopped before its turn ended, and the turn's own failure
	// was lost.
	running := s.runningNow(f.session)
	e.mu.Lock()
	stopped, why := f.stopped && !running, f.why
	between := e.betweenReads
	e.mu.Unlock()
	if between != nil {
		between(f)
	}
	entries, err := w.Read(ctx, f.from+1, 0)
	if err != nil {
		return false, "", false
	}
	turned := false
	for _, entry := range entries {
		switch b := entry.Item.Body.(type) {
		case event.UserMessage:
			delivered = delivered || entry.Item.ID == inbox.DeliveryID(f.item)
		case event.Notice:
			switch {
			case b.Code == loop.NoticeCancelled:
				return true, "", delivered
			case !delivered && b.Code == loop.NoticeEventHeld:
				return true, cmp.Or(b.Text, "the session wouldn't start a turn"), false
			case !delivered:
			case b.Code == loop.NoticeTurnStarted:
				turned = false
			case b.Code == loop.NoticeTurnCompleted, b.Code == loop.NoticeTurnInterrupted:
				turned, failure = true, ""
			case b.Code == loop.NoticeTurnFailed:
				turned, failure = true, cmp.Or(b.Text, "the turn failed")
			}
		}
	}
	if !turned && !stopped {
		return false, "", delivered
	}
	if !e.quiet(ctx, f, w, running && delivered) {
		return false, "", delivered
	}
	if !turned {
		failure = cmp.Or(why, "the session stopped before its turn ended")
	}
	return true, failure, delivered
}

// quiet reports whether nothing a firing set going is left: no child running, no
// background command, and with work asked after, nothing a run would go on to.
func (e *scheduler) quiet(ctx context.Context, f *firing, w *writer, work bool) bool {
	s := e.s
	use, err := s.treeUse(ctx, f.session)
	if err != nil || use.running > 0 {
		return false
	}
	s.mu.Lock()
	table := s.tasks[f.session]
	s.mu.Unlock()
	if table != nil && (table.Running() > 0 || table.EventsWaiting()) {
		return false
	}
	if !work {
		return true
	}
	checks, err := w.runChecks(ctx)
	return err == nil && !checks.hasWork
}

// end closes a firing, and decides what that means for its schedule.
func (e *scheduler) end(ctx context.Context, sch schedule.Schedule, f *firing, failure string, delivered bool) {
	if !delivered {
		if err := e.withdraw(ctx, f.session, f.item); err != nil {
			e.s.logf("schedule %s: take back its prompt: %v", sch.ID, err)
		}
	}
	var spent spending
	if use, err := e.s.treeUse(ctx, f.session); err == nil {
		spent = use.whole.since(f.before)
	} else {
		e.s.logf("schedule %s: what firing spent: %v", sch.ID, err)
	}
	report := e.report(ctx, f.session, f.from+1)
	e.mu.Lock()
	over, timedOut := f.over, f.timedOut
	delete(e.firings, f.session)
	e.mu.Unlock()
	if timedOut != "" {
		failure = timedOut
	}
	pause := over
	now := e.s.now()
	e.change(sch.ID, func(c *schedule.Schedule) {
		closeFiring(c, delivered)
		addSpent(c, spent)
		if run, ok := c.Run(string(f.item)); ok {
			c.Runs = c.WithRun(finished(run, report, timedOut, over, failure, now))
		}
		c.Failures, c.LastError = c.Failures+1, failure
		if failure == "" {
			c.Failures = 0
		}
		if !c.Recurring() {
			finish(c, schedule.Done, now)
		}
		if pause == "" && c.Failures >= schedule.MaxFailures {
			pause = fmt.Sprintf("it failed %d times in a row, most recently: %s", c.Failures, failure)
		}
	})
	if pause != "" {
		e.pause(ctx, sch, pause)
	}
}

// call's side.

func (c *call) schedules() (*scheduler, error) {
	e := c.s.sched
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.broken != nil {
		return nil, fail(rpcServerError, CodeInternal, "schedules can't be read: %v", e.broken)
	}
	return e, nil
}

// scheduleID is a schedule's ID, from whatever can only make it once.
func scheduleID(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "sch_" + hex.EncodeToString(sum[:12])
}

// target is where a schedule runs, as a client asked for it.
func (c *call) target(p CreateScheduleParams) (event.ProjectID, bool, error) {
	if p.SessionID == "" {
		if p.ProjectID == "" && p.Path == "" {
			return "", false, invalidParams("sessionId, projectId or path is required")
		}
		if p.Path != "" && !filepath.IsAbs(p.Path) {
			return "", false, invalidParams("path %q is not absolute", p.Path)
		}
		meta, _, err := c.s.cfg.Projects.PlanSession(event.SessionMeta{ProjectID: p.ProjectID}, p.Path)
		return meta.ProjectID, true, err
	}
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return "", false, err
	}
	if err := runsSchedules(meta, p.NewSession); err != nil {
		return "", false, err
	}
	return meta.ProjectID, p.NewSession, nil
}

// runsSchedules says whether a session can be where a schedule runs. Driving a wrapped
// agent with nobody there isn't something omni has settled.
func runsSchedules(meta event.SessionMeta, newSession bool) error {
	if meta.Kind != nativeKind {
		return fail(rpcServerError, CodeNotNative, "only native sessions can run schedules")
	}
	if meta.Parent != nil && !newSession {
		return invalidParams("a child session has one task, so a schedule can't run in it: start a new session instead")
	}
	return nil
}

func (c *call) scheduleCreate(p CreateScheduleParams) (ScheduleResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return ScheduleResult{}, err
	}
	e, err := c.schedules()
	if err != nil {
		return ScheduleResult{}, err
	}
	who, err := c.callerOf("make a schedule")
	if err != nil {
		return ScheduleResult{}, err
	}
	p.ClientMsgID = ""
	request, err := fingerprint(p)
	if err != nil {
		return ScheduleResult{}, err
	}
	id := scheduleID(key)
	e.mu.Lock()
	found := e.all[id]
	e.mu.Unlock()
	if found != nil {
		if found.Request != request {
			return ScheduleResult{}, errKeyReused
		}
		return ScheduleResult{e.view(*found)}, nil
	}
	if !who.person {
		if err := who.makes(p); err != nil {
			return ScheduleResult{}, err
		}
		if err := e.within(c.ctx, who.session, p.Path); err != nil {
			return ScheduleResult{}, err
		}
		p.SessionID = who.session
	}
	sch, err := schedule.Plan(p.Spec, c.s.now())
	if err != nil {
		return ScheduleResult{}, invalidParams("%v", err)
	}
	projectID, newSession, err := c.target(p)
	if err != nil {
		return ScheduleResult{}, err
	}
	// What the spec leaves out, the project's settings can say.
	if c.s.cfg.ScheduleDefaults != nil && projectID != "" {
		if filled := withScheduleDefaults(p.Spec, c.s.cfg.ScheduleDefaults(projectID)); filled != p.Spec {
			if sch, err = schedule.Plan(filled, c.s.now()); err != nil {
				return ScheduleResult{}, invalidParams("with this project's schedule settings: %v", err)
			}
		}
	}
	sch.ID, sch.Request, sch.ProjectID, sch.SessionID, sch.NewSession = id, request, projectID, p.SessionID, newSession
	if p.SessionID == "" {
		sch.Folder = p.Path
	}
	if err := e.mayRun(c.ctx, sch); err != nil {
		return ScheduleResult{}, err
	}
	if sch.Folders, err = e.reach(c.ctx, sch); err != nil {
		return ScheduleResult{}, err
	}
	if who.person {
		sch.Author = schedule.Author{Kind: schedule.AuthorPerson, Client: c.c.identity}
		sch.ApprovedBy = c.c.identity
	} else {
		// Taint never clears, so this is the last thing read before the schedule is kept.
		if tainted, err := e.tainted(c.ctx, who.session); err != nil || tainted {
			return ScheduleResult{}, cmp.Or(err, errTaintedMakes())
		}
		sch.Author = schedule.Author{Kind: schedule.AuthorAgent, Session: who.session}
	}
	if err := e.add(sch); err != nil {
		return ScheduleResult{}, err
	}
	return ScheduleResult{e.view(sch)}, nil
}

// withScheduleDefaults fills what spec leaves empty from a project's settings. How
// long a schedule lasts only means something for one that repeats.
func withScheduleDefaults(spec, d schedule.Spec) schedule.Spec {
	if spec.TimeZone == "" {
		spec.TimeZone = d.TimeZone
	}
	if spec.OnMissed == "" {
		spec.OnMissed = d.OnMissed
	}
	if spec.ExpiresIn == "" && spec.Cron != "" {
		spec.ExpiresIn = d.ExpiresIn
	}
	if spec.MaxTokensPerFiring == 0 {
		spec.MaxTokensPerFiring = d.MaxTokensPerFiring
	}
	if spec.MaxTokensTotal == 0 {
		spec.MaxTokensTotal = d.MaxTokensTotal
	}
	return spec
}

func (c *call) scheduleList(p ListSchedulesParams) (ListSchedulesResult, error) {
	e, err := c.schedules()
	if err != nil {
		return ListSchedulesResult{}, err
	}
	out := ListSchedulesResult{Schedules: []schedule.Schedule{}, Note: scheduleNote}
	for _, sch := range e.list() {
		if (p.SessionID == "" || sch.SessionID == p.SessionID) && (p.ProjectID == "" || sch.ProjectID == p.ProjectID) {
			out.Schedules = append(out.Schedules, e.view(sch))
		}
	}
	return out, nil
}

func (c *call) scheduleUpdate(p UpdateScheduleParams) (ScheduleResult, error) {
	e, err := c.schedules()
	if err != nil {
		return ScheduleResult{}, err
	}
	if p.Action != schedulePause && !c.c.may(grantSchedule) {
		return ScheduleResult{}, fail(rpcServerError, CodeNotPermitted, "schedule.update with action %s needs the %s grant", p.Action, grantSchedule)
	}
	switch p.Action {
	case schedulePause:
		// Anything may take a schedule away. The session that wrote one pausing it is
		// told apart, as that is the one pause it may undo itself.
		why := "paused by " + c.c.identity
		if sch, err := e.get(p.ScheduleID); err == nil && sch.Author.Kind == schedule.AuthorAgent {
			if who, err := c.callerOf("pause a schedule"); err == nil && who.session == sch.Author.Session {
				why = pausedByWriter
			}
		}
		err = e.pauseBy(why, p.ScheduleID)
	case scheduleResume, scheduleExtend:
		var who caller
		if who, err = c.callerOf("resume or extend a schedule"); err != nil {
			return ScheduleResult{}, err
		}
		if !who.person {
			if err := who.runsOn(e, p); err != nil {
				return ScheduleResult{}, err
			}
		}
		if p.Action == scheduleResume {
			err = e.resume(c.ctx, p.ScheduleID, who, c.c.identity)
		} else {
			err = e.extend(p.ScheduleID, p.By)
		}
	default:
		err = invalidParams("action %q isn't one of pause, resume and extend", p.Action)
	}
	if err != nil {
		return ScheduleResult{}, err
	}
	sch, err := e.get(p.ScheduleID)
	return ScheduleResult{e.view(sch)}, err
}

// pausedByWriter is the reason a schedule's own session gives when it pauses one.
const pausedByWriter = "paused by the session that wrote it"

// errTaintedMakes refuses a tainted session's process a schedule. The socket has no way
// to ask the person, and the session's schedule tools do.
func errTaintedMakes() error {
	return fail(rpcServerError, CodeNotPermitted,
		"this session holds outside content, so a schedule it makes, resumes or extends needs a person's yes: ask through the session's schedule tools, which ask them")
}

// errFiringMakes refuses a turn a schedule started. Nobody is there, and a schedule it
// made would run on with no person ever having looked at it.
func errFiringMakes() error {
	return fail(rpcServerError, CodeNotPermitted,
		"a schedule's run is going on in this session, with nobody there, so it can't make, resume or extend a schedule")
}

// unattended is what keeps a session from saying, for itself, that something may run
// with nobody there: holding outside content, or being a turn nobody started.
func (who caller) unattended() error {
	switch {
	case who.tainted:
		return errTaintedMakes()
	case who.firing:
		return errFiringMakes()
	}
	return nil
}

// makes is whether a session's process may make the schedule p asks for. It makes one
// for that session, as its schedule tools would, so it can't name a project or another
// session. Its taint is read last of all, just before the schedule is kept, as a
// session can take some in while this is planned.
func (who caller) makes(p CreateScheduleParams) error {
	if (p.SessionID != "" && p.SessionID != who.session) || p.ProjectID != "" {
		return fail(rpcServerError, CodeNotPermitted,
			"session %s's process can make a schedule only for that session, with its folders: leave out projectId, and give no other sessionId", who.session)
	}
	if who.firing {
		return errFiringMakes()
	}
	return nil
}

// within refuses a path outside a session's folders. A session's schedule has that
// session's folders whatever path says, so one inside them, such as the folder the
// command ran in, which `omni schedule create` sends when nothing else is named, says
// nothing more; one outside them would be a schedule somewhere it was never let in.
func (e *scheduler) within(ctx context.Context, id event.SessionID, path string) error {
	if path == "" {
		return nil
	}
	folders, err := e.reach(ctx, schedule.Schedule{SessionID: id})
	if err != nil {
		return err
	}
	canon, err := project.Canonical(path)
	if err != nil || project.Widens(folders, event.FolderGrant{Path: canon, Access: event.AccessRO}) {
		return fail(rpcServerError, CodeNotPermitted,
			"session %s's process can make a schedule only for that session, with its folders, and %s isn't in them", id, path)
	}
	return nil
}

// runsOn is whether a session's process may resume or extend a schedule. Only the one
// it wrote, and of pauses only its own: what a person paused, a restart held, or omni
// stopped for reaching more, failing or spending is a person's to turn back on.
func (who caller) runsOn(e *scheduler, p UpdateScheduleParams) error {
	sch, err := e.get(p.ScheduleID)
	if err != nil {
		return err
	}
	if sch.Author.Kind != schedule.AuthorAgent || sch.Author.Session != who.session {
		return fail(rpcServerError, CodeNotPermitted, "session %s didn't write schedule %s, so only a person can %s it", who.session, sch.ID, p.Action)
	}
	if err := who.unattended(); err != nil {
		return err
	}
	e.mu.Lock()
	self := e.selfPaused[sch.ID]
	e.mu.Unlock()
	if p.Action == scheduleResume && (!self || sch.State != schedule.Paused) {
		return notSelfPaused(sch)
	}
	return nil
}

func notSelfPaused(sch schedule.Schedule) error {
	return fail(rpcServerError, CodeNotPermitted, "schedule %s wasn't paused by its own session since the daemon started, so only a person can resume it: %s", sch.ID, cmp.Or(sch.Reason, sch.State))
}

func (e *scheduler) get(id string) (schedule.Schedule, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	sch := e.all[id]
	if sch == nil {
		return schedule.Schedule{}, fail(rpcServerError, CodeNotFound, "no schedule %q", id)
	}
	return *sch, nil
}

// settled says a schedule has run its course, which an action can't change.
func settled(sch schedule.Schedule) error {
	switch sch.State {
	case schedule.Done:
		return invalidParams("schedule %s has run, and is finished", sch.ID)
	case schedule.Expired:
		return invalidParams("schedule %s has expired: extend it first", sch.ID)
	}
	return nil
}

func (e *scheduler) pauseBy(why, id string) error {
	sch, err := e.get(id)
	if err != nil {
		return err
	}
	if err := settled(sch); err != nil {
		return err
	}
	e.dropCheck(id)
	writer := why == pausedByWriter
	return e.update(id, func(c *schedule.Schedule) {
		// Only a schedule that is running can become one its session paused, which is the
		// pause it may undo. Over a pause or a hold already there, a session's pause changes
		// nothing about whose it is to turn back on.
		running := c.State == schedule.Active && e.approved[id]
		switch {
		case !writer:
			c.State, c.Reason = schedule.Paused, why
			delete(e.selfPaused, id)
		case running:
			c.State, c.Reason = schedule.Paused, why
			e.selfPaused[id] = true
		case c.State == schedule.Active:
			c.State, c.Reason = schedule.Paused, heldReason
		}
		delete(e.approved, id)
	})
}

// resume turns a schedule on again. A person's resume approves it again, with what it
// can reach now. A session undoing its own pause approves nothing: the schedule keeps
// the folders it was approved with, so if its session reaches more by now it pauses
// again, for a person. It then runs once if it missed a time, which is a time it has
// left in the past, unless it says to skip those.
func (e *scheduler) resume(ctx context.Context, id string, who caller, identity string) error {
	sch, err := e.get(id)
	if err != nil {
		return err
	}
	if err := settled(sch); err != nil {
		return err
	}
	// Taint never clears, so resuming can't be a person's yes to what a tainted session's
	// command needs one for each time, and it's one the sandbox can't tell from a process.
	if err := e.mayRun(ctx, sch); err != nil {
		return err
	}
	// A firing that couldn't be closed at the start, as nothing says how it ended.
	if sch.Firing != nil && !e.running(id) {
		if err := e.recover(ctx, sch); err != nil {
			return fail(rpcServerError, CodeInternal, "schedule %s's last firing can't be closed: %v", id, err)
		}
	}
	folders, by := sch.Folders, sch.ApprovedBy
	if who.person {
		if folders, err = e.reach(ctx, sch); err != nil {
			return err
		}
		by = identity
	}
	lost := false
	err = e.update(id, func(c *schedule.Schedule) {
		// Someone else's pause can come in since the session's was checked.
		if lost = !who.person && !(e.selfPaused[id] && c.State == schedule.Paused); !lost {
			c.State, c.Reason, c.Failures, c.ApprovedBy, c.Folders = schedule.Active, "", 0, by, folders
			delete(e.selfPaused, id)
			e.approved[id] = true
		}
	})
	if err != nil {
		return err
	}
	if lost {
		return notSelfPaused(sch)
	}
	e.nudge()
	return nil
}

// extend gives a recurring schedule longer. It approves nothing: an expired one comes
// back paused, for a person to resume.
func (e *scheduler) extend(id, by string) error {
	sch, err := e.get(id)
	if err != nil {
		return err
	}
	if !sch.Recurring() {
		return invalidParams("schedule %s runs once, so it has no expiry to extend", id)
	}
	more, err := time.ParseDuration(by)
	if err != nil || more <= 0 {
		return invalidParams("by %q isn't a duration such as 72h", by)
	}
	now := e.s.now()
	until := max(sch.ExpiresAtMs, now.UnixMilli()) + more.Milliseconds()
	if until > now.Add(schedule.MaxExpiry).UnixMilli() {
		return invalidParams("that would run past %s from now: extend it again nearer the time", schedule.MaxExpiry)
	}
	return e.update(id, func(c *schedule.Schedule) {
		c.ExpiresAtMs = until
		if c.State == schedule.Expired {
			c.State, c.Reason, c.FinalAtMs = schedule.Paused, "extended after it expired: resume it to run", 0
			c.NextAtMs = nextMs(*c, now)
		}
	})
}

func (c *call) scheduleDelete(p ScheduleRef) (Empty, error) {
	e, err := c.schedules()
	if err != nil {
		return Empty{}, err
	}
	return Empty{}, e.remove(p.ScheduleID)
}

func (e *scheduler) remove(id string) error {
	if _, err := e.get(id); err != nil {
		return err
	}
	e.dropCheck(id)
	e.mu.Lock()
	delete(e.all, id)
	delete(e.approved, id)
	delete(e.selfPaused, id)
	e.mu.Unlock()
	return e.save()
}

// servers is what a session gets of this: the schedule tools, if there's a store.
func (e *scheduler) servers(id event.SessionID) []mcp.Server {
	if e.s.cfg.Schedules == nil {
		return nil
	}
	return []mcp.Server{newScheduleTools(e, id)}
}
