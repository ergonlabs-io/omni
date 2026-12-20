package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// What a person can see of a run: how it is going or how it went, and what happened
// along the way, in words. All of it is read from the logs of the run's sessions, and
// nothing here decides or answers anything.

const (
	// stopGrace is how long a run that has hit its time limit has to wind down after
	// being interrupted, before it is ended the hard way.
	stopGrace = 30 * time.Second

	runSteps  = 60
	stepBytes = 200
	// answerBytes is how much of the model's last words a run keeps.
	answerBytes = 1500

	timedOutAsking  = "waiting for your approval timed out"
	timedOutWorking = "it ran longer than its time limit"
	overSpent       = "it reached the most it may use in one run"
)

// runReport is what the logs say about one run.
type runReport struct {
	steps   []schedule.RunStep
	answer  string
	blocked int  // steps a safety check stopped
	waiting bool // a question is waiting for a person
	stopped bool // a person stopped it
	done    bool // its turn finished
}

// report reads a run's session, and every session it started, from where the run began.
func (e *scheduler) report(ctx context.Context, session event.SessionID, from uint64) runReport {
	var r runReport
	seen := map[event.SessionID]bool{}
	queue := []event.SessionID{session}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		l, err := e.s.hub.use(ctx, id)
		if err != nil {
			continue // a session that has gone has nothing more to say
		}
		view := l.w.view()
		start := uint64(0)
		if id == session {
			start = from
		}
		var entries []event.Entry
		if w, err := localWriter(ctx, l.w); err == nil {
			entries, _ = w.Read(ctx, start, 0)
		} else {
			entries, _ = e.s.cfg.Sessions.Peek(ctx, id, 0)
			entries = slices.DeleteFunc(entries, func(en event.Entry) bool { return en.Seq < start })
		}
		e.s.hub.done(l)
		r.waiting = r.waiting || len(view.pending) > 0
		r.read(entries, id == session)
		for _, child := range view.children {
			queue = append(queue, child.id)
		}
	}
	slices.SortStableFunc(r.steps, func(a, b schedule.RunStep) int { return cmp.Compare(a.AtMs, b.AtMs) })
	if extra := len(r.steps) - runSteps; extra > 0 {
		kept := slices.Clone(r.steps[:runSteps/2])
		kept = append(kept, schedule.RunStep{Text: fmt.Sprintf("… %d more steps …", extra+1)})
		r.steps = append(kept, r.steps[len(r.steps)-runSteps/2+1:]...)
	}
	return r
}

// read adds one session's entries. top says it is the run's own session, whose turns
// and answer are the run's.
func (r *runReport) read(entries []event.Entry, top bool) {
	// A tool call is written again as it goes, so only its latest counts.
	last := map[event.ItemID]int{}
	for i, en := range entries {
		last[en.Item.ID] = i
	}
	for i, en := range entries {
		if last[en.Item.ID] != i {
			continue
		}
		at := en.EmittedAtMs
		add := func(text string) {
			r.steps = append(r.steps, schedule.RunStep{AtMs: at, Text: event.Excerpt(text, stepBytes)})
		}
		switch b := en.Item.Body.(type) {
		case event.ToolCall:
			r.tool(b, add)
		case event.Activity:
			switch b.Outcome {
			case event.StepRefused:
				r.blocked++
				add("A safety check blocked: " + b.Text)
			default:
				add(b.Text)
			}
		case event.ApprovalRequest:
			add("Asked for your approval: " + b.Title)
		case event.ApprovalDecision:
			switch {
			case b.IsAutomatic:
				add("That question was closed without an answer")
			case b.Decision == event.AllowOnce || b.Decision == event.AllowAlways:
				add("You said yes")
			default:
				add("You said no")
			}
		case event.AssistantMessage:
			if text := partsText(b.Content); top && text != "" {
				r.answer = event.Excerpt(text, answerBytes)
			}
		case event.Notice:
			if !top {
				continue
			}
			switch b.Code {
			case loop.NoticeTurnStarted:
				r.done = false
			case loop.NoticeTurnCompleted:
				r.done = true
			case loop.NoticeTurnInterrupted, loop.NoticeCancelled:
				r.stopped = true
			case loop.NoticeTurnFailed, loop.NoticeEventHeld:
				add("Stopped with a problem: " + b.Text)
			}
		}
	}
}

func (r *runReport) tool(c event.ToolCall, add func(string)) {
	// A browser or computer step has its own line, in words about what it did.
	if c.Tool == "todo" {
		return
	}
	what := toolWords(c)
	var out struct {
		Error string `json:"error"`
		// NetworkRefused is the sandbox's own count that its proxy refused a host while
		// the step ran, so it needs no message to match: see tools.NetworkRefusedField.
		NetworkRefused bool `json:"network_refused"`
	}
	_ = json.Unmarshal(c.RawOutput, &out)
	switch {
	case out.NetworkRefused:
		r.blocked++
		add("A safety check blocked a step: " + what)
	case c.Status == event.ToolFailed && (strings.HasPrefix(out.Error, loop.DeniedText) || strings.Contains(out.Error, "this session has nobody to ask") || strings.Contains(out.Error, sandbox.ErrOutside.Error())):
		r.blocked++
		add("A safety check blocked a step: " + what)
	case c.Status == event.ToolFailed:
		add(what + " (this didn’t work)")
	default:
		add(what)
	}
}

// toolWords names what a tool call was for, without what it printed or was given
// beyond a file's name.
func toolWords(c event.ToolCall) string {
	var in struct {
		Path     string `json:"path"`
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal(c.RawInput, &in)
	file := cmp.Or(in.Path, in.FilePath)
	if file == "" && len(c.Locations) > 0 {
		file = c.Locations[0].Path
	}
	if file != "" {
		file = filepath.Base(file)
	}
	with := func(verb, without string) string {
		if file == "" {
			return without
		}
		return verb + " " + file
	}
	switch {
	case c.ToolKind == event.ToolKindRead || c.Tool == "read":
		return with("Read", "Read a file")
	case c.ToolKind == event.ToolKindEdit || c.Tool == "edit" || c.Tool == "write":
		return with("Changed", "Changed a file")
	case c.ToolKind == event.ToolKindDelete:
		return with("Deleted", "Deleted a file")
	case c.ToolKind == event.ToolKindSearch || c.Tool == "search":
		return "Searched your files"
	case c.ToolKind == event.ToolKindExecute || c.Tool == "bash":
		return "Ran a command"
	case c.ToolKind == event.ToolKindFetch:
		return "Looked something up on the web"
	}
	return "Used the " + c.Tool + " tool"
}

func partsText(parts []event.Part) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// finished is how a run that is over went.
func finished(run schedule.Run, r runReport, timedOut, overLimit, failure string, at time.Time) schedule.Run {
	run.EndedAtMs, run.Log, run.Answer = at.UnixMilli(), r.steps, r.answer
	switch {
	case timedOut != "":
		run.Status, run.Detail = schedule.RunTimedOut, timedOut
	case overLimit != "":
		run.Status, run.Detail = schedule.RunFailed, overSpent
	case strings.HasSuffix(failure, " has no model"):
		run.Status, run.Detail = schedule.RunFailed, "no AI model is set up: choose one in Settings"
	case failure != "":
		run.Status, run.Detail = schedule.RunFailed, failure
	case r.stopped:
		run.Status, run.Detail = schedule.RunStopped, "it was stopped before it finished"
	case r.blocked > 0:
		run.Status, run.Detail = schedule.RunBlocked, "it finished, but a safety check blocked a step"
	default:
		run.Status, run.Detail = schedule.RunDone, ""
	}
	return run
}

// watchRun brings a live run's record up to date, and stops one that has run past its
// time limit: it is interrupted the way a person's stop interrupts, which also answers
// no to a question waiting, and if it hasn't wound down stopGrace later it is ended.
// It reports whether the run was ended here.
func (e *scheduler) watchRun(ctx context.Context, f *firing, delivered bool) bool {
	now := e.s.now()
	r := e.report(ctx, f.session, f.from+1)
	e.mu.Lock()
	var sch schedule.Schedule
	found := e.all[f.id]
	if found != nil {
		sch = *found
	}
	stopAt, stopped := f.started.Add(f.limit), f.stopAt
	e.mu.Unlock()
	if found != nil {
		if run, ok := sch.Run(string(f.item)); ok {
			next := run
			next.Log, next.Answer, next.Status = r.steps, r.answer, schedule.RunRunning
			if r.waiting {
				next.Status = schedule.RunWaiting
			}
			if next.Status != run.Status || next.Answer != run.Answer || !slices.Equal(next.Log, run.Log) {
				e.change(f.id, func(c *schedule.Schedule) { c.Runs = c.WithRun(next) })
			}
		}
	}
	if now.Before(stopAt) {
		return false
	}
	if stopped.IsZero() {
		why := timedOutWorking
		if r.waiting {
			why = timedOutAsking
		}
		e.mu.Lock()
		f.timedOut = why
		e.mu.Unlock()
		if _, err := e.s.interruptTree(ctx, f.session, "schedule-time-limit\x00"+string(f.item), "stopped by omni: "+why); err != nil {
			e.s.logf("schedule %s: stop a run past its time limit: %v", f.id, err)
			return false
		}
		e.mu.Lock()
		f.stopAt = now
		e.mu.Unlock()
		return false
	}
	if now.Before(stopped.Add(stopGrace)) {
		return false
	}
	// Only a session the run started is the run's to end.
	if f.own {
		if _, err := e.s.cancelTree(ctx, f.session, "schedule-time-limit-end\x00"+string(f.item)); err != nil {
			e.s.logf("schedule %s: end a run past its time limit: %v", f.id, err)
		}
	}
	if found == nil {
		if !delivered {
			if err := e.withdraw(ctx, f.session, f.item); err != nil {
				e.s.logf("schedule %s: take back its prompt: %v", f.id, err)
			}
		}
		e.mu.Lock()
		delete(e.firings, f.session)
		e.mu.Unlock()
		return true
	}
	e.end(ctx, sch, f, "", delivered)
	return true
}

// missed records times that went by with nothing running.
func missed(c *schedule.Schedule, slot time.Time, times int, why string, now time.Time) {
	if times < 1 {
		return
	}
	c.Runs = c.WithRun(schedule.Run{
		ID: "missed:" + slotKey(slot), SlotMs: slot.UnixMilli(), EndedAtMs: now.UnixMilli(),
		Status: schedule.RunMissed, Detail: why, Times: times,
	})
}
