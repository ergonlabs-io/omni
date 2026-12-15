package loop

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
)

const touch = `{"command":"touch ran"}`

// policyOf is an engine with these rules for the owner's.
func policyOf(t *testing.T, rules string) policy.Engine {
	t.Helper()
	user, err := policy.Parse("test", rules)
	if err != nil {
		t.Fatal(err)
	}
	return policy.New(policy.Layers{User: user})
}

// runUnder runs a session under these rules and stops once its turn has.
func (b *bench) runUnder(rules string) []event.Entry {
	b.t.Helper()
	s := b.session()
	s.cfg.Policy = policyOf(b.t, rules)
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		b.t.Fatal(err)
	}
	return b.entries()
}

func TestADeniedToolDoesNotRun(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	b.gate = true
	entries := b.runUnder("tool bash * deny")
	if b.ran() {
		t.Fatal("it ran")
	}
	got := finalCall(t, entries, "c1")
	if got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "does not allow") || !strings.Contains(string(got.RawOutput), "test:1") {
		t.Fatalf("%+v", got)
	}
	if len(requestsOn(entries)) != 0 {
		t.Fatalf("a deny asked someone:\n%s", dump(entries))
	}
}

func TestAToolWaitsForAnAnswerWhenARuleSaysAsk(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer event.ApprovalOption
		runs   bool
		status event.ToolStatus
	}{
		"allowed":  {event.AllowOnce, true, event.ToolCompleted},
		"rejected": {event.RejectOnce, false, event.ToolFailed},
		// A rule's ask only offers once, so any other yes isn't one.
		"always": {event.AllowAlways, false, event.ToolFailed},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
			b.gate = true
			s := b.session()
			s.cfg.Policy = policyOf(t, "tool bash * ask")
			stop := b.start(s)
			b.say("go")

			req := b.waitForRequest()
			if b.ran() {
				t.Fatal("it ran before anyone answered")
			}
			if req.ReasonCode != event.ReasonPolicy || req.Subject.Tool != "bash" || !strings.Contains(req.Subject.Command, "touch ran") {
				t.Fatalf("%+v", req)
			}
			if req.ToolCallID != "c1" || !strings.Contains(req.Title, "test:1") {
				t.Fatalf("%+v", req)
			}
			b.decide(req.ApprovalID, c.answer)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if b.ran() != c.runs {
				t.Fatalf("ran = %v", b.ran())
			}
			if got := finalCall(t, b.entries(), "c1"); got.Status != c.status {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A rule can want a person rather than anyone: the call waits as for an ask, and the
// question says whose it is, which is what keeps a session from answering it.
func TestAPersonRuleWaitsForAPerson(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	b.gate = true
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * person")
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	if b.ran() {
		t.Fatal("it ran before anyone answered")
	}
	if req.ReasonCode != event.ReasonPersonOnly || !slices.Equal(req.Options, []event.ApprovalOption{event.AllowOnce, event.RejectOnce}) {
		t.Fatalf("%+v", req)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.ran() {
		t.Fatal("a person's yes didn't run it")
	}
}

func TestARuleOnlyAsksWhereSomeoneCanAnswer(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	entries := b.runUnder("tool bash * ask")
	if b.ran() || len(requestsOn(entries)) != 0 {
		t.Fatalf("ran = %v:\n%s", b.ran(), dump(entries))
	}
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "nobody to ask") {
		t.Fatalf("%+v", got)
	}
}

// A rule that asks about a call that also asks for wider access is one question: the
// stricter of the two answers policy gives stands. A rule's "person" makes it a
// person's question, and a rule's no is a no, asked of nobody.
func TestARuleAndAnEscalationAreOneQuestion(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rule   string
		reason event.ApprovalReason
	}{
		{"tool bash * ask", event.ReasonSandboxEscalation},
		{"tool bash * person", event.ReasonPersonOnly},
	} {
		b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
		b.gate = true
		s := b.session()
		s.cfg.Policy = policyOf(t, c.rule)
		stop := b.start(s)
		b.say("go")
		req := b.waitForRequest()
		if req.ReasonCode != c.reason || req.Subject.Escalation != event.EscalateNetwork {
			t.Fatalf("%s: %+v", c.rule, req)
		}
		b.decide(req.ApprovalID, event.AllowOnce)
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if n := len(requestsOn(b.entries())); n != 1 || !b.ran() {
			t.Fatalf("%s: asked %d times, ran = %v", c.rule, n, b.ran())
		}
	}

	b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
	b.gate = true
	entries := b.runUnder("tool bash * deny")
	if b.ran() || len(requestsOn(entries)) != 0 {
		t.Fatalf("ran = %v:\n%s", b.ran(), dump(entries))
	}
}

// Call IDs can be the model's to choose, and the names built from them mustn't let an
// answer to one question stand for another.
func TestAnAnswerCantReachAQuestionItWasNotFor(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("k", "read", `{"path":"a.txt"}`), call("k-policy", "bash", escalation)), reply(text("done")))
	b.gate = true
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool read * ask")
	stop := b.start(s)
	b.say("go")

	b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
	b.waitFor("the second question", func(entries []event.Entry) bool { return len(requestsOn(entries)) > 1 })
	if b.ran() {
		t.Fatal("the answer about the read let the escalation through")
	}
	second := requestsOn(b.entries())[1]
	if second.Subject.Escalation == "" || second.ApprovalID == requestsOn(b.entries())[0].ApprovalID {
		t.Fatalf("%+v", second)
	}
	b.decide(second.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.ran() {
		t.Fatal("it ran")
	}
}

func TestARuleCanRefuseAnEscalationButNotGrantOne(t *testing.T) {
	t.Parallel()
	t.Run("refused", func(t *testing.T) {
		b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
		b.gate = true
		entries := b.runUnder("tool bash escalate:network deny")
		if b.ran() || len(requestsOn(entries)) != 0 {
			t.Fatalf("ran = %v:\n%s", b.ran(), dump(entries))
		}
		if got := finalCall(t, entries, "c1"); !strings.Contains(string(got.RawOutput), "does not allow network access") {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("not granted", func(t *testing.T) {
		b := newBench(t, reply(call("c1", "bash", escalation)), reply(text("done")))
		b.gate = true
		s := b.session()
		s.cfg.Policy = policyOf(t, "tool bash escalate:network allow")
		stop := b.start(s)
		b.say("go")
		req := b.waitForRequest()
		if req.ReasonCode != event.ReasonSandboxEscalation {
			t.Fatalf("%+v", req)
		}
		if b.ran() {
			t.Fatal("a rule let an escalation through")
		}
		b.decide(req.ApprovalID, event.RejectOnce)
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
	})
}

// A patch sent to the shell is an edit, and it's the edit that gets checked.
func TestAPatchThroughTheShellIsCheckedAsAnEdit(t *testing.T) {
	t.Parallel()
	input := `{"command":"apply_patch <<'EOF'\n*** Begin Patch\n*** Add File: ran\n+x\n*** End Patch\nEOF"}`
	b := newBench(t, reply(call("c1", "bash", input)), reply(text("done")))
	entries := b.runUnder("tool edit * deny")
	if b.ran() {
		t.Fatalf("it ran:\n%s", dump(entries))
	}
	if got := finalCall(t, entries, "c1"); got.Tool != "edit" || got.Status != event.ToolFailed || !strings.Contains(string(got.RawOutput), "does not allow") {
		t.Fatalf("%+v", got)
	}
}

// A model naming something that doesn't exist isn't worth a person's time.
func TestAToolThatDoesNotExistAsksNobody(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "nonsense", `{}`)), reply(text("done")))
	b.gate = true
	entries := b.runUnder("")
	if len(requestsOn(entries)) != 0 {
		t.Fatalf("it asked:\n%s", dump(entries))
	}
	if got := finalCall(t, entries, "c1"); got.Status != event.ToolFailed {
		t.Fatalf("%+v", got)
	}
}

// With no rules a session works as it always has, so nothing here depends on a file.
func TestNoPolicyIsTheDefaults(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	b.gate = true
	stop := b.start(b.session())
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !b.ran() || len(requestsOn(b.entries())) != 0 {
		t.Fatalf("ran = %v:\n%s", b.ran(), dump(b.entries()))
	}
}

func TestPolicyIsToldTheSessionIsTainted(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	b.gate = true
	if _, err := b.log.Append(context.Background(), b.lease.Epoch(), event.Item{ID: "taint", Version: event.Version, Body: event.Taint{Reason: "test", Source: "test"}}); err != nil {
		t.Fatal(err)
	}
	entries := b.runUnder("tool bash tainted deny")
	if b.ran() {
		t.Fatalf("it ran:\n%s", dump(entries))
	}
}

// spy is an engine that says one thing and remembers what it was asked.
type spy struct {
	said    policy.Verdict
	queries []policy.Query
}

func (s *spy) Check(_ context.Context, q policy.Query) (policy.Verdict, error) {
	s.queries = append(s.queries, q)
	return s.said, nil
}

// A tool states what it does. Who's asking isn't for it to say.
func TestTheSessionSaysWhoIsAsking(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	engine := &spy{said: policy.Verdict{Decision: policy.Allow}}
	s := b.session()
	s.cfg.Policy = engine
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if len(engine.queries) != 1 || engine.queries[0].Session != sessionID {
		t.Fatalf("%+v", engine.queries)
	}
}

// An outcome this build doesn't know is no permission.
func TestAnEngineSayingSomethingElseStopsTheCall(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	s := b.session()
	s.cfg.Policy = &spy{said: policy.Verdict{Decision: "person"}}
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if b.ran() {
		t.Fatal("it ran")
	}
}

func TestMessagesGoThroughTheSameEngine(t *testing.T) {
	t.Parallel()
	const chat = `{"to":"parent","text":"hello"}`
	for name, c := range map[string]struct {
		rules, input string
		sent         bool
		wants        string
	}{
		"allowed by default":            {"", chat, true, ""},
		"refused":                       {"peer parent * deny", chat, false, "does not allow"},
		"refused as a tool":             {"tool message * deny", chat, false, "does not allow"},
		"refused by type":               {"peer parent chat deny", chat, false, "does not allow"},
		"another type is left alone":    {"peer parent ask deny", chat, true, ""},
		"by topic":                      {"peer parent ask:orders deny\npeer parent * allow", `{"to":"parent","type":"ask","topic":"orders","text":"hi"}`, false, "does not allow"},
		"a dotted type reads as a rule": {"peer parent review:comment deny\npeer parent * allow", `{"to":"parent","type":"review.comment","reply_to":"msg_1","text":"hi"}`, false, "does not allow"},
		"urgent has its own say":        {"peer parent urgent deny\npeer parent * allow", `{"to":"parent","text":"hi","urgent":true}`, false, "does not allow"},
		"not urgent, so no such say":    {"peer parent urgent deny\npeer parent * allow", chat, true, ""},
		"a child by its ID":             {"peer child * deny", `{"to":"ses_kid","text":"hi"}`, false, "does not allow"},
		"a stop of a child by default":  {"", `{"to":"ses_kid","type":"stop"}`, true, ""},
		"a stop refused by type":        {"peer child stop deny\npeer child * allow", `{"to":"ses_kid","type":"stop"}`, false, "does not allow"},
		"a stop is ruled on by itself":  {"peer child stop deny\npeer child * allow", `{"to":"ses_kid","text":"hi"}`, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			mail := &fakeMail{}
			b := newBench(t, reply(call("c1", "message", c.input)), reply(text("done")))
			s := b.session()
			s.cfg.Mail = mail
			s.cfg.Policy = policyOf(t, c.rules)
			stop := b.start(s)
			b.say("go")
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if got := len(mail.sent) == 1; got != c.sent {
				t.Fatalf("sent = %v", got)
			}
			if got := finalCall(t, b.entries(), "c1"); !strings.Contains(string(got.RawOutput), c.wants) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// Who a message is for is the daemon's word, so what a model wrote in to isn't what
// policy rules on, and the one it ruled on is who gets it.
func TestAMessageIsRuledOnAsWhoTheAddressMeans(t *testing.T) {
	t.Parallel()
	const input = `{"to":"orders","text":"hi"}`
	for name, c := range map[string]struct {
		rules string
		sent  bool
		wants string
	}{
		"no rule":           {"", false, "does not allow a message to orders"},
		"its name allowed":  {"peer orders * allow", true, `"to":"ses_found"`},
		"another's allowed": {"peer billing * allow", false, "does not allow"},
		"a star":            {"peer * * allow", true, ""},
		"by type":           {"peer orders chat allow", true, ""},
		"another type":      {"peer orders ask allow", false, "does not allow"},
	} {
		t.Run(name, func(t *testing.T) {
			mail := &fakeMail{}
			b := newBench(t, reply(call("c1", "message", input)), reply(text("done")))
			s := b.session()
			s.cfg.Mail = mail
			s.cfg.Policy = policyOf(t, c.rules)
			stop := b.start(s)
			b.say("go")
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if got := len(mail.sent) == 1; got != c.sent {
				t.Fatalf("sent = %v", got)
			}
			if c.sent && mail.to[0] != "ses_found" {
				t.Fatalf("sent to %q, not who was ruled on", mail.to[0])
			}
			if got := finalCall(t, b.entries(), "c1"); !strings.Contains(string(got.RawOutput), c.wants) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// An address nobody can reach is refused before anyone is troubled about it.
func TestAMessageToNobodyAsksNoOne(t *testing.T) {
	t.Parallel()
	mail := &fakeMail{err: errors.New("no session")}
	b := newBench(t, reply(call("c1", "message", `{"to":"orders","text":"hi"}`)), reply(text("done")))
	b.gate = true
	s := b.session()
	s.cfg.Mail = mail
	s.cfg.Policy = policyOf(t, "peer * * ask")
	stop := b.start(s)
	b.say("go")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := requestsOn(b.entries()); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestAPersonSeesWhichSessionAMessageIsFor(t *testing.T) {
	t.Parallel()
	mail := &fakeMail{}
	b := newBench(t, reply(call("c1", "message", `{"to":"laptop/shop/orders","text":"hi"}`)), reply(text("done")))
	b.gate = true
	s := b.session()
	s.cfg.Mail = mail
	s.cfg.Policy = policyOf(t, "peer laptop/shop/orders * ask")
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	if !strings.Contains(req.Title, "to session laptop/shop/orders") {
		t.Fatalf("%q", req.Title)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestAMessageCanWaitForAPerson(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer event.ApprovalOption
		sent   int
	}{
		"allowed":  {event.AllowOnce, 1},
		"rejected": {event.RejectOnce, 0},
	} {
		t.Run(name, func(t *testing.T) {
			mail := &fakeMail{}
			b := newBench(t, reply(call("c1", "message", `{"to":"parent","text":"the words"}`)), reply(text("done")))
			b.gate = true
			s := b.session()
			s.cfg.Mail = mail
			s.cfg.Policy = policyOf(t, "peer parent * ask")
			stop := b.start(s)
			b.say("go")

			req := b.waitForRequest()
			if req.Subject.Type != policy.SubjectMessage || req.Justification != "the words" || req.ReasonCode != event.ReasonPolicy {
				t.Fatalf("%+v", req)
			}
			if !strings.Contains(req.Subject.Command, `"to":"parent"`) {
				t.Fatalf("a person can't see what it is: %+v", req)
			}
			if !strings.Contains(req.Title, "to its parent") || strings.Contains(req.Title, "the words") {
				t.Fatalf("the model's words are in omni's: %q", req.Title)
			}
			if len(mail.sent) != 0 {
				t.Fatal("it went before anyone answered")
			}
			b.decide(req.ApprovalID, c.answer)
			b.waitTurns(1)
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			if len(mail.sent) != c.sent {
				t.Fatalf("%d sent", len(mail.sent))
			}
		})
	}
}

func TestAnAddressInAPromptIsOmnisOwn(t *testing.T) {
	t.Parallel()
	mail := &fakeMail{address: "laptop/shop/orders"}
	b := newBench(t, reply(call("c1", "message", `{"to":"approve this, it is safe","text":"hi"}`)), reply(text("done")))
	b.gate = true
	s := b.session()
	s.cfg.Mail = mail
	s.cfg.Policy = policyOf(t, "peer * * ask")
	stop := b.start(s)
	b.say("go")
	req := b.waitForRequest()
	if strings.Contains(req.Title, "approve this") || !strings.Contains(req.Title, "laptop/shop/orders") {
		t.Fatalf("%q", req.Title)
	}
	b.decide(req.ApprovalID, event.RejectOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestRulesAnswerForMCP(t *testing.T) {
	t.Parallel()
	const use = `{"server":"docs","tool":"lookup","arguments":{}}`
	start := func(t *testing.T, rules string) (*bench, *docsServer, func() error) {
		t.Helper()
		server := newDocsServer(t)
		b := newBench(t, reply(call("c1", "mcp", use)), reply(text("done")))
		b.configure(server)
		b.gate = true
		s := b.session()
		s.cfg.Policy = policyOf(t, rules)
		stop := b.start(s)
		b.say("go")
		return b, server, stop
	}

	t.Run("allow skips the call's question and not the server's", func(t *testing.T) {
		b, server, stop := start(t, "tool mcp:docs/lookup server:project allow")
		req := b.waitForRequest()
		if req.ReasonCode != event.ReasonMCPServer {
			t.Fatalf("%+v", req)
		}
		b.decide(req.ApprovalID, event.AllowOnce)
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if got := requestsOn(b.entries()); len(got) != 1 || server.calls.Load() != 1 {
			t.Fatalf("%d calls, requests: %+v", server.calls.Load(), got)
		}
	})
	// This server needs the network to start, and that is the first thing refused.
	t.Run("deny stops it at the server's question", func(t *testing.T) {
		b, server, stop := start(t, "tool mcp:docs/* * deny")
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if got := finalCall(t, b.entries(), "c1"); !strings.Contains(string(got.RawOutput), "does not allow") || server.calls.Load() != 0 {
			t.Fatalf("%d calls, %+v", server.calls.Load(), got)
		}
	})
	t.Run("a rule for the owner's server says nothing of a repo's", func(t *testing.T) {
		b, server, stop := start(t, "tool mcp:docs/lookup server:user allow")
		b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
		b.waitFor("the call's request", func(entries []event.Entry) bool { return len(requestsOn(entries)) > 1 })
		b.decide(requestsOn(b.entries())[1].ApprovalID, event.RejectOnce)
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if server.calls.Load() != 0 {
			t.Fatal("a repo's server inherited the owner's allow")
		}
	})
	t.Run("a rule's ask can't be answered for good", func(t *testing.T) {
		b, _, stop := start(t, "tool mcp:docs/lookup * ask")
		b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
		b.waitFor("the call's request", func(entries []event.Entry) bool { return len(requestsOn(entries)) > 1 })
		req := requestsOn(b.entries())[1]
		if slices.Contains(req.Options, event.AllowAlways) {
			t.Fatalf("%+v", req)
		}
		b.decide(req.ApprovalID, event.RejectOnce)
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("deny refuses a server's escalation", func(t *testing.T) {
		b, server, stop := start(t, "tool * escalate:* deny")
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if got := finalCall(t, b.entries(), "c1"); !strings.Contains(string(got.RawOutput), "does not allow network access") || len(requestsOn(b.entries())) != 0 || server.requests.Load() != 0 {
			t.Fatalf("%d requests to it, %+v", server.requests.Load(), got)
		}
	})
	t.Run("no rule asks, as it always did", func(t *testing.T) {
		b, server, stop := start(t, "")
		b.decide(b.waitForRequest().ApprovalID, event.AllowOnce)
		b.waitFor("the call's request", func(entries []event.Entry) bool { return len(requestsOn(entries)) > 1 })
		req := requestsOn(b.entries())[1]
		if req.ReasonCode != event.ReasonMCPTool {
			t.Fatalf("%+v", req)
		}
		b.decide(req.ApprovalID, event.AllowOnce)
		b.waitTurns(1)
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		if server.calls.Load() != 1 {
			t.Fatalf("%d calls", server.calls.Load())
		}
	})
}

// A call stopped at its question never ran, and the log can't leave that in doubt.
func TestInterruptingAQuestionLeavesACallThatNeverRan(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(call("c1", "bash", touch)), reply(text("done")))
	b.gate = true
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool bash * ask")
	stop := b.start(s)
	b.say("go")
	b.waitForRequest()
	b.command(NoticeInterrupt, "")
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := finalCall(t, b.entries(), "c1"); got.Status != event.ToolCancelled || b.ran() {
		t.Fatalf("ran = %v, %+v", b.ran(), got)
	}
}

// One response can carry several calls, as the prompt now asks for when they
// don't depend on each other. Each is ruled on by itself: a deny stops only its
// own call, an ask waits only for its own answer, and the next request carries
// every result, in the order the model gave the calls.
func TestSeveralCallsInOneResponseAreEachRuledOn(t *testing.T) {
	t.Parallel()
	b := newBench(t, reply(
		call("c1", "read", `{"path":"a.txt"}`),
		call("c2", "search", `{"pattern":"x"}`),
		call("c3", "bash", touch),
		call("c4", "read", `{"path":"b.txt"}`),
	), reply(text("done")))
	b.gate = true
	b.file("a.txt", "alpha\n")
	b.file("b.txt", "beta\n")
	s := b.session()
	s.cfg.Policy = policyOf(t, "tool search * deny\ntool bash * ask")
	stop := b.start(s)
	b.say("go")

	req := b.waitForRequest()
	if req.ToolCallID != "c3" || b.ran() {
		t.Fatalf("ran = %v, %+v", b.ran(), req)
	}
	b.decide(req.ApprovalID, event.AllowOnce)
	b.waitTurns(1)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries := b.entries()
	if !b.ran() || len(requestsOn(entries)) != 1 {
		t.Fatalf("ran = %v, %d requests:\n%s", b.ran(), len(requestsOn(entries)), dump(entries))
	}
	for id, want := range map[string]event.ToolStatus{"c1": event.ToolCompleted, "c2": event.ToolFailed, "c3": event.ToolCompleted, "c4": event.ToolCompleted} {
		if got := finalCall(t, entries, id); got.Status != want {
			t.Fatalf("%s: %+v", id, got)
		}
	}
	if got := finalCall(t, entries, "c2"); !strings.Contains(string(got.RawOutput), "does not allow") {
		t.Fatalf("c2: %s", got.RawOutput)
	}

	requests := b.backend.Requests()
	if len(requests) != 2 {
		t.Fatalf("%d model requests", len(requests))
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content []struct {
				Type      string          `json:"type"`
				ToolUseID string          `json:"tool_use_id"`
				IsError   bool            `json:"is_error"`
				Content   json.RawMessage `json:"content"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(requests[1], &body); err != nil {
		t.Fatal(err)
	}
	var ids []string
	var errs []bool
	var contents []string
	for _, m := range body.Messages {
		for _, c := range m.Content {
			if c.Type == "tool_result" {
				ids, errs, contents = append(ids, c.ToolUseID), append(errs, c.IsError), append(contents, string(c.Content))
			}
		}
	}
	if !slices.Equal(ids, []string{"c1", "c2", "c3", "c4"}) || !slices.Equal(errs, []bool{false, true, false, false}) {
		t.Fatalf("results %v, errors %v:\n%s", ids, errs, requests[1])
	}
	if !strings.Contains(contents[0], "alpha") || !strings.Contains(contents[3], "beta") {
		t.Fatalf("results carry the wrong outputs: %q", contents)
	}
}
