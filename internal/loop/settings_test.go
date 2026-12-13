package loop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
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
	t.Parallel()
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
	t.Parallel()
	top := requestAfter(t, newBench(t, serve(anthropicStream(text("done")))))
	if _, ok := top["output_config"]; ok {
		t.Error("output_config was sent")
	}
	if got := string(top["max_tokens"]); got != "16000" {
		t.Errorf("max_tokens = %s", got)
	}
}

func TestMaxOutputTokensReachesEachAPI(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	for _, tc := range []struct {
		name, subagent, input, want string
	}{
		{"none configured", "", `{"task":"t"}`, "claude-test"},
		{"configured", "claude-small", `{"task":"t"}`, "claude-small"},
		{"the call names one", "claude-small", `{"task":"t","model":"claude-big"}`, "claude-big"},
		{"a fork stays put", "claude-small", `{"task":"t","fork":true}`, "claude-test"},
		{"a fork can be told", "claude-small", `{"task":"t","fork":true,"model":"claude-big"}`, "claude-big"},
		{"inherit is no choice", "claude-small", `{"task":"t","model":"inherit"}`, "claude-small"},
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

// A route moves only a fresh child that would have run on the session's own
// model. A fork, a browser child, and a model a person or the call chose stay as they
// were, and the route isn't even asked about them.
func TestARouteMovesOnlyAFreshChild(t *testing.T) {
	t.Parallel()
	receipt := routing.Receipt{ID: "rcpt"}
	for _, tc := range []struct {
		name, subagent, input, want string
		routed                      bool
	}{
		{"a fresh child", "", `{"task":"t"}`, "claude-cheap", true},
		{"the call names one", "", `{"task":"t","model":"claude-big"}`, "claude-big", false},
		{"a person set the subagent model", "claude-small", `{"task":"t"}`, "claude-small", false},
		{"a fork", "", `{"task":"t","fork":true}`, "claude-test", false},
		{"a browser child", "", `{"task":"t","browser":true}`, "claude-test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nest := &spawnNest{}
			var asked []routing.Segment
			b := newBench(t, serve(anthropicStream(call("c1", "spawn", tc.input))), serve(anthropicStream(text("done"))))
			b.model, b.subagent, b.nest = "claude-test", tc.subagent, nest
			b.route = func(seg routing.Segment, from string) (routing.Decision, bool, []error) {
				asked = append(asked, seg)
				if seg != routing.SegmentChild || from != "claude-test" {
					t.Errorf("asked about %s from %s", seg, from)
				}
				return routing.Decision{Segment: seg, From: from, To: "claude-cheap", Receipt: receipt}, true, nil
			}
			requestAfter(t, b)
			if len(nest.got) != 1 || nest.got[0].Model != tc.want || (nest.got[0].Route != nil) != tc.routed {
				t.Fatalf("got %+v, want %s routed %v", nest.got, tc.want, tc.routed)
			}
			if tc.routed && (nest.got[0].Route.Receipt.ID != "rcpt" || nest.got[0].Route.From != "claude-test") {
				t.Fatalf("route: %+v", nest.got[0].Route)
			}
			if !tc.routed && len(asked) != 0 {
				t.Fatalf("the route was asked about %v", asked)
			}
			// The session itself stays on its model: the next request is still its own.
			for _, e := range b.entries() {
				if c, ok := e.Item.Body.(event.ModelCall); ok && c.Model != "claude-test" {
					t.Fatalf("the session called %s", c.Model)
				}
			}
		})
	}
}

// A route that is refused when it would be used leaves the child on the session's
// model, and the session's log says why.
func TestARefusedRouteIsSaid(t *testing.T) {
	t.Parallel()
	nest := &spawnNest{}
	b := newBench(t, serve(anthropicStream(call("c1", "spawn", `{"task":"t"}`))), serve(anthropicStream(text("done"))))
	b.model, b.nest = "claude-test", nest
	b.route = func(routing.Segment, string) (routing.Decision, bool, []error) {
		return routing.Decision{}, false, []error{errors.New("routing: receipt abc was made 2026-09-01, more than 30 days ago")}
	}
	requestAfter(t, b)
	if len(nest.got) != 1 || nest.got[0].Model != "claude-test" || nest.got[0].Route != nil {
		t.Fatalf("got %+v", nest.got)
	}
	var said bool
	for _, e := range b.entries() {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeRouteRefused {
			said = strings.Contains(n.Text, "more than 30 days") && strings.Contains(n.Text, "stays on claude-test")
		}
	}
	if !said {
		t.Fatalf("no refusal on the log:\n%s", dump(b.entries()))
	}
}

// The schema is in every frozen prefix and doesn't change for a browser child: the
// flag is read from a call without being advertised, and the schema's bytes stay put.
func TestSpawnBrowserIsReadAndNotAdvertised(t *testing.T) {
	t.Parallel()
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

// projectedTop freezes a session's prefix as a run would, then projects its first
// request and returns the request's top-level fields. A refused prefix or projection
// is returned as the error.
func projectedTop(t *testing.T, b *bench, edit func([]byte) []byte) (map[string]json.RawMessage, error) {
	t.Helper()
	s := b.session()
	s.tools = s.build()
	params, err := s.params()
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		params = edit(params)
	}
	if err := s.freeze(context.Background(), "system", params, ""); err != nil {
		return nil, err
	}
	b.say("hi")
	req, err := project.Project(b.entries(), project.Policy{})
	if err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(req.Body, &top); err != nil {
		t.Fatal(err)
	}
	return top, nil
}

// Anthropic models that take adaptive thinking are asked for it, on every route a
// Messages request goes by, unless config says not to. Older ones are sent none, and
// no request carries a sampling parameter.
func TestThinkingGoesInTheRequest(t *testing.T) {
	t.Parallel()
	off, on := false, true
	const adaptive = `{"type":"adaptive"}`
	for _, tc := range []struct {
		name, family, model, effort string
		thinking                    *bool
		want, wantEffort            string // "" is absent
	}{
		{"haiku 5.5", provider.FamilyAnthropic, "claude-haiku-5-5", "", nil, adaptive, ""},
		{"opus 4.6", provider.FamilyAnthropic, "claude-opus-4-6", "", nil, adaptive, ""},
		{"opus 5.5 with effort", provider.FamilyAnthropic, "claude-opus-5-5", "high", nil, adaptive, `{"effort":"high"}`},
		{"fable", provider.FamilyAnthropic, "claude-fable-5-2", "", nil, adaptive, ""},
		{"config says on", provider.FamilyAnthropic, "claude-sonnet-5-5", "", &on, adaptive, ""},
		{"vertex", provider.FamilyAnthropicVertex, "claude-sonnet-4-6", "medium", nil, adaptive, `{"effort":"medium"}`},
		{"vertex dated", provider.FamilyAnthropicVertex, "claude-opus-4-6@20260205", "", nil, adaptive, ""},
		{"gateway", provider.FamilyAnthropic, "anthropic/claude-haiku-5.5", "", nil, adaptive, ""},
		{"gateway dashed", provider.FamilyAnthropic, "anthropic/claude-opus-4-7", "", nil, adaptive, ""},
		{"older model", provider.FamilyAnthropic, "claude-haiku-4-5", "", nil, "", ""},
		{"older on vertex", provider.FamilyAnthropicVertex, "claude-opus-4-5@20251101", "low", nil, "", `{"effort":"low"}`},
		{"older through a gateway", provider.FamilyAnthropic, "anthropic/claude-sonnet-4.5", "", nil, "", ""},
		{"unknown name", provider.FamilyAnthropic, "claude-test", "", nil, "", ""},
		{"config off", provider.FamilyAnthropic, "claude-opus-4-8", "", &off, "", ""},
		{"config off keeps effort", provider.FamilyAnthropicVertex, "claude-opus-5-5", "low", &off, "", `{"effort":"low"}`},
		{"openai", provider.FamilyOpenAI, "gpt-6", "", nil, "", ""},
		{"openai named like claude", provider.FamilyOpenAI, "anthropic/claude-opus-5-5", "", nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBench(t)
			b.family, b.model, b.effort, b.thinking = tc.family, tc.model, tc.effort, tc.thinking
			top, err := projectedTop(t, b, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(top["thinking"]); got != tc.want {
				t.Errorf("thinking = %q, want %q", got, tc.want)
			}
			if got := string(top["output_config"]); got != tc.wantEffort {
				t.Errorf("output_config = %q, want %q", got, tc.wantEffort)
			}
			for _, sampling := range []string{"temperature", "top_p", "top_k", "tool_choice"} {
				if v, ok := top[sampling]; ok {
					t.Errorf("%s = %s was sent", sampling, v)
				}
			}
			if provider.MessagesShaped(tc.family) && string(top["max_tokens"]) != "16000" {
				t.Errorf("max_tokens = %s", top["max_tokens"])
			}
		})
	}
}

// A sampling parameter can't be frozen alongside thinking: the API version omni uses
// refuses them, so omni refuses the prefix before any request goes.
func TestSamplingParamsAreRefusedWithThinking(t *testing.T) {
	t.Parallel()
	for _, param := range []string{"temperature", "top_p", "top_k"} {
		t.Run(param, func(t *testing.T) {
			b := newBench(t)
			b.model = "claude-opus-5-5"
			_, err := projectedTop(t, b, func(p []byte) []byte {
				if !strings.Contains(string(p), `"thinking":{"type":"adaptive"}`) {
					t.Fatalf("params %s", p)
				}
				return []byte(strings.Replace(string(p), "{", `{"`+param+`":1,`, 1))
			})
			if err == nil || !strings.Contains(err.Error(), param) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
