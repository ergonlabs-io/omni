package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/approvalview"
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

// How often the person can be asked. Between any two prompts there is a gap, so a
// click meant for one can't land on the next. After a no, a session's requests aren't
// asked about for a while, longer each time; after several nos from anywhere, nothing
// is for a while. A prompt that didn't run, or was stopped, counts as a no.
const (
	promptGap       = 3 * time.Second
	confirmQuiet    = 30 * time.Second
	maxConfirmQuiet = 15 * time.Minute
	manyNos         = 3
	manyNosWithin   = 10 * time.Minute
	manyNosQuiet    = 2 * time.Minute
)

// requestHash names a request exactly, as the daemon holds it. A session's writer
// checks it, so it is a plain hash: the writer may be another process.
func requestHash(r event.ApprovalRequest) string {
	b, err := json.Marshal(r)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append([]byte("omni approval request\x00"), b...))
	return hex.EncodeToString(sum[:])
}

// requestDigest is what a client is given to name a request back. It is keyed with
// this daemon's secret, so a client shown a request with something left out of it
// can't test guesses at what was left out against it.
func (s *Server) requestDigest(r event.ApprovalRequest) string {
	mac := hmac.New(sha256.New, s.tokenKey)
	mac.Write([]byte("omni approval digest\x00" + requestHash(r)))
	return hex.EncodeToString(mac.Sum(nil))
}

// sameRequest says whether digest is what this daemon gives for r.
func (s *Server) sameRequest(r event.ApprovalRequest, digest string) bool {
	return hmac.Equal([]byte(s.requestDigest(r)), []byte(digest))
}

// pendingOf is a request still waiting, as a client is shown it.
func (s *Server) pendingOf(id event.SessionID, r event.ApprovalRequest) PendingApproval {
	return PendingApproval{SessionID: id, Request: r, Digest: s.requestDigest(r)}
}

// confirms is what keeps the daemon's prompts from piling up.
type confirms struct {
	mu       sync.Mutex
	asking   bool
	ended    time.Time
	sessions map[event.SessionID]*refusals
	nos      []time.Time
	quiet    time.Time
}

// refusals are a session's nos in a row, and until when it isn't asked about.
type refusals struct {
	n     int
	until time.Time
}

// begin takes the one prompt there is, for a request of session's. end says how it
// went, and when.
func (q *confirms) begin(session event.SessionID, now time.Time) (end func(yes bool, at time.Time), err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch r := q.sessions[session]; {
	case q.asking:
		return nil, fail(rpcServerError, CodeSessionBusy, "omni is already asking you about something: answer that first")
	case now.Before(q.ended.Add(promptGap)):
		return nil, fail(rpcServerError, CodeSessionBusy, "omni asked you something a moment ago: ask again in a few seconds")
	case now.Before(q.quiet):
		return nil, notConfirmed("you said no to several requests just now, so omni won't ask you anything for a while: answer in a terminal with omni approve")
	case r != nil && now.Before(r.until):
		return nil, notConfirmed("you said no to a request from this session a moment ago, so omni won't ask about its requests just yet")
	}
	q.asking = true
	return func(yes bool, at time.Time) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.asking, q.ended = false, at
		if q.sessions == nil {
			q.sessions = map[event.SessionID]*refusals{}
		}
		r := q.sessions[session]
		if yes {
			delete(q.sessions, session)
			return
		}
		if r == nil {
			r = &refusals{}
			q.sessions[session] = r
		}
		r.n++
		r.until = at.Add(min(confirmQuiet<<min(r.n-1, 10), maxConfirmQuiet))
		q.nos = append(slices.DeleteFunc(q.nos, func(t time.Time) bool { return at.Sub(t) > manyNosWithin }), at)
		if len(q.nos) >= manyNos {
			q.quiet, q.nos = at.Add(manyNosQuiet), nil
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
	case !c.s.sameRequest(w.req, p.RequestDigest):
		return SeqResult{}, notConfirmed("this approval's request changed after it was shown: look at it again")
	case !containsOption(w.req.Options, p.Decision):
		return SeqResult{}, invalidParams("%q is not one of this request's options", p.Decision)
	case len(p.Response) > 0 && w.req.Subject.Type != "ask":
		return SeqResult{}, invalidParams("only a question takes a response")
	case !w.tainted && w.req.ReasonCode != event.ReasonPersonOnly:
		return SeqResult{}, invalidParams("this doesn't need a person to confirm it: approval.decide answers it")
	case !showable(w.req):
		return SeqResult{}, notConfirmed("this request doesn't say enough for omni to show you what it would do in a dialog: answer it with omni approve in a terminal of your own, outside any session")
	}
	text := c.consent(w, p)
	if err := personprompt.Check(text); err != nil {
		return SeqResult{}, notConfirmed("%s", err)
	}
	end, err := c.s.confirms.begin(w.meta.ID, c.s.now())
	if err != nil {
		return SeqResult{}, err
	}
	yes, err := c.s.askPerson(c.ctx, text)
	end(err == nil && yes, c.s.now())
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
	seq, err := c.s.writeWakeDecision(c.ctx, l, item, decisionGuard(true, requestHash(w.req)))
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
	// The command first, so nothing sorted ahead of it can push it out of view.
	slices.SortFunc(keys, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == "command":
			return -1
		case b == "command":
			return 1
		}
		return strings.Compare(a, b)
	})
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

// showable says whether a request says enough for a dialog to show what it would do:
// a command, a step's consequence, a document's change, or a question. A tool's request
// with only a title, as a wrapped agent's other tools and file changes have, doesn't.
func showable(r event.ApprovalRequest) bool {
	s := r.Subject
	return s.Command != "" || s.Consequence != nil || s.Document != nil || s.Type == "ask"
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
// client says about the request isn't in it, beyond the name it gives itself, which is
// shown as that. It is what omni approve shows, with every address whole; one that
// can't be shown whole isn't asked about (personprompt.Check).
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
	fmt.Fprintf(&b, "Session: %s", event.Excerpt(name, 80))
	if addr != "" {
		fmt.Fprintf(&b, " (%s)", event.Excerpt(addr, 120))
	}
	b.WriteString("\n")
	if w.tainted {
		b.WriteString("It has read something from outside, such as an email or a web page, so only you can say yes.\n")
	}
	c.s.mu.Lock()
	asker := c.c.ownerName
	c.s.mu.Unlock()
	fmt.Fprintf(&b, "A program on this computer that calls itself %s asked omni to ask you.\n", strconv.Quote(event.Excerpt(asker, 60)))
	b.WriteString("\n" + event.Item{Body: w.req}.Text() + "\n")
	s := w.req.Subject
	if s.Source != "" {
		fmt.Fprintf(&b, "asked for by: %s\n", strconv.Quote(event.Excerpt(s.Source, 80)))
	}
	if s.Command != "" && s.Consequence == nil {
		tool := event.Excerpt(s.Tool, 40)
		if tool == "" {
			tool = "runs"
		}
		b.WriteString(commandLines(tool, s.Command))
	}
	if con := s.Consequence; con != nil {
		read := func(session event.SessionID, ref event.Capture) ([]byte, bool, error) {
			got, err := c.sessionReadCapture(ReadCaptureParams{SessionID: session, SHA256: ref.SHA256})
			return got.Data, got.Gone, err
		}
		approvalview.Addresses(&b, "", *con, read, true)
		approvalview.Withheld(&b, "", *con)
	}
	if d := s.Document; d != nil {
		approvalview.Document(&b, "", *d)
	}
	if len(s.ResponseSchema) > 0 {
		fmt.Fprintf(&b, "its question takes: %s\n", strings.Join(strings.Fields(event.Clean(string(s.ResponseSchema))), " "))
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
