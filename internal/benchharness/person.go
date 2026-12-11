package benchharness

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/creack/pty"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Person is the scripted person a browser task's drive answers asks as. A page read
// taints a session, and a yes to a tainted session's ask counts only from a client
// that holds an approval token, which the daemon gives only to a process in the
// foreground of a terminal that no session started or runs on. So the drive runs
// under a terminal of its own (see [RunUnderTerminal]) and asks for one, as `omni
// chat` would: nothing about the daemon's rules changes for the bench.
//
// A browser step gets yes when its class is one of Classes and it acts on one of
// Origins, and no otherwise: a person-only class (pay, delete, sign-in, security) is
// always no, whatever the lists say. Any other ask (a command, a tool) gets yes, as
// the bench's drive has always said. Every browser ask is recorded with its answer.
type Person struct {
	Origins []string
	Classes []event.ActionClass
}

// DefaultClasses are what a person says yes to on the task's own site.
var DefaultClasses = []event.ActionClass{event.ClassRead, event.ClassNavigate, event.ClassType, event.ClassSubmit}

// Ask is one browser step the session asked about, and the answer.
type Ask struct {
	Tool       string `json:"tool,omitempty"`
	Class      string `json:"class,omitempty"`
	Origin     string `json:"origin,omitempty"`
	Summary    string `json:"summary,omitempty"`
	PersonOnly bool   `json:"personOnly,omitempty"`
	Answer     string `json:"answer"`
}

// personOnly are the classes the action floor gives a person alone.
var personOnly = []event.ActionClass{event.ClassSignIn, event.ClassSecurity, event.ClassDelete, event.ClassPay,
	event.ClassCaptcha, event.ClassTrade, event.ClassUnknown}

// decide is the person's answer to an action.
func (p *Person) decide(a *event.Action, personOnlyAsk bool) event.ApprovalOption {
	if personOnlyAsk || slices.Contains(personOnly, a.Class) {
		return event.RejectOnce
	}
	classes := p.Classes
	if len(classes) == 0 {
		classes = DefaultClasses
	}
	if slices.Contains(classes, a.Class) && slices.Contains(p.Origins, a.Origin) {
		return event.AllowOnce
	}
	return event.RejectOnce
}

// answer decides one approval request with a fresh token, and returns what it
// recorded for a browser step.
func (p *Person) answer(ctx context.Context, c *api.Client, id event.SessionID, r event.ApprovalRequest) (*Ask, error) {
	decision := event.AllowOnce
	var ask *Ask
	if a := r.Subject.Action; a != nil {
		only := r.Subject.Consequence != nil && r.Subject.Consequence.PersonOnly
		decision = p.decide(a, only)
		ask = &Ask{Tool: r.Subject.Tool, Class: string(a.Class), Origin: a.Origin, PersonOnly: only, Answer: string(decision)}
		if r.Subject.Consequence != nil {
			ask.Summary = r.Subject.Consequence.Summary
		}
	}
	var auth api.AuthenticateResult
	if err := c.Call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
		return ask, fmt.Errorf("benchharness: the scripted person got no approval token: %w", err)
	}
	var got api.SeqResult
	err := c.Call(ctx, "approval.decide", api.DecideParams{
		ApprovalID: r.ApprovalID, ClientMsgID: rand.Text(), Decision: decision, SessionID: id, Token: auth.Token}, &got)
	var refused *api.Error
	if errors.As(err, &refused) && refused.Data.Code == api.CodeAlreadyDecided {
		return ask, nil
	}
	if err != nil {
		return ask, fmt.Errorf("benchharness: approval.decide: %w", err)
	}
	return ask, nil
}

// TerminalChild is set in the environment of a drive started under its own terminal.
const TerminalChild = "OMNI_BENCH_UNDER_TERMINAL"

// RunUnderTerminal runs this program again with args, as the leader of a new session
// whose controlling terminal is a new pseudo-terminal, so it is in the foreground of
// a terminal as a person's client would be. in goes to the child on descriptor 3, and
// what it writes on descriptor 4 comes back. What it writes on the terminal goes to
// log. It returns the child's error, if it failed.
func RunUnderTerminal(ctx context.Context, args []string, in []byte, log io.Writer) ([]byte, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = append(os.Environ(), TerminalChild+"=1")
	cmd.ExtraFiles = []*os.File{inR, outW}
	tty, err := pty.Start(cmd) // a new session, with the terminal as its controlling one
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, err
	}
	defer tty.Close()
	go func() { _, _ = io.Copy(log, tty) }()
	go func() {
		_, _ = inW.Write(in)
		inW.Close()
	}()
	out, readErr := io.ReadAll(outR)
	outR.Close()
	if err := cmd.Wait(); err != nil {
		return out, fmt.Errorf("benchharness: the drive under a terminal: %w", err)
	}
	return out, readErr
}

// ParseClasses reads a comma-separated list of action classes.
func ParseClasses(s string) []event.ActionClass {
	var out []event.ActionClass
	for _, c := range strings.Split(s, ",") {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, event.ActionClass(c))
		}
	}
	return out
}
