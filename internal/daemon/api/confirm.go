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
//
// One client is the exception: omni's own signed desktop app, told apart by the
// kernel and the system's code signing rather than by anything it says, whose press
// in its own window is the yes for the requests onePress names (onepress.go).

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

// dialogEnd is how a dialog ended.
type dialogEnd int

const (
	saidNo dialogEnd = iota
	saidYes
	// answeredElsewhere is a dialog taken down because its request was answered
	// or ended while it was up, such as by Reject in the app.
	answeredElsewhere
)

// confirmWatch is how often a dialog's request is looked at while the dialog is up.
const confirmWatch = 250 * time.Millisecond

// takeDownWhenAnswered cancels a dialog once its request is no longer the one waiting,
// answered or ended elsewhere. Anything it can't read takes the dialog down too: that
// only ever loses a yes.
func (c *call) takeDownWhenAnswered(ctx context.Context, cancel context.CancelFunc, w waitingRequest) {
	hash := requestHash(w.req)
	tick := time.NewTicker(confirmWatch)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now, err := c.waitingRequest(w.meta.ID, w.req.ApprovalID)
		if err != nil || requestHash(now.req) != hash {
			cancel()
			return
		}
	}
}

// waitWords is how long a person waits, in words, never said as less than it is.
func waitWords(d time.Duration) string {
	switch {
	case d <= time.Second:
		return "a second"
	case d < time.Minute:
		return fmt.Sprintf("%d seconds", int((d+time.Second-1)/time.Second))
	case d <= time.Minute:
		return "a minute"
	}
	return fmt.Sprintf("%d minutes", int((d+time.Minute-1)/time.Minute))
}

// asksPaused is the reasonCode of a refusal because omni isn't asking for a while
// after a no. Its retryAfterMs is how long until it would ask again, so a client can
// say so where the person pressed, and turn its Allow off until then. It is only
// ever the daemon's own wait: no client can shorten it, and a yes still needs the
// person's Allow in the dialog after it.
const asksPaused = "asks_paused"

// paused is a refusal for a wait of d after a no, which says how long it is.
func paused(d time.Duration, format string, a ...any) *Error {
	e := fail(rpcServerError, CodeNotPermitted, format, a...)
	e.Data.ReasonCode, e.Data.RetryAfterMs = asksPaused, retryMs(d)
	return e
}

// retryMs is d in milliseconds, rounded up, so that a client waiting it out is never
// early.
func retryMs(d time.Duration) int64 {
	return int64((max(d, 0) + time.Millisecond - 1) / time.Millisecond)
}

// begin takes the one prompt there is, for a request of session's. end says how it
// went, and when, and returns how long from then this session's requests aren't
// asked about: none after a yes.
func (q *confirms) begin(session event.SessionID, now time.Time) (end func(said dialogEnd, at time.Time) time.Duration, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch r := q.sessions[session]; {
	case q.asking:
		return nil, fail(rpcServerError, CodeSessionBusy, "omni is already asking you about something: answer that first")
	case now.Before(q.ended.Add(promptGap)):
		e := fail(rpcServerError, CodeSessionBusy, "omni asked you something a moment ago: try again in %s", waitWords(q.ended.Add(promptGap).Sub(now)))
		e.Data.RetryAfterMs = retryMs(q.ended.Add(promptGap).Sub(now))
		return nil, e
	case now.Before(q.quiet):
		// After several nos, from any sessions: new sessions don't get around it.
		return nil, paused(q.quiet.Sub(now), "you said no to several requests just now, so omni won't ask you to allow anything for %s. You can still reject what you don't want", waitWords(q.quiet.Sub(now)))
	case r != nil && now.Before(r.until):
		return nil, paused(r.until.Sub(now), "you said no to a request from this session a moment ago, so omni won't ask you to allow its requests for %s", waitWords(r.until.Sub(now)))
	}
	q.asking = true
	return func(said dialogEnd, at time.Time) time.Duration {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.asking, q.ended = false, at
		if said == answeredElsewhere {
			// The person, or omni, ended the request while the dialog was up: that is
			// no no of theirs to count against the session.
			return 0
		}
		yes := said == saidYes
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
			return 0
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
		until := r.until
		if q.quiet.After(until) {
			until = q.quiet
		}
		return until.Sub(at)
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
	if err := c.outsideSessions(); err != nil {
		return notConfirmed("%s, so it can't ask omni to ask you", err)
	}
	return nil
}

// outsideSessions says whether this client is a process on this device that no
// session started: no agent's command, and nothing such a command left behind.
func (c *call) outsideSessions() error {
	why, err := c.sessionReach()
	if err != nil {
		return err
	}
	if why != "" {
		return errors.New(why)
	}
	return nil
}

// reachPid is the process sessionReach looks at.
func (c *conn) reachPid() int {
	if c.sharingOnly {
		return c.sharingPeer.pid
	}
	return c.peer.pid
}

// sessionReach says how a session reaches this client, or "" if none does; the error
// is the daemon not being able to tell.
//
// On a sharing connection it looks at the process that opened it. A process no
// session started passes here, so every caller that guards what only the person's
// own client may do checks the client's scope (scoped, taints) first: this check
// never lets a named client in (TestSharingClientsAreScopedBeforeReach).
func (c *call) sessionReach() (string, error) {
	who := procID{c.c.peer.pid, c.c.peer.start}
	if c.c.sharingOnly {
		who = c.c.sharingPeer
	}
	if who.pid <= 0 {
		return "", errors.New("the daemon can't tell which process this client is")
	}
	table, err := c.s.procs.Snapshot()
	if err != nil {
		return "", fmt.Errorf("the daemon can't read the process table: %v", err)
	}
	me, ok := table[who.pid]
	if !ok || me.Start != who.start {
		return "", errors.New("the process that opened this connection has gone")
	}
	return c.s.reachOf(c.ctx, table, me)
}

// waitingRequest is one request still waiting, where it is, and whether its session
// has taken in something from outside.
type waitingRequest struct {
	meta    event.SessionMeta
	req     event.ApprovalRequest
	tainted bool
	why     approvalview.Why
	prompt  string // the start of the session's first message, as written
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
		out = waitingRequest{meta, f.pending[i], f.tainted, approvalview.Why{Reasons: slices.Clone(f.taintWhy), Marks: f.taintMarks}, f.firstWords}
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
	// A challenge is for one call, whatever becomes of it.
	ch := c.takeChallenge()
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
	case !w.tainted && w.req.ReasonCode != event.ReasonPersonOnly && !typesWithheld(w.req):
		// A clean step that types withheld text is answered here too: approval.decide
		// refuses it, since only this dialog shows the text.
		return SeqResult{}, invalidParams("this doesn't need a person to confirm it: approval.decide answers it")
	case !showable(w.req):
		return SeqResult{}, notConfirmed("this request doesn't say enough for omni to show you what it would do, so it can't be allowed here")
	}
	text, err := c.consent(w, p, false)
	if err == nil {
		err = personprompt.Check(text)
	}
	short := false
	if errors.Is(err, personprompt.ErrTooLong) {
		// Too long as it is: shorter in omni's own words, as Fits allows for.
		short = true
		if text, err = c.consent(w, p, true); err == nil {
			err = personprompt.Check(text)
		}
	}
	if err != nil {
		return SeqResult{}, notConfirmed("%s", err)
	}
	// The signed app's own press is the yes for the requests onePress names: the card
	// it was pressed on showed this same request, and the daemon checked it whole
	// just now, as it would for its prompt. Anything else asks (onepress.go).
	//
	// It is paced as the prompt is: one at a time, a gap after each, and none while
	// omni isn't asking after a no. A yes needs no prompt here, but a run of them
	// as fast as a program could send them is not a person pressing.
	if c.pressedInApp(p, w, ch) == nil {
		end, err := c.s.confirms.begin(w.meta.ID, c.s.now())
		if err != nil {
			return SeqResult{}, err
		}
		res, err := c.confirmed(key, p, w)
		if err != nil {
			// Nothing was allowed, and nothing the person said no to.
			end(answeredElsewhere, c.s.now())
			return SeqResult{}, err
		}
		end(saidYes, c.s.now())
		return res, nil
	}
	end, err := c.s.confirms.begin(w.meta.ID, c.s.now())
	if err != nil {
		return SeqResult{}, err
	}
	asking, takeDown := context.WithCancel(c.ctx)
	defer takeDown()
	go c.takeDownWhenAnswered(asking, takeDown, w)
	yes, err := c.s.askPerson(asking, text)
	if errors.Is(err, personprompt.ErrTooLong) && !short {
		// The count let it by but this screen's own layout can't hold it (a small laptop,
		// or large text): the same ask in omni's shorter words, still all that a yes
		// allows, rather than a refusal the person can't act on.
		if more, e := c.consent(w, p, true); e == nil && personprompt.Check(more) == nil {
			yes, err = c.s.askPerson(asking, more)
		}
	}
	gone := asking.Err() != nil && c.ctx.Err() == nil
	var wait time.Duration
	switch {
	case gone:
		end(answeredElsewhere, c.s.now())
		return SeqResult{}, notConfirmed("this request was answered or ended while omni was asking you, so nothing was allowed")
	case err == nil && yes:
		end(saidYes, c.s.now())
	default:
		wait = end(saidNo, c.s.now())
	}
	// Each no says how long omni now waits before asking again (asksPaused).
	if errors.Is(err, personprompt.ErrTooFast) {
		return SeqResult{}, paused(wait, "%s", err)
	}
	// No answer is a no to the pacing, and isn't the person saying no.
	if errors.Is(err, personprompt.ErrUnanswered) {
		return SeqResult{}, paused(wait, "%s", err)
	}
	if err != nil {
		return SeqResult{}, paused(wait, "omni couldn't ask you: %v", err)
	}
	if !yes {
		return SeqResult{}, paused(wait, "you didn't allow it, so nothing was answered")
	}
	return c.confirmed(key, p, w)
}

// confirmed writes the person's yes, for exactly the request they were shown.
func (c *call) confirmed(key string, p ConfirmParams, w waitingRequest) (SeqResult, error) {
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
		Confirmed:  true,
	}}
	seq, err := c.s.writeWakeDecision(c.ctx, l, item, decisionGuard(true, requestHash(w.req)))
	if err != nil {
		return SeqResult{}, err
	}
	return SeqResult{seq}, nil
}

// errNotWhole is a request part of which a dialog couldn't show.
var errNotWhole = errors.New("omni can't show you all of this request in its dialog, so it can't be allowed")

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

// consent is the whole of what the person is asked, all of it the daemon's: nothing a
// client says is in it. It asks first, in omni's words: the question, then one plain
// line of what a yes does (describe.Step), worked out here again from the request
// rather than taken from the log, and the session by its name. Then all of what a yes
// would allow, as omni approve shows it, with every address whole, each value of the
// model's or a page's marked as a value (approvalview.Mark, Quote), and the rest shown
// with any character that wouldn't draw (approvalview.Visible), so the person sees all
// of what is there. A request part of which can't be shown isn't asked about.
//
// Any program running as the person can have omni ask, so the last line says to allow
// only what they just asked for themselves.
//
// short is a dialog for when the whole one wouldn't fit, shorter only in omni's own
// words and in how much of the agent's reason it shows (approvalview.Body): what a yes
// allows is all there.
func (c *call) consent(w waitingRequest, p ConfirmParams, short bool) (string, error) {
	var b strings.Builder
	approvalview.Head(&b, w.req, c.askingSession(w), w.tainted, w.why, short)
	if err := approvalview.Body(&b, w.req, short); err != nil {
		return "", fmt.Errorf("%w: omni can't show you all of this request, so it can't be allowed", err)
	}
	s := w.req.Subject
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
		// The dialog is the person's own, at this computer: what is typed is shown in
		// it, as the site gets it as it is typed.
		if !approvalview.Typed(&b, "", *con, read) {
			return "", errNotWhole
		}
	}
	// What Fits measures too, built the same way.
	if err := approvalview.Rest(&b, w.req); err != nil {
		return "", errNotWhole
	}
	if len(p.Response) > 0 {
		fmt.Fprintf(&b, "your answer, which goes with the yes: %s\n", approvalview.Quote(string(p.Response)))
	}
	approvalview.Tail(&b, w.req, p.Decision)
	return approvalview.Visible(b.String()), nil
}

// askingSession is which session a dialog names: by its name, else by the start of
// its first message, which is what a client shows for it, so a person with several
// sessions waiting can tell which one asks.
func (c *call) askingSession(w waitingRequest) approvalview.Session {
	who := approvalview.Session{Name: w.meta.Name, Prompt: w.prompt, Age: -1}
	if c.s.cfg.Names != nil {
		if n, a := c.s.cfg.Names.Of(w.meta.ID, w.meta.ProjectID); n != "" {
			who.Name, who.Address = n, a
		}
	}
	if w.meta.CreatedAtMs > 0 {
		who.Age = max(c.s.now().Sub(time.UnixMilli(w.meta.CreatedAtMs)), 0)
	}
	return who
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
