package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

// maxEgressAsks is how many hosts one bash call puts to a person. The rest are
// told to the model as refused, and wait again when a command next tries them.
const maxEgressAsks = 4

// TaintEgress marks a session whose commands a person has let reach a host: what
// comes back from it is outside content. A registry reached before taint doesn't
// mark it. The reason names the hosts opened with the mark; the log keeps the first.
func TaintEgress(hosts ...string) event.Taint {
	reason := "a person let the session's commands reach a host"
	if len(hosts) > 0 {
		reason = "a person let the session's commands reach " + strings.Join(hosts, ", ")
	}
	return event.Taint{Reason: reason, Source: "bash:egress", By: event.TaintPeer, Via: event.TaintViaEgress}
}

// TaintTainting marks a session whose command connected to one of the hosts open
// before taint that anyone can publish to, such as github.com: see egress.Tainting.
func TaintTainting(host string) event.Taint {
	return event.Taint{Reason: "a command connected to " + host + ", where anyone can publish", Source: "bash:egress:" + host, By: event.TaintPeer, Via: event.TaintViaEgress}
}

// askEgress puts the hosts the sandbox's proxy refused, for want of a person's
// answer, to a person, one question each, and says what came of it for the model.
// A yes marks the session first, and opens the host for the rest of the session.
// It runs once a bash call is done, so a command is never held while someone gets
// to a terminal: it was told it was refused, and a retry after a yes gets through.
func askEgress(ctx context.Context, call Call, command string, env Env) (string, error) {
	e, ok := env.Sandbox.(Egress)
	if !ok {
		return "", nil
	}
	hosts := e.Waiting()
	if len(hosts) == 0 {
		return "", nil
	}
	if env.Gate == nil {
		return fmt.Sprintf("omni's egress proxy refused %s, and this session has nobody to ask", strings.Join(hosts, ", ")), nil
	}
	var opened, shut, unasked []string
	var nos []event.ApprovalDecision
	for i, host := range hosts {
		if i >= maxEgressAsks {
			unasked = append(unasked, host)
			continue
		}
		req := event.ApprovalRequest{
			ApprovalID: event.ApprovalID(fmt.Sprintf("apr-%s-egress-%d", call.ID, i)),
			ToolCallID: call.ID,
			// The host is a daemon fact: the proxy checked it is spelled as a host.
			// Hosts names it as what a yes opens, so the person reads it first.
			Subject: event.Subject{Type: policy.SubjectTool, Tool: "bash", Command: command, Escalation: EscalateNetwork, Hosts: []string{host}},
			// A yes opens the host, but can't let every later command reach it
			// unasked: a command's own words could carry anything the session has read
			// there. So the words promise what holds: the commands a person allows.
			Title: fmt.Sprintf("Let this session's commands you allow connect to %s from now on. "+
				"What comes back is outside content, so the session will be marked as tainted, "+
				"and you're asked before each command that can reach the internet or change your files", host),
			ReasonCode: event.ReasonSandboxEscalation,
			Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		}
		decision, err := Ask(ctx, event.ItemID(fmt.Sprintf("%s-egress-%d", call.ID, i)), req, env)
		if err != nil {
			return "", err
		}
		if decision.Decision != event.AllowOnce {
			e.Answer(host, false)
			shut = append(shut, host)
			nos = append(nos, decision)
			continue
		}
		if err := MarkTaint(env, TaintEgress(host)); err != nil {
			// Unmarked, it stays shut: what it sends would reach the model unmarked.
			return fmt.Sprintf("omni couldn't record this session's taint, so %s stays shut: %v", host, err), nil
		}
		e.Answer(host, true)
		opened = append(opened, host)
	}
	var notes []string
	if len(opened) > 0 {
		notes = append(notes, fmt.Sprintf("a person let this session's commands reach %s, so running the command again will get through", strings.Join(opened, ", ")))
	}
	if len(shut) > 0 {
		notes = append(notes, fmt.Sprintf("a person said no to %s for this session.%s", strings.Join(shut, ", "), event.SaidOnce(nos)))
	}
	if len(unasked) > 0 {
		notes = append(notes, fmt.Sprintf("omni's egress proxy refused %s, and nobody was asked yet: a command that tries again will be asked about", strings.Join(unasked, ", ")))
	}
	return strings.Join(notes, "; "), nil
}

// NetworkRefusedField is the field of a bash result that is true when the sandbox's
// proxy refused a connection while the call ran, whatever the command printed or its
// exit code said. It is omni's own, never the command's: a count made in the proxy.
const NetworkRefusedField = "network_refused"

// EgressRefusals is a sandbox whose proxy counts the connections it has refused.
type EgressRefusals interface {
	Refusals() int
}

// EgressReasons is a sandbox that can also say why its proxy refused, in words for
// the agent: a command often prints nothing of it, and the agent then guesses that
// someone said no.
type EgressReasons interface {
	// RefusedSince is why the refusals counted after the first n were refused, each
	// said once, leaving out those a question follows.
	RefusedSince(n int) []string
}

// refusedSince is EgressReasons' answer, if the sandbox has one.
func refusedSince(env Env, n int) string {
	r, ok := env.Sandbox.(EgressReasons)
	if !ok {
		return ""
	}
	why := r.RefusedSince(n)
	if len(why) > maxRefusedReasons {
		why = why[len(why)-maxRefusedReasons:]
	}
	return strings.Join(why, "; ")
}

const maxRefusedReasons = 3

// egressRefusals is how many connections the session's proxy has refused so far.
func egressRefusals(env Env) int {
	if r, ok := env.Sandbox.(EgressRefusals); ok {
		return r.Refusals()
	}
	return 0
}

// withField sets one field of a result's JSON output, keeping everything else.
func withField(res Result, name string, value any) (Result, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(res.Output, &fields); err != nil || fields == nil {
		return res, err
	}
	enc, err := json.Marshal(value)
	if err != nil {
		return res, err
	}
	fields[name] = enc
	out, err := json.Marshal(fields)
	if err != nil {
		return res, err
	}
	res.Output = out
	return res, nil
}

// withNote adds to a result's note, keeping everything else it says.
func withNote(res Result, note string) (Result, error) {
	if note == "" {
		return res, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(res.Output, &fields); err != nil || fields == nil {
		return res, err
	}
	var had string
	if raw, ok := fields["note"]; ok {
		_ = json.Unmarshal(raw, &had)
	}
	if had != "" {
		note = had + "; " + note
	}
	enc, err := json.Marshal(note)
	if err != nil {
		return res, err
	}
	fields["note"] = enc
	out, err := json.Marshal(fields)
	if err != nil {
		return res, err
	}
	res.Output = out
	return res, nil
}
