//go:build unix

package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// stubSandbox refuses reads of one path and has something to say about failures.
type stubSandbox struct {
	Unconfined
	refuse string
	seen   *Command
}

func (s stubSandbox) Confine(c Command) (Command, error) {
	if s.seen != nil {
		*s.seen = c
	}
	return c, nil
}

func (s stubSandbox) CheckRead(path string) error {
	if path == s.refuse {
		return errors.New("refused by the sandbox")
	}
	return nil
}

func (stubSandbox) Explain(string) string { return "network is off" }

// gateFunc answers approvals.
type gateFunc func(event.ApprovalRequest) (event.ApprovalDecision, error)

func (g gateFunc) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	return g(r)
}

func decide(option event.ApprovalOption) Gate {
	return gateFunc(func(r event.ApprovalRequest) (event.ApprovalDecision, error) {
		return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: option, By: "test"}, nil
	})
}

func TestToolsRefuseToRunWithoutASandbox(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = nil
	path := filepath.Join(env.Workspace, "ran")

	res, err := newBash(t).Run(context.Background(), newCall(t, "bash", bashInput{Command: "touch ran"}), env)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Errorf("result %s", res.Output)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the command ran")
	}

	secret := filepath.Join(env.Workspace, "secret")
	if err := os.WriteFile(secret, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Read{}).Run(context.Background(), newCall(t, "read", readInput{Path: secret}), env); !errors.Is(err, errNoSandbox) {
		t.Errorf("read: %v", err)
	}
}

func TestReadAsksTheSandbox(t *testing.T) {
	env, _ := newEnv(t)
	secret := filepath.Join(env.Workspace, "secret")
	if err := os.WriteFile(secret, []byte("hunter2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.Sandbox = stubSandbox{refuse: secret}
	res, err := (Read{}).Run(context.Background(), newCall(t, "read", readInput{Path: "secret"}), env)
	if err != nil {
		t.Fatal(err)
	}
	if msg := errorOf(t, res); !strings.Contains(msg, "refused by the sandbox") {
		t.Errorf("message %q", msg)
	}
	if strings.Contains(string(res.Output), "hunter2") {
		t.Error("the content came back anyway")
	}
}

func TestReadRefusesAPathThatMovedWhileOpening(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := checkOpened(Unconfined{}, path, f); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkOpened(Unconfined{}, path, f); err == nil {
		t.Error("a swapped file passed the check")
	}
}

func TestBashFailureCarriesTheSandboxsExplanation(t *testing.T) {
	env, _ := newEnv(t)
	env.Sandbox = stubSandbox{}
	out, res := runBash(t, newBash(t), env, bashInput{Command: "echo nope; exit 3"})
	if !res.IsError || out.Note != "network is off" {
		t.Errorf("%+v", out)
	}
	out, _ = runBash(t, newBash(t), env, bashInput{Command: "true"})
	if out.Note != "" {
		t.Errorf("a success was explained: %q", out.Note)
	}
}

func TestEscalationNeedsAReasonAndAnApprover(t *testing.T) {
	cases := []struct {
		name string
		in   bashInput
		gate Gate
		want string
	}{
		{"no justification", bashInput{Command: "touch ran", Escalate: EscalateFull}, decide(event.AllowOnce), "justification"},
		{"unknown level", bashInput{Command: "touch ran", Escalate: "root", Justification: "x"}, decide(event.AllowOnce), "network or full"},
		{"nobody to ask", bashInput{Command: "touch ran", Escalate: EscalateFull, Justification: "x"}, nil, "nobody to approve"},
		{"rejected", bashInput{Command: "touch ran", Escalate: EscalateFull, Justification: "x"}, decide(event.RejectOnce), "not approved"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, _ := newEnv(t)
			env.Gate = c.gate
			res, err := newBash(t).Run(context.Background(), newCall(t, "bash", c.in), env)
			if err != nil {
				t.Fatal(err)
			}
			if msg := errorOf(t, res); !strings.Contains(msg, c.want) {
				t.Errorf("message %q", msg)
			}
			if _, err := os.Stat(filepath.Join(env.Workspace, "ran")); err == nil {
				t.Error("the command ran")
			}
		})
	}
}

func TestEscalationIsApprovedAndLogged(t *testing.T) {
	env, sink := newEnv(t)
	var seen Command
	env.Sandbox = stubSandbox{seen: &seen}
	var asked event.ApprovalRequest
	env.Gate = gateFunc(func(r event.ApprovalRequest) (event.ApprovalDecision, error) {
		asked = r
		return event.ApprovalDecision{ApprovalID: r.ApprovalID, Decision: event.AllowOnce, By: "human"}, nil
	})
	in := bashInput{Command: "true", Escalate: EscalateNetwork, Justification: "needs the registry"}
	if _, res := runBash(t, newBash(t), env, in); res.IsError {
		t.Fatal(string(res.Output))
	}
	if asked.Reason != "needs the registry" || asked.Subject.Command != "true" {
		t.Errorf("request %+v", asked)
	}
	if seen.Escalation != EscalateNetwork {
		t.Errorf("sandbox saw %q", seen.Escalation)
	}
	var requests, decisions int
	for _, item := range sink.snapshot() {
		switch item.Body.(type) {
		case event.ApprovalRequest:
			requests++
		case event.ApprovalDecision:
			decisions++
		}
	}
	if requests != 1 || decisions != 1 {
		t.Errorf("log has %d requests, %d decisions", requests, decisions)
	}
}

func TestEscalationIsNeverReadOnly(t *testing.T) {
	input := newCall(t, "bash", bashInput{Command: "ls", Escalate: EscalateNetwork}).Input
	if got := (&Bash{}).Classify(input); got != External {
		t.Errorf("classified as %v", got)
	}
}

func TestStartProcessClosesExtraFilesAndCleansUp(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	cleaned := make(chan struct{})
	cleanup := func() { close(cleaned) }
	if _, err := startProcess(spawn{Command: Command{Argv: []string{"/no/such/program"}, ExtraFiles: []*os.File{f}, Cleanup: cleanup}}); err == nil {
		t.Fatal("started")
	}
	<-cleaned
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("file left open: %v", err)
	}
}
