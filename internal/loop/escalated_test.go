package loop

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// openSandbox records what is opened, and says which hosts may be asked about.
type openSandbox struct {
	tools.Unconfined
	mu       sync.Mutex
	askable  []string
	answered []string
}

func (s *openSandbox) Waiting() []string { return nil }
func (s *openSandbox) Answer(h string, yes bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if yes {
		s.answered = append(s.answered, h)
	}
}
func (s *openSandbox) Askable(h string) bool { return slices.Contains(s.askable, h) }

// recordSink keeps what is emitted, in order.
type recordSink struct {
	mu    sync.Mutex
	items []event.Item
}

func (r *recordSink) Emit(it event.Item) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, it)
	return nil
}
func (r *recordSink) EmitDelta(event.Delta) {}

// answerGate answers every question the same, after noting what was opened by then.
type answerGate struct {
	with    event.ApprovalOption
	message string
	sb      *openSandbox
	asked   []event.ApprovalRequest
	openYet []string
}

func (g *answerGate) Wait(_ context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error) {
	g.asked = append(g.asked, req)
	g.openYet = slices.Clone(g.sb.answered)
	return event.ApprovalDecision{ApprovalID: req.ApprovalID, Decision: g.with, Message: g.message}, nil
}

// The sites an escalated command reads from are named in its one question and opened
// only on its yes, the session marked first; a site the proxy wouldn't have asked
// about, or one in a command omni can't follow, is neither named nor opened.
func TestHostsAreOpenedOnlyOnTheYesThatNamesThem(t *testing.T) {
	const input = `{"command":"curl -sS https://example.com && curl https://shut.example/","escalate":"network","justification":"read it"}`
	call := tools.Call{ID: "c1", Name: "bash", Input: []byte(input)}
	for _, yes := range []bool{true, false} {
		sb := &openSandbox{askable: []string{"example.com:443"}}
		sink := &recordSink{}
		gate := &answerGate{with: event.RejectOnce, sb: sb}
		if yes {
			gate.with = event.AllowOnce
		}
		env := tools.Env{Sandbox: sb, Sink: sink, Gate: gate, Policy: func(context.Context, policy.Query) (policy.Verdict, error) {
			return policy.Verdict{Decision: policy.Ask}, nil
		}}
		esc, ok := tools.BashEscalation(call.Input)
		if !ok {
			t.Fatal("not an escalation")
		}
		_, _, err := authorizeEscalated(context.Background(), call, esc, env)
		if len(gate.asked) != 1 || !slices.Equal(gate.asked[0].Subject.Hosts, []string{"example.com:443"}) || len(gate.openYet) != 0 {
			t.Fatalf("asked %+v, open before the answer: %v", gate.asked, gate.openYet)
		}
		// The agent's reason is shown as the agent's, apart from omni's words.
		if gate.asked[0].Justification != esc.Justification || esc.Justification == "" {
			t.Fatalf("the agent's reason isn't shown: %+v", gate.asked[0])
		}
		if !yes {
			if err == nil || len(sb.answered) != 0 {
				t.Fatalf("a no opened %v, err %v", sb.answered, err)
			}
			continue
		}
		if err != nil || !slices.Equal(sb.answered, []string{"example.com:443"}) {
			t.Fatalf("opened %v, err %v", sb.answered, err)
		}
		marked := slices.ContainsFunc(sink.items, func(it event.Item) bool {
			tt, ok := it.Body.(event.Taint)
			return ok && tt.Source == tools.TaintEgress().Source
		})
		if !marked {
			t.Fatal("opened a host without marking the session")
		}
	}

	sb := &openSandbox{askable: []string{"example.com:443"}}
	gate := &answerGate{with: event.AllowOnce, sb: sb}
	env := tools.Env{Sandbox: sb, Sink: &recordSink{}, Gate: gate, Policy: func(context.Context, policy.Query) (policy.Verdict, error) {
		return policy.Verdict{Decision: policy.Ask}, nil
	}}
	if _, _, err := authorizeEscalated(context.Background(), call, tools.Escalated{Command: "echo https://example.com > /dev/null; curl https://example.com", Access: tools.EscalateNetwork, Justification: "x"}, env); err != nil {
		t.Fatal(err)
	}
	if len(gate.asked[0].Subject.Hosts) != 0 || len(sb.answered) != 0 {
		t.Fatalf("named %v, opened %v for a command omni can't follow", gate.asked[0].Subject.Hosts, sb.answered)
	}
}

// What the person says with a no reaches the agent with the refusal, as theirs.
func TestTheAgentHearsWhatThePersonSaidWithANo(t *testing.T) {
	const input = `{"command":"curl -sS https://example.com","escalate":"network","justification":"read it"}`
	call := tools.Call{ID: "c1", Name: "bash", Input: []byte(input)}
	sb := &openSandbox{}
	gate := &answerGate{with: event.RejectOnce, message: "use the copy in Downloads", sb: sb}
	env := tools.Env{Sandbox: sb, Sink: &recordSink{}, Gate: gate, Policy: func(context.Context, policy.Query) (policy.Verdict, error) {
		return policy.Verdict{Decision: policy.Ask}, nil
	}}
	_, _, err := authorizeEscalated(context.Background(), call, tools.Escalated{Command: "curl -sS https://example.com", Access: tools.EscalateNetwork, Justification: "x"}, env)
	if err == nil || !strings.HasSuffix(err.Error(), "did not run. The person said: \u201cuse the copy in Downloads\u201d "+event.RefusedText) {
		t.Fatalf("got %v", err)
	}
	// Words on a yes say nothing: only a no carries them.
	if said := (event.ApprovalDecision{Decision: event.AllowOnce, Message: "x"}).Said(); said != "" {
		t.Fatalf("a yes said %q", said)
	}
	// A no omni gave when nobody answered is nobody's: the agent isn't told a person refused.
	if said := event.Expired("a1", event.ReasonTurnCompleted).Said(); said != "" {
		t.Fatalf("an automatic no said %q", said)
	}
	// A no without words still says what a no means.
	if said := (event.ApprovalDecision{Decision: event.RejectOnce, By: "phone"}).Said(); said != " "+event.RefusedText {
		t.Fatalf("a plain no said %q", said)
	}
}
