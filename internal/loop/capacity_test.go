package loop

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func limited(retryAfter string) replaybackend.Exchange {
	r := serve([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`))
	r.Status = http.StatusTooManyRequests
	r.Header = http.Header{"Content-Type": {"application/json"}}
	if retryAfter != "" {
		r.Header.Set("Retry-After", retryAfter)
	}
	return r
}

func failing(status int, kind string) replaybackend.Exchange {
	r := serve([]byte(`{"type":"error","error":{"type":"` + kind + `","message":"no"}}`))
	r.Status = status
	r.Header = http.Header{"Content-Type": {"application/json"}}
	return r
}

// hold takes every slot of the bench's account, and returns what frees them.
func (b *bench) hold(n int) (free func()) {
	b.t.Helper()
	var slots []*capacity.Slot
	for range n {
		s, err := b.account.Acquire(context.Background(), capacity.Ticket{Tree: "holder"}, nil)
		if err != nil {
			b.t.Fatal(err)
		}
		slots = append(slots, s)
	}
	return func() {
		for _, s := range slots {
			s.Release()
		}
	}
}

func (b *bench) waitRunning(n int) {
	b.t.Helper()
	if !poll(testTimeout, func() bool { return b.account.Running() == n }) {
		b.t.Fatalf("%d running, want %d", b.account.Running(), n)
	}
}

func modelCalls(entries []event.Entry) []event.ModelCall {
	var out []event.ModelCall
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ModelCall); ok {
			out = append(out, c)
		}
	}
	return out
}

func TestASlotGoesBackHoweverARequestEnds(t *testing.T) {
	t.Parallel()
	t.Run("success", func(t *testing.T) {
		b := newBench(t, reply(text("done")))
		b.say("go")
		b.complete(1)
		b.waitRunning(0)
	})
	t.Run("error", func(t *testing.T) {
		b := newBench(t, failing(http.StatusBadRequest, "invalid_request_error"))
		b.say("go")
		b.complete(1)
		if got := ends(b.entries()); got[0] != NoticeTurnFailed {
			t.Fatalf("ended %v", got)
		}
		b.waitRunning(0)
	})
	t.Run("cancel", func(t *testing.T) {
		b := newBench(t, stalled())
		saw := make(chan struct{})
		b.onDelta = func(event.Delta) {
			select {
			case <-saw:
			default:
				close(saw)
			}
		}
		b.say("go")
		stop := b.start(b.session())
		<-saw
		b.waitRunning(1)
		b.command(NoticeInterrupt, "")
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		b.waitRunning(0)
	})
	t.Run("disconnect", func(t *testing.T) {
		// The connection ends with no terminal event.
		b := newBench(t, serve(anthropicStream(part{text: "x", unfinished: true})))
		b.limits.MaxAttempts = 1
		b.say("go")
		b.complete(1)
		if got := ends(b.entries()); got[0] != NoticeTurnFailed {
			t.Fatalf("ended %v", got)
		}
		b.waitRunning(0)
	})
	t.Run("daemon stopping", func(t *testing.T) {
		b := newBench(t, stalled())
		saw := make(chan struct{})
		b.onDelta = func(event.Delta) {
			select {
			case <-saw:
			default:
				close(saw)
			}
		}
		b.say("go")
		stop := b.start(b.session())
		<-saw
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		b.waitRunning(0)
	})
}

// Tools run after the response, with its slot already back.
func TestToolsRunWithoutASlot(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "probe", `{}`)), reply(text("done")))
	running := -1
	probe := fakeTool{name: "probe", effect: tools.ReadOnly, run: func(context.Context, tools.Call, tools.Env) (tools.Result, error) {
		running = b.account.Running()
		return tools.Result{}, nil
	}}
	b.say("go")
	stop := b.startWith(b.session(), probe)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if running != 0 {
		t.Fatalf("%d slots held while a tool ran", running)
	}
}

// A parent waiting on its child holds no slot, so a chain of sessions each running
// the next finishes on a single slot. If a parent held one, this would hang.
func TestADeepTreeFinishesOnOneSlot(t *testing.T) {
	t.Parallel()
	const depth = 5
	account := capacity.New(capacity.Options{}).Account("test", 1)
	var run func(level int) (stop func() error, b *bench)
	run = func(level int) (func() error, *bench) {
		script := []replaybackend.Exchange{reply(text("leaf"))}
		var extra []tools.Tool
		if level < depth {
			script = []replaybackend.Exchange{reply(call("c1", "spawn_child", `{}`)), reply(text("parent"))}
			extra = append(extra, fakeTool{name: "spawn_child", effect: tools.ReadOnly, run: func(context.Context, tools.Call, tools.Env) (tools.Result, error) {
				stop, child := run(level + 1)
				child.waitTurns(1)
				return tools.Result{}, stop()
			}})
		}
		b := newBench(t, script...)
		b.account = account
		b.parent = level > 0
		b.say("go")
		return b.startWith(b.session(), extra...), b
	}
	stop, top := run(0)
	top.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := ends(top.entries()); got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v\n%s", got, dump(top.entries()))
	}
	if account.Running() != 0 {
		t.Fatal("a slot was left held")
	}
}

func TestAQueuedSessionSaysSoAndItsCallRecordsTheWait(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("done")))
	free := b.hold(b.limit)
	b.say("go")
	stop := b.start(b.session())
	b.waitFor("the wait to be reported", func(entries []event.Entry) bool {
		return len(notices(entries, NoticeWaiting)) == 1
	})
	if calls := modelCalls(b.entries()); len(calls) != 0 {
		t.Fatalf("a queued request has a model_call: %+v", calls)
	}
	if n := len(b.backend.Requests()); n != 0 {
		t.Fatalf("%d request(s) went out while queued", n)
	}
	const held = 20 * time.Millisecond
	time.Sleep(held) // sleep: the queue time under test is real elapsed time
	free()
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	calls := modelCalls(b.entries())
	if len(calls) == 0 || calls[0].QueueMs < held.Milliseconds() {
		t.Fatalf("calls %+v, want a queue of at least %s", calls, held)
	}
	if last := calls[len(calls)-1]; last.QueueMs != calls[0].QueueMs {
		t.Fatalf("settling lost the queue time: %+v", calls)
	}
}

func TestARequestWithNoWaitSaysNothing(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("done")))
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := notices(entries, NoticeWaiting); len(got) != 0 {
		t.Fatalf("notices %+v", got)
	}
}

func TestInterruptingAQueuedRequestNeverSendsIt(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("the model answered anyway")))
	free := b.hold(b.limit)
	defer free()
	b.say("go")
	stop := b.start(b.session())
	b.waitFor("the wait", func(entries []event.Entry) bool { return len(notices(entries, NoticeWaiting)) == 1 })
	b.command(NoticeInterrupt, "")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnInterrupted {
		t.Fatalf("ended %v", got)
	}
	if n := len(b.backend.Requests()); n != 0 {
		t.Fatalf("%d request(s) went out", n)
	}
	if calls := modelCalls(entries); len(calls) != 0 {
		t.Fatalf("model_call for a request never sent: %+v", calls)
	}
	if b.account.Waiting() != 0 {
		t.Fatal("still in the queue")
	}
}

func TestStoppingTheDaemonEndsAWait(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	free := b.hold(b.limit)
	defer free()
	b.say("go")
	stop := b.start(b.session())
	b.waitFor("the wait", func(entries []event.Entry) bool { return len(notices(entries, NoticeWaiting)) == 1 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.account.Waiting() != 0 {
		t.Fatal("still in the queue")
	}
}

// One session's 429 holds back another on the account, which hasn't been limited
// itself, for as long as Retry-After says.
func TestA429PausesEverySessionOnTheAccount(t *testing.T) {
	t.Parallel()
	limitedOne := newBench(t, limited("2"), reply(text("first")))
	other := newBench(t, reply(text("second")))
	other.account = limitedOne.account

	limitedOne.say("go")
	stopFirst := limitedOne.start(limitedOne.session())
	limitedOne.waitFor("the 429", func(entries []event.Entry) bool { return len(notices(entries, NoticeRetry)) == 1 })

	other.say("go")
	stopOther := other.start(other.session())
	other.waitFor("the pause to hold it back", func(entries []event.Entry) bool {
		return len(notices(entries, NoticeWaiting)) == 1
	})
	if n := len(other.backend.Requests()); n != 0 {
		t.Fatalf("%d request(s) went out during the pause", n)
	}

	limitedOne.waitTurns(1)
	other.waitTurns(1)
	if err := errors.Join(stopFirst(), stopOther()); err != nil {
		t.Fatal(err)
	}
	if got := ends(other.entries()); got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v", got)
	}
	if calls := modelCalls(other.entries()); len(calls) == 0 || calls[0].QueueMs == 0 {
		t.Fatalf("calls %+v", calls)
	}
}

func TestA429WithNoRetryAfterStillPauses(t *testing.T) {
	t.Parallel()
	b := newBench(t, limited(""), reply(text("done")))
	b.limits.Backoff, b.limits.MaxBackoff = time.Hour, time.Hour // nothing should wait this long
	b.limits.RetryBudget = time.Nanosecond                       // so it gives up, but the pause stands
	b.say("go")
	b.complete(1)
	if got := ends(b.entries()); got[0] != NoticeTurnFailed {
		t.Fatalf("ended %v", got)
	}
	if _, err := waitBriefly(b.account); err == nil {
		t.Fatal("the account is not paused")
	}
}

// waitBriefly tries for a slot on an account that should have none to give.
func waitBriefly(a *capacity.Account) (*capacity.Slot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	return a.Acquire(ctx, capacity.Ticket{Tree: "probe"}, nil)
}

func TestOnlyA429Pauses(t *testing.T) {
	t.Parallel()
	b := newBench(t, failing(http.StatusBadRequest, "invalid_request_error"))
	b.say("go")
	b.complete(1)
	s, err := waitBriefly(b.account)
	if err != nil {
		t.Fatal(err)
	}
	s.Release()
}

// The retry budget is for retries. A long queue doesn't use it up.
func TestQueueTimeDoesNotCountAgainstTheRetryBudget(t *testing.T) {
	t.Parallel()
	b := newBench(t, failing(http.StatusInternalServerError, "api_error"), reply(text("done")))
	b.limits.RetryBudget = 300 * time.Millisecond
	free := b.hold(b.limit)
	b.say("go")
	stop := b.start(b.session())
	b.waitFor("the wait", func(entries []event.Entry) bool { return len(notices(entries, NoticeWaiting)) == 1 })
	// sleep: the wait has to outlast the retry budget, in real time, to show it isn't counted
	time.Sleep(b.limits.RetryBudget + 50*time.Millisecond)
	free()
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := ends(b.entries()); got[0] != NoticeTurnCompleted {
		t.Fatalf("ended %v\n%s", got, dump(b.entries()))
	}
}

func TestPriorityOfATurn(t *testing.T) {
	t.Parallel()
	msg := func(source event.MessageSource) event.Entry {
		return event.Entry{Item: event.Item{Body: event.UserMessage{Source: source}}}
	}
	system := msg(event.SourceSystem)
	for name, c := range map[string]struct {
		parent  bool
		entries []event.Entry
		want    capacity.Priority
	}{
		"a person is waiting": {false, []event.Entry{msg(event.SourceHuman), system}, capacity.Active},
		"a peer asked":        {false, []event.Entry{msg(event.SourceHuman), msg(event.SourcePeer)}, capacity.Background},
		"nobody asked":        {false, []event.Entry{system}, capacity.Background},
		"a schedule fired": {false, []event.Entry{
			msg(event.SourceHuman),
			{Item: event.Item{ID: "fire", Body: event.PeerMessage{Schedule: &event.ScheduleFiring{ID: "sch_a"}}}},
			{Item: event.Item{ID: inbox.DeliveryID("fire"), Body: event.UserMessage{Source: event.SourcePeer}}},
			system,
		}, capacity.Scheduled},
		"a child": {true, []event.Entry{msg(event.SourceHuman)}, capacity.Subagent},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Session{}
			if c.parent {
				s.cfg.Meta.Parent = &event.ParentRef{Session: "ses_parent"}
			}
			var f turnFold
			for _, e := range c.entries {
				f.add(e)
			}
			if got := s.priorityOf(&f); got != c.want {
				t.Fatalf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestASessionWithNoCapacityIsRefused(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	if _, err := New(Config{Meta: b.meta(), Provider: b.provider(), Sandbox: tools.Unconfined{}}); err == nil {
		t.Fatal("no error")
	}
}

// Session.send takes a slot to send anything. That only protects an account if
// nothing else can reach a provider, so this looks.
// isGatewayProbe is the one other caller. A gateway's test call is a person's click, one
// call of a few tokens with no session to count it against, so no budget or capacity slot
// sees it, and the docs say so. daemon's onGateway is a Provider itself, and
// only passes on what send gave it. Nothing else gets to be here.
func isGatewayProbe(path string) bool {
	path = filepath.ToSlash(path)
	return strings.HasSuffix(path, "internal/provider/probe.go") || strings.HasSuffix(path, "internal/daemon/models.go")
}

// isSkillGenerator is the skill generator's one call, and only that function: a
// person's `omni skill generate`, whose body must never be a session's stored request,
// so it can't go through send. The daemon holds it to the project's budget before it
// and charges the day ledger after it instead. Another call in that file is not exempt.
func isSkillGenerator(path string, fn *ast.FuncDecl) bool {
	if !strings.HasSuffix(filepath.ToSlash(path), "internal/skillgen/model.go") || fn == nil || fn.Name.Name != "Generate" || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	id, ok := fn.Recv.List[0].Type.(*ast.Ident)
	return ok && id.Name == "ProviderModel"
}

func TestNothingButSendCallsAProvider(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	var found []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "clients"):
			return filepath.SkipDir
		case d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		var fn *ast.FuncDecl
		ast.Inspect(f, func(n ast.Node) bool {
			if d, ok := n.(*ast.FuncDecl); ok {
				fn = d
			}
			if c, ok := n.(*ast.CallExpr); ok {
				if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Stream" && !isGatewayProbe(path) && !isSkillGenerator(path, fn) {
					found = append(found, filepath.ToSlash(path))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || !strings.HasSuffix(found[0], "internal/loop/turn.go") {
		t.Fatalf("calls to Stream: %v", found)
	}
}
