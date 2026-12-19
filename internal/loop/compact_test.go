package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

const asksForSummary = "Write a summary of this session so far"

var goodSummary = "Goal: finish the parser. Decisions: kept the old grammar, because the new one breaks the fixtures. " +
	"Done: parser.go. Remaining: the tests. Next: run them." + strings.Repeat(" More detail.", 20)

// withUsage reports a prompt of the given size, the way the API would.
func withUsage(stream []byte, tokens int) []byte {
	return []byte(strings.Replace(string(stream), `"input_tokens":5`, fmt.Sprintf(`"input_tokens":%d`, tokens), 1))
}

func tooLong() replaybackend.Exchange {
	return replaybackend.Exchange{
		Status:   http.StatusBadRequest,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Response: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 999999 tokens"}}`),
	}
}

// big answers with a lot of text, which is what fills a context.
func big(size int) fakeTool {
	var n atomic.Int64
	return fakeTool{name: "big", effect: tools.ReadOnly, run: func(_ context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
		return tools.Report(call, env, tools.CallInfo{Kind: event.ToolKindOther, Title: "big"}, func() (tools.Result, error) {
			out, err := json.Marshal(fmt.Sprintf("output-%d %s", n.Add(1), strings.Repeat("x", size)))
			return tools.Result{Output: out}, err
		})
	}}
}

func compactions(entries []event.Entry) []event.Compaction {
	var out []event.Compaction
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.Compaction); ok {
			out = append(out, c)
		}
	}
	return out
}

func summaryRequests(bodies [][]byte) (asked, other [][]byte) {
	for _, body := range bodies {
		if strings.Contains(string(body), asksForSummary) {
			asked = append(asked, body)
		} else {
			other = append(other, body)
		}
	}
	return asked, other
}

func TestDue(t *testing.T) {
	t.Parallel()
	const window = 200000
	base := pressure{window: window, hard: 0.9, reply: 16000, write: cacheWrite, warm: true, after: 20000, ahead: 3}
	for _, c := range []struct {
		name string
		edit func(*pressure)
		want bool
	}{
		{"small", func(p *pressure) { p.used = 50000 }, false},
		{"under the floor, however cold", func(p *pressure) { p.used = 100000; p.warm = false; p.ahead = 100 }, false},
		{"a warm cache isn't worth losing for a few requests", func(p *pressure) { p.used = 130000 }, false},
		{"a warm cache is worth losing for a lot of them", func(p *pressure) { p.used = 130000; p.ahead = 10 }, true},
		{"cold pays for itself in those few", func(p *pressure) { p.used = 130000; p.warm = false }, true},
		{"cold, but next to nothing would go", func(p *pressure) { p.used = 130000; p.after = 125000; p.warm = false }, false},
		{"nothing to gain", func(p *pressure) { p.used = 130000; p.after = 130000; p.ahead = 100 }, false},
		{"the hard limit doesn't ask", func(p *pressure) { p.used = 170000; p.ahead = 1 }, true},
		{"a cache that costs nothing to write changes the sum", func(p *pressure) { p.used = 130000; p.write = 1; p.warm = false }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := base
			c.edit(&p)
			if got := p.due(); got != c.want {
				t.Errorf("due = %v, want %v, for %+v", got, c.want, p)
			}
		})
	}
}

func TestCompactAtPercentIsWhereItCantWait(t *testing.T) {
	t.Parallel()
	const window = 100000
	p := pressure{window: window, used: 60000, reply: 0, hard: 0.5, after: 59000, write: cacheWrite, warm: true, ahead: 1}
	if !p.due() {
		t.Error("past the configured limit, and not due")
	}
	p.hard = 0.7
	if p.due() {
		t.Error("below the configured limit, with nothing to gain, and due")
	}
	s := &Session{lim: Limits{ContextWindow: window}.withDefaults()}
	if got := s.pressure(nil, "", 0, 0, false).hard; got != 0.9 {
		t.Errorf("default = %v", got)
	}
	s.lim.CompactAtPercent = 75
	if got := s.pressure(nil, "", 0, 0, false).hard; got != 0.75 {
		t.Errorf("configured = %v", got)
	}
}

func compactingBench(t *testing.T, script ...replaybackend.Exchange) *bench {
	b := newBench(t, script...)
	b.limits.ContextWindow = 20000
	b.limits.MaxTokens = 1000
	return b
}

// fullContext is what a request reports once the session is well past the limit.
const fullContext = 19000

func TestCompactionIsAnItemAndTheOriginalsStay(t *testing.T) {
	t.Parallel()
	b := compactingBench(t,
		serve(withUsage(anthropicStream(call("c1", "big", `{}`)), 100)),
		serve(withUsage(anthropicStream(text("that was big")), fullContext)),
		serve(withUsage(anthropicStream(text(goodSummary)), fullContext)),
		reply(text("done")),
	)
	var seen atomic.Int64
	b.onDelta = func(d event.Delta) {
		if strings.Contains(d.Text, "Goal:") {
			seen.Add(1)
		}
	}
	b.say("read the big file")
	s := b.session()
	s.cfg.OutputDir = filepath.Join(t.TempDir(), "output")
	stop := b.startWith(s, big(4000))
	b.waitTurns(1)
	b.say("and now the rest")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := b.entries()
	got := compactions(entries)
	if len(got) != 1 {
		t.Fatalf("compactions = %+v\n%s", got, dump(entries))
	}
	c := got[0]
	if c.PrefixEpoch != 1 || c.Summary != goodSummary || c.Model != testModel || c.Summarises.From != 1 ||
		c.TokensBefore != fullContext || c.TokensAfter == 0 || c.TokensAfter >= c.TokensBefore {
		t.Errorf("compaction = %+v", c)
	}
	if seen.Load() != 0 {
		t.Error("the summary was streamed to clients as if it were a reply")
	}

	// Everything is still on the log, for clients and for the model.
	output := ""
	for _, call := range finalCalls(entries) {
		if call.ToolCallID == "c1" {
			output = string(call.RawOutput)
		}
	}
	if !strings.Contains(output, "output-1") {
		t.Fatalf("the tool's output has gone from the log: %q", output)
	}
	segment := filepath.Join(s.cfg.OutputDir, "compacted", fmt.Sprintf("log-1-%d.txt", c.Summarises.To))
	data, err := os.ReadFile(segment)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"output-1", "read the big file", "that was big", "tool big, completed"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("the segment doesn't have %q:\n%.500s", want, data)
		}
	}

	asked, sent := summaryRequests(b.backend.Requests())
	if len(asked) != 1 {
		t.Fatalf("%d summary requests", len(asked))
	}
	if !strings.Contains(string(asked[0]), "output-1") {
		t.Error("the summary was written without the tool's output")
	}
	last := string(sent[len(sent)-1])
	for _, gone := range []string{"output-1", "that was big"} {
		if strings.Contains(last, gone) {
			t.Errorf("%q is still sent", gone)
		}
	}
	for _, here := range []string{"read the big file", "and now the rest", goodSummary, segment} {
		if !strings.Contains(last, here) {
			t.Errorf("%q isn't sent:\n%s", here, last)
		}
	}
	if strings.Index(last, goodSummary) > strings.Index(last, "and now the rest") {
		t.Error("input that was waiting came before the summary")
	}

	var kinds []event.ThreadKind
	var hashes = map[string]bool{}
	for _, e := range entries {
		if m, ok := e.Item.Body.(event.ModelCall); ok && m.Status == 200 {
			kinds = append(kinds, m.ThreadKind)
			hashes[m.PrefixHash] = true
			if m.Model != testModel {
				t.Errorf("a call went to %s", m.Model)
			}
		}
	}
	if len(hashes) != 1 {
		t.Errorf("the frozen prefix changed: %v", hashes)
	}
	if want := []event.ThreadKind{event.ThreadMain, event.ThreadMain, event.ThreadSide, event.ThreadMain}; fmt.Sprint(kinds) != fmt.Sprint(want) {
		t.Errorf("calls = %v", kinds)
	}
	if n := notices(entries, project.NoticeCode); len(n) != 0 {
		t.Errorf("mismatch: %+v", n)
	}
}

func TestSmallSessionsAreLeftAlone(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(text("hello")))
	b.say("hi")
	b.complete(1)
	if got := compactions(b.entries()); len(got) != 0 {
		t.Errorf("compactions = %+v", got)
	}
}

func TestContextOverflowCompactsAndSendsAgain(t *testing.T) {
	t.Parallel()
	b := compactingBench(t,
		serve(withUsage(anthropicStream(call("c1", "big", `{}`)), 100)),
		tooLong(),
		serve(anthropicStream(text(goodSummary))),
		reply(text("done")),
	)
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnCompleted {
		t.Fatalf("turn ended %v\n%s", got, dump(entries))
	}
	if len(compactions(entries)) != 1 {
		t.Fatalf("compactions = %+v", compactions(entries))
	}
}

func TestSummaryThatDoesNotFitTakesAShorterSpan(t *testing.T) {
	t.Parallel()
	b := compactingBench(t,
		reply(call("c1", "big", `{}`)),
		reply(call("c2", "big", `{}`)),
		reply(call("c3", "big", `{}`)),
		tooLong(), // the next step
		tooLong(), // a summary of all of it
		serve(anthropicStream(text(goodSummary))),
		reply(text("done")),
	)
	b.say("go")
	stop := b.startWith(b.session(), big(4000))
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if got := ends(entries); got[0] != NoticeTurnCompleted {
		t.Fatalf("turn ended %v\n%s", got, dump(entries))
	}
	got := compactions(entries)
	if len(got) != 1 {
		t.Fatalf("compactions = %+v", got)
	}
	if to := got[0].Summarises.To; to >= lastSeq(entries) || to >= finalCallSeq(entries, "c3") {
		t.Errorf("span ends at %d, past the last response", to)
	}
	bodies := b.backend.Requests()
	if last := string(bodies[len(bodies)-1]); !strings.Contains(last, "output-3") || !strings.Contains(last, goodSummary) {
		t.Errorf("what the span didn't reach should stay live: %s", last)
	}
}

func finalCallSeq(entries []event.Entry, id event.ToolCallID) uint64 {
	var seq uint64
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok && c.ToolCallID == id {
			seq = e.Seq
			break
		}
	}
	return seq
}

func TestBadSummariesAreNeverInstalled(t *testing.T) {
	t.Parallel()
	for name, bad := range map[string][]byte{
		"empty":     anthropicStream(text("  ")),
		"too short": anthropicStream(text("All done.")),
		"too long":  anthropicStream(text(strings.Repeat("x", maxSummary+1))),
		"a call":    anthropicStream(text(goodSummary), call("c9", "big", `{}`)),
	} {
		t.Run(name, func(t *testing.T) {
			b := compactingBench(t,
				serve(withUsage(anthropicStream(text("first")), fullContext)),
				serve(bad), serve(bad), serve(bad),
				serve(withUsage(anthropicStream(text("still going")), 100)),
			)
			b.say("one")
			stop := b.startWith(b.session(), big(10))
			b.waitTurns(1)
			b.say("two")
			b.waitTurns(2)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			entries := b.entries()
			if got := compactions(entries); len(got) != 0 {
				t.Errorf("installed %+v", got)
			}
			if n := notices(entries, NoticeCompactionFailed); len(n) != 1 {
				t.Errorf("failures = %+v", n)
			}
			if got := ends(entries); got[1] != NoticeTurnCompleted {
				t.Errorf("a compaction that failed ended the turn: %v", got)
			}
		})
	}
}

func TestTheLoopBreakerStopsAndReports(t *testing.T) {
	t.Parallel()
	// The model says the context is full however little it is sent.
	var mu sync.Mutex
	full := 0
	b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(string(body), asksForSummary) {
			return serve(withUsage(anthropicStream(text(goodSummary)), fullContext))
		}
		full++
		if full > 8 {
			return serve(withUsage(anthropicStream(text("gave up")), fullContext))
		}
		return serve(withUsage(anthropicStream(call(fmt.Sprintf("c%d", full), "big", `{}`)), fullContext))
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
	if got := len(compactions(entries)); got != stallRun {
		t.Errorf("%d compactions, want %d", got, stallRun)
	}
	stopped := notices(entries, NoticeCompactionStopped)
	if len(stopped) != 1 || stopped[0].Level != "error" {
		t.Errorf("stopped = %+v", stopped)
	}
	if got := ends(entries); got[0] != NoticeTurnCompleted {
		t.Errorf("turn ended %v", got)
	}

	// A new turn may do better, and it is told how the last one went.
	if tries, stop := compactionStreak(entries, "turn_next"); tries != 0 || stop {
		t.Errorf("next turn: %d tries, stopped %v", tries, stop)
	}
}

func TestProgressBetweenCompactionsIsNotAStall(t *testing.T) {
	t.Parallel()
	var c conversationLog
	for range 6 {
		c.add(event.Compaction{Summary: "x"})
		for range stallSteps {
			c.add(event.ModelOutput{Items: []json.RawMessage{json.RawMessage(`{}`)}})
		}
	}
	if tries, stop := compactionStreak(c.entries, "t"); tries != 0 || stop {
		t.Errorf("%d tries, stopped %v", tries, stop)
	}
	c.add(event.Compaction{Summary: "x"})
	c.add(event.Notice{Code: NoticeCompactionFailed})
	if tries, _ := compactionStreak(c.entries, "t"); tries != 2 {
		t.Errorf("%d tries, want 2", tries)
	}
}

type conversationLog struct{ entries []event.Entry }

func (c *conversationLog) add(body event.Body) {
	c.entries = append(c.entries, event.Entry{Seq: uint64(len(c.entries) + 1), Item: event.Item{ID: event.ItemID(randomID()), Body: body}})
}

func TestKeepersHoldWhatTheSummaryCantRestate(t *testing.T) {
	t.Parallel()
	var c conversationLog
	message := func(id, s string, source event.MessageSource) {
		c.add(event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: s}}, Source: source})
		c.entries[len(c.entries)-1].Item.ID = event.ItemID(id)
	}
	message(environmentItem+"1", "old date", event.SourceSystem)
	message(instructionsItem+"1", "rules", event.SourceSystem)
	message("u1", strings.Repeat("o", maxKeptBytes), event.SourceHuman) // over what's left
	message("u2", "ask", event.SourceHuman)
	c.add(event.FolderGrant{Path: "/a", Access: event.AccessRO})
	c.add(event.FolderGrant{Path: "/a", Access: event.AccessRW})
	c.add(event.Todo{Steps: []event.TodoStep{{Text: "old"}}})
	c.add(event.Todo{Steps: []event.TodoStep{{Text: "new"}}})
	message(environmentItem+"9", "new date", event.SourceSystem)
	message(originalsItem+"9", "stale pointer", event.SourceSystem)
	message("u3", "latest", event.SourceHuman)
	c.add(event.NetworkGrant{Allow: true})
	c.add(event.NetworkGrant{})
	c.add(event.GitWriteGrant{Allow: true})
	message("u4", "past the cut", event.SourceHuman)

	got := keepers(c.entries, 14)
	if want := []uint64{2, 4, 6, 8, 9, 11, 13, 14}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("kept %v, want %v", got, want)
	}

	// However long, the latest thing a person said is never dropped.
	got = keepers(c.entries, 3)
	if want := []uint64{1, 2, 3}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("kept %v, want %v", got, want)
	}
}

// crashingLog stops taking writes at the first item fail picks, as a crash would, and
// that item never lands. after is true for a crash just past it instead.
type crashingLog struct {
	Log
	fail  func(event.Item) bool
	after bool
	dead  *atomic.Bool
}

var errCrashed = errors.New("crashed")

func (f crashingLog) Append(ctx context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	if f.dead.Load() {
		return event.Entry{}, errCrashed
	}
	if !f.fail(item) {
		return f.Log.Append(ctx, epoch, item)
	}
	f.dead.Store(true)
	if f.after {
		_, _ = f.Log.Append(ctx, epoch, item)
	}
	return event.Entry{}, errCrashed
}

// A session that dies anywhere in a compaction carries on from the log, with its
// history whole and its requests good, whichever side of the install it died on.
func TestCompactionSurvivesACrashAtAnyStep(t *testing.T) {
	t.Parallel()
	isSummaryCall := func(i event.Item) bool {
		m, ok := i.Body.(event.ModelCall)
		return ok && m.ThreadKind == event.ThreadSide
	}
	for name, point := range map[string]struct {
		fail  func(event.Item) bool
		after bool
	}{
		"before the summary is asked for": {isSummaryCall, false},
		"after it is asked for":           {isSummaryCall, true},
		"with the summary back": {func(i event.Item) bool {
			return strings.HasPrefix(string(i.ID), "usage:") && strings.Contains(string(i.ID), ":compaction:")
		}, true},
		"before the item":   {func(i event.Item) bool { return i.Body.ItemKind() == event.KindCompaction }, false},
		"after the item":    {func(i event.Item) bool { return i.Body.ItemKind() == event.KindCompaction }, true},
		"after the pointer": {func(i event.Item) bool { return strings.HasPrefix(string(i.ID), originalsItem) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
				switch {
				case strings.Contains(string(body), asksForSummary):
					return serve(anthropicStream(text(goodSummary)))
				case strings.Contains(string(body), "tool_result"), strings.Contains(string(body), "assistant"):
					return serve(withUsage(anthropicStream(text("done")), fullContext))
				}
				return serve(withUsage(anthropicStream(call("c1", "big", `{}`)), fullContext))
			}))
			b.limits.ContextWindow = 20000
			b.limits.MaxTokens = 1000

			var dead atomic.Bool
			b.wrapLog = func(l Log) Log { return crashingLog{l, point.fail, point.after, &dead} }
			b.say("go")
			s := b.session()
			s.cfg.OutputDir = filepath.Join(t.TempDir(), "output")
			stop := b.startWith(s, big(4000))
			if !poll(testTimeout, dead.Load) {
				t.Fatalf("never reached that point:\n%s", dump(b.entries()))
			}
			if err := stop(); !errors.Is(err, errCrashed) {
				t.Fatalf("run ended with %v", err)
			}
			crashed := len(b.entries())

			b.wrapLog = nil
			s = b.session()
			s.cfg.OutputDir = filepath.Join(t.TempDir(), "elsewhere")
			stop = b.startWith(s, big(4000))
			b.waitFor("the turn to end", func(entries []event.Entry) bool { return !turnOpen(entries) })
			if !strings.Contains(ends(b.entries())[0], "completed") {
				if err := stop(); err != nil {
					t.Fatal(err)
				}
				t.Fatalf("turn ended %v:\n%s", ends(b.entries()), dump(b.entries()))
			}
			if err := stop(); err != nil {
				t.Fatal(err)
			}

			entries := b.entries()
			if len(entries) <= crashed {
				t.Fatal("nothing happened after the crash")
			}
			if got := compactions(entries); len(got) == 0 {
				t.Fatalf("no compaction after recovering:\n%s", dump(entries))
			}
			last := compactions(entries)
			segment := filepath.Join(s.cfg.OutputDir, "compacted", fmt.Sprintf("log-1-%d.txt", last[0].Summarises.To))
			if _, err := os.Stat(segment); err != nil {
				t.Errorf("the new run has no originals to read: %v", err)
			}
			if !strings.Contains(prior(entries, originalsItem), segment) {
				t.Errorf("the model wasn't told about %s: %q", segment, prior(entries, originalsItem))
			}
			final := entries[:len(entries)-1] // the turn's end
			if _, err := project.Project(final, project.Policy{}); err != nil && !errors.Is(err, project.ErrInvalid) {
				t.Errorf("the log no longer projects: %v", err)
			}
		})
	}
}

// A session from before compaction moves up to a version that can do it, without
// the cache noticing.
func TestSessionsFrozenEarlierCanCompact(t *testing.T) {
	t.Parallel()
	b := compactingBench(t,
		serve(withUsage(anthropicStream(text("first")), fullContext)),
		serve(anthropicStream(text(goodSummary))),
		reply(text("second")),
	)
	s := b.session()
	if err := s.Prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Rewrite history: this session started when version 2 was current.
	entries := b.entries()
	var prefix event.ContextPrefix
	var id event.ItemID
	for _, e := range entries {
		if p, ok := e.Item.Body.(event.ContextPrefix); ok {
			prefix, id = p, e.Item.ID
		}
	}
	prefix.ProjectionVersion = 2
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), event.Item{ID: id, Version: event.Version, Body: prefix}); err != nil {
		t.Fatal(err)
	}

	b.say("one")
	stop := b.start(b.session())
	b.waitTurns(1)
	b.say("two")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	after := b.entries()
	if len(compactions(after)) != 1 {
		t.Fatalf("compactions = %+v", compactions(after))
	}
	bodies := b.backend.Requests()
	if last := string(bodies[len(bodies)-1]); !strings.Contains(last, goodSummary) {
		t.Errorf("the summary isn't sent: %s", last)
	}
	if n := notices(after, project.NoticeCode); len(n) != 0 {
		t.Errorf("moving version cost the cache: %+v", n)
	}
}

// A fork copies the log, compaction and all, so it has to send what its source
// sends, and one cut before a compaction has to send what the source sent then.
func TestForksOfACompactedLog(t *testing.T) {
	t.Parallel()
	b := compactingBench(t,
		serve(withUsage(anthropicStream(text("first")), fullContext)),
		serve(anthropicStream(text(goodSummary))),
		reply(text("second")),
	)
	b.say("one")
	stop := b.start(b.session())
	b.waitTurns(1)
	b.say("two")
	b.waitTurns(2)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	at := 0
	for i, e := range entries {
		if _, ok := e.Item.Body.(event.Compaction); ok {
			at = i
		}
	}
	if at == 0 {
		t.Fatal("no compaction")
	}

	whole, err := project.Project(append(entries[:len(entries):len(entries)], input("three", uint64(len(entries)+1))), project.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	fork := roundTripped(t, entries)
	fork = append(fork, input("three", uint64(len(fork)+1)))
	copied, err := project.Project(fork, project.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if string(copied.Body) != string(whole.Body) {
		t.Errorf("a fork sends something else\n got %s\nwant %s", copied.Body, whole.Body)
	}

	early := roundTripped(t, entries[:at])
	early = append(early, input("instead", uint64(at+1)))
	before, err := project.Project(early, project.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if body := string(before.Body); strings.Contains(body, goodSummary) || !strings.Contains(body, "first") {
		t.Errorf("a fork from before the compaction got it anyway: %s", body)
	}
}

func input(s string, seq uint64) event.Entry {
	return event.Entry{Seq: seq, Item: event.Item{
		ID:      event.ItemID("user:" + s),
		Version: event.Version,
		Body:    event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: s}}, Source: event.SourceHuman},
	}}
}

func roundTripped(t *testing.T, entries []event.Entry) []event.Entry {
	t.Helper()
	out := make([]event.Entry, len(entries))
	for i, e := range entries {
		data, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// Input that lands while the summary is being written is news to the model, and has
// to reach it after the summary, not vanish into a span that doesn't cover it.
func TestInputDuringASummaryStaysLive(t *testing.T) {
	t.Parallel()
	var b *bench
	var mu sync.Mutex
	served := 0
	b = benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		mu.Lock()
		defer mu.Unlock()
		served++
		switch {
		case served == 1:
			return serve(withUsage(anthropicStream(call("c1", "big", `{}`)), fullContext))
		case strings.Contains(string(body), asksForSummary):
			b.say("one more thing")
			return serve(anthropicStream(text(goodSummary)))
		}
		return serve(anthropicStream(text("done")))
	}))
	b.limits.ContextWindow = 20000
	b.limits.MaxTokens = 1000
	b.say("go")
	stop := b.startWith(b.session(), big(10))
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	bodies := b.backend.Requests()
	last := string(bodies[len(bodies)-1])
	summary, late := strings.Index(last, goodSummary), strings.Index(last, "one more thing")
	if summary < 0 || late < summary {
		t.Errorf("summary at %d, input at %d:\n%s", summary, late, dump(b.entries()))
	}
	if got := compactions(b.entries()); len(got) != 1 {
		t.Errorf("compactions = %+v", got)
	}
}

// Compacting on the way back from a long pause is the cheap time to do it.
func TestColdCacheCompactsSoonerAndWritesNoCache(t *testing.T) {
	t.Parallel()
	const used = 130000 // past the floor and well short of the limit
	run := func(t *testing.T, pause time.Duration) *bench {
		b := benchOn(t, replaybackend.Respond(func(body []byte) replaybackend.Exchange {
			if strings.Contains(string(body), asksForSummary) {
				return serve(anthropicStream(text(goodSummary)))
			}
			return serve(withUsage(anthropicStream(text("answer")), used))
		}))
		s := b.session()
		start := time.Now()
		s.cfg.Now = func() time.Time { return start.Add(pause) }
		b.say("one")
		stop := b.start(s)
		b.waitTurns(1)
		b.say("two")
		b.waitTurns(2)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		return b
	}
	if got := compactions(run(t, 0).entries()); len(got) != 0 {
		t.Errorf("warm: compactions = %+v", got)
	}
	cold := run(t, time.Hour)
	if got := compactions(cold.entries()); len(got) != 1 {
		t.Fatalf("cold: compactions = %+v", got)
	}
	asked, _ := summaryRequests(cold.backend.Requests())
	if n := strings.Count(string(asked[0]), "cache_control"); n != 1 {
		t.Errorf("a cold summary request has %d breakpoints", n)
	}
}

// memoryLog is a log held in memory, on a simulated clock. A session re-reads its log
// all the time and fsyncs every step, which a test this long would otherwise spend
// its whole time on, and the file log has the other tests. Entries go through their
// JSON form as they would there. Having no subscriptions costs only a little latency.
type memoryLog struct {
	now     func() time.Time
	mu      sync.Mutex
	entries []event.Entry
	ended   chan string // every turn's end, so that the test needn't poll
}

func (m *memoryLog) Append(_ context.Context, epoch uint64, item event.Item) (event.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	turn := item.TurnID
	item.TurnID = "" // it belongs on the entry
	data, err := json.Marshal(event.Entry{
		Seq: uint64(len(m.entries) + 1), SessionID: sessionID, Epoch: epoch, TurnID: turn,
		EmittedAtMs: m.now().UnixMilli(), Item: item,
	})
	if err != nil {
		return event.Entry{}, err
	}
	var e event.Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return event.Entry{}, err
	}
	m.entries = append(m.entries, e)
	if n, ok := item.Body.(event.Notice); ok {
		switch n.Code {
		case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
			m.ended <- n.Code
		}
	}
	return e, nil
}

func (m *memoryLog) Read(_ context.Context, from uint64, limit int) ([]event.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.entries[min(uint64(len(m.entries)), max(from, 1)-1):]
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out[:len(out):len(out)], nil
}

func (m *memoryLog) Subscribe(context.Context, uint64) (sessionlog.Subscription, error) {
	return nil, errors.New("no subscriptions here")
}

// soakModel is a model with a real limit. It answers a request by its size, refuses
// one that doesn't fit, and takes its time on a simulated clock.
type soakModel struct {
	window  int
	clock   *atomic.Int64 // simulated ms since the start
	mu      sync.Mutex
	calls   int
	largest int
	refused int
}

func (m *soakModel) respond(body []byte) replaybackend.Exchange {
	m.mu.Lock()
	defer m.mu.Unlock()
	tokens := len(body) / bytesPerToken
	m.largest = max(m.largest, tokens)
	m.clock.Add((40 * time.Second).Milliseconds())
	if tokens > m.window {
		m.refused++
		return tooLong()
	}
	if strings.Contains(string(body), asksForSummary) {
		return serve(withUsage(anthropicStream(text(goodSummary)), tokens))
	}
	m.calls++
	if m.calls%40 == 0 {
		return serve(withUsage(anthropicStream(text("that part is done")), tokens))
	}
	return serve(withUsage(anthropicStream(call(fmt.Sprintf("c%d", m.calls), "big", `{}`)), tokens))
}

// TestThreeHourSession runs a session the length of a working afternoon: 3 simulated
// hours of tool calls with pauses for a person to answer, against a model that
// enforces its window. The session has to get through it with nothing refused and
// nothing lost, at a bounded size and with its frozen prefix intact.
func TestThreeHourSession(t *testing.T) {
	t.Parallel()
	const window = 40000
	var clock atomic.Int64
	start := time.Date(2026, 10, 30, 13, 0, 0, 0, time.UTC)
	now := func() time.Time { return start.Add(time.Duration(clock.Load()) * time.Millisecond) }
	model := &soakModel{window: window, clock: &clock}
	b := benchOn(t, replaybackend.Respond(model.respond))
	b.limits.ContextWindow = window
	b.limits.MaxTokens = 1000
	log := &memoryLog{now: now, ended: make(chan string, 1)}
	b.wrapLog = func(Log) Log { return log }

	s := b.session()
	s.cfg.Now = now
	s.cfg.OutputDir = filepath.Join(t.TempDir(), "output")
	stop := b.startWith(s, big(4000))

	turns := 0
	for clock.Load() < (3 * time.Hour).Milliseconds() {
		say := event.Item{ID: event.ItemID(fmt.Sprintf("user:%d", turns)), Version: event.Version, Body: event.UserMessage{
			Content: []event.Part{{Type: event.PartText, Text: fmt.Sprintf("part %d of the work", turns)}},
			Source:  event.SourceHuman,
		}}
		if _, err := log.Append(context.Background(), 1, say); err != nil {
			t.Fatal(err)
		}
		turns++
		select {
		case <-log.ended:
		case <-time.After(testTimeout):
			t.Fatalf("turn %d did not end: %v\n%s", turns, stop(), dump(log.entries))
		}
		// A person reads the answer. Sometimes the cache goes cold meanwhile.
		pause := 30 * time.Second
		if turns%5 == 0 {
			pause = 10 * time.Minute
		}
		clock.Add(pause.Milliseconds())
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	entries := log.entries
	if got := ends(entries); len(got) != turns {
		t.Fatalf("%d turns ended of %d", len(got), turns)
	}
	for i, end := range ends(entries) {
		if end != NoticeTurnCompleted {
			t.Fatalf("turn %d ended %s: %+v", i, end, notices(entries, NoticeTurnFailed))
		}
	}
	if model.refused != 0 {
		t.Errorf("the model refused %d requests", model.refused)
	}
	if model.largest > window {
		t.Errorf("largest request %d tokens", model.largest)
	}
	if n := notices(entries, NoticeCompactionStopped); len(n) != 0 {
		t.Errorf("the breaker tripped: %+v", n)
	}
	if n := notices(entries, NoticeCompactionFailed); len(n) != 0 {
		t.Errorf("compaction failed: %+v", n)
	}
	if n := notices(entries, project.NoticeCode); len(n) != 0 {
		t.Errorf("the frozen prefix moved: %+v", n)
	}

	all := compactions(entries)
	if len(all) < 5 {
		t.Fatalf("only %d compactions in 3 hours", len(all))
	}
	var to uint64
	for i, c := range all {
		if c.PrefixEpoch != i+1 {
			t.Errorf("compaction %d has epoch %d", i, c.PrefixEpoch)
		}
		if c.Summarises.To <= to {
			t.Errorf("epoch %d went backwards: %d after %d", c.PrefixEpoch, c.Summarises.To, to)
		}
		to = c.Summarises.To
		if c.TokensAfter*2 > c.TokensBefore {
			t.Errorf("epoch %d only went from %d to %d tokens", c.PrefixEpoch, c.TokensBefore, c.TokensAfter)
		}
	}

	// Every output is in the log, and every span the model was told of is on disk.
	calls := finalCalls(entries)
	if len(calls) < 200 {
		t.Errorf("only %d tool calls", len(calls))
	}
	for _, c := range calls {
		if c.Status != event.ToolCompleted || !strings.Contains(string(c.RawOutput), "output-") {
			t.Fatalf("call %s: %s %.40s", c.ToolCallID, c.Status, c.RawOutput)
		}
	}
	dir := filepath.Join(s.cfg.OutputDir, "compacted")
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(all) {
		t.Errorf("%d segments for %d compactions", len(files), len(all))
	}
	var size int
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		size += strings.Count(string(data), "output-")
	}
	if size < len(calls)/2 {
		t.Errorf("segments hold %d outputs of %d", size, len(calls))
	}
	t.Logf("%s simulated, %d turns, %d calls, %d compactions, largest request %d tokens, %d log entries",
		time.Duration(clock.Load())*time.Millisecond, turns, model.calls, len(all), model.largest, len(entries))
}

// Put backs stay word for word, the newest however long, the ones before it only
// while they fit their own budget, which never pushes out what a person said.
func TestKeepersHoldPutBacksWithinABudget(t *testing.T) {
	t.Parallel()
	var c conversationLog
	note := func(id, s string, source event.MessageSource) {
		c.add(event.UserMessage{Content: []event.Part{{Type: event.PartText, Text: s}}, Source: source})
		c.entries[len(c.entries)-1].Item.ID = event.ItemID(id)
	}
	note(revertItem+"1", "short and old", event.SourceSystem)
	note(revertItem+"2", strings.Repeat("n", keptRevertBytes), event.SourceSystem) // too long, unless newest
	note(revertItem+"3", "short", event.SourceSystem)
	note(revertItem+"4", strings.Repeat("n", keptRevertBytes+1), event.SourceSystem) // the newest
	note("u1", "ask", event.SourceHuman)
	if got, want := keepers(c.entries, 5), []uint64{5, 4, 3, 1}; !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("kept %v, want %v", got, want)
	}
}

func sorted(xs []uint64) []uint64 {
	out := slices.Clone(xs)
	slices.Sort(out)
	return out
}
