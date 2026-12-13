package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	maxManyNosQuiet = 30 * time.Minute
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
// can't test guesses at what was left out against it. It names the session too, so
// the same request in another session is another digest.
func (s *Server) requestDigest(session event.SessionID, r event.ApprovalRequest) string {
	mac := hmac.New(sha256.New, s.tokenKey)
	mac.Write([]byte("omni approval digest\x00" + string(session) + "\x00" + requestHash(r)))
	return hex.EncodeToString(mac.Sum(nil))
}

// sameRequest says whether digest is what this daemon gives for r in session.
func (s *Server) sameRequest(session event.SessionID, r event.ApprovalRequest, digest string) bool {
	return hmac.Equal([]byte(s.requestDigest(session, r)), []byte(digest))
}

// pendingOf is a request still waiting, as a client is shown it.
func (s *Server) pendingOf(id event.SessionID, r event.ApprovalRequest) PendingApproval {
	return PendingApproval{SessionID: id, Request: r, Digest: s.requestDigest(id, r)}
}

// confirms is what keeps the daemon's prompts from piling up.
type confirms struct {
	mu       sync.Mutex
	asking   bool
	ended    time.Time
	sessions map[event.SessionID]*refusals
	nos      []time.Time
	quiet    time.Time
	quiets   int // times in a row nothing was asked for a while, each longer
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
		// After several nos, from any sessions: new sessions don't get around it.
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
		// A session's nos are forgotten once it has been quiet for a long while.
		for id, r := range q.sessions {
			if at.Sub(r.until) > maxConfirmQuiet {
				delete(q.sessions, id)
			}
		}
		r := q.sessions[session]
		if yes {
			delete(q.sessions, session)
			q.quiets = 0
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
			q.quiet, q.nos = at.Add(min(manyNosQuiet<<min(q.quiets, 10), maxManyNosQuiet)), nil
			q.quiets++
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
	case !c.s.sameRequest(w.meta.ID, w.req, p.RequestDigest):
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
	text, err := c.consent(w, p)
	if err == nil {
		err = personprompt.Check(text)
	}
	if err != nil {
		return SeqResult{}, notConfirmed("%s", err)
	}
	end, err := c.s.confirms.begin(w.meta.ID, c.s.now())
	if err != nil {
		return SeqResult{}, err
	}
	yes, err := c.s.askPerson(c.ctx, text)
	end(err == nil && yes, c.s.now())
	if errors.Is(err, personprompt.ErrTooFast) {
		return SeqResult{}, notConfirmed("%s", err)
	}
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

// errNotWhole is a request part of which a dialog couldn't show.
var errNotWhole = errors.New("omni can't show you all of this request in a dialog: answer it with omni approve in a terminal of your own, outside any session")

// showable says whether a request says enough for a dialog to show what it would do:
// a command, a step's consequence, a document's change, or a question. A tool's request
// with only a title, as a Codex file change has, doesn't.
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

// maxJustification is how much of the agent's own reason a dialog shows. It is the
// agent's words about the request, not the request, so the rest can be left out, and
// the dialog says how much was.
const maxJustification = 300

// consent is the whole of what the person is asked, all of it the daemon's: nothing a
// client says is in it. What a yes would do comes first, all of it, as omni approve
// shows it, with every address whole; then what the agent says about it, quoted under
// omni's label. Every value of the model's or a page's is quoted to ASCII, and the rest
// shows any character that wouldn't draw (approvalview.Visible), so the person sees
// all of what is there. A request part of which can't be shown isn't asked about.
func (c *call) consent(w waitingRequest, p ConfirmParams) (string, error) {
	var b strings.Builder
	b.WriteString("A session is waiting for your yes.\n")
	name, addr := w.meta.Name, ""
	if c.s.cfg.Names != nil {
		if n, a := c.s.cfg.Names.Of(w.meta.ID, w.meta.ProjectID); n != "" {
			name, addr = n, a
		}
	}
	if name == "" {
		name = string(w.meta.ID)
	}
	fmt.Fprintf(&b, "Session: %s", approvalview.Quote(name))
	if addr != "" {
		fmt.Fprintf(&b, " at %s", approvalview.Quote(addr))
	}
	b.WriteString("\n")
	if w.tainted {
		b.WriteString("It read something from outside, such as an email or a web page, so only you can say yes.\n")
	}
	b.WriteString("omni can't tell which program asked for this dialog. Say yes only if you just chose Allow yourself.\n\n")

	s := w.req.Subject
	b.WriteString("What a yes allows:\n")
	if s.Command != "" && s.Consequence == nil {
		tool := s.Tool
		if tool == "" {
			tool = "runs"
		}
		if err := approvalview.Call(&b, "", tool, s.Command); err != nil {
			return "", fmt.Errorf("%w: answer it with omni approve in a terminal of your own, outside any session", err)
		}
	}
	if con := s.Consequence; con != nil {
		if slices.ContainsFunc(con.Values, func(v event.ConsequenceValue) bool { return v.Cut > 0 }) {
			return "", errNotWhole
		}
		b.WriteString(event.Item{Body: w.req}.Text() + "\n")
		read := func(session event.SessionID, ref event.Capture) ([]byte, bool, error) {
			got, err := c.sessionReadCapture(ReadCaptureParams{SessionID: session, SHA256: ref.SHA256})
			return got.Data, got.Gone, err
		}
		if !approvalview.Addresses(&b, "", *con, read, true) {
			return "", errNotWhole
		}
		approvalview.Withheld(&b, "", *con)
	}
	if d := s.Document; d != nil && !approvalview.Document(&b, "", *d) {
		return "", errNotWhole
	}
	if s.Type == "ask" {
		b.WriteString("an answer to the agent's question\n")
		if len(s.ResponseSchema) > 0 {
			fmt.Fprintf(&b, "its question takes: %s\n", approvalview.Quote(string(s.ResponseSchema)))
		}
	}
	if len(p.Response) > 0 {
		fmt.Fprintf(&b, "your answer, which goes with the yes: %s\n", approvalview.Quote(string(p.Response)))
	}

	if s.Consequence == nil {
		b.WriteString("\n")
		if s.Escalation != "" {
			fmt.Fprintf(&b, "it grants: %s\n", approvalview.Quote(string(s.Escalation)))
		}
		if w.req.Title != "" {
			fmt.Fprintf(&b, "the agent's title for it: %s\n", approvalview.Quote(w.req.Title))
		}
		if j := []rune(w.req.Justification); len(j) > 0 {
			said := approvalview.Quote(string(j[:min(len(j), maxJustification)]))
			if len(j) > maxJustification {
				said += fmt.Sprintf(" and %d characters more", len(j)-maxJustification)
			}
			fmt.Fprintf(&b, "the agent says: %s\n", said)
		}
	}
	if s.Source != "" {
		fmt.Fprintf(&b, "asked for by: %s\n", approvalview.Quote(s.Source))
	}
	words := decisionWords[p.Decision]
	if words == "" {
		words = "Allow answers " + string(p.Decision) + "."
	}
	b.WriteString("\n" + words + " Choose Allow only if you meant to.")
	return approvalview.Visible(b.String()), nil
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
