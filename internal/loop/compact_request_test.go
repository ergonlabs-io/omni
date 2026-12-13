package loop

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// worked is a scripted turn that leaves a session with plenty to compact and no reason
// to do it for itself: a call, then an answer, in a context well below the window.
func worked(rest ...replaybackend.Exchange) []replaybackend.Exchange {
	return append([]replaybackend.Exchange{
		serve(withUsage(anthropicStream(call("c1", "big", `{}`)), 100)),
		serve(withUsage(anthropicStream(text("that was big")), 50000)),
	}, rest...)
}

// idleAfterATurn is a session that has finished a turn and is still running.
func idleAfterATurn(t *testing.T, rest ...replaybackend.Exchange) (*bench, func() error) {
	t.Helper()
	b := newBench(t, worked(rest...)...)
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	b.waitTurns(1)
	return b, stop
}

func (b *bench) requestCompaction() {
	b.t.Helper()
	b.command(NoticeCompactionRequested, "")
}

func answered(entries []event.Entry) bool {
	return len(entries) > 0 && !CompactionWanted(entries)
}

func turnsStarted(entries []event.Entry) int { return len(notices(entries, NoticeTurnStarted)) }

func humanMessages(entries []event.Entry) int {
	n := 0
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.UserMessage); ok && m.Source != event.SourceSystem {
			n++
		}
	}
	return n
}

func TestARequestCompactsAnIdleSessionWithoutATurn(t *testing.T) {
	t.Parallel()
	b, stop := idleAfterATurn(t, reply(text(goodSummary)))
	defer stop()
	before := b.entries()

	b.requestCompaction()
	b.waitFor("the compaction", func(entries []event.Entry) bool { return len(compactions(entries)) == 1 })
	entries := b.entries()
	c := compactions(entries)[0]
	if !c.Requested || c.Summary != strings.TrimSpace(goodSummary) || c.TokensBefore == 0 {
		t.Errorf("compaction = %+v", c)
	}
	if turnsStarted(entries) != turnsStarted(before) || humanMessages(entries) != humanMessages(before) {
		t.Errorf("that started something:\n%s", dump(entries))
	}
	if got := ends(entries); len(got) != 1 {
		t.Errorf("turns ended: %v", got)
	}

	// It goes through the books like any other model call.
	var sideCall, usage bool
	for _, e := range entries[len(before):] {
		switch b := e.Item.Body.(type) {
		case event.ModelCall:
			sideCall = sideCall || b.ThreadKind == event.ThreadSide
		case event.Usage:
			usage = usage || Spend(b) > 0
		}
	}
	if !sideCall || !usage {
		t.Errorf("model call %v, usage %v:\n%s", sideCall, usage, dump(entries))
	}
}

func TestARequestWaitsForCapacity(t *testing.T) {
	t.Parallel()
	b, stop := idleAfterATurn(t, reply(text(goodSummary)))
	defer stop()
	free := b.hold(b.limit)
	defer free()
	b.requestCompaction()
	b.waitFor("the queue", func(entries []event.Entry) bool { return len(notices(entries, NoticeWaiting)) == 1 })
	if len(compactions(b.entries())) != 0 {
		t.Fatal("compacted without a slot")
	}
	free()
	b.waitFor("the compaction", func(entries []event.Entry) bool { return len(compactions(entries)) == 1 })
}

func TestNothingToCompactCostsNothing(t *testing.T) {
	t.Parallel()
	b, stop := idleAfterATurn(t, reply(text(goodSummary)))
	defer stop()
	b.requestCompaction()
	b.waitFor("the compaction", func(entries []event.Entry) bool { return len(compactions(entries)) == 1 })
	asked := len(b.backend.Requests())

	b.requestCompaction()
	b.waitFor("an answer", func(entries []event.Entry) bool { return len(notices(entries, NoticeCompactionSkipped)) == 1 })
	if got := len(b.backend.Requests()); got != asked {
		t.Errorf("%d requests, was %d", got, asked)
	}
	if !answered(b.entries()) {
		t.Errorf("left unanswered:\n%s", dump(b.entries()))
	}
}

func TestANewSessionHasNothingToCompact(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	stop := b.start(b.session())
	defer stop()
	b.requestCompaction()
	b.waitFor("an answer", func(entries []event.Entry) bool { return len(notices(entries, NoticeCompactionSkipped)) == 1 })
	if got := len(b.backend.Requests()); got != 0 {
		t.Errorf("%d requests", got)
	}
}

// blocking answers a request for a summary only once it's let go.
func blockingSummary(reached, release chan struct{}) replaybackend.Exchange {
	close(reached)
	<-release
	return serve(anthropicStream(text(goodSummary)))
}

func TestTwoRequestsAtOnceAreOneCompaction(t *testing.T) {
	t.Parallel()
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	responses := worked()
	var n atomic.Int64
	b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		if strings.Contains(string(body), asksForSummary) {
			var out replaybackend.Exchange
			once.Do(func() { out = blockingSummary(reached, release) })
			if out.Response == nil {
				t.Error("a second summary was asked for")
				return serve(anthropicStream(text(goodSummary)))
			}
			return out
		}
		return responses[n.Add(1)-1]
	}))
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	defer stop()
	b.waitTurns(1)

	b.requestCompaction()
	<-reached
	b.requestCompaction() // lands while the first is being written
	close(release)
	b.waitFor("the compaction", func(entries []event.Entry) bool { return len(compactions(entries)) == 1 })
	b.waitFor("the requests to be answered", answered)

	entries := b.entries()
	if len(notices(entries, NoticeCompactionRequested)) != 2 || len(compactions(entries)) != 1 {
		t.Errorf("log:\n%s", dump(entries))
	}
	if got := notices(entries, NoticeCompactionSkipped); len(got) != 0 {
		t.Errorf("skipped: %+v", got)
	}
}

// A request during a tool lets the tool finish, and goes in before the next model call.
func TestARequestWaitsForATool(t *testing.T) {
	t.Parallel()
	running, finish := make(chan struct{}), make(chan struct{})
	slow := fakeTool{name: "slow", effect: tools.ReadOnly, run: func(ctx context.Context, c tools.Call, env tools.Env) (tools.Result, error) {
		return tools.Report(c, env, tools.CallInfo{Kind: event.ToolKindOther, Title: "slow"}, func() (tools.Result, error) {
			close(running)
			select {
			case <-finish:
				return tools.Result{Output: []byte(`"` + strings.Repeat("x", 4000) + `"`)}, nil
			case <-ctx.Done():
				return tools.Result{}, ctx.Err()
			}
		})
	}}
	b := newBench(t,
		serve(withUsage(anthropicStream(call("c1", "slow", `{}`)), 50000)),
		reply(text(goodSummary)),
		reply(text("done")),
	)
	b.say("go")
	stop := b.startWith(b.session(), slow)
	defer stop()
	<-running
	b.requestCompaction()
	b.waitFollowed() // the request is noted, and the turn is busy with a tool
	if got := compactions(b.entries()); len(got) != 0 {
		t.Fatalf("compacted during a tool: %+v", got)
	}
	close(finish)
	b.waitTurns(1)

	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnCompleted {
		t.Fatalf("turn ended %v:\n%s", got, dump(entries))
	}
	got := compactions(entries)
	if len(got) != 1 || !got[0].Requested {
		t.Fatalf("compactions = %+v", got)
	}
	var finished, compacted, answer uint64
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.ToolCall:
			if b.Status == event.ToolCompleted {
				finished = e.Seq
			}
		case event.Compaction:
			compacted = e.Seq
		case event.AssistantMessage:
			answer = e.Seq
		}
	}
	if finished == 0 || finished >= compacted || compacted >= answer {
		t.Errorf("tool at %d, compaction at %d, answer at %d:\n%s", finished, compacted, answer, dump(entries))
	}
}

// A request during a response lets it finish, and goes in once the turn has.
func TestARequestWaitsForAModelCall(t *testing.T) {
	t.Parallel()
	streaming, finish := make(chan struct{}), make(chan struct{})
	var n, summaries atomic.Int64
	b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		if strings.Contains(string(body), asksForSummary) {
			summaries.Add(1)
			return serve(anthropicStream(text(goodSummary)))
		}
		if n.Add(1) == 1 {
			return serve(withUsage(anthropicStream(call("c1", "big", `{}`)), 100))
		}
		close(streaming)
		<-finish
		return serve(withUsage(anthropicStream(text("whole answer")), 50000))
	}))
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	defer stop()
	<-streaming
	b.requestCompaction()
	b.waitFollowed() // the request is noted, and the turn is busy with a response
	if summaries.Load() != 0 {
		t.Fatal("asked for a summary during a response")
	}
	close(finish)
	b.waitFor("the compaction", func(entries []event.Entry) bool { return len(compactions(entries)) == 1 })

	entries := b.entries()
	if got := ends(entries); len(got) != 1 || got[0] != NoticeTurnCompleted {
		t.Errorf("turn ended %v", got)
	}
	whole := false
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.AssistantMessage:
			whole = whole || joinText(b.Content) == "whole answer"
		case event.ModelCall:
			if len(b.Flags) != 0 {
				t.Errorf("model call flagged %v", b.Flags)
			}
		}
	}
	if !whole {
		t.Errorf("the response was lost:\n%s", dump(entries))
	}
}

// The breaker stops a loop nobody asked for, and nothing else. What it decided still
// stands afterwards, with the request as one more try.
func TestARequestGetsPastTheLoopBreaker(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	full, after := 0, 0
	var b *bench
	asked := false
	b = benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(body), asksForSummary) {
			return serve(withUsage(anthropicStream(text(goodSummary)), fullContext))
		}
		if !asked && len(notices(b.entries(), NoticeCompactionStopped)) == 1 {
			asked = true
			b.requestCompaction()
		}
		if asked {
			after++
		}
		if after > 1 {
			return serve(withUsage(anthropicStream(text("gave up")), fullContext))
		}
		full++
		return serve(withUsage(anthropicStream(call("c"+string(rune('a'+full)), "big", `{}`)), fullContext))
	}))
	b.limits.ContextWindow = 20000
	b.limits.MaxTokens = 1000
	b.say("go")
	stop := b.startWith(b.session(), big(10))
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := b.entries()
	got := compactions(entries)
	if !asked || len(got) != stallRun+1 {
		t.Fatalf("asked %v, %d compactions, want %d:\n%s", asked, len(got), stallRun+1, dump(entries))
	}
	if !got[stallRun].Requested || got[0].Requested {
		t.Errorf("compactions = %+v", got)
	}
	if n := len(notices(entries, NoticeCompactionStopped)); n != 1 {
		t.Errorf("stopped %d times", n)
	}
	turn := event.TurnID("")
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeCompactionStopped {
			turn = e.TurnID
		}
	}
	if tries, stopped := compactionStreak(entries, turn); tries != 1 || !stopped {
		t.Errorf("the turn's count: %d tries, stopped %v", tries, stopped)
	}
}

func TestAFailedRequestIsAnAnswerAndACountedTry(t *testing.T) {
	t.Parallel()
	short := reply(text("too short"))
	b, stop := idleAfterATurn(t, short, short, short, reply(text("still here")))
	defer stop()
	b.requestCompaction()
	b.waitFor("the failure", func(entries []event.Entry) bool { return len(notices(entries, NoticeCompactionFailed)) == 1 })

	entries := b.entries()
	if len(compactions(entries)) != 0 || !answered(entries) {
		t.Errorf("log:\n%s", dump(entries))
	}
	if tries, _ := compactionStreak(entries, "turn_next"); tries != 1 {
		t.Errorf("%d tries", tries)
	}
	b.say("carry on")
	b.waitTurns(2)
	if got := ends(b.entries()); got[1] != NoticeTurnCompleted {
		t.Errorf("turn ended %v", got)
	}
}

func TestAnIdleCompactionCanBeInterrupted(t *testing.T) {
	t.Parallel()
	reached, release := make(chan struct{}), make(chan struct{})
	responses := worked()
	var n atomic.Int64
	b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		if strings.Contains(string(body), asksForSummary) {
			return blockingSummary(reached, release)
		}
		return responses[n.Add(1)-1]
	}))
	defer close(release)
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	defer stop()
	b.waitTurns(1)
	b.requestCompaction()
	<-reached
	b.command(NoticeInterrupt, "")
	b.waitFor("the failure", func(entries []event.Entry) bool { return len(notices(entries, NoticeCompactionFailed)) == 1 })
	if entries := b.entries(); !answered(entries) || len(compactions(entries)) != 0 {
		t.Errorf("log:\n%s", dump(entries))
	}
}

func TestARequestOverTheTreesLimitIsRefused(t *testing.T) {
	t.Parallel()
	b, stop := idleAfterATurn(t)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	b.nest = &admitNest{err: &LimitError{Limit: "spend", Text: "the tree is over its limit"}}
	stop = b.startWith(b.session(), big(4000))
	defer stop()
	asked := len(b.backend.Requests())
	b.requestCompaction()
	b.waitFor("the failure", func(entries []event.Entry) bool { return len(notices(entries, NoticeCompactionFailed)) == 1 })
	if got := len(b.backend.Requests()); got != asked {
		t.Errorf("%d requests, was %d", got, asked)
	}
}

// A crash during a requested compaction leaves what one during an automatic one does:
// a session that is only as big as it was. Whoever asked has gone, so a daemon's start
// says so and spends nothing, and the session carries on from the log.
func TestACrashDuringARequestLeavesTheSessionAsItWas(t *testing.T) {
	t.Parallel()
	isSummaryCall := func(i event.Item) bool {
		m, ok := i.Body.(event.ModelCall)
		return ok && m.ThreadKind == event.ThreadSide
	}
	isCompaction := func(i event.Item) bool { return i.Body.ItemKind() == event.KindCompaction }
	for name, point := range map[string]struct {
		fail  func(event.Item) bool
		after bool
		done  bool
	}{
		"before the summary is asked for": {fail: isSummaryCall},
		"after it is asked for":           {fail: isSummaryCall, after: true},
		"with the summary back": {fail: func(i event.Item) bool {
			return strings.HasPrefix(string(i.ID), "usage:") && strings.Contains(string(i.ID), ":compaction:")
		}, after: true},
		"before the item": {fail: isCompaction},
		"after the item":  {fail: isCompaction, after: true, done: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
				switch {
				case strings.Contains(string(body), asksForSummary):
					return serve(anthropicStream(text(goodSummary)))
				case strings.Contains(string(body), "after the crash"):
					return serve(anthropicStream(text("carried on")))
				case strings.Contains(string(body), "tool_result"):
					return serve(withUsage(anthropicStream(text("done")), 50000))
				}
				return serve(withUsage(anthropicStream(call("c1", "big", `{}`)), 100))
			}))
			b.say("go")
			stop := b.startWith(b.session(), big(4000))
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}

			var dead atomic.Bool
			b.wrapLog = func(l Log) Log { return crashingLog{l, point.fail, point.after, &dead} }
			stop = b.start(b.session())
			b.requestCompaction()
			if !poll(testTimeout, dead.Load) {
				t.Fatalf("never reached that point:\n%s", dump(b.entries()))
			}
			if err := stop(); !errors.Is(err, errCrashed) {
				t.Fatalf("run ended with %v", err)
			}
			b.wrapLog = nil
			// The daemon that settles is another one, which writes under a newer epoch.
			if err := b.lease.Release(); err != nil {
				t.Fatal(err)
			}
			var err error
			if b.lease, err = b.store.Acquire(context.Background(), sessionID); err != nil {
				t.Fatal(err)
			}

			asked := len(b.backend.Requests())
			if err := b.session().Settle(context.Background()); err != nil {
				t.Fatal(err)
			}
			entries := b.entries()
			if got := len(b.backend.Requests()); got != asked {
				t.Errorf("settling spent: %d requests, was %d", got, asked)
			}
			if !answered(entries) {
				t.Errorf("left unanswered:\n%s", dump(entries))
			}
			if got := len(compactions(entries)); (got == 1) != point.done {
				t.Errorf("%d compactions:\n%s", got, dump(entries))
			}
			if !point.done && len(notices(entries, NoticeCompactionFailed)) != 1 {
				t.Errorf("no failure to report:\n%s", dump(entries))
			}
			if _, err := project.Project(entries, project.Policy{}); err != nil && !errors.Is(err, project.ErrInvalid) {
				t.Errorf("the log no longer projects: %v", err)
			}

			b.say("after the crash")
			stop = b.startWith(b.session(), big(4000))
			defer stop()
			b.waitTurns(2)
			if got := ends(b.entries()); got[1] != NoticeTurnCompleted {
				t.Fatalf("turn ended %v:\n%s", got, dump(b.entries()))
			}
		})
	}
}

// A run that dies with a request it hadn't got to, as opposed to a daemon that did:
// someone is still asking, so a new run does it.
func TestANewRunAnswersWhatTheLastLeft(t *testing.T) {
	t.Parallel()
	b, stop := idleAfterATurn(t, reply(text(goodSummary)))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	b.requestCompaction()
	if !HasWork(b.entries()) || WouldTurn(b.entries()) {
		t.Fatalf("has work %v, would turn %v", HasWork(b.entries()), WouldTurn(b.entries()))
	}
	stop = b.startWith(b.session(), big(4000))
	defer stop()
	b.waitFor("the compaction", func(entries []event.Entry) bool { return len(compactions(entries)) == 1 })
	if got := turnsStarted(b.entries()); got != 1 {
		t.Errorf("%d turns", got)
	}
}

func TestWhatAnswersARequest(t *testing.T) {
	t.Parallel()
	notice := func(seq uint64, code string) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: "n", Body: event.Notice{Code: code, Text: code}}}
	}
	asked := notice(1, NoticeCompactionRequested)
	for name, c := range map[string]struct {
		entries []event.Entry
		want    bool
	}{
		"nothing":   {nil, false},
		"asked":     {[]event.Entry{asked}, true},
		"skipped":   {[]event.Entry{asked, notice(2, NoticeCompactionSkipped)}, false},
		"failed":    {[]event.Entry{asked, notice(2, NoticeCompactionFailed)}, false},
		"cancelled": {[]event.Entry{asked, notice(2, NoticeCancelled)}, false},
		"forked":    {[]event.Entry{asked, notice(2, NoticeForked)}, false},
		"compacted": {[]event.Entry{asked, {Seq: 2, Item: event.Item{ID: "c", Body: event.Compaction{}}}}, false},
		"again":     {[]event.Entry{asked, notice(2, NoticeCompactionFailed), notice(3, NoticeCompactionRequested)}, true},
		"stopped":   {[]event.Entry{asked, notice(2, NoticeCompactionStopped)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := CompactionWanted(c.entries); got != c.want {
				t.Errorf("wanted = %v", got)
			}
			var r Recovery
			for _, e := range c.entries {
				r.Add(e)
			}
			if got := r.Needed(); got != c.want {
				t.Errorf("needs recovery = %v", got)
			}
		})
	}
}

// A compaction is a model call, so one that left the session over a limit is the last.
func TestAStepAsksAgainAfterACompaction(t *testing.T) {
	t.Parallel()
	b := compactingBench(t,
		serve(withUsage(anthropicStream(call("c1", "big", `{}`)), fullContext)),
		serve(withUsage(anthropicStream(text("a summary "+strings.Repeat("x", 400))), 100)),
		serve(anthropicStream(text("the step that should not be sent"))),
	)
	b.nest = &admitNest{left: 2, err: &LimitError{Limit: LimitBudget, Text: "the budget is spent"}}
	b.say("go")
	stop := b.startWith(b.session(), big(40))
	defer stop()
	b.waitTurns(1)
	entries := b.entries()
	if got := len(b.backend.Requests()); got != 2 {
		t.Fatalf("%d requests:\n%s", got, dump(entries))
	}
	if len(compactions(entries)) != 1 || len(notices(entries, NoticeBudget)) != 1 {
		t.Fatalf("log:\n%s", dump(entries))
	}
}

// A request to compact that a daemon takes while it is still settling the session
// is under the lease it settles with. Whoever asked is still there, so settling
// leaves it for the run that follows.
func TestSettlingLeavesARequestThisDaemonTook(t *testing.T) {
	t.Parallel()
	b := benchOn(t, replaybackend.Respond(func([]byte) replaybackend.Exchange {
		return serve(anthropicStream(text("done")))
	}))
	b.requestCompaction()
	if err := b.session().Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if entries := b.entries(); len(notices(entries, NoticeCompactionFailed)) != 0 {
		t.Errorf("answered for the run:\n%s", dump(entries))
	}
}
