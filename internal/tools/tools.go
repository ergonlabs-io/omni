// Package tools defines the tools a native session can call.
package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/ergonlabs-io/omni/internal/describe"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/trash"
)

// Tool is one capability offered to the model.
type Tool interface {
	Name() string
	// Render returns the schema for a model family, e.g. its edit format.
	Render(family string) ToolSpec
	// Classify drives retries and policy.
	Classify(input json.RawMessage) Effect
	Run(ctx context.Context, call Call, env Env) (Result, error)
}

// InputLogger is a tool that says how its calls' input is written on the log. The log
// is append-only and what it holds goes to clients, so a call is logged this way from
// the first entry, before it runs; Report does the same to the entries after.
type InputLogger interface {
	LogInput(input json.RawMessage) json.RawMessage
}

// Doer is a tool that says in words what a call of it does, as its row's title while
// the call waits to run, so a row asked about reads the same as once it runs.
type Doer interface {
	Doing() string
}

// PendingTitle is a call's row title before it runs: the tool's words where it has
// them, else its name.
func PendingTitle(t Tool, name string) string {
	if d, ok := t.(Doer); ok && d.Doing() != "" {
		return d.Doing()
	}
	return name
}

// LoggedInput is input as the log may hold it for a call of t.
func LoggedInput(t Tool, input json.RawMessage) json.RawMessage {
	if l, ok := t.(InputLogger); ok {
		return l.LogInput(input)
	}
	return input
}

// Effect is what running a call does to the world.
type Effect int

const (
	ReadOnly Effect = iota
	Mutating
	External
)

// ToolSpec is a tool as a model sees it.
type ToolSpec struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

// Call is one request by the model to run a tool.
type Call struct {
	ID    event.ToolCallID
	Name  string
	Input json.RawMessage
}

// Result is what a tool gives back to the model.
type Result struct {
	Output  json.RawMessage
	IsError bool
	// Unknown says the call may have taken effect and nothing will say whether it
	// did, as with a request sent to a server that never answered.
	Unknown bool
	// Images are shown to the model with the output, as a tool's Env lets it.
	Images []event.Image
	// Capture marks Output as a capture: what a browser showed of a page. The log
	// gets a note and a reference, and the text goes to Env.Captures.
	Capture bool
	// Seen is the file a read showed, for the log: see event.ToolCall.Seen.
	Seen *event.FileSeen
	// Trashed is what the call moved to the person's Trash, so that the checkpoint
	// can say where, and putting the turn back can take those files back out.
	Trashed []trash.Moved
}

// Env is what a tool runs against. Tools report through Sink and never touch
// the log directly.
type Env struct {
	// Turn is the command's active turn, for its own checkpoint diff.
	Turn      event.TurnID
	Workspace string
	Sandbox   Sandbox
	Sink      event.Sink
	Gate      Gate
	Policy    Policy
	// Images is where a tool puts what it shows the model. Nil means this session's
	// model can't be shown any, so a tool answers as it would have without them.
	Images *ImageStore
	// Captures is where a capture's text is kept, apart from the log. Nil means
	// nowhere, so a capture's text is kept nowhere and the log says so.
	Captures *CaptureStore
	// Secrets is what this daemon knows to be secret by value. Nil means what is in its
	// environment, and no more.
	Secrets *Secrets
	// Documents serves `omni doc` to the commands bash runs. Nil means a command
	// gets no way to reach it, and `omni doc` says it needs a session.
	Documents Documents
	// Shown collects what `omni doc` shows the model while a command runs: the
	// images go with that command's result. Nil means nothing can be shown that
	// way, as for a command in the background.
	Shown *Shown
	// Tainted says whether the session has taken in outside content, as of now, so
	// that only its person can say yes. Nil means no one can say.
	Tainted func(context.Context) bool
	// Withheld says why omni won't put a question to the person now, as of now, or
	// nil: after a no that asked to stop, nothing more is asked in the turn, and after
	// any no, full access to the machine isn't. See Ask. Nil withholds nothing.
	Withheld func(event.ApprovalRequest) error
}

// With is e with its sink and gate replaced, made whole, field by field: a wrapper
// passes its own sink and gate on this way, never by setting the field, so nothing
// in the tree assigns a gate.
func (e Env) With(sink event.Sink, gate Gate) Env {
	return Env{
		Turn:      e.Turn,
		Workspace: e.Workspace,
		Sandbox:   e.Sandbox,
		Sink:      sink,
		Gate:      gate,
		Policy:    e.Policy,
		Images:    e.Images,
		Captures:  e.Captures,
		Secrets:   e.Secrets,
		Documents: e.Documents,
		Shown:     e.Shown,
		Tainted:   e.Tainted,
		Withheld:  e.Withheld,
	}
}

// Shown is the images a command's `omni doc` calls put in the session's image
// store, for the command's result to carry. They are in Images already.
type Shown struct {
	mu     sync.Mutex
	images []event.Image
}

// Add puts images on the result.
func (s *Shown) Add(imgs ...event.Image) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.images = append(s.images, imgs...)
}

// Images are what was added, in order.
func (s *Shown) Images() []event.Image {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.images)
}

// Documents answers one `omni doc` call from a command, on conn, as the session
// env describes. The call's result reaches the model only through the command's
// output, so whatever taints the session is marked here, before conn is answered.
type Documents interface {
	Serve(ctx context.Context, conn io.ReadWriter, env Env)
}

// EditPreview is a document edit made on a private copy, outside the session's
// files, waiting on a person. Commit puts exactly that copy in place, refusing if
// the document has changed since the preview; Discard drops it. Exactly one of them
// is called, once.
type EditPreview interface {
	Preview() event.DocumentPreview
	// Commit returns what the edit's reply would have said.
	Commit() (string, error)
	Discard()
}

// Check puts a query to the session's policy. With none, nothing has been allowed,
// so it comes down to asking.
func (e Env) Check(ctx context.Context, q policy.Query) (policy.Verdict, error) {
	if e.Policy == nil {
		return policy.Verdict{Decision: policy.Ask}, nil
	}
	return e.Policy(ctx, q)
}

// Sandbox confines what a tool can reach. Tools refuse to work without one, so
// a session that nobody set up runs nothing, and a nil Sandbox in Env can't pass
// for a confined session. Unconfined is the explicit way to have none.
type Sandbox interface {
	// Confine rewrites a command before it starts. An error means the command
	// must not run. The wrapper it returns stays the process group's leader,
	// so killing the group covers everything it starts.
	Confine(cmd Command) (Command, error)
	// CheckRead and CheckWrite decide for a tool that does its own file access
	// in the daemon, where no sandbox can reach. A nil error allows it. The
	// path may be a symlink: the answer is about what it leads to.
	CheckRead(path string) error
	CheckWrite(path string) error
	// Explain looks at a failed command's output and says what the sandbox may
	// have refused, or nothing. It is advice for the reader: output is
	// untrusted, so nothing may act on it.
	Explain(output string) string
}

// UnaskedSandbox is a Sandbox that can hold a step to what a session that has taken
// in outside content may do without asking its person: change nothing of theirs and
// send nothing anywhere. Unasked returns the session's sandbox as such a step has it:
// commands it confines carry Unasked, and CheckWrite allows only the unasked folder.
// ok is false where that can't be held, as with no sandbox of omni's. The view has
// no egress of its own, so nothing it runs asks to open a host.
type UnaskedSandbox interface {
	Unasked() (sb Sandbox, ok bool)
}

// PlainExplainer is a sandbox whose explanation is for the agent alone: it names
// folders and inputs the person never sees. ForPerson is what the person is told
// instead, one plain sentence, the same every time.
type PlainExplainer interface {
	ForPerson() string
}

// UnaskedFolder is a sandbox with a folder that steps nobody was asked about write in.
type UnaskedFolder interface {
	UnaskedFolder() string
}

// maxUnaskedCount is as far as UnaskedFiles counts.
const maxUnaskedCount = 10000

// UnaskedFiles counts what steps nobody was asked about have left in sb's unasked
// folder, if it has one: every entry that isn't a folder, links included, none
// followed, up to maxUnaskedCount. A folder that can't be read counts as one, so that
// what can't be counted is never taken for nothing.
func UnaskedFiles(sb Sandbox) int {
	u, ok := sb.(UnaskedFolder)
	if !ok {
		return 0
	}
	n := 0
	_ = filepath.WalkDir(u.UnaskedFolder(), func(_ string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			n++
		case !d.IsDir():
			n++
		}
		if n >= maxUnaskedCount {
			return fs.SkipAll
		}
		return nil
	})
	return n
}

// NeutralDir is where a command with Neutral starts: the root of the filesystem,
// which nobody but the system can write, and nothing a session does can put
// anything in, so a program that looks for its packages or its settings where it
// starts finds none of the session's.
const NeutralDir = "/"

// Unconfined is a Sandbox that allows everything. It is for tests and benchmarks, and
// says nothing of the network, so a command it runs doesn't taint: a test that wants
// one that does sets Network itself.
type Unconfined struct{}

func (Unconfined) Confine(cmd Command) (Command, error) { return cmd, nil }
func (Unconfined) CheckRead(string) error               { return nil }
func (Unconfined) CheckWrite(string) error              { return nil }
func (Unconfined) Explain(string) string                { return "" }

// Escalation widens what a single command may reach. It never opens the
// sandbox's floor. It is the type an approval states it in, so what a person is
// told and what a sandbox is given can't be two different things.
type Escalation = event.Escalation

const (
	EscalateNone    Escalation = ""
	EscalateNetwork            = event.EscalateNetwork
	EscalateFull               = event.EscalateFull
)

// Command is a process about to start. Env is the whole environment.
type Command struct {
	Argv []string
	Env  []string
	Dir  string
	// Neutral starts the command at NeutralDir, whatever Dir says, and is how a
	// sandbox knows that a working directory outside the session's folders was meant.
	// Only an MCP server's start sets it: a model never chooses where one starts.
	Neutral bool
	// Private, if set, is a directory the daemon made for this command alone. A
	// sandbox gives it the command in place of the session's scratch, as its home,
	// temporary files and caches, so nothing another of the session's commands left
	// there can be picked up by this one. It must exist, and stay where no other
	// command of the session reaches.
	Private string
	// Escalation has been approved by the time a Sandbox sees it, and the command
	// it returns must carry the same value.
	Escalation Escalation
	// Unasked runs the command as a step nobody was asked about, in a session that
	// has taken in outside content: see UnaskedSandbox. It has no network, can write
	// nothing of a person's, and keeps its home, temporary files and caches in the
	// session's unasked folder, the one place it can write, which no other command
	// takes for its own. The command a Sandbox returns must carry the same value.
	Unasked bool
	// TTY, if set, is the terminal device the command is given as its own (a pty
	// omni opened for it). A sandbox lets it use that terminal and no other, so a
	// command can't write over what a person reads in theirs.
	TTY string
	// terminal, with TTY, is the pty the command starts on, opened before it was
	// confined so the sandbox could be told its name (bash.go).
	terminal *terminal
	// ExtraFiles are inherited from descriptor 3 up, and closed once it starts.
	ExtraFiles []*os.File
	// Cleanup, if set, runs once when the process has ended or failed to start.
	Cleanup func()
	// Notice, if set, says what the sandbox did once the command ended, such as
	// undoing a setting it left, for the session to be told. It is asked after
	// Cleanup has run, and returns "" for nothing.
	Notice func() string
	// Alert, if set, says what the sandbox couldn't take back once the command
	// ended, for the person, and returns "" for nothing. It goes on the session's
	// log as a warning notice, which a client shows and the model isn't sent: the
	// model is the party a command like that may be working for. It is asked
	// after Cleanup has run.
	Alert func() string
	// Refused, if set, says the sandbox took back something the command made that
	// no command may make, so the call failed whatever the command's exit code. It
	// is asked after Cleanup has run.
	Refused func() bool
	// Background, if set, is called once as the command goes on in the background:
	// started there, or moved there past its deadline. Not after Cleanup.
	Background func()
	// Wrapped says Argv[0] stays around as the sandbox's own process, and that the
	// command goes down with it. It has no use for a signal meant for the command.
	Wrapped bool
	// Mark, if set, is a label the sandbox put on the command that every process it
	// starts carries and none can take off, whatever it does to its group, session
	// or parent. Only a Sandbox sets it. When the command ends, so does everything
	// carrying its mark: what it was allowed was for that one command. See endMarked.
	Mark string
	// Network says the command can reach the network. Only a Sandbox says so, from
	// the same plan it confined the command with, so what was decided is what runs.
	Network bool
	// Proxied says that network is only the sandbox's egress proxy, which decides
	// each connection by the session's rules and its taint at the time. A host a
	// person opens is outside content, so the session is marked when they open it,
	// rather than when such a command starts. See Egress.
	Proxied bool
	// Reads lists the folders outside the project the command can read that hold a
	// person's files: folders granted after the session started, or the whole machine.
	// The system, toolchains and scratch aren't in it. Only a Sandbox says so, from the
	// plan it confined the command with. Omni can't tell what a command read, so these
	// are what taints, unless the command plainly reads nothing in them: see
	// MarkCommandReads.
	Reads []string
}

// Egress is a Sandbox whose commands reach the network host by host, through a
// proxy that refuses a host nothing has opened and keeps it for a person to answer.
// A refused command is told so, and running it again after a yes gets through.
type Egress interface {
	// Waiting takes the hosts refused for want of a person's answer since it was
	// last asked, as host:port, oldest first. Each is a name or an address the proxy
	// has checked is spelled as one.
	Waiting() []string
	// Answer opens a host:port to the session's commands for the rest of the
	// session, or shuts it.
	Answer(hostport string, yes bool)
}

// EgressAsk is an Egress that can say which hosts a person may be asked to open
// before a command tries them: see egress.Rules.Askable.
type EgressAsk interface {
	Egress
	Askable(hostport string) bool
}

var errNoSandbox = errors.New("this session has no sandbox, so nothing can run")

// Policy says what local policy makes of something a call is about to do. Whoever
// runs the tool says whose session it is and whether it is tainted, so a tool only
// states what it is doing.
type Policy func(ctx context.Context, q policy.Query) (policy.Verdict, error)

// Gate blocks until an approval is decided. It is declared here so tools needn't
// import a sibling service. A request goes on the log before Wait, and whoever
// decides writes the decision there, so it is on the log by the time Wait returns
// and a tool never writes one.
type Gate interface {
	Wait(ctx context.Context, req event.ApprovalRequest) (event.ApprovalDecision, error)
}

// ErrFullAfterNo is what the agent reads of a full-access request that wasn't asked.
var ErrFullAfterNo = errors.New("omni didn't ask the person for full access to their machine: they said no to a step earlier in this task. " +
	"Don't look for another way to do it. Stop, and tell them in plain words what you couldn't do")

// Ask puts a question on the log and waits for its answer. The caller has checked
// there is a gate. A call's ID can be the model's choice, and the first answer to an
// approval ID is the one that counts, so the ID ends in something nobody chose: no
// two questions can share an answer, however their calls are named.
func Ask(ctx context.Context, id event.ItemID, req event.ApprovalRequest, env Env) (event.ApprovalDecision, error) {
	// A step's question is the daemon's to word, whoever built the request: whatever
	// a page or a model wrote doesn't reach it. See policy.Prompt.
	if req.Subject.Action != nil {
		asked := policy.Verdict{Decision: policy.Ask}
		if req.ReasonCode == event.ReasonPersonOnly {
			asked.Decision = policy.Person
		}
		req, _ = policy.Prompt(req, asked)
	}
	// After a no, some questions aren't put to the person at all, such as one about
	// the whole machine, the riskiest way round whatever was refused. They are never
	// asked, before they are on the log, so this only ever asks less.
	if env.Withheld != nil {
		if err := env.Withheld(req); err != nil {
			return event.ApprovalDecision{}, err
		}
	}
	// What the person reads first is omni's, worked out from the subject alone.
	describe.Fill(&req)
	var unique [8]byte
	if _, err := rand.Read(unique[:]); err != nil {
		return event.ApprovalDecision{}, err
	}
	req.ApprovalID += event.ApprovalID("-" + hex.EncodeToString(unique[:]))
	// Nobody can answer a question that isn't on the log.
	if err := env.Sink.Emit(event.Item{ID: id, Version: event.Version, Body: req}); err != nil {
		return event.ApprovalDecision{}, err
	}
	decision, err := env.Gate.Wait(ctx, req)
	if err != nil {
		return event.ApprovalDecision{}, err
	}
	// An answer doesn't bring back a turn that has been stopped.
	if err := ctx.Err(); err != nil {
		return event.ApprovalDecision{}, err
	}
	return decision, nil
}

// PolicyNamer is a tool that policy knows by another tool's name, as one of the mcp
// tool's servers offered to the model directly is still a call of mcp: the rules
// written for mcp answer it, and nothing about it is new to them.
type PolicyNamer interface {
	PolicyName() string
}

// PolicyName is the name policy judges a call of t by.
func PolicyName(t Tool, name string) string {
	if p, ok := t.(PolicyNamer); ok {
		return p.PolicyName()
	}
	return name
}
