package loop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// requestAfter runs one turn and returns the top of the request it sent.
func requestAfter(t *testing.T, b *bench) map[string]json.RawMessage {
	t.Helper()
	b.say("go")
	stop := b.start(b.session())
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b.backend.Requests()[0], &top); err != nil {
		t.Fatal(err)
	}
	return top
}

func TestReasoningEffortGoesInTheRequest(t *testing.T) {
	b := newBench(t, serve(anthropicStream(text("done"))))
	b.effort = "xhigh"
	top := requestAfter(t, b)
	if got := string(top["output_config"]); got != `{"effort":"xhigh"}` {
		t.Errorf("output_config = %s", got)
	}

	o := newBench(t, serve(openaiStream(text("done"))))
	o.family, o.model = provider.FamilyOpenAI, "gpt-test"
	o.effort = "minimal"
	top = requestAfter(t, o)
	if got := string(top["reasoning"]); got != `{"effort":"minimal"}` {
		t.Errorf("reasoning = %s", got)
	}
	if !strings.Contains(string(top["include"]), "reasoning.encrypted_content") {
		t.Errorf("include = %s", top["include"])
	}
}

func TestNoEffortSendsNoEffort(t *testing.T) {
	top := requestAfter(t, newBench(t, serve(anthropicStream(text("done")))))
	if _, ok := top["output_config"]; ok {
		t.Error("output_config was sent")
	}
	if got := string(top["max_tokens"]); got != "16000" {
		t.Errorf("max_tokens = %s", got)
	}
}

func TestMaxOutputTokensReachesEachAPI(t *testing.T) {
	b := newBench(t, serve(anthropicStream(text("done"))))
	b.limits.MaxTokens = 4000
	if got := string(requestAfter(t, b)["max_tokens"]); got != "4000" {
		t.Errorf("max_tokens = %s", got)
	}

	o := newBench(t, serve(openaiStream(text("done"))))
	o.family, o.model = provider.FamilyOpenAI, "gpt-test"
	o.limits.MaxTokens = 4000
	if got := string(requestAfter(t, o)["max_output_tokens"]); got != "4000" {
		t.Errorf("max_output_tokens = %s", got)
	}

	// With nothing configured OpenAI's request says nothing, as it always has.
	d := newBench(t, serve(openaiStream(text("done"))))
	d.family, d.model = provider.FamilyOpenAI, "gpt-test"
	if _, ok := requestAfter(t, d)["max_output_tokens"]; ok {
		t.Error("max_output_tokens was sent")
	}
}

// An effort frozen into a session would be refused on every request after it.
func TestAnEffortTheAPIDoesntTakeIsNotFrozen(t *testing.T) {
	b := newBench(t)
	b.effort = "minimal"
	err := b.session().Prepare(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reasoning_effort") {
		t.Fatalf("got %v", err)
	}
	if entries := b.entries(); len(entries) != 0 {
		for _, e := range entries {
			if _, ok := e.Item.Body.(event.ContextPrefix); ok {
				t.Fatal("it was frozen")
			}
		}
	}
	b.effort = "low"
	if err := b.session().Prepare(context.Background()); err != nil {
		t.Fatalf("mending config didn't mend the session: %v", err)
	}
}

// spawnNest records what it is asked for.
type spawnNest struct{ got []Spawn }

func (n *spawnNest) Spawn(_ context.Context, req Spawn) (event.Result, error) {
	n.got = append(n.got, req)
	return event.Result{}, nil
}
func (*spawnNest) Await(context.Context, event.ToolCallID) (event.Result, error) {
	return event.Result{}, nil
}
func (*spawnNest) Abandon(context.Context, event.ToolCallID) error { return nil }
func (*spawnNest) TurnStopped(context.Context) error               { return nil }
func (*spawnNest) Admit(context.Context) error                     { return nil }
func (*spawnNest) AdmitEvent(context.Context) error                { return nil }
func (*spawnNest) AdmitCommand(context.Context) (func(), error)    { return func() {}, nil }
func (*spawnNest) Parked(context.Context, event.ApprovalID) error  { return nil }

func TestSubagentModelIsForAChildNothingNames(t *testing.T) {
	for _, tc := range []struct {
		name, subagent, input, want string
	}{
		{"none configured", "", `{"task":"t"}`, "claude-test"},
		{"configured", "claude-small", `{"task":"t"}`, "claude-small"},
		{"the call names one", "claude-small", `{"task":"t","model":"claude-big"}`, "claude-big"},
		{"a fork stays put", "claude-small", `{"task":"t","fork":true}`, "claude-test"},
		{"a fork can be told", "claude-small", `{"task":"t","fork":true,"model":"claude-big"}`, "claude-big"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nest := &spawnNest{}
			b := newBench(t, serve(anthropicStream(call("c1", "spawn", tc.input))), serve(anthropicStream(text("done"))))
			b.model, b.subagent, b.nest = "claude-test", tc.subagent, nest
			requestAfter(t, b)
			if len(nest.got) != 1 || nest.got[0].Model != tc.want {
				t.Fatalf("got %+v, want %s", nest.got, tc.want)
			}
		})
	}
}

// The schema is in every frozen prefix and doesn't change for a browser child: the
// flag is read from a call without being advertised, and the schema's bytes stay put.
func TestSpawnBrowserIsReadAndNotAdvertised(t *testing.T) {
	for input, want := range map[string]bool{`{"task":"t"}`: false, `{"task":"t","browser":true}`: true} {
		nest := &spawnNest{}
		b := newBench(t, serve(anthropicStream(call("c1", "spawn", input))), serve(anthropicStream(text("done"))))
		b.nest = nest
		requestAfter(t, b)
		if len(nest.got) != 1 || nest.got[0].Browser != want {
			t.Fatalf("%s: got %+v", input, nest.got)
		}
	}
	if strings.Contains(spawnSchema, "browser") {
		t.Error("the spawn schema advertises browser, which changes every prefix")
	}
}
