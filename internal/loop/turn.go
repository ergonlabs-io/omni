package loop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// runTurn sees a turn to its notice: a new one, or the one in resumed, which a
// process that died never finished. That turn carries on under its own ID, so it has
// one end on the log and a crash during the resume changes nothing. Only a failure
// of the log comes back as an error: anything else is how the turn ended, and the
// session lives on.
func (s *Session) runTurn(ctx context.Context, resumed *startedTurn) error {
	turn := resumed
	if turn == nil {
		id := event.TurnID("turn_" + randomID())
		started, err := s.notify(id, "info", NoticeTurnStarted, "turn started")
		if err != nil {
			return err
		}
		turn = &startedTurn{id: id, seq: started.Seq}
	}
	id := turn.id
	turnCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	s.mu.Lock()
	s.turn = &activeTurn{id: id, seq: turn.seq, cancel: cancel, started: time.Now()}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.turn = nil
		s.mu.Unlock()
	}()

	// From here follow delivers anything new, so whatever this look misses is
	// follow's, and an interrupt can't fall between the two. The view has read the
	// log before, so it reads only what came since.
	var stop bool
	var priority capacity.Priority
	var taken int
	var heard heardFold
	if err := s.look(func(v *view) {
		// An urgent message that drive didn't deliver came in after it looked.
		stop = v.turns.interrupted(id) || urgentWaiting(v.mail.Pending())
		priority, taken = s.priorityOf(&v.turns), v.turns.stepsTaken(id)
		heard = v.turns.heard.of(id)
	}); err != nil {
		return err
	}
	s.resumeHeard(id, heard)
	if stop {
		cancel()
	}
	s.priority = priority
	// What the last turn's document checks found is the model's before this turn's
	// first step, so it never works on a file whose check it hasn't seen.
	s.waitDocuments(turnCtx)

	end := s.steps(turnCtx, id, taken+1)
	if err := s.failure(); err != nil {
		return err
	}
	// Nobody asked this turn to stop: the daemon is going. Its end is left unwritten
	// so that it is resumed, the same as if the daemon had crashed here. What it asked
	// ends now all the same, because nothing is left to act on an answer.
	if end.code == NoticeTurnInterrupted && s.stopping() {
		return s.endRequests(id, event.ReasonSessionStopped)
	}
	if err := s.endRequests(id, event.ApprovalReason(end.code)); err != nil {
		return err
	}
	// The turn is over however it ended, so the project's browser is free for another
	// session in the folder before anyone hears so. This session's next step takes it
	// back.
	s.mcp.LetGoOfBrowser()
	// A stopped turn takes its children with it, or a stopped parent would leave work
	// waiting that nobody can see. spawnTool.abandon does this for the child it was
	// waiting on, and this for those that were waiting on it.
	if end.code == NoticeTurnInterrupted && s.cfg.Nest != nil {
		if err := s.cfg.Nest.TurnStopped(s.logCtx); err != nil {
			if _, err := s.notify(id, "warn", NoticeChildLeft, "the turn was stopped, and a child waiting on it could not be cancelled: "+err.Error()); err != nil {
				return err
			}
		}
	}
	if err := s.turnDiff(id); err != nil {
		return err
	}
	// The guard runs beside the turn's end, not before it: a person isn't kept
	// waiting for it, and the next turn waits for it before the model goes on.
	if err := s.checkDocuments(id); err != nil {
		return err
	}
	// Everything the turn did is on the log by now, and each write was fsynced, so
	// a client told it's over can rely on what it reads.
	_, err := s.add(id, event.ItemID("note:"+randomID()), event.Notice{Level: end.level, Code: end.code, Text: end.text, Failure: end.failure})
	return err
}

// endRequests ends every request still waiting, as a turn's end or a new run finds
// them. Turns don't overlap, so whatever is waiting belongs to the one that's over.
func (s *Session) endRequests(turn event.TurnID, why event.ApprovalReason) error {
	var open []event.ApprovalRequest
	if err := s.look(func(v *view) { open = v.turns.unanswered() }); err != nil {
		return s.fail(fmt.Errorf("loop: read the log: %w", err))
	}
	for _, r := range open {
		if err := s.endRequest(turn, r, why); err != nil {
			return err
		}
	}
	return nil
}

// stopping reports whether the run is ending from outside, not because the session
// was cancelled.
func (s *Session) stopping() bool {
	return s.outer.Err() != nil && !s.over.Load()
}

// priorityOf says how soon a turn's requests go. A person is waiting on a turn their
// own message started, in a session nothing else started.
func (s *Session) priorityOf(t *turnFold) capacity.Priority {
	if p := s.cfg.Meta.Parent; p != nil {
		if p.Wake != "" {
			return capacity.Background
		}
		return capacity.Subagent
	}
	return t.priority()
}

// ending is how a turn finished.
type ending struct {
	level, code, text string
	overflow          bool                // the request was too big for the model
	failure           *event.ModelFailure // set when a model call is why it failed
}

var (
	completed   = ending{level: "info", code: NoticeTurnCompleted, text: "turn completed"}
	interrupted = ending{level: "info", code: NoticeTurnInterrupted, text: "turn interrupted"}
)

func failedTurn(format string, args ...any) ending {
	return ending{level: "error", code: NoticeTurnFailed, text: fmt.Sprintf(format, args...)}
}

// steps runs model calls and their tools, numbered from first, until the model has
// nothing to add.
func (s *Session) steps(ctx context.Context, turn event.TurnID, first int) ending {
	if err := s.refresh(s.logCtx, turn); err != nil {
		return failedTurn("%v", err)
	}
	if why := s.mcp.Missing(); why != "" {
		// A turn that ends before its first slot leaves its input looking unseen, and
		// the next one would stop here too, for ever.
		if _, err := s.add(turn, event.ItemID(fmt.Sprintf("out:%s:%d", turn, first)), event.ModelOutput{Family: s.family, Items: []json.RawMessage{}}); err != nil {
			return failedTurn("%v", err)
		}
		return failedTurn("%s", why)
	}
	if err := s.pointToOriginals(s.logCtx, turn); err != nil {
		return failedTurn("%v", err)
	}
	s.cutInARow = 0
	for n := first; ; n++ {
		if ctx.Err() != nil {
			return interrupted
		}
		// A turn the person asked to stop on its last allowed step still has its one
		// response with no tools, to tell them in words: decided here, once, so that
		// this step can't then run tools.
		final := false
		if n > s.lim.MaxSteps {
			if n > s.lim.MaxSteps+1 || !s.stopped(turn) {
				return failedTurn("stopped after %d model calls in one turn", s.lim.MaxSteps)
			}
			final = true
		}
		if end, stop := s.overLimit(ctx, turn, n); stop {
			return end
		}
		// Before the slot, so that a failure here costs nothing: the step goes ahead
		// as if nothing had been tried, and a turn only ends by reaching a model.
		if !s.answerRequest(ctx, turn) {
			s.compact(ctx, turn, compactIfDue)
		}
		if ctx.Err() != nil {
			return interrupted
		}
		end, more := s.step(ctx, turn, n, final)
		if !more {
			return end
		}
	}
}

// step is one model call and whatever it asks for. more says to go round again.
//
// Input lands on the log as it arrives, even during a response, but a model must
// not be shown a message as if it came before an answer that never saw it. So a
// response takes its place in the log first, as an empty slot, and the request
// reads up to there. An item keeps the place of its first entry, so the response
// that fills the slot comes before anything that arrived while it was being
// written. An interrupted response leaves its slot empty, which the projection
// drops, and that is how partial output stays out of later requests.
//
// A person's message sent now cuts a step off where it stands, and the turn goes
// round again with it: see now.go. The step's own context is the one it ends.
func (s *Session) step(ctx context.Context, turn event.TurnID, n int, final bool) (end ending, more bool) {
	stepCtx, uncut := s.cuttable(ctx)
	defer uncut()
	// Before the slot, as a steer would be: after the latest tool results.
	if err := s.noteWaiting(turn, n); err != nil {
		return failedTurn("%v", err), false
	}
	// A turn the person asked to stop has this one response left: see stop.go. final
	// is that response past the turn's last allowed step.
	last := final || s.stopped(turn)
	if err := s.noteStopped(turn, n); err != nil {
		return failedTurn("%v", err), false
	}
	slotID := event.ItemID(fmt.Sprintf("out:%s:%d", turn, n))
	slot, err := s.add(turn, slotID, event.ModelOutput{Family: s.family, Items: []json.RawMessage{}})
	if err != nil {
		return failedTurn("%v", err), false
	}
	s.placed(slot.Seq)
	var seen shown
	images, captures := s.loaders(&seen)
	req, err := s.proj.Build(stepCtx, s.cfg.Log, s.cfg.Lease.Epoch(), project.Policy{Through: slot.Seq - 1, Images: images, Captures: captures})
	switch {
	case cutOff(ctx, stepCtx):
		return ending{}, true
	case ctx.Err() != nil:
		return interrupted, false
	case err != nil:
		return failedTurn("build the request: %v", err), false
	}

	res, end, ok := s.call(stepCtx, turn, n, req, seen)
	if !ok {
		// Cut off for a message sent now: its slot stays empty, and what was written
		// of it is for people to read. The next step's request has the message.
		if cutOff(ctx, stepCtx) && s.failure() == nil {
			return ending{}, true
		}
		// Send it again if that made room. This step's slot stays empty.
		if end.overflow && s.compact(ctx, turn, compactOverflow) {
			return ending{}, true
		}
		if end.overflow && ctx.Err() != nil {
			return interrupted, false
		}
		return end, false
	}
	done := res.done

	// The whole response is on the log before any of it acts.
	if err := s.written(turn, n, res); err != nil {
		return failedTurn("%v", err), false
	}
	if _, err := s.add(turn, slotID, event.ModelOutput{Family: s.family, Items: done.Output}); err != nil {
		return failedTurn("%v", err), false
	}

	if last {
		// Nothing it asks for runs, and the turn ends here, whatever it said.
		if len(done.ToolCalls) > 0 {
			s.dispatch(ctx, alreadyCut(ctx), turn, done.ToolCalls)
		}
		if len(done.CutCalls) > 0 {
			if err := s.answerCut(turn, done.CutCalls, outputLimit(req.Body)); err != nil {
				return failedTurn("%v", s.fail(fmt.Errorf("loop: answer a cut-off call: %w", err))), false
			}
		}
		if ctx.Err() != nil {
			return interrupted, false
		}
		return completed, false
	}
	if len(done.ToolCalls) > 0 {
		s.dispatch(ctx, stepCtx, turn, done.ToolCalls)
		if ctx.Err() != nil {
			return interrupted, false
		}
		return end, s.failure() == nil
	}
	if done.FilledContext() {
		// What it did say stands, and what comes next needs room.
		defer func() {
			if s.failure() == nil && ctx.Err() == nil {
				s.compact(ctx, turn, compactOverflow)
			}
		}()
	}
	if len(done.CutCalls) > 0 {
		// Sending this again would run out again. The model is told, and goes on,
		// unless it keeps doing the same thing.
		limit := outputLimit(req.Body)
		if err := s.answerCut(turn, done.CutCalls, limit); err != nil {
			return failedTurn("%v", s.fail(fmt.Errorf("loop: answer a cut-off call: %w", err))), false
		}
		if s.cutInARow++; s.cutInARow >= maxCutInARow {
			return failedTurn("the model ran out of output tokens (%d) in the middle of a tool call %d times in a row", limit, s.cutInARow), false
		}
		return end, true
	}
	s.cutInARow = 0

	var unseen bool
	if err := s.look(func(v *view) { unseen = v.work.UnseenInput() }); err != nil {
		return failedTurn("%v", err), false
	}
	if unseen {
		return end, true // it came in as this response was finishing
	}
	if done.StopReason != provider.StopEnd {
		if _, err := s.notify(turn, "warn", NoticeStopped, stopText(done)); err != nil {
			return failedTurn("%v", err), false
		}
	}
	return completed, false
}

// maxCutInARow is how many responses in a row may run out of output tokens in the
// middle of a call before the turn ends. Each is told to send less, and one that
// doesn't would otherwise go on until MaxSteps, at a full response's cost each time.
const maxCutInARow = 3

// stoppedEarly starts every NoticeStopped's text, and the provider's reason follows.
const stoppedEarly = "the response stopped early: "

func stopText(done *provider.Done) string {
	reason := done.ProviderReason
	if reason == "" {
		reason = done.StopReason
	}
	return stoppedEarly + reason
}

// refusedText says whether a NoticeStopped's text is a refusal, in either family's words.
func refusedText(text string) bool {
	switch strings.TrimPrefix(text, stoppedEarly) {
	case "refusal", "content_filter":
		return true
	}
	return false
}

// written logs a response for people to read.
func (s *Session) written(turn event.TurnID, n int, res *response) error {
	if res.reasoning.Len() > 0 {
		if _, err := s.add(turn, reasoningID(turn, n), event.Reasoning{Summary: res.reasoning.String()}); err != nil {
			return err
		}
	}
	if res.text.Len() == 0 {
		return nil
	}
	phase := event.PhaseFinalAnswer
	if res.done == nil || len(res.done.ToolCalls) > 0 || len(res.done.CutCalls) > 0 {
		phase = event.PhaseCommentary
	}
	_, err := s.add(turn, messageID(turn, n), event.AssistantMessage{
		Content: []event.Part{{Type: event.PartText, Text: res.text.String()}},
		Phase:   phase,
	})
	return err
}

func messageID(turn event.TurnID, n int) event.ItemID {
	return event.ItemID(fmt.Sprintf("msg:%s:%d", turn, n))
}

func reasoningID(turn event.TurnID, n int) event.ItemID {
	return event.ItemID(fmt.Sprintf("rsn:%s:%d", turn, n))
}

// response is what came back from a model call, whole or not.
type response struct {
	done      *provider.Done
	text      strings.Builder
	reasoning strings.Builder
}

// call sends a request until it works or there's no point. Each attempt is its own
// model_call, because a failed one costs money too. Sending again is safe however
// far the last attempt got, since nothing runs but what a finished response lists.
func (s *Session) call(ctx context.Context, turn event.TurnID, n int, req project.Request, seen shown) (*response, ending, bool) {
	ref, err := s.cfg.Requests.PutRequest(req.Thread, req.Body)
	if err == nil {
		err = s.cfg.Requests.Sync(ref)
	}
	if err == nil {
		err = s.outlived(seen)
	}
	if err != nil {
		return nil, failedTurn("%v", s.fail(fmt.Errorf("loop: store request: %w", err))), false
	}
	began := time.Now()
	for attempt := 1; ; attempt++ {
		if err := s.stillAdmitted(ctx); err != nil {
			return nil, s.refused(turn, err), false
		}
		// A request that never gets a slot was never sent, so it has no model_call.
		slot, err := s.take(ctx, turn)
		if err != nil {
			return nil, interrupted, false
		}
		began = began.Add(slot.Queued()) // the retry budget is for retries
		id := event.ItemID(fmt.Sprintf("call:%s:%d:%d", turn, n, attempt))
		record := req.ModelCall(ref)
		record.QueueMs = slot.Queued().Milliseconds()
		if g, ok := s.cfg.Provider.(provider.OnGateway); ok {
			record.Gateway = g.Gateway()
		}
		if _, err := s.add(turn, id, record); err != nil {
			slot.Release()
			return nil, failedTurn("%v", err), false
		}

		res, err := s.attempt(ctx, turn, n, attempt, req, slot)
		if logErr := s.settle(ctx, turn, id, record, res, err); logErr != nil {
			return nil, failedTurn("%v", logErr), false
		}
		if err == nil {
			return res, ending{}, true
		}

		if ctx.Err() != nil {
			if err := s.written(turn, n, res); err != nil {
				return nil, failedTurn("%v", err), false
			}
			return nil, interrupted, false
		}
		var failure *provider.Error
		errors.As(err, &failure)
		wait, retry := s.retryWait(failure, attempt, began)
		s.limited(failure, wait)
		if !retry {
			if err := s.written(turn, n, res); err != nil {
				return nil, failedTurn("%v", err), false
			}
			if failure != nil && failure.Kind == provider.KindGatewayGone {
				s.gatewayGone = true
				if _, err := s.notify(turn, "error", NoticeGatewayGone, failure.Message); err != nil {
					return nil, failedTurn("%v", err), false
				}
				return nil, failedTurn("this message wasn't sent"), false
			}
			if failure != nil && failure.Kind == provider.KindEmptyResponse && n > 1 {
				// A model may have nothing to add after a tool result, and no
				// amount of asking again changes that. It is said, as what it said
				// last was said before its tools ran, and is no answer.
				if _, err := s.notify(turn, "info", NoticeEmptyAnswer, "the response after the tool results was empty"); err != nil {
					return nil, failedTurn("%v", err), false
				}
				return nil, completed, false
			}
			end := failedTurn("model call failed: %v", err)
			if text, why, ok := s.plainFailure(failure, record.Model, 0); ok {
				end.text, end.failure = text, why
			}
			end.overflow = failure != nil && failure.Kind == provider.KindContextOverflow
			return nil, end, false
		}
		text, why := fmt.Sprintf("model call failed, trying again in %s: %v", wait.Round(time.Millisecond), err), (*event.ModelFailure)(nil)
		if plain, detail, ok := s.plainFailure(failure, record.Model, wait); ok {
			text, why = plain, detail
		}
		if _, err := s.add(turn, event.ItemID("note:"+randomID()), event.Notice{Level: "warn", Code: NoticeRetry, Text: text, Failure: why}); err != nil {
			return nil, failedTurn("%v", err), false
		}
		select {
		case <-ctx.Done():
			return nil, interrupted, false
		case <-time.After(wait):
		}
	}
}

// plainFailure says a failed model call in words a person can act on, with what a
// client needs to offer the fix, and the error as it came for support. ok is false for
// a failure the loop handles without the person.
func (s *Session) plainFailure(failure *provider.Error, model string, retry time.Duration) (string, *event.ModelFailure, bool) {
	if failure == nil {
		return "", nil, false
	}
	p, ok := failure.Plain(model, retry)
	if !ok {
		return "", nil, false
	}
	why := &event.ModelFailure{
		Why:       string(p.Why),
		Provider:  p.Name,
		Host:      p.Host,
		Family:    failure.Family,
		Fix:       string(p.Fix),
		FixURL:    p.FixURL,
		RetryInMs: retry.Milliseconds(),
		Detail:    failure.Error(),
	}
	if g, ok := s.cfg.Provider.(provider.OnGateway); ok {
		why.Gateway = g.Gateway()
	}
	return p.Text, why, true
}

// CostAtListPrice is the Basis of a cost worked out from list prices.
const CostAtListPrice = "list_price"

// settle completes an attempt's model_call and logs what it used.
func (s *Session) settle(ctx context.Context, turn event.TurnID, id event.ItemID, record event.ModelCall, res *response, err error) error {
	var usage *provider.Usage
	var failure *provider.Error
	switch {
	case err == nil:
		record.Status = 200
		usage = &res.done.Usage
	case errors.As(err, &failure):
		record.Status = failure.Status
		usage = failure.Usage
		record.Flags = []string{"failed"}
	default:
		record.Flags = []string{"failed"}
	}
	if ctx.Err() != nil {
		record.Flags = []string{"interrupted"}
	}
	if _, err := s.add(turn, id, record); err != nil {
		return err
	}
	s.unchecked = true
	if usage == nil {
		return nil
	}
	// A provider needn't name the model, and what it costs goes by the name.
	model := usage.ModelUsage
	model.Model = cmp.Or(model.Model, record.Model)
	body := event.Usage{Scope: ModelCallScope, Models: []event.ModelUsage{model}}
	// What it cost goes on the log with it, at the price of the day, for a client to
	// show. A model omni has no price for has none.
	if c := ledger.DefaultPrices().UsageCost(model, time.Now()); c.Effective != nil {
		body.Cost = &event.Cost{Amount: *c.Effective, Currency: "USD", Basis: CostAtListPrice}
	}
	if usage.ContextTokens != nil {
		body.Context = &event.ContextUsage{Used: usage.ContextTokens}
		// A window [models] gives the model, under whatever name a gateway has for it.
		// The loop's own default is a guess, which shows as unknown.
		if w := s.cfg.Limits.ContextWindow; w > 0 {
			body.Context.Size = &w
		}
	}
	if _, err = s.add(turn, event.UsageItemID(id), body); err != nil {
		return err
	}
	if c, ok := s.cfg.Nest.(Charger); ok {
		c.Charged(ctx, body)
	}
	return nil
}

// ModelCallScope is the scope of a usage item that reports one model call.
const ModelCallScope = "model_call"

// emptyAttempts is how many tries an empty response gets.
const emptyAttempts = 2

// retryWait says how long to wait before trying again, if at all. The provider's
// own deadline wins over the backoff, and a deadline past the budget is the same
// as being told no.
func (s *Session) retryWait(failure *provider.Error, attempt int, began time.Time) (time.Duration, bool) {
	if failure == nil || !failure.Retryable() || attempt >= s.lim.MaxAttempts {
		return 0, false
	}
	// A model that answers nothing once may answer on a second ask. Asking more than
	// that is billed and changes nothing.
	if failure.Kind == provider.KindEmptyResponse && attempt >= emptyAttempts {
		return 0, false
	}
	wait := s.lim.Backoff
	for range attempt - 1 {
		wait *= 2
		if wait >= s.lim.MaxBackoff {
			wait = s.lim.MaxBackoff
			break
		}
	}
	wait += rand.N(wait/4 + 1)
	if !failure.RetryAt.IsZero() {
		wait = max(wait, time.Until(failure.RetryAt))
	}
	return wait, time.Since(began)+wait <= s.lim.RetryBudget
}

// limited pauses the account after a 429, for every session on it. A provider that
// names no time gets the wait this attempt would have had anyway.
func (s *Session) limited(failure *provider.Error, wait time.Duration) {
	if failure == nil || failure.Kind != provider.KindRateLimited {
		return
	}
	until := time.Now().Add(max(wait, s.lim.Backoff))
	if failure.RetryAt.After(until) {
		until = failure.RetryAt
	}
	s.cfg.Capacity.Pause(until)
}

// take waits for a slot. Nothing is held while it does, so nothing else has to wait
// for this session, and it ends with ctx. If the notice can't be written the session
// is stopping, which ends the wait too.
func (s *Session) take(ctx context.Context, turn event.TurnID) (*capacity.Slot, error) {
	ticket := capacity.Ticket{Tree: string(s.cfg.Tree), Priority: s.priority}
	return s.cfg.Capacity.Acquire(ctx, ticket, func() {
		_, _ = s.notify(turn, "info", NoticeWaiting, "waiting for model capacity")
	})
}

// send is the only place a model request leaves the session, and it takes a slot to
// do it. The stream owns the slot from here, so the slot goes back when the request
// is over and not a step later. Nothing a session waits on after that can hold one.
func (s *Session) send(ctx context.Context, req project.Request, slot *capacity.Slot) (provider.Stream, error) {
	stream, err := s.cfg.Provider.Stream(ctx, req.Request)
	if err != nil {
		slot.Release()
		return nil, err
	}
	return slotStream{stream, slot}, nil
}

// slotStream is a response that gives its slot back when it is closed.
type slotStream struct {
	provider.Stream
	slot *capacity.Slot
}

func (s slotStream) Close() error {
	defer s.slot.Release()
	return s.Stream.Close()
}

// attempt reads one response. Tool calls are for display until Done lists them.
// max_tokens is only a request to the model, so what a backend sends is bounded here.
func (s *Session) attempt(ctx context.Context, turn event.TurnID, n, attempt int, req project.Request, slot *capacity.Slot) (*response, error) {
	res := &response{}
	message, reasoning := messageID(turn, n), reasoningID(turn, n)
	if req.Side {
		message, reasoning = "", "" // nothing to show anyone
	}
	stream, err := s.send(ctx, req, slot)
	if err != nil {
		return res, err
	}
	defer stream.Close()
	size := 0
	for {
		ev, err := stream.Next()
		if errors.Is(err, io.EOF) {
			if res.done == nil {
				return res, errors.New("loop: the stream ended without a result")
			}
			return res, nil
		}
		if err != nil {
			return res, err
		}
		if size += len(ev.Data); size > s.lim.MaxResponseBytes {
			return res, &provider.Error{Family: s.family, Kind: provider.KindProtocol, Message: fmt.Sprintf("the response passed %d bytes", s.lim.MaxResponseBytes)}
		}
		switch ev.Type {
		case provider.EventTextDelta:
			if err := s.delta(ev, &res.text, message, "text", attempt); err != nil {
				return res, err
			}
		case provider.EventReasoningDelta:
			if err := s.delta(ev, &res.reasoning, reasoning, "reasoning", attempt); err != nil {
				return res, err
			}
		case provider.EventDone:
			var done provider.Done
			if err := json.Unmarshal(ev.Data, &done); err != nil {
				return res, fmt.Errorf("loop: read the response: %w", err)
			}
			res.done = &done
		}
	}
}

func (s *Session) delta(ev provider.StreamEvent, to *strings.Builder, id event.ItemID, field string, attempt int) error {
	var d provider.TextDelta
	if err := json.Unmarshal(ev.Data, &d); err != nil {
		return fmt.Errorf("loop: read the response: %w", err)
	}
	to.WriteString(d.Text)
	if s.cfg.Deltas != nil && id != "" {
		s.cfg.Deltas(event.Delta{SessionID: s.cfg.Meta.ID, ItemID: id, Field: field, Text: d.Text, Attempt: attempt})
	}
	return nil
}
