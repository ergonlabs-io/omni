package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	defaultGrace       = 5 * time.Second
	defaultMaxLifetime = 10 * time.Hour

	taskPrefix = "bash-"

	// defaultMatchSettle is how long a match waits for the ones behind it. Output
	// comes in bursts, and a turn for each line of one would be paid for each time.
	defaultMatchSettle = 2 * time.Second
	// stdinWait is how long a write waits on a process that isn't reading.
	stdinWait = 5 * time.Second
	// maxEventLine is how much of a matching line an event carries.
	maxEventLine = 400
	// maxStdinKeys is how many writes a task remembers, for telling a retry.
	maxStdinKeys = 256
)

// What can stop a task's stdin taking a write.
var (
	ErrTaskEnded   = errors.New("the task has ended")
	ErrNoStdin     = errors.New("the task has no stdin")
	ErrStdinStuck  = errors.New("the task isn't reading its stdin")
	ErrStdinReused = errors.New("that write's key was used for different data")
	ErrBadSignal   = errors.New("not a signal that can be sent")
)

// Processes owns commands running in the background. It keeps their output
// draining into their logs, says on the log when they start and end, and kills
// them at the limit of their lifetime or at Shutdown. What the session should hear
// about waits in the table, coalesced, until TakeEvents. How many can run is a tree's
// limit and not a table's: see Bash.Admit. The zero value is ready to use, and one
// table lasts as long as a run: whoever makes it must Shutdown.
type Processes struct {
	MaxLifetime time.Duration // default 10h
	Grace       time.Duration // SIGTERM to SIGKILL; default 5s
	MatchSettle time.Duration // how long a watch match gathers others; default 2s
	// Dir holds tasks' output. It has to be out of a command's reach, since that's
	// what makes redacting the output mean anything. Unset, it's a temporary folder
	// that goes at Shutdown, and the output doesn't outlive the table.
	Dir string
	// Wake is told when there is something for TakeEvents.
	// Left is told, once, when something a command of this run started first outlives
	// it (not for LeftBefore), so the session can record that where a later run, or a
	// later daemon, reads it. It is called without the table's lock held.
	Left func()
	Wake func()

	mu      sync.Mutex
	running map[event.TaskID]*task
	used    map[event.TaskID]bool // every ID so far, as none is ever reused
	ended   map[event.TaskID]TaskStatus
	waiting []*TaskEvent
	closed  bool
	lost    bool // what's still running goes down as lost
	// left says something a command started outlived it, for the rest of the run.
	left bool
	temp string
	wg   sync.WaitGroup
}

// task is a command in the background.
type task struct {
	id      event.TaskID
	p       *process
	log     *outputLog
	stdin   io.WriteCloser // nil if it can't be written to
	watch   atomic.Pointer[regexp.Regexp]
	writing sync.Mutex
	sent    map[string]string // write keys, and what each wrote
	quiet   bool              // whoever ended it has been told
	seq     int               // events so far
	over    chan struct{}     // closed when its state is on the log
}

// TaskStatus is where a task has got to.
type TaskStatus struct {
	State    event.TaskState
	ExitCode *int
	Signal   string
}

// TaskEvent is news of a task for the session that started it. One event stands for
// everything since the last one was taken: Matches counts them, and Line is the latest.
type TaskEvent struct {
	Task event.TaskID
	Seq  int // this task's nth event, for naming it
	// TaskStatus is set once the task is over.
	TaskStatus
	Matches int
	Line    string
	End     int64 // how far its output has got

	since time.Time
}

func (t *Processes) settle() time.Duration {
	if t.MatchSettle > 0 {
		return t.MatchSettle
	}
	return defaultMatchSettle
}

func (t *Processes) grace() time.Duration {
	if t.Grace > 0 {
		return t.Grace
	}
	return defaultGrace
}

// dir is where output goes. The caller has the lock.
func (t *Processes) dir() (string, error) {
	if t.Dir != "" {
		return t.Dir, nil
	}
	if t.temp == "" {
		dir, err := os.MkdirTemp("", "omni-tasks-")
		if err != nil {
			return "", err
		}
		t.temp = dir
	}
	return t.temp, nil
}

// open readies a task with somewhere for its output to go. watch can be nil.
func (t *Processes) open(id event.TaskID, watch *regexp.Regexp, known *Secrets) (*task, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.room(id); err != nil {
		return nil, err
	}
	dir, err := t.dir()
	if err != nil {
		return nil, err
	}
	tk := &task{id: id, sent: map[string]string{}, over: make(chan struct{})}
	tk.watch.Store(watch)
	tk.log, err = openOutputLog(dir, id, known.output(), func(line string) { t.matched(tk, line) })
	if err != nil {
		return nil, err
	}
	return tk, nil
}

// room says why a task can't be added, if it can't. The caller has the lock.
func (t *Processes) room(id event.TaskID) error {
	switch {
	case t.closed:
		return errors.New("the session is shutting down")
	case t.used[id]:
		return fmt.Errorf("task ID %s is already taken", id)
	}
	return nil
}

// adopt takes ownership of a running command, whose output is going to tk's log or,
// if it started out as a call of its own, to out, which hands over here. On an error
// the caller keeps it. The table closes out once the process ends.
func (t *Processes) adopt(tk *task, p *process, out *capture, stdin io.WriteCloser, sink event.Sink) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.room(tk.id); err != nil {
		return err
	}
	if t.running == nil {
		t.running = make(map[event.TaskID]*task)
		t.used = make(map[event.TaskID]bool)
		t.ended = make(map[event.TaskID]TaskStatus)
	}
	tk.p, tk.stdin = p, stdin
	if out != nil {
		out.handOver(tk.log)
	}
	t.running[tk.id] = tk
	t.used[tk.id] = true
	report(sink, tk.id, TaskStatus{State: event.TaskRunning})

	lifetime := t.MaxLifetime
	if lifetime == 0 {
		lifetime = defaultMaxLifetime
	}
	var expired sync.Once
	var outOfTime bool
	timer := time.AfterFunc(lifetime, func() {
		expired.Do(func() { outOfTime = true })
		p.stop(t.grace())
	})

	t.wg.Add(1)
	go func() {
		defer t.wg.Done()
		<-p.done
		timer.Stop()
		expired.Do(func() {})
		if p.stopped.Load() {
			tk.log.cutOff()
		}
		if notice := p.noticed(); notice != "" {
			// After the output, where whoever reads the task finds it.
			_, _ = io.WriteString(tk.log, "\n[omni] "+notice+"\n")
		}
		tk.p.tellPerson(sink)
		tk.log.close()
		if tk.stdin != nil {
			tk.stdin.Close()
		}
		t.finish(tk, outOfTime, sink)
	}()
	return nil
}

// finish records how a task ended, and tells the session unless it knows.
func (t *Processes) finish(tk *task, outOfTime bool, sink event.Sink) {
	t.mu.Lock()
	status := taskStatus(tk.p.exit(), tk.p.stopped.Load() || outOfTime)
	if status.State == event.TaskCompleted && tk.p.refused() {
		status.State = event.TaskFailed
	}
	if t.lost {
		status.State = event.TaskLost
	}
	delete(t.running, tk.id)
	t.ended[tk.id] = status
	if !tk.quiet {
		ev := t.eventFor(tk)
		ev.TaskStatus = status
		ev.End = tk.log.base + tk.log.size
	}
	t.mu.Unlock()
	report(sink, tk.id, status)
	close(tk.over)
	if t.Wake != nil {
		t.Wake()
	}
}

func taskStatus(end exit, killed bool) TaskStatus {
	status := TaskStatus{State: event.TaskCompleted, Signal: end.Signal}
	if end.Signal == "" {
		code := end.Code
		status.ExitCode = &code
	}
	switch {
	case killed, end.Signal != "":
		status.State = event.TaskKilled
	case end.Code != 0:
		status.State = event.TaskFailed
	}
	return status
}

// eventFor is the event waiting for a task, which is new if none is. The caller has
// the lock.
func (t *Processes) eventFor(tk *task) *TaskEvent {
	for _, ev := range t.waiting {
		if ev.Task == tk.id {
			return ev
		}
	}
	tk.seq++
	ev := &TaskEvent{Task: tk.id, Seq: tk.seq, since: time.Now()}
	t.waiting = append(t.waiting, ev)
	return ev
}

// matched is every line of a task's output, on its way to the log.
func (t *Processes) matched(tk *task, line string) {
	watch := tk.watch.Load()
	if watch == nil || !watch.MatchString(line) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ev := t.eventFor(tk)
	if ev.Matches == 0 {
		time.AfterFunc(t.settle(), func() {
			if t.Wake != nil {
				t.Wake()
			}
		})
	}
	ev.Matches++
	ev.Line = line
	if len(line) > maxEventLine {
		ev.Line = cutRune(line[:maxEventLine]) + "…"
	}
	ev.End = tk.log.base + tk.log.size
}

// TakeEvents hands over what has happened. A match that may have more behind it stays
// a little longer, unless its task has ended.
func (t *Processes) TakeEvents() []TaskEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []TaskEvent
	var left []*TaskEvent
	for _, ev := range t.waiting {
		if ev.State != "" || time.Since(ev.since) >= t.settle() {
			out = append(out, *ev)
		} else {
			left = append(left, ev)
		}
	}
	t.waiting = left
	return out
}

// EventsWaiting reports whether anything is yet to be taken, ready or not.
func (t *Processes) EventsWaiting() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.waiting) > 0
}

// Status says where a task has got to, if this table knows it.
func (t *Processes) Status(id event.TaskID) (TaskStatus, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.running[id]; ok {
		return TaskStatus{State: event.TaskRunning}, true
	}
	status, ok := t.ended[id]
	return status, ok
}

// live finds a running task, or says why there isn't one.
func (t *Processes) live(id event.TaskID) (*task, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if tk, ok := t.running[id]; ok {
		return tk, nil
	}
	if _, ok := t.ended[id]; ok {
		return nil, ErrTaskEnded
	}
	return nil, ErrNoTask
}

// Read reads a task's output, from the task's log. This table may not have started
// it: see ReadTaskOutput.
func (t *Processes) Read(id event.TaskID, offset int64, limit int) (TaskOutput, error) {
	t.mu.Lock()
	dir, err := t.dir()
	t.mu.Unlock()
	if err != nil {
		return TaskOutput{}, err
	}
	return ReadTaskOutput(dir, id, offset, limit)
}

// Write sends data to a task's stdin. key, if set, makes it safe to repeat: a key this
// task has seen writes nothing, and a write that was stuck may still finish.
func (t *Processes) Write(id event.TaskID, key, data string) error {
	tk, err := t.live(id)
	if err != nil {
		return err
	}
	if tk.stdin == nil {
		return ErrNoStdin
	}
	t.mu.Lock()
	wrote, repeat := tk.sent[key]
	if key != "" && !repeat {
		if len(tk.sent) >= maxStdinKeys {
			clear(tk.sent)
		}
		tk.sent[key] = data
	}
	t.mu.Unlock()
	switch {
	case key != "" && repeat && wrote == data:
		return nil
	case key != "" && repeat:
		return ErrStdinReused
	}
	if !tk.writing.TryLock() {
		return ErrStdinStuck
	}
	done := make(chan error, 1)
	go func() {
		defer tk.writing.Unlock()
		_, err := io.WriteString(tk.stdin, data)
		done <- err
	}()
	timer := time.NewTimer(stdinWait)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil && tk.p.ended() {
			return ErrTaskEnded
		}
		return err
	case <-timer.C:
		return ErrStdinStuck
	}
}

// CloseStdin ends a task's input, which is how a program that reads to the end is
// told it has got there.
func (t *Processes) CloseStdin(id event.TaskID) error {
	tk, err := t.live(id)
	if err != nil {
		return err
	}
	if tk.stdin == nil {
		return ErrNoStdin
	}
	return tk.stdin.Close()
}

// Signal sends a signal to a task's process group.
func (t *Processes) Signal(id event.TaskID, name string) error {
	sig, ok := parseSignal(name)
	if !ok {
		return fmt.Errorf("%w: %q", ErrBadSignal, name)
	}
	tk, err := t.live(id)
	if err != nil {
		return err
	}
	return tk.p.signal(sig)
}

// Kill ends a task the way a session ends one, and returns once that's on the log.
// told says the caller will pass on how it ended, so no event is needed.
func (t *Processes) Kill(id event.TaskID, told bool) (TaskStatus, error) {
	tk, err := t.live(id)
	if err != nil {
		return TaskStatus{}, err
	}
	t.mu.Lock()
	tk.quiet = tk.quiet || told
	t.mu.Unlock()
	tk.p.stop(t.grace())
	select {
	case <-tk.over:
	case <-time.After(killWait):
		return TaskStatus{State: event.TaskRunning}, nil
	}
	status, _ := t.Status(id)
	return status, nil
}

// Wait returns once a task has ended or d has passed. A caller that saw the end is
// going to say so, and the event that would say it again is dropped. A task of an
// earlier run isn't in the table and has nothing to wait for: Read says what is left.
func (t *Processes) Wait(ctx context.Context, id event.TaskID, d time.Duration) error {
	tk, err := t.live(id)
	switch {
	case errors.Is(err, ErrNoTask):
		return nil
	case errors.Is(err, ErrTaskEnded):
		t.told(id)
		return nil
	case err != nil:
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-tk.over:
		t.told(id)
	case <-timer.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// told drops the news of a task's end. One that also holds watch matches stays.
func (t *Processes) told(id event.TaskID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.waiting = slices.DeleteFunc(t.waiting, func(ev *TaskEvent) bool {
		return ev.Task == id && ev.State != "" && ev.Matches == 0
	})
}

// Watch replaces the pattern a task's output is matched against.
func (t *Processes) Watch(id event.TaskID, watch *regexp.Regexp) error {
	tk, err := t.live(id)
	if err != nil {
		return err
	}
	tk.watch.Store(watch)
	return nil
}

// TaskItemID is the log item that holds a task.
func TaskItemID(id event.TaskID) event.ItemID { return event.ItemID("task:" + id) }

// TaskCall is the call a background command was started by.
func TaskCall(id event.TaskID) event.ToolCallID {
	return event.ToolCallID(strings.TrimPrefix(string(id), taskPrefix))
}

// report logs a task's state. It has nobody to tell of a failure: the command is
// running or ended either way, and a log that won't take this has stopped the
// session, whose shutdown ends the rest.
func report(sink event.Sink, id event.TaskID, status TaskStatus) {
	_ = sink.Emit(event.Item{
		ID:      TaskItemID(id),
		Version: event.Version,
		Body:    event.Task{TaskID: id, TaskKind: "bash", State: status.State, ExitCode: status.ExitCode, Signal: status.Signal},
	})
}

// Running counts the commands in the background now.
func (t *Processes) Running() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.running)
}

// leftBehind records that something a command started outlived it. It is never
// cleared: what outlived its command is out of omni's sight from then on.
func (t *Processes) leftBehind() {
	if t == nil {
		return
	}
	t.mu.Lock()
	first := !t.left
	t.left = true
	tell := t.Left
	t.mu.Unlock()
	if first && tell != nil {
		tell()
	}
}

// Outlived records that a command of an earlier run, found still running as this
// one starts, couldn't be stopped or shown to be gone: as leftBehind, Left is told.
func (t *Processes) Outlived() { t.leftBehind() }

// LeftBefore records that an earlier run of the session left something running out
// of omni's sight, which this run inherits: like leftBehind, it is never cleared. It
// tells Left nothing: that run recorded it already.
func (t *Processes) LeftBefore() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.left = true
	t.mu.Unlock()
}

// LeftBehind says something a command started may have outlived it, in this run or
// an earlier one of the session (LeftBefore):
// a process that couldn't be stopped, one that left its group and kept its output
// open, or a command that couldn't be stopped at all. What still runs from an
// approved command has what it was approved with, so nothing may run beside it
// without asking (see the loop's unasked steps).
func (t *Processes) LeftBehind() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.left
}

// RunningTasks names what is running now, in a steady order.
func (t *Processes) RunningTasks() []event.TaskID {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Sorted(maps.Keys(t.running))
}

// Shutdown kills everything still running and waits for it, or for ctx. No
// process is adopted after it starts, and nobody is told: whoever calls this knows.
func (t *Processes) Shutdown(ctx context.Context) error {
	t.mu.Lock()
	for _, tk := range t.running {
		tk.quiet = true
	}
	t.mu.Unlock()
	return t.shutdown(ctx)
}

// Abandon is Shutdown for a daemon on its way down. A process lasts no longer than
// its daemon, and how it would have ended is nobody's to say, so what's running goes
// down as lost, and there is an event to take for each.
func (t *Processes) Abandon(ctx context.Context) error {
	t.mu.Lock()
	t.lost = true
	t.mu.Unlock()
	return t.shutdown(ctx)
}

func (t *Processes) shutdown(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	running := make([]*process, 0, len(t.running))
	for _, tk := range t.running {
		running = append(running, tk.p)
	}
	temp := t.temp
	t.mu.Unlock()

	for _, p := range running {
		go p.stop(t.grace())
	}
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		if temp != "" {
			_ = os.RemoveAll(temp)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
