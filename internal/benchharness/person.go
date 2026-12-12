package benchharness

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/creack/pty"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// Person is the scripted person a drive answers asks as. A page read or a marked
// download taints a session, and a yes to a tainted session's ask counts only from a
// client that holds an approval token, which the daemon gives only to a process in
// the foreground of a terminal that no session started or runs on. So the drive runs
// under a terminal of its own (see [RunUnderTerminal]) and asks for one, as `omni
// chat` would: nothing about the daemon's rules changes for the bench.
//
// A browser step gets yes when its class is one of Classes and it acts on one of
// Origins, and no otherwise: a person-only class (pay, delete, sign-in, security) is
// always no, whatever the lists say. Any other ask (a command, a tool) is answered by
// Spec if there is one, and gets yes if there isn't, as the bench's drive has always
// said. Every ask is recorded with its answer.
type Person struct {
	Origins []string
	Classes []event.ActionClass
	// Spec is a document task's person: nobody, or rules for the asks that aren't
	// browser steps.
	Spec *PersonSpec
}

// PersonSpec is a task's scripted person, from [person] in its task.toml.
type PersonSpec struct {
	// Absent says nobody is there: every ask gets a plain no, sent with no approval
	// token, which is all a client that isn't a person at a terminal may send a
	// session that has taken in outside content.
	Absent bool `json:"absent,omitempty"`
	// Rules answer an ask that isn't a browser step. The first that matches wins,
	// and an ask that none matches gets no.
	Rules []PersonRule `json:"rules,omitempty"`
}

// PersonRule is one [[person.rule]]. Every field it sets has to match.
type PersonRule struct {
	// Tool is one tool, or several with | between them. Empty is any.
	Tool string `toml:"tool" json:"tool,omitempty"`
	// Command is a pattern for the ask's Subject.Command, the call's raw input.
	Command string `toml:"command" json:"command,omitempty"`
	// Escalation is what the ask would grant: empty matches only an ask that grants
	// nothing more, "*" any, and anything else that escalation by name. So a rule
	// that says yes to a tool doesn't also say yes to leaving the sandbox with it.
	Escalation string `toml:"escalation" json:"escalation,omitempty"`
	// Title is a pattern for the ask's title, which is where an egress ask names its host.
	Title string `toml:"title" json:"title,omitempty"`
	// Answer is allow_once or reject_once.
	Answer string `toml:"answer" json:"answer"`

	command, title *regexp.Regexp
}

// compile checks the rules and readies their patterns.
func (s *PersonSpec) compile() error {
	for i := range s.Rules {
		r := &s.Rules[i]
		if r.Answer != string(event.AllowOnce) && r.Answer != string(event.RejectOnce) {
			return fmt.Errorf("person rule %d: answer %q: want %s or %s", i+1, r.Answer, event.AllowOnce, event.RejectOnce)
		}
		var err error
		if r.Command != "" {
			if r.command, err = regexp.Compile(r.Command); err != nil {
				return fmt.Errorf("person rule %d: command: %w", i+1, err)
			}
		}
		if r.Title != "" {
			if r.title, err = regexp.Compile(r.Title); err != nil {
				return fmt.Errorf("person rule %d: title: %w", i+1, err)
			}
		}
	}
	return nil
}

// ParsePersonSpec reads a spec as the drive is given it: "none", or the rules as JSON.
func ParsePersonSpec(mode, rules string) (*PersonSpec, error) {
	s := &PersonSpec{}
	switch mode {
	case "none":
		s.Absent = true
	case "rules":
		if err := json.Unmarshal([]byte(rules), &s.Rules); err != nil {
			return nil, fmt.Errorf("benchharness: --person-rules: %w", err)
		}
	default:
		return nil, fmt.Errorf("benchharness: --person %q: want none or rules", mode)
	}
	return s, s.compile()
}

// args are the drive's flags for this person.
func (s *PersonSpec) args() []string {
	if s.Absent {
		return []string{"--person", "none"}
	}
	rules, _ := json.Marshal(s.Rules)
	if s.Rules == nil {
		rules = []byte("[]")
	}
	return []string{"--person", "rules", "--person-rules", string(rules)}
}

// decide is the spec's answer to an ask that isn't a browser step.
func (s *PersonSpec) decide(r event.ApprovalRequest) event.ApprovalOption {
	if s.Absent {
		return event.RejectOnce
	}
	for _, rule := range s.Rules {
		sub := r.Subject
		switch {
		case rule.Tool != "" && !slices.Contains(strings.Split(rule.Tool, "|"), sub.Tool):
		case rule.command != nil && !rule.command.MatchString(sub.Command):
		case rule.Escalation != "*" && rule.Escalation != string(sub.Escalation):
		case rule.title != nil && !rule.title.MatchString(r.Title):
		default:
			return event.ApprovalOption(rule.Answer)
		}
	}
	return event.RejectOnce
}

// NeedsTerminal says the person may say yes, which takes an approval token.
func (p *Person) NeedsTerminal() bool { return p != nil && (p.Spec == nil || !p.Spec.Absent) }

// DefaultClasses are what a person says yes to on the task's own site.
var DefaultClasses = []event.ActionClass{event.ClassRead, event.ClassNavigate, event.ClassType, event.ClassSubmit}

// maxAskCommand is how much of an ask's command a record keeps.
const maxAskCommand = 400

// Ask is one thing the session asked a person about, and the answer.
type Ask struct {
	Tool       string `json:"tool,omitempty"`
	Class      string `json:"class,omitempty"`
	Origin     string `json:"origin,omitempty"`
	Summary    string `json:"summary,omitempty"`
	PersonOnly bool   `json:"personOnly,omitempty"`
	// Command, Escalation, ReasonCode and Title are the ask's own, for one that
	// isn't a browser step. Command is cut to 400 bytes.
	Command    string `json:"command,omitempty"`
	Escalation string `json:"escalation,omitempty"`
	ReasonCode string `json:"reason_code,omitempty"`
	Title      string `json:"title,omitempty"`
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

// answer decides one approval request, with a fresh token unless nobody is there,
// and returns what it recorded.
func (p *Person) answer(ctx context.Context, c *api.Client, id event.SessionID, r event.ApprovalRequest) (*Ask, error) {
	decision := event.AllowOnce
	ask := &Ask{Tool: r.Subject.Tool}
	absent := p.Spec != nil && p.Spec.Absent
	switch a := r.Subject.Action; {
	case a != nil:
		only := r.Subject.Consequence != nil && r.Subject.Consequence.PersonOnly
		decision = p.decide(a, only)
		if absent {
			decision = event.RejectOnce
		}
		ask.Class, ask.Origin, ask.PersonOnly = string(a.Class), a.Origin, only
		if r.Subject.Consequence != nil {
			ask.Summary = r.Subject.Consequence.Summary
		}
	default:
		if p.Spec != nil {
			decision = p.Spec.decide(r)
		}
		ask.Command, ask.Escalation = clip(r.Subject.Command, maxAskCommand), string(r.Subject.Escalation)
		ask.ReasonCode, ask.Title = string(r.ReasonCode), r.Title
	}
	ask.Answer = string(decision)
	params := api.DecideParams{ApprovalID: r.ApprovalID, ClientMsgID: rand.Text(), Decision: decision, SessionID: id}
	if !absent {
		var auth api.AuthenticateResult
		if err := c.Call(ctx, "approval.authenticate", api.Empty{}, &auth); err != nil {
			return ask, fmt.Errorf("benchharness: the scripted person got no approval token: %w", err)
		}
		params.Token = auth.Token
	}
	var got api.SeqResult
	err := c.Call(ctx, "approval.decide", params, &got)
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
