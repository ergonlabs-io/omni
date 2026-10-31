package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	defaultGrace       = 5 * time.Second
	defaultMaxRunning  = 8
	defaultMaxLifetime = 10 * time.Hour

	taskPrefix = "bash-"
)

// Processes owns commands running in the background. It keeps their output
// draining, says on the log when they start and end, and kills them at the
// limit of their lifetime or at Shutdown. The zero value is ready to use, and
// one table lasts as long as a session: whoever makes it must Shutdown.
type Processes struct {
	MaxRunning  int           // default 8
	MaxLifetime time.Duration // default 10h
	Grace       time.Duration // SIGTERM to SIGKILL; default 5s

	mu      sync.Mutex
	running map[event.TaskID]*process
	used    map[event.TaskID]bool // every ID so far, as none is ever reused
	closed  bool
	wg      sync.WaitGroup
}

func (t *Processes) grace() time.Duration {
	if t.Grace > 0 {
		return t.Grace
	}
	return defaultGrace
}

// adopt takes ownership of a running command. On an error the caller keeps
// it. The table closes out once the process ends.
func (t *Processes) adopt(id event.TaskID, p *process, out *capture, sink event.Sink) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	limit := t.MaxRunning
	if limit == 0 {
		limit = defaultMaxRunning
	}
	switch {
	case t.closed:
		return errors.New("the session is shutting down")
	case len(t.running) >= limit:
		return fmt.Errorf("%d background processes are already running", limit)
	case t.used[id]:
		return fmt.Errorf("task ID %s is already taken", id)
	}
	if t.running == nil {
		t.running = make(map[event.TaskID]*process)
		t.used = make(map[event.TaskID]bool)
	}
	t.running[id] = p
	t.used[id] = true
	report(sink, id, event.TaskRunning)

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
		out.close()
		t.mu.Lock()
		delete(t.running, id)
		t.mu.Unlock()
		report(sink, id, taskState(p.exit(), outOfTime))
	}()
	return nil
}

func taskState(end exit, outOfTime bool) string {
	switch {
	case outOfTime, end.Signal != "":
		return event.TaskKilled
	case end.Code != 0:
		return event.TaskFailed
	}
	return event.TaskCompleted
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
func report(sink event.Sink, id event.TaskID, state string) {
	_ = sink.Emit(event.Item{
		ID:      TaskItemID(id),
		Version: event.Version,
		Body:    event.Task{TaskID: id, TaskKind: "bash", State: state},
	})
}

// Running counts the commands in the background now.
func (t *Processes) Running() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.running)
}

// Shutdown kills everything still running and waits for it, or for ctx. No
// process is adopted after it starts.
func (t *Processes) Shutdown(ctx context.Context) error {
	t.mu.Lock()
	t.closed = true
	running := make([]*process, 0, len(t.running))
	for _, p := range t.running {
		running = append(running, p)
	}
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
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
