package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/approvalview"
	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// callSink is a call's way onto the log. Once a turn has given up on a call, its
// status is settled, and what the tool reports after that is dropped: what it says
// about itself, what it asks, which nobody would be left to act on, and the rest of
// what it would have shown, such as an edit's diff, which would land in a later turn
// as if that turn had done it. What stays true whoever is listening still counts: a
// command it moved to the background goes on being real, a taint mark only ever
// makes the session stricter, and a message it took from the inbox would be lost.
//
// Nothing stops the tool itself. It has its context, which ended with the turn, and
// a goroutine that ignores that can't be stopped from outside.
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
	request, isRequest := item.Body.(event.ApprovalRequest)
	if c.dropped && !outlivesCall(item.Body) {
		return nil
	}
	if t, ok := item.Body.(event.Taint); ok {
		return c.s.markOnce(c.turn, item.ID, t)
	}
	// The tag is omni's: a background child's requests carry its task, whatever the
	// tool or the model put there.
	if isRequest {
		request.TaskID = c.s.taskID()
		item.Body = request
	}
	_, err := c.s.add(c.turn, item.ID, item.Body)
	if err == nil && isCall {
		c.last = call
		c.s.noteDocRefusal(c.turn, call)
	}
	return err
}

// noteDocRefusal remembers the turn in which omni doc said it can't do something,
// so that the turn doesn't go looking for another tool to do it.
func (s *Session) noteDocRefusal(turn event.TurnID, call event.ToolCall) {
	if bytes.Contains(call.RawOutput, []byte(tools.DocRefusedMarker)) {
		s.docRefused.Store(string(turn))
	}
}

// outlivesCall says whether a report still counts from a call whose outcome is settled.
func outlivesCall(body event.Body) bool {
	switch body.(type) {
	case event.Task, event.Taint, event.UserMessage:
		return true
	}
	return false
}

// taskID is the task this session is to its parent, if it runs in the background.
// A child its parent waits for is a call, not a task, so it has none.
func (s *Session) taskID() event.TaskID {
	if p := s.cfg.Meta.Parent; p != nil && p.Wake != "" {
		return event.TaskID(s.cfg.Meta.ID)
	}
	return ""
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
	// alone says the call is the only one in its batch: nothing runs beside it.
	alone bool
}

// dispatch runs a response's tool calls. Every intent is durable before the first
// one runs, so nothing runs that the log doesn't know about, and a crash partway
// leaves each of them accounted for. Read-only calls run together and everything
// else alone, in the order the model gave.
//
// cut ends with ctx, and also when a person's message is sent now: then the calls
// that are safe to stop are stopped, the rest finish, and those yet to start don't.
// See now.go.
func (s *Session) dispatch(ctx, cut context.Context, turn event.TurnID, calls []provider.ToolCall) {
	if err := s.cfg.Lease.Renew(); err != nil {
		_ = s.fail(fmt.Errorf("loop: lost the lease: %w", err))
		return
	}
	// What the log says, as of the response: each of these reads only what is new.
	ids := make([]event.ToolCallID, len(calls))
	for i, c := range calls {
		ids[i] = event.ToolCallID(c.ID)
	}
	names, err := s.proj.CallNamesOf(s.logCtx, s.cfg.Log, ids)
	if err == nil {
		s.callNames = names
		var shows bool
		shows, err = s.proj.ShowsImages(s.logCtx, s.cfg.Log)
		s.showImages = s.cfg.ImageRoot != "" && shows
	}
	if err == nil {
		err = s.readTaint(s.logCtx)
	}
	if err != nil {
		_ = s.fail(fmt.Errorf("loop: read the log: %w", err))
		return
	}
	if s.noteStale(turn, calls) != nil || s.noteRunningTasks(turn) != nil {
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
			s.settleAll(batch, false, false)
			continue
		}
		if cut.Err() != nil {
			s.settleAll(batch, false, true)
			continue
		}
		s.runBatch(ctx, cut, batch)
	}
	if cutOff(ctx, cut) {
		_ = s.endCutRequests(turn, calls)
	}
}

// endCutRequests ends the questions of calls a message sent now cut off, which
// nothing is waiting on any more. A call that finished had its answer.
func (s *Session) endCutRequests(turn event.TurnID, calls []provider.ToolCall) error {
	entries, err := s.cfg.Log.Read(s.logCtx, 0, 0)
	if err != nil {
		return s.fail(fmt.Errorf("loop: read the log: %w", err))
	}
	ids := map[event.ToolCallID]bool{}
	for _, c := range calls {
		id, ok := s.callNames[event.ToolCallID(c.ID)]
		if !ok {
			id = event.ToolCallID(c.ID)
		}
		ids[id] = true
	}
	for _, r := range Unanswered(entries) {
		if r.ToolCallID != "" && ids[r.ToolCallID] {
			if err := s.endRequest(turn, r, s.cutReason(turn)); err != nil {
				return err
			}
		}
	}
	return nil
}

// noSuchTool is what a model reads when it calls a tool it made up: what there is
// instead, as a model often guessed the name of one it has, or of an MCP tool.
func (s *Session) noSuchTool(name string) string {
	names := slices.Sorted(maps.Keys(s.tools))
	why := fmt.Sprintf("there is no tool called %s. The tools are: %s", name, strings.Join(names, ", "))
	if _, ok := s.tools["mcp"]; ok {
		why += ". An MCP server's tools are called through mcp"
	}
	return why
}

// answerCut answers the calls of a response that ran out of output tokens. None of
// them runs: a cut call's arguments are gone, and a whole one belongs to a response
// that didn't finish. Each is answered as failed, saying why, so that the model sends
// less at once. limit is the request's output limit, 0 if it named none.
func (s *Session) answerCut(turn event.TurnID, cut []provider.CutCall, limit int) error {
	ids := make([]event.ToolCallID, len(cut))
	for i, c := range cut {
		ids[i] = event.ToolCallID(c.ID)
	}
	names, err := s.proj.CallNamesOf(s.logCtx, s.cfg.Log, ids)
	if err != nil {
		return err
	}
	s.callNames = names
	reached := "its output limit"
	if limit > 0 {
		reached = fmt.Sprintf("the output limit of %d tokens", limit)
	}
	seen := map[string]bool{}
	for _, c := range cut {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		id, ok := names[event.ToolCallID(c.ID)]
		if !ok {
			id = event.ToolCallID(c.ID)
		}
		why := "not run: your response hit " + reached + " before this call was complete. " +
			"Send it again in smaller pieces: for a large file, write part of it and add the rest with further edits."
		if c.Whole {
			why = "not run: your response hit " + reached + " after this call, so the response was cut off. " +
				"Send the call again if it is still needed, and keep what goes with it shorter."
		}
		output, err := json.Marshal(struct {
			Error string `json:"error"`
		}{why})
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		item := event.ToolCall{
			ToolCallID:    id,
			Tool:          c.Name,
			ToolKind:      event.ToolKindOther,
			Title:         tools.PendingTitle(s.tools[c.Name], c.Name),
			Status:        event.ToolFailed,
			RawInput:      tools.LoggedInput(s.tools[c.Name], c.Arguments),
			RawOutput:     output,
			StartedAtMs:   now,
			CompletedAtMs: &now,
		}
		if _, err := s.add(turn, tools.CallItemID(id), item); err != nil {
			return err
		}
	}
	return nil
}

// outputLimit reads the response limit a request body set, 0 if it set none.
func outputLimit(body []byte) int {
	var p struct {
		MaxTokens       int `json:"max_tokens"`
		MaxOutputTokens int `json:"max_output_tokens"`
	}
	if json.Unmarshal(body, &p) != nil {
		return 0
	}
	return max(p.MaxTokens, p.MaxOutputTokens)
}

// resolve works out what a call really is. A patch sent to the shell, which GPT
// models do out of habit, is an edit, and goes through the edit engine. A trash
// command goes through the trash tool, in the daemon, where the Trash can be
// reached.
func (s *Session) resolve(turn event.TurnID, c provider.ToolCall) *pending {
	id, ok := s.callNames[event.ToolCallID(c.ID)]
	if !ok {
		id = event.ToolCallID(c.ID)
	}
	call := tools.Call{ID: id, Name: c.Name, Input: c.Arguments}
	tool, known := s.tools[call.Name]
	if !known {
		tool = unavailable{name: call.Name, why: s.noSuchTool(call.Name)}
	}
	if call.Name == "bash" {
		var in struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(call.Input, &in) == nil {
			if patch, ok := edit.InterceptShell(in.Command); ok {
				call.Name, call.Input = "edit", patch
				tool = s.tools["edit"]
			} else if paths, ok := tools.InterceptTrash(in.Command, s.workspace); ok {
				// The trash tool has no entry in the tool list, which every request
				// carries: the model is told of the command, in the turn's context.
				call.Name, call.Input = tools.TrashToolName, paths
				tool = edit.JudgeTrash(s.cfg.Trash, s.workspace, paths)
			} else if s.docRefused.Load() == string(turn) && tools.DocHunt(in.Command) {
				// omni doc said it can't do this, in this turn: looking for or installing
				// another program for it is refused here, not left to the wording alone.
				tool = unavailable{name: call.Name, why: tools.DocHuntRefused}
			} else if why, refused := tools.TrashMisuse(in.Command); refused {
				// Nothing of it runs and nobody is asked: the agent is told to send
				// trash on its own, which is asked about as the trash tool.
				tool = unavailable{name: call.Name, why: why}
			}
		}
	}
	p := &pending{call: call, tool: tool, effect: tool.Classify(call.Input), sink: &callSink{s: s, turn: turn}}
	p.intent = event.ToolCall{
		ToolCallID:  call.ID,
		Tool:        call.Name,
		ToolKind:    event.ToolKindOther,
		Title:       tools.PendingTitle(tool, call.Name),
		Status:      event.ToolPending,
		RawInput:    tools.LoggedInput(tool, call.Input),
		StartedAtMs: time.Now().UnixMilli(),
	}
	return p
}

// runBatch runs calls together and waits for them, or for an interrupt and then
// the grace period. Whatever has not stopped by then is abandoned where it stands.
// A batch is read-only calls, or one call that isn't (see dispatch), so either all of
// it runs until cut, or none of it does, and a message sent now waits for it.
func (s *Session) runBatch(ctx, cut context.Context, batch []*pending) {
	runCtx, stopped := ctx, ctx.Done()
	if !slices.ContainsFunc(batch, func(p *pending) bool { return !runsUntilCut(p.effect) }) {
		runCtx, stopped = cut, cut.Done()
	}
	finished := make(chan struct{})
	var running sync.WaitGroup
	for _, p := range batch {
		p.alone = len(batch) == 1
	}
	for _, p := range batch {
		running.Go(func() { s.run(ctx, runCtx, p) })
	}
	go func() {
		running.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return
	case <-stopped:
	}
	select {
	case <-finished:
	case <-time.After(s.lim.Grace):
	}
	s.settleAll(batch, true, cutOff(ctx, runCtx))
}

// run is one call. A Go error means the call broke down, and that goes to the
// model like any other result: it can often work around it, and a session that
// stopped here would lose more than the one call. ctx is the call's, which a message
// sent now can end, and turn is its turn's.
func (s *Session) run(turn, ctx context.Context, p *pending) {
	id := p.sink.turn
	defer s.cutIfStopped(id)
	env := tools.Env{Turn: id, Workspace: s.workspace, Sandbox: s.cfg.Sandbox, Sink: p.sink, Gate: s.heardGate(id), Policy: s.check, Secrets: s.cfg.Secrets, Documents: s.cfg.Documents,
		Tainted:  func(context.Context) bool { t, _ := s.taintNow(); return t },
		Withheld: func(req event.ApprovalRequest) error { return s.withheld(id, req) }}
	if s.showImages {
		env.Images = &tools.ImageStore{Root: s.cfg.ImageRoot, Session: s.cfg.Meta.ID, LongEdge: s.cfg.ImageLongEdge}
	}
	if s.cfg.ImageRoot != "" {
		env.Captures = &tools.CaptureStore{Root: s.cfg.ImageRoot, Session: s.cfg.Meta.ID}
	}
	// What stops here never started, which an interrupt mustn't leave in doubt.
	var preview tools.EditPreview
	runCtx := ctx
	lane, unasked, err := s.unasked(ctx, p, env)
	if unasked {
		env.Sandbox = lane
	} else if err == nil {
		preview, runCtx, err = s.authorize(ctx, p, env)
	}
	if preview != nil {
		defer preview.Discard() // nothing, once it has been put in place
	}
	if err != nil {
		status, why := event.ToolFailed, err.Error()
		if ctx.Err() != nil {
			status = event.ToolCancelled
		}
		if cutOff(turn, ctx) {
			why, _ = s.cutTexts(id)
		}
		p.finish(status, why)
		return
	}
	// Approved after a message sent now: it is too late to start. A preview that came
	// with the yes is discarded, as nothing will put it in place.
	if cutOff(turn, ctx) {
		notRun, _ := s.cutTexts(id)
		p.finish(event.ToolCancelled, notRun)
		return
	}
	var trashed []trash.Moved
	after := s.checkpoint(p)
	defer func() { after(trashed) }()
	err = func() (err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("the %s tool crashed: %v", p.call.Name, r)
			}
		}()
		// An edit a person was shown is put in place as it was shown, or not at all.
		if bash, ok := p.tool.(*tools.Bash); ok && preview != nil {
			_, err = bash.RunPreviewed(ctx, p.call, env, preview)
			return err
		}
		var res tools.Result
		res, err = p.tool.Run(runCtx, p.call, env)
		trashed = res.Trashed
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

// check puts a query to policy as this session. The session and its taint are stated
// here, so a tool can't say otherwise. If the log can't say whether the session is
// tainted there is no answer, and whatever asked doesn't go ahead.
func (s *Session) check(ctx context.Context, q policy.Query) (policy.Verdict, error) {
	if s.cfg.Meta.Role == event.RoleWake && (q.Subject.Type != policy.SubjectTool || (q.Subject.Tool != "read" && q.Subject.Tool != "search") ||
		// A wake through a project link that doesn't grant read answers from its
		// history alone.
		(s.cfg.Meta.Wake != nil && s.cfg.Meta.Wake.NoReads)) {
		return policy.Verdict{Decision: policy.Deny, Source: "wake role"}, nil
	}

	if err := s.readTaint(ctx); err != nil {
		return policy.Verdict{}, fmt.Errorf("loop: read the session's taint: %w", err)
	}
	q.Session, q.Tainted, q.TaintedBy = s.cfg.Meta.ID, s.tainted.Load(), s.taintKinds()
	return s.cfg.Policy.Check(ctx, q)
}

// readTaint brings the session's taint up to date from what the log has added since
// the last look. A mark can land while a batch of calls is running, and a stale no is
// the one wrong answer. Taint never clears, but a tainted session can still take in a
// new kind of content, which a stale list would leave out, so it always looks.
func (s *Session) readTaint(ctx context.Context) error {
	entries, err := s.cfg.Log.Read(ctx, s.taintRead.Load(), 0)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if t, ok := e.Item.Body.(event.Taint); ok {
			s.markTaint(t)
		}
	}
	if n := len(entries); n > 0 {
		s.taintRead.Store(entries[n-1].Seq + 1)
	}
	return nil
}

// markOnce writes a tool's taint mark, unless the log already has one for that way
// in, so a log says each way in once however often it is taken, run after run. A
// mark that can't be written is an error, and the tool shows nothing.
func (s *Session) markOnce(turn event.TurnID, id event.ItemID, t event.Taint) error {
	s.marking.Lock()
	defer s.marking.Unlock()
	if err := s.readTaint(s.logCtx); err != nil {
		return err
	}
	s.taintMu.Lock()
	marked := s.taintFrom[t.Source]
	s.taintMu.Unlock()
	if marked {
		return nil
	}
	if _, err := s.add(turn, id, t); err != nil {
		return err
	}
	s.markTaint(t)
	return nil
}

// markTaint notes a taint mark the log has. Marking twice is harmless.
func (s *Session) markTaint(t event.Taint) {
	s.taintMu.Lock()
	defer s.taintMu.Unlock()
	s.tainted.Store(true)
	if s.taintFrom == nil {
		s.taintFrom = map[string]bool{}
	}
	s.taintFrom[t.Source] = true
	if k := t.Known(); !slices.Contains(s.taintedBy, k) {
		s.taintedBy = append(s.taintedBy, k)
	}
}

// taintKinds is what has tainted the session, as of the latest look.
func (s *Session) taintKinds() []event.TaintKind {
	s.taintMu.Lock()
	defer s.taintMu.Unlock()
	return slices.Clone(s.taintedBy)
}

// taintNow is the session's taint as the log has it now, for a browser step working
// out where its words come from. If the log can't be read it is tainted by who knows
// what, which is the strict answer.
func (s *Session) taintNow() (bool, []event.TaintKind) {
	if err := s.readTaint(s.logCtx); err != nil {
		return true, nil
	}
	return s.tainted.Load(), s.taintKinds()
}

// noteRunningTasks tells a person, once, what the gate can't reach: commands from
// before the session was tainted go on as they were. Nothing the session does can get
// at them now without an approval, as stdin and signals are bash calls, but a person
// should know they are there, as only a person would stop one.
func (s *Session) noteRunningTasks(turn event.TurnID) error {
	if !s.tainted.Load() || s.tasksNoted.Swap(true) {
		return nil
	}
	running := s.procs.RunningTasks()
	if len(running) == 0 {
		return nil
	}
	names := make([]string, len(running))
	for i, id := range running {
		names[i] = string(id)
	}
	_, err := s.notify(turn, "warn", NoticeTaintedTasks,
		"this session is tainted, and commands it started earlier are still running with the access they had: "+strings.Join(names, ", "))
	return err
}

// authorize settles whether a call may run. This is the one place every tool passes
// through, so none has to remember to. A call that can't run has nothing to decide.
//
// A bash call that is a plain `omni doc edit`, and that a person is to be asked
// about, is previewed first, so the question shows what the edit changes. The
// preview comes back with a yes, and the call is then run by putting that preview in
// place: see tools.PreviewBashEdit.
func (s *Session) authorize(ctx context.Context, p *pending, env tools.Env) (tools.EditPreview, context.Context, error) {
	if _, cannotRun := p.tool.(unavailable); cannotRun {
		return nil, ctx, nil
	}
	_, bash := p.tool.(*tools.Bash)
	if bash && env.Gate != nil {
		if esc, ok := tools.BashEscalation(p.call.Input); ok {
			grant, asked, err := authorizeEscalated(ctx, p.call, esc, env)
			if err != nil {
				return nil, ctx, err
			}
			ctx = tools.WithEscalation(ctx, grant)
			if asked {
				// The person was shown the whole call, deletes and all: one press, one yes.
				return nil, ctx, nil
			}
			return nil, ctx, s.askBeforeDeleting(ctx, p.call, p.tool, env)
		}
	}
	preview, asked, err := authorizeCall(ctx, p.call, p.tool, env, bash)
	if err != nil || asked {
		// A call policy put to the person was shown to them as it is, deletes and all,
		// and one press is one yes: they aren't asked about it twice.
		return preview, ctx, err
	}
	if err := s.askBeforeDeleting(ctx, p.call, p.tool, env); err != nil {
		if preview != nil {
			preview.Discard()
		}
		return nil, ctx, err
	}
	return preview, ctx, nil
}

// unasked is the sandbox a call runs in without asking anyone, in a session that has
// read outside content, and false for a call that goes to authorize as ever.
//
// In such a session omni's floor asks before every command and edit, so that nothing
// new leaves the machine and nothing changes the person's files without a yes. A call
// held where it can do neither needs no yes: a command with no network, no socket,
// and nothing to write but the session's unasked folder, or an edit of a file in
// that folder. Reading is as it was, as the session is already tainted.
//
// That holds only where the floor is all that asks. Policy is asked as ever, with the
// taint and without it: the call goes this way only when the answer without the taint
// is a plain allow and the answer with it is exactly the floor's ask for this tool.
// Any rule a person, an org or a repo wrote that asks or denies, any budget, an
// escalation, a task, a command for the background, or one that says ask_person is
// asked as ever. So is a call beside another in its batch, or while a task is
// running: what runs with network or a person's yes is not to be fed by one that
// runs without either.
func (s *Session) unasked(ctx context.Context, p *pending, env tools.Env) (tools.Sandbox, bool, error) {
	if !p.alone || s.cfg.Meta.Role != "" || env.Gate == nil {
		return nil, false, nil
	}
	view, ok := s.cfg.Sandbox.(tools.UnaskedSandbox)
	if !ok {
		return nil, false, nil
	}
	switch p.tool.(type) {
	case *tools.Bash:
		if !tools.UnaskedBash(p.call.Input) || tools.WritesDocument(p.call.Input) {
			return nil, false, nil
		}
	case *edit.Tool:
		if _, ok := edit.OnePath(p.call.Input); !ok {
			return nil, false, nil
		}
	default:
		return nil, false, nil
	}
	// Nor beside what an earlier command left running, out of sight, with the
	// network or the yes it had: for the rest of the session.
	if len(s.procs.RunningTasks()) > 0 || s.procs.LeftBehind() {
		return nil, false, nil
	}
	q := policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: p.call.Name, Command: string(p.call.Input)}}
	tainted, err := s.check(ctx, q)
	if err != nil {
		return nil, false, err
	}
	if !tainted.FloorAsks(p.call.Name) {
		return nil, false, nil
	}
	q.Session = s.cfg.Meta.ID
	clean, err := s.cfg.Policy.Check(ctx, q)
	if err != nil {
		return nil, false, err
	}
	if clean.Decision != policy.Allow || len(clean.Budgets) != 0 {
		return nil, false, nil
	}
	lane, ok := view.Unasked()
	if !ok {
		return nil, false, nil
	}
	if path, ok := edit.OnePath(p.call.Input); ok && p.call.Name == "edit" {
		// An edit elsewhere is the person's file: it is asked about, not refused.
		if lane.CheckWrite(path) != nil {
			return nil, false, nil
		}
	}
	return lane, true, nil
}

// maxOpenAsked is how many hosts one escalated command's question can open, as
// askEgress asks about at most so many after a command.
const maxOpenAsked = 4

// authorizeEscalated asks once about a native bash call that asks to leave the
// sandbox, where it would otherwise be asked twice: by the floor about the call (in a
// tainted session) and about its escalation. Both are put to policy as they always
// are, and the stricter answer stands: either's no is a no, and either's "only a
// person" makes the one question a person's. The question shows the call's whole
// input. For network access, the sites the command reads from, as omni follows it,
// that the person could otherwise only open after it failed are named in the question,
// and opened, the session marked first, only on its yes. The yes is a grant for this
// call and input alone, which the bash tool takes in place of asking again.
func authorizeEscalated(ctx context.Context, call tools.Call, esc tools.Escalated, env tools.Env) (grant tools.EscalationGrant, asked bool, err error) {
	command, access := esc.Command, esc.Access
	plain, err := env.Check(ctx, policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: call.Name, Command: string(call.Input)}})
	if err != nil {
		return tools.EscalationGrant{}, false, err
	}
	switch {
	case plain.Decision == policy.Allow && len(plain.Budgets) == 0, plain.Decision.Asks() && len(plain.Budgets) == 0:
	case plain.Decision == policy.Allow || plain.Decision.Asks():
		// A budget is counted where permit counts it: ask the usual way.
		_, asked, err := authorizeCall(ctx, call, nil, env, false)
		return tools.EscalationGrant{}, asked, err
	default:
		return tools.EscalationGrant{}, false, fmt.Errorf(DeniedText+"the %s call (%s)", call.Name, plain.Source)
	}
	escalated, err := env.Check(ctx, policy.Query{Subject: event.Subject{Type: policy.SubjectTool, Tool: "bash", Command: command, Escalation: access}})
	if err != nil {
		return tools.EscalationGrant{}, false, err
	}
	if !escalated.Decision.Asks() {
		return tools.EscalationGrant{}, false, fmt.Errorf("local policy does not allow %s access (%s), so the command did not run", access, escalated.Source)
	}
	var hosts []string
	if e, ok := env.Sandbox.(tools.EgressAsk); ok && access == tools.EscalateNetwork {
		for _, h := range describe.Hosts(command) {
			if len(hosts) < maxOpenAsked && e.Askable(h) {
				hosts = append(hosts, h)
			}
		}
	}
	req := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + call.ID),
		ToolCallID: call.ID,
		Subject:    event.Subject{Type: policy.SubjectTool, Tool: "bash", Command: string(call.Input), Escalation: access, Hosts: hosts},
		Title:      tools.EscalationTitle(access, env.Sandbox),
		ReasonCode: event.ReasonSandboxEscalation,
		// Only this field carries the model's words, which a client shows as the
		// agent's, apart from omni's: the rest is checked above or fixed here.
		Justification: esc.Justification,
		Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	if plain.Decision == policy.Person || escalated.Decision == policy.Person {
		req.ReasonCode = event.ReasonPersonOnly
	}
	req.Subject.Unasked = tools.UnaskedFiles(env.Sandbox)
	if err := fitsAsk(env, req); err != nil {
		return tools.EscalationGrant{}, false, err
	}
	decision, err := tools.Ask(ctx, event.ItemID(call.ID+"-approval"), req, env)
	if err != nil {
		return tools.EscalationGrant{}, false, err
	}
	if decision.Decision != event.AllowOnce {
		return tools.EscalationGrant{}, false, fmt.Errorf("%s access was not approved, so the command did not run.%s", access, decision.Said())
	}
	if err := tools.OpenHosts(env, hosts); err != nil {
		return tools.EscalationGrant{}, false, fmt.Errorf("omni couldn't record this session's taint, so the command did not run: %w", err)
	}
	return tools.GrantEscalation(call, access), true, nil
}

// AuthorizeCall is policy's say on a call of a tool, and a person's where policy asks
// for one, through env's gate. Another front that runs a native tool's work, such as a
// wrapped agent's bridge, calls this with the native tool's name, so that the same
// rules answer it. It never previews: a front that then runs the command would make
// the edit again, rather than the one a person was shown.
func AuthorizeCall(ctx context.Context, call tools.Call, env tools.Env) error {
	_, _, err := authorizeCall(ctx, call, nil, env, false)
	return err
}

// authorizeCall is AuthorizeCall (tool is nil for a front that has none), previewing a bash call's document edit when
// previewBash says the caller will put the preview in place on a yes. asked says a
// person said yes to the call.
func authorizeCall(ctx context.Context, call tools.Call, tool tools.Tool, env tools.Env, previewBash bool) (preview tools.EditPreview, asked bool, err error) {
	// A browser tool offered to the model directly is judged as the mcp call it is.
	name := call.Name
	if tool != nil {
		name = tools.PolicyName(tool, name)
	}
	subject := event.Subject{Type: policy.SubjectTool, Tool: name, Command: string(call.Input)}
	verdict, err := env.Check(ctx, policy.Query{Subject: subject})
	if err != nil {
		return nil, false, err
	}
	title := fmt.Sprintf("Local policy asks before this session uses %s (%s).", name, verdict.Source)
	if verdict.TaintGate() {
		title = policy.TaintGateTitle(name)
	}
	req := event.ApprovalRequest{
		ApprovalID: event.ApprovalID("apr-" + call.ID + "-policy"),
		ToolCallID: call.ID,
		Subject:    subject,
		Title:      title,
	}
	if name == "mcp" || name == "mcp_script" {
		// The question is on the log, and a browser call's typed text and address
		// queries aren't to be there. Policy was judged on the call
		// itself, above.
		if tool != nil {
			req.Subject.Command = string(tools.LoggedInput(tool, call.Input))
		} else {
			req.Subject.Command = string(event.ScrubJSON(event.WithholdTypedCall(call.Input)))
		}
	}
	// Only a question gets a preview: an allow runs the command as it is, and a deny
	// runs nothing, so neither pays for one.
	if previewBash && asks(verdict) && env.Gate != nil {
		if preview, err = tools.PreviewBashEdit(ctx, call, env); err != nil {
			return nil, false, err
		}
	}
	if preview != nil {
		doc := preview.Preview()
		req.Subject.Document = &doc
	}
	if name == "bash" && preview == nil {
		// A command can run what steps nobody was asked about wrote, which its
		// question can't show: it says how many there are. A previewed edit runs
		// nothing: its yes puts the change shown in place.
		req.Subject.Unasked = tools.UnaskedFiles(env.Sandbox)
	}
	if err := permit(ctx, env, verdict, event.ItemID(call.ID+"-approval-policy"), req, "the "+call.Name+" call"); err != nil {
		if preview != nil {
			preview.Discard()
		}
		return nil, false, err
	}
	return preview, asks(verdict), nil
}

// asks says permit puts a verdict to a person.
func asks(v policy.Verdict) bool {
	return v.Decision.Asks() || (v.Decision == policy.Allow && len(v.Budgets) > 0)
}

// DeniedText starts the error of a call policy refused, which is how a reader of the
// log tells a safety check's no from a tool that failed.
const DeniedText = "local policy does not allow "

// permit acts on a verdict. what names the action in the error that stops it, which
// the model reads.
func permit(ctx context.Context, env tools.Env, verdict policy.Verdict, id event.ItemID, req event.ApprovalRequest, what string) error {
	switch {
	case verdict.Decision == policy.Allow && len(verdict.Budgets) == 0:
		return nil
	case verdict.Decision == policy.Allow, verdict.Decision.Asks():
		// An allow with a budget nothing counts would be an allow without one.
	default:
		return fmt.Errorf(DeniedText+"%s (%s)", what, verdict.Source)
	}
	if env.Gate == nil {
		return fmt.Errorf("local policy asks about %s, and this session has nobody to ask, so it did not happen", what)
	}
	req.ReasonCode = event.ReasonPolicy
	if verdict.Decision == policy.Person {
		req.ReasonCode = event.ReasonPersonOnly
	}
	req.Options = []event.ApprovalOption{event.AllowOnce, event.RejectOnce}
	if err := fitsAsk(env, req); err != nil {
		return err
	}
	decision, err := tools.Ask(ctx, id, req, env)
	if err != nil {
		return err
	}
	if decision.Decision != event.AllowOnce {
		return fmt.Errorf("%s was not approved, so it did not happen.%s", what, decision.Said())
	}
	return nil
}

// tooLongToAsk starts what the agent is told of a step its person couldn't be shown.
const tooLongToAsk = "this step is too long for the person to check in omni's approval dialog, so they were not asked and it did not run. "

// errTooLongToAsk is that for a command.
var errTooLongToAsk = errors.New(tooLongToAsk + "Split it into smaller steps, each a short command that does one thing, and try again")

// errTooLongToAskFile is that for an edit of a text file. Told only to split, a model
// wrote a table to six scratch files and then joined them: seven questions, and the
// joined table was still too long to ask about.
var errTooLongToAskFile = errors.New(tooLongToAsk + "Write a shorter first part straight into the finished file and add the rest to it with later edits. " +
	"Never write pieces to join afterwards: the person is asked about every one of them, and about joining them. " +
	"If this was a file of edits for omni doc, don't write one: give omni doc edit a few rows at a time in the command itself, as --edit '<json>'")

// errTooLongToAskDoc is that for an omni doc edit whose change omni couldn't work out
// before asking, so what was too long is the command itself.
var errTooLongToAskDoc = errors.New(tooLongToAsk + "omni couldn't show this omni doc edit as the change it makes, only as a command, which takes far more room. " +
	"Run it as one plain omni doc edit and nothing else, with the edit in the command itself as --edit '<json>' and only a few rows in it. Don't write the edits to files first: the person is asked about each of those too")

// changesTooMuch starts what the agent is told of a document edit the person couldn't be
// shown: what was too long is its change, so splitting the command line wouldn't help.
const changesTooMuch = "this edit changes more than the person can check at once in omni's approval dialog, so they were not asked and nothing was changed. "

// errTooLongToShowChange is that for an edit that isn't only cells' values, such as an
// inserted column, which moves every cell after it: what is too long is all it moves,
// so the agent is steered to an edit that moves nothing.
var errTooLongToShowChange = errors.New(changesTooMuch +
	"Make the change without moving what is there: to add a column or a row, set its cells after the last one instead of inserting it. " +
	"If it sets cells and does something else too, such as a format or a new sheet, set the cells in an edit of their own, which takes the least room, and try again")

// maxPartsNamed is how many parts of a split table the agent is told of: the rest go
// the same way.
const maxPartsNamed = 4

// tooLongTable is what the agent is told of a table of cells the person couldn't be
// shown whole: the parts of it that fit, worked out as the question itself would be, so
// the next try isn't a guess that is refused too.
func tooLongTable(req event.ApprovalRequest, tainted bool) error {
	parts, tooLong := approvalview.Split(req, tainted)
	switch {
	case tooLong != "":
		return errors.New(changesTooMuch + "Splitting it won't help: " + tooLong + " is too long to show even by itself. Shorten what goes in that cell, or tell the person it couldn't be saved")
	case len(parts) == 0:
		return errTooLongToShowChange
	}
	named, more := parts, ""
	if len(named) > maxPartsNamed {
		named, more = named[:maxPartsNamed], ", and so on with the rest"
	}
	return fmt.Errorf(changesTooMuch+"Make it %d edits instead, one after another: %s%s. "+
		"Each is one set straight into the workbook, given in the command itself as --edit '<json>', with the hash the edit before it gave. "+
		"Don't write the rows to scratch files first: the person is asked about each of those too", len(parts), strings.Join(named, "; then "), more)
}

// fitsAsk refuses a question that only the person can answer, in omni's own dialog,
// when the dialog couldn't show all of it: the person would be shown a step they
// can't allow, with nothing to do but say no. The agent is told how to split it instead,
// and the person is told it happened. It only ever asks less of a yes: what isn't
// asked doesn't run.
func fitsAsk(env tools.Env, req event.ApprovalRequest) error {
	tainted := env.Tainted != nil && env.Tainted(context.Background())
	if !tainted && req.ReasonCode != event.ReasonPersonOnly {
		return nil
	}
	if approvalview.Fits(req, tainted) {
		return nil
	}
	note := event.Notice{Level: "warn", Code: NoticeTooLongToAsk,
		Text: "omni didn't ask you about a step too long to show you whole, and told the agent to split it into smaller steps."}
	if err := env.Sink.Emit(event.Item{ID: event.ItemID("note:too-long:" + string(req.ApprovalID)), Version: event.Version, Body: note}); err != nil {
		return err
	}
	if d := req.Subject.Document; d != nil {
		return tooLongTable(req, tainted)
	}
	switch {
	case req.Subject.Tool == "edit":
		return errTooLongToAskFile
	case strings.Contains(req.Subject.Command, "omni doc edit"):
		return errTooLongToAskDoc
	}
	return errTooLongToAsk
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
	// An edit refused while it was being worked out, before anyone is asked, ends
	// here and never reports for itself.
	p.sink.s.noteDocRefusal(p.sink.turn, item)
}

// settleAll closes calls an interrupt got to first. started says they were
// running, and so may have done something by now. now says it was a person's message
// sent now, and not an interrupt, which only ever gets to read-only calls running.
func (s *Session) settleAll(batch []*pending, started, now bool) {
	for _, p := range batch {
		notRun, cut := s.cutTexts(p.sink.turn)
		switch {
		case !open(p.sink.status()):
		case !started && now:
			p.finish(event.ToolCancelled, notRun)
		case !started:
			p.finish(event.ToolCancelled, "not run: the turn was interrupted")
		case p.effect == tools.ReadOnly && now:
			p.finish(event.ToolCancelled, cut)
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
