package tools

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

const (
	defaultGrace       = 5 * time.Second
	defaultMaxRunning  = 8
	defaultMaxLifetime = 10 * time.Hour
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
	}
	if t.running == nil {
		t.running = make(map[event.TaskID]*process)
	}
	t.running[id] = p
	report(sink, id, "running")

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
		return "killed"
	case end.Code != 0:
		return "failed"
	}
	return "completed"
}

func report(sink event.Sink, id event.TaskID, state string) {
	sink.Emit(event.Item{
		ID:      event.ItemID("task:" + id),
		Version: event.Version,
		Body:    event.Task{TaskID: id, TaskKind: "bash", State: state},
	})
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
