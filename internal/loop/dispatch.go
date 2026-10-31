package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
)

// callSink is a call's way onto the log. Once a turn has given up on a call, its
// status is settled, so whatever the tool says about itself later is dropped, and
// so is anything it asks, which nobody would be left to act on. The rest of what it
// reports still counts: a command it moved to the background goes on being real.
type callSink struct {
	s    *Session
	turn event.TurnID

	mu      sync.Mutex
	dropped bool
	last    event.ToolCall
}

func (c *callSink) Emit(item event.Item) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	call, isCall := item.Body.(event.ToolCall)
	_, isRequest := item.Body.(event.ApprovalRequest)
	if (isCall || isRequest) && c.dropped {
		return nil
	}
	_, err := c.s.add(c.turn, item.ID, item.Body)
	if err == nil && isCall {
		c.last = call
	}
	return err
}

func (c *callSink) EmitDelta(d event.Delta) {
	if c.s.cfg.Deltas != nil {
		c.s.cfg.Deltas(d)
	}
}

// drop stops the tool's reports and returns the last thing it said. ok is false if
// that had already happened, so a call's outcome is only written once.
func (c *callSink) drop() (last event.ToolCall, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ok = !c.dropped
	c.dropped = true
	return c.last, ok
}

func (c *callSink) status() event.ToolStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last.Status
}

// pending is a call on its way to running.
type pending struct {
	call   tools.Call
	tool   tools.Tool
	effect tools.Effect
	sink   *callSink
	intent event.ToolCall
}

// dispatch runs a response's tool calls. Every intent is durable before the first
// one runs, so nothing runs that the log doesn't know about, and a crash partway
// leaves each of them accounted for. Read-only calls run together and everything
// else alone, in the order the model gave.
func (s *Session) dispatch(ctx context.Context, turn event.TurnID, calls []provider.ToolCall) {
	if err := s.cfg.Lease.Renew(); err != nil {
		_ = s.fail(fmt.Errorf("loop: lost the lease: %w", err))
		return
	}
	entries, err := s.cfg.Log.Read(s.logCtx, 0, 0)
	if err == nil {
		var names map[event.ToolCallID]event.ToolCallID
		if names, err = project.CallNames(entries); err == nil {
			s.callNames = names
		}
	}
	if err != nil {
		_ = s.fail(fmt.Errorf("loop: read the log: %w", err))
		return
	}

	queue := make([]*pending, 0, len(calls))
	seen := map[string]bool{}
	for _, c := range calls {
		// The projection leaves a repeat out of later requests, so it never ran.
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		p := s.resolve(turn, c)
		if _, err := s.add(turn, tools.CallItemID(p.call.ID), p.intent); err != nil {
			return
		}
		p.sink.last = p.intent
		queue = append(queue, p)
	}

	for len(queue) > 0 {
		n := 1
		if queue[0].effect == tools.ReadOnly {
			for n < len(queue) && queue[n].effect == tools.ReadOnly {
				n++
			}
		}
		batch := queue[:n]
		queue = queue[n:]
		if ctx.Err() != nil {
			s.settleAll(batch, false)
			continue
		}
		s.runBatch(ctx, batch)
	}
}

// resolve works out what a call really is. A patch sent to the shell, which GPT
// models do out of habit, is an edit, and goes through the edit engine.
func (s *Session) resolve(turn event.TurnID, c provider.ToolCall) *pending {
	id, ok := s.callNames[event.ToolCallID(c.ID)]
	if !ok {
		id = event.ToolCallID(c.ID)
	}
	call := tools.Call{ID: id, Name: c.Name, Input: c.Arguments}
	tool, known := s.tools[call.Name]
	if !known {
		tool = unavailable{name: call.Name, why: "there is no tool called " + call.Name}
	}
	if call.Name == "bash" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(call.Input, &in) == nil {
			if patch, ok := edit.InterceptShell(in.Command); ok {
				call.Name, call.Input = "edit", patch
				tool = s.tools["edit"]
			}
		}
	}
	p := &pending{call: call, tool: tool, effect: tool.Classify(call.Input), sink: &callSink{s: s, turn: turn}}
	p.intent = event.ToolCall{
		ToolCallID:  call.ID,
		Tool:        call.Name,
		ToolKind:    event.ToolKindOther,
		Title:       call.Name,
		Status:      event.ToolPending,
		RawInput:    call.Input,
		StartedAtMs: time.Now().UnixMilli(),
	}
	return p
}

// runBatch runs calls together and waits for them, or for an interrupt and then
// the grace period. Whatever has not stopped by then is abandoned where it stands.
func (s *Session) runBatch(ctx context.Context, batch []*pending) {
	finished := make(chan struct{})
	var running sync.WaitGroup
	for _, p := range batch {
		running.Go(func() { s.run(ctx, p) })
	}
	go func() {
		running.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return
	case <-ctx.Done():
	}
	select {
	case <-finished:
	case <-time.After(s.lim.Grace):
	}
	s.settleAll(batch, true)
}

// run is one call. A Go error means the call broke down, and that goes to the
// model like any other result: it can often work around it, and a session that
// stopped here would lose more than the one call.
func (s *Session) run(ctx context.Context, p *pending) {
	env := tools.Env{Workspace: s.workspace, Sandbox: s.cfg.Sandbox, Sink: p.sink, Gate: s.cfg.Gate}
	err := func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("the %s tool crashed: %v", p.call.Name, r)
			}
		}()
		_, err = p.tool.Run(ctx, p.call, env)
		return err
	}()
	cancelled := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if (err == nil || cancelled) && !open(p.sink.status()) {
		return
	}
	if err == nil {
		err = errors.New("the tool reported no outcome")
	}
	p.finish(event.ToolFailed, err.Error())
}

// finish writes a call's outcome on the tool's behalf.
func (p *pending) finish(status event.ToolStatus, message string) {
	item, first := p.sink.drop()
	if !first {
		return
	}
	done := time.Now().UnixMilli()
	item.Status, item.CompletedAtMs = status, &done
	item.RawOutput = nil
	if message != "" {
		item.RawOutput, _ = json.Marshal(struct {
			Error string `json:"error"`
		}{message})
	}
	// A failure here has stopped the session, and resuming it finds this call.
	_, _ = p.sink.s.add(p.sink.turn, tools.CallItemID(p.call.ID), item)
}

// settleAll closes calls an interrupt got to first. started says they were
// running, and so may have done something by now.
func (s *Session) settleAll(batch []*pending, started bool) {
	for _, p := range batch {
		switch {
		case !open(p.sink.status()):
		case !started:
			p.finish(event.ToolCancelled, "not run: the turn was interrupted")
		case p.effect == tools.ReadOnly:
			p.finish(event.ToolCancelled, "interrupted before it finished")
		default:
			p.finish(event.ToolUnknown, "")
		}
	}
}

// open reports whether a call has yet to have an outcome.
func open(status event.ToolStatus) bool {
	return status == "" || status == event.ToolPending || status == event.ToolInProgress
}
