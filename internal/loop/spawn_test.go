package loop

import (
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestSpendCountsACachedReadAsATenth(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	got := Spend(event.Usage{Scope: "model_call", Models: []event.ModelUsage{{
		InputTokens: n(100), OutputTokens: n(10), CacheWriteTokens: n(1), CacheReadTokens: n(1000),
	}}})
	if got != 211 {
		t.Fatalf("spend = %d", got)
	}
	if got := Spend(event.Usage{Scope: "turn", Models: []event.ModelUsage{{InputTokens: n(100)}}}); got != 0 {
		t.Fatalf("a turn's total counted again: %d", got)
	}
}

func notice(code, text string) event.Entry {
	return event.Entry{Item: event.Item{Body: event.Notice{Code: code, Text: text}}}
}

func message(text string) event.Entry {
	return event.Entry{Item: event.Item{Body: event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: text}}}}}
}

func TestOutcomeReadsTheLog(t *testing.T) {
	for _, c := range []struct {
		name    string
		entries []event.Entry
		why     error
		status  string
		summary string
	}{
		{"finished", []event.Entry{message("first"), message("last"), notice(NoticeTurnCompleted, "")}, nil, event.ResultCompleted, "last"},
		{"failed", []event.Entry{message("partly"), notice(NoticeTurnFailed, "the model broke")}, nil, event.ResultFailed, "the model broke"},
		{"interrupted", []event.Entry{message("partly"), notice(NoticeTurnInterrupted, "")}, nil, event.ResultInterrupted, "partly"},
		{"cancelled", []event.Entry{notice(NoticeTurnInterrupted, ""), notice(NoticeCancelled, "")}, nil, event.ResultCancelled, ""},
		{"over budget", []event.Entry{notice(NoticeTreeLimit, "spent"), notice(NoticeTurnFailed, "spent")}, nil, event.ResultOverBudget, "spent"},
		{"never ran", []event.Entry{notice(NoticeCannotRun, "no key")}, nil, event.ResultFailed, "no key"},
		{"run broke", nil, errors.New("lost the lease"), event.ResultFailed, "lost the lease"},
	} {
		got := Outcome(c.entries, c.why)
		if got.Status != c.status || got.Summary != c.summary {
			t.Errorf("%s: got %+v", c.name, got)
		}
	}
}

func TestForkPointStopsBeforeTheResponseThatCalled(t *testing.T) {
	item := func(id string, body event.Body) event.Entry {
		return event.Entry{Item: event.Item{ID: event.ItemID(id), Body: body}}
	}
	entries := []event.Entry{
		item("in", event.UserMessage{}),
		item("out:1", event.ModelOutput{}),
		item("out:1", event.ModelOutput{}),
		item("tool:a", event.ToolCall{ToolCallID: "a"}),
		item("out:2", event.ModelOutput{}),
		item("in2", event.UserMessage{}), // arrived during the response, and is the parent's
		item("out:2", event.ModelOutput{}),
		item("tool:b", event.ToolCall{ToolCallID: "b"}),
	}
	if got := ForkPoint(entries, "b"); got != 4 {
		t.Fatalf("fork point = %d", got)
	}
}

func TestSummaryIsCutForTheModelNotTheLog(t *testing.T) {
	res, err := spawnOutput(event.Result{Status: event.ResultCompleted, Summary: strings.Repeat("é", maxResultBytes), SessionID: "ses_x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Output) > maxResultBytes+200 || !strings.Contains(string(res.Output), "ses_x") {
		t.Fatalf("%d bytes", len(res.Output))
	}
}

// A retry is another call, and the one it follows can have spent something.
func TestARetryAsksAgain(t *testing.T) {
	cut := serve(anthropicStream(part{text: "x", unfinished: true}))
	b := newBench(t, cut, cut, cut)
	b.limits.MaxAttempts = 3
	b.nest = &admitNest{left: 1, err: &LimitError{Limit: LimitBudget, Text: "the budget is spent"}}
	b.say("go")
	b.complete(1)
	entries := b.entries()
	if got := len(b.backend.Requests()); got != 1 {
		t.Fatalf("%d requests:\n%s", got, dump(entries))
	}
	got := notices(entries, NoticeBudget)
	if len(got) != 1 || got[0].Text != "the budget is spent" || len(notices(entries, NoticeTreeLimit)) != 0 {
		t.Fatalf("log:\n%s", dump(entries))
	}
}

// What a call cost goes by the model's name, which a provider needn't give.
func TestUsageNamesTheModelAProviderDidnt(t *testing.T) {
	unnamed := strings.Replace(string(anthropicStream(text("hi"))), `"model":"claude-test",`, "", 1)
	b := newBench(t, serve([]byte(unnamed)))
	b.say("go")
	b.complete(1)
	for _, e := range b.entries() {
		if u, ok := e.Item.Body.(event.Usage); ok && u.Scope == ModelCallScope {
			if u.Models[0].Model != b.model {
				t.Fatalf("usage names %q", u.Models[0].Model)
			}
			return
		}
	}
	t.Fatal("no usage")
}
