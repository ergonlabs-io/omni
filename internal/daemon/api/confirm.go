package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/personprompt"
)

// approval.confirm is how a yes that only a person may give comes from somewhere
// other than a terminal of their own: the daemon asks the person itself, in a prompt
// of the system's own (personprompt), and only their answer there counts.
//
// So nothing about the client that asks is trusted. Any process the daemon will talk
// to can ask it to ask; none can answer. The prompt's answer comes back to the
// daemon alone, over a pipe of its own, and the prompt shows what the daemon has, not
// what the client says: the session's name, the request in omni's own words, the
// command, the site, where it sends and the values it would type, and any answer to
// a question that would go with the yes. A client names the request it showed by its
// digest, and the yes goes in only for that exact request, checked in the same step
// as the write, so a request that has since taken the same ID is refused, not
// answered.
//
// Some refusals aren't about safety but keep a prompt from being something a
// session can use to pester the person: a process a session started, or one on a
// terminal a session is using, can't ask (sessionsReach); nor can a connection that
// carries the app window's own calls (approval.renounceApp), or a client from
// elsewhere; only one prompt shows at a time; and after a no, the same request isn't
// asked about again for a while.
//
// What it doesn't stop: a program running as the person that has been given
// Accessibility, which can press a button in any window, the system's own dialogs
// among them. That is the same as such a program typing into the person's terminal.

// confirmQuiet is how long, after the person says no to a request, omni won't ask
// about it again.
const confirmQuiet = 30 * time.Second

// requestDigest names a request exactly, as the daemon holds it.
func requestDigest(r event.ApprovalRequest) string {
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("omni approval request\x00"), b...))
	return hex.EncodeToString(sum[:])
}

// pendingOf is a request still waiting, as a client is shown it.
func pendingOf(id event.SessionID, r event.ApprovalRequest) PendingApproval {
	return PendingApproval{SessionID: id, Request: r, Digest: requestDigest(r)}
}

// confirms is what keeps the daemon's prompts from piling up.
type confirms struct {
	mu      sync.Mutex
	asking  bool
	refused map[string]time.Time
}

// begin takes the one prompt there is, for the request named key.
func (q *confirms) begin(key string, now time.Time) (func(no bool), error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.asking {
		return nil, fail(rpcServerError, CodeSessionBusy, "omni is already asking you about something: answer that first")
	}
	for k, at := range q.refused {
		if now.Sub(at) >= confirmQuiet {
			delete(q.refused, k)
		}
	}
	if _, ok := q.refused[key]; ok {
		return nil, fail(rpcServerError, CodeNotPermitted, "you said no to this a moment ago, so omni won't ask about it again just yet")
	}
	q.asking = true
	return func(no bool) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.asking = false
		if no {
			if q.refused == nil {
				q.refused = map[string]time.Time{}
			}
			q.refused[key] = now
		}
	}, nil
}

func notConfirmed(format string, a ...any) error {
	return fail(rpcServerError, CodeNotPermitted, format, a...)
}

// mayAsk says why this client can't have the daemon ask the person, or nil if it
// can. None of it makes a yes: only the person's answer does.
func (c *call) mayAsk() error {
	if c.c.remote != nil || c.c.scoped() {
		return notConfirmed("only a client on this device's own socket can ask omni to ask you")
	}
	if c.c.renounced.Load() {
		return notConfirmed("this connection carries the app window's own calls, which can't ask omni to ask you")
	}
	if c.s.askPerson == nil {
		return notConfirmed("%s", personprompt.ErrUnavailable)
	}
	who := c.c.peer
	if who.pid <= 0 {
		return notConfirmed("the daemon can't tell which process this client is")
	}
	table, err := c.s.procs.Snapshot()
	if err != nil {
		return notConfirmed("the daemon can't read the process table: %v", err)
	}
	me, ok := table[who.pid]
	if !ok || me.Start != who.start {
		return notConfirmed("the process that opened this connection has gone")
	}
	if why := c.s.sessionsReach(c.ctx, table, me); why != "" {
		return notConfirmed("%s, so it can't ask omni to ask you", why)
	}
	return nil
}

// waitingRequest is one request still waiting, where it is, and whether its session
// has taken in something from outside.
type waitingRequest struct {
	meta    event.SessionMeta
	req     event.ApprovalRequest
	tainted bool
}

func (c *call) waitingRequest(session event.SessionID, id event.ApprovalID) (waitingRequest, error) {
	var out waitingRequest
	found, decided, ambiguous := false, false, false
	err := c.eachSession(session, func(meta event.SessionMeta, f *fold) bool {
		_, done := f.decided[id]
		i := -1
		for j, r := range f.pending {
			if r.ApprovalID == id {
				i = j
			}
		}
		if !done && i < 0 {
			return false
		}
		if found || decided {
			ambiguous = true
			return true
		}
		if done {
			decided = true
			return false
		}
		found = true
		out = waitingRequest{meta, f.pending[i], f.tainted}
		return false
	})
	switch {
	case err != nil:
		return out, err
	case ambiguous:
		return out, invalidParams("more than one session has approval %q: name a sessionId", id)
	case decided:
		return out, fail(rpcServerError, CodeAlreadyDecided, "approval %q has already been answered", id)
	case !found:
		return out, fail(rpcServerError, CodeNotFound, "no approval %q", id)
	}
	return out, nil
}

// approvalConfirm asks the person, in the daemon's own prompt, whether to give one
// answer that only a person may give, and gives it if they say yes.
func (c *call) approvalConfirm(p ConfirmParams) (SeqResult, error) {
	key, err := c.key(p.ClientMsgID)
	if err != nil {
		return SeqResult{}, err
	}
	switch {
	case p.Decision == "":
		return SeqResult{}, invalidParams("decision is required")
	case p.RequestDigest == "":
		return SeqResult{}, invalidParams("requestDigest is required: the digest approval.list gave for the request shown")
	case len(p.Response) > maxResponseBytes:
		return SeqResult{}, invalidParams("response is over %d bytes", maxResponseBytes)
	case plainNo(event.ApprovalDecision{Decision: p.Decision, Response: p.Response}):
		return SeqResult{}, invalidParams("a no needs no one to confirm it: approval.decide gives it")
	}
	if err := c.mayAsk(); err != nil {
		return SeqResult{}, err
	}
	w, err := c.waitingRequest(p.SessionID, p.ApprovalID)
	if err != nil {
		return SeqResult{}, err
	}
	// A child only hears of a parent's taint when it looks, so look, then look again.
	if err := c.s.inherit(c.ctx, w.meta); err != nil {
		return SeqResult{}, err
	}
	if w, err = c.waitingRequest(w.meta.ID, p.ApprovalID); err != nil {
		return SeqResult{}, err
	}
	switch {
	case requestDigest(w.req) != p.RequestDigest:
		return SeqResult{}, notConfirmed("this approval's request changed after it was shown: look at it again")
	case !containsOption(w.req.Options, p.Decision):
		return SeqResult{}, invalidParams("%q is not one of this request's options", p.Decision)
	case len(p.Response) > 0 && w.req.Subject.Type != "ask":
		return SeqResult{}, invalidParams("only a question takes a response")
	case !w.tainted && w.req.ReasonCode != event.ReasonPersonOnly:
		return SeqResult{}, invalidParams("this doesn't need a person to confirm it: approval.decide answers it")
	}
	done, err := c.s.confirms.begin(string(w.meta.ID)+"\x00"+string(p.ApprovalID), c.s.now())
	if err != nil {
		return SeqResult{}, err
	}
	yes, err := c.s.askPerson(c.ctx, c.consent(w, p))
	done(err == nil && !yes)
	if err != nil {
		return SeqResult{}, notConfirmed("omni couldn't ask you: %v", err)
	}
	if !yes {
		return SeqResult{}, notConfirmed("you didn't allow it, so nothing was answered")
	}
	l, err := c.s.hub.use(c.ctx, w.meta.ID)
	if err != nil {
		return SeqResult{}, err
	}
	defer c.s.hub.done(l)
	item := event.Item{ID: itemIDFor(key), Body: event.ApprovalDecision{
		ApprovalID: p.ApprovalID,
		Decision:   p.Decision,
		By:         c.c.identity,
		Response:   p.Response,
	}}
	seq, err := c.s.writeWakeDecision(c.ctx, l, item, decisionGuard(true, p.RequestDigest))
	if err != nil {
		return SeqResult{}, err
	}
	return SeqResult{seq}, nil
}

// commandLines shows what a tool would be run with. A call's arguments as a JSON
// object, as a native session's are, get a line each, so a command reads as itself and
// nothing else it is given is out of view; anything else is shown whole.
func commandLines(tool, command string) string {
	var args map[string]any
	if json.Unmarshal([]byte(command), &args) != nil || len(args) == 0 {
		return fmt.Sprintf("%s: %s\n", tool, strconv.Quote(event.Clean(command)))
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		v, ok := args[k].(string)
		if !ok {
			raw, _ := json.Marshal(args[k])
			v = string(raw)
		}
		fmt.Fprintf(&b, "%s %s: %s\n", tool, strconv.Quote(event.Clean(k)), strconv.Quote(event.Clean(v)))
	}
	return b.String()
}

func containsOption(options []event.ApprovalOption, o event.ApprovalOption) bool {
	for _, x := range options {
		if x == o {
			return true
		}
	}
	return false
}

// decisionWords say what a yes would do, in the person's words.
var decisionWords = map[event.ApprovalOption]string{
	event.AllowOnce:    "Allow lets it do this once.",
	event.AllowAlways:  "Allow lets it do this from now on, without asking.",
	event.RejectAlways: "Allow refuses this from now on, without asking.",
}

// consent is the whole of what the person is asked, all of it the daemon's: what a
// client says about the request isn't in it.
func (c *call) consent(w waitingRequest, p ConfirmParams) string {
	var b strings.Builder
	b.WriteString("A session is waiting for your yes.\n\n")
	name, addr := w.meta.Name, ""
	if c.s.cfg.Names != nil {
		if n, a := c.s.cfg.Names.Of(w.meta.ID, w.meta.ProjectID); n != "" {
			name, addr = n, a
		}
	}
	if name == "" {
		name = string(w.meta.ID)
	}
	fmt.Fprintf(&b, "Session: %s", strings.Join(strings.Fields(name), " "))
	if addr != "" {
		fmt.Fprintf(&b, " (%s)", addr)
	}
	b.WriteString("\n")
	if w.tainted {
		b.WriteString("It has read something from outside, such as an email or a web page, so only you can say yes.\n")
	}
	b.WriteString("\n" + event.Item{Body: w.req}.Text() + "\n")
	s := w.req.Subject
	if s.Command != "" && s.Consequence == nil {
		tool := s.Tool
		if tool == "" {
			tool = "runs"
		}
		b.WriteString(commandLines(strings.Join(strings.Fields(tool), " "), s.Command))
	}
	if d := s.Document; d != nil {
		fmt.Fprintf(&b, "document: edits %s, %d changes\n", strconv.Quote(event.Clean(d.Path)), d.Changes)
		for _, line := range strings.Split(strings.TrimRight(d.Patch, "\n"), "\n") {
			b.WriteString("  | " + event.Clean(line) + "\n")
		}
	}
	if len(p.Response) > 0 {
		fmt.Fprintf(&b, "\nYour answer to its question, which goes with the yes: %s\n", strconv.Quote(string(p.Response)))
	}
	words := decisionWords[p.Decision]
	if words == "" {
		words = "Allow answers " + string(p.Decision) + "."
	}
	b.WriteString("\n" + words + " Choose Allow only if you meant to.")
	return b.String()
}

// askPersonFor is the prompt this system has, or nil for none.
func askPersonFor() func(context.Context, string) (bool, error) {
	if !personprompt.Available() {
		return nil
	}
	return personprompt.Ask
}

// approvalRenounce marks this connection as one that can't ask omni to ask the
// person: the app's main process says so first thing on each connection it carries
// its window's frames on. There is no undoing it.
func (c *call) approvalRenounce(Empty) (Empty, error) {
	c.c.renounced.Store(true)
	return Empty{}, nil
}
