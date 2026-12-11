package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/proxy/routing"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// maxResultBytes is how much of a child's answer goes to its parent's model. All of
// it stays on the child's log.
const maxResultBytes = 32 << 10

// ResultAsked is what a wait on a child comes back with when the child has asked its
// parent something. It is a state of the wait and never a child's result.
const ResultAsked = "asked"

// Spawn is what a session asks of a child.
type Spawn struct {
	Call     event.ToolCallID // the call asking, which the child is linked to
	Task     string
	Model    string // config's subagent model, or the session's own, if empty
	Fork     bool   // start from the parent's context, not from nothing
	Worktree bool   // work in its own git worktree, or not at all
	// Wake makes it a background child: Spawn doesn't wait for it, and this says what it
	// sends that starts a turn here. Empty means Spawn waits.
	Wake string
	// Browser makes it a browser child (event.RoleBrowser): it can't run commands or
	// edit, and what it sends back taints this session.
	Browser bool
	// Route is the route that put the child on Model instead of its parent's model, if
	// one did. The child's log says so, for the ledger.
	Route *routing.Decision
}

// Nest is the daemon's side of a session's tree. It is an interface because the
// daemon imports this package, and because limits on a tree are nothing one
// session can check by itself.
type Nest interface {
	// Spawn starts a child and waits for its result, until ctx ends. A child that
	// never got going is an error, and a child that did is a Result, however it went.
	// A child that asks its parent something ends the wait early, as ResultAsked. A
	// background child is a Result with status event.ChildRunning, once it has started.
	Spawn(ctx context.Context, req Spawn) (event.Result, error)
	// Await goes on waiting for the child of a spawn call, in the same way. A zero
	// Result means that child is over, and its result reaches the inbox instead.
	Await(ctx context.Context, call event.ToolCallID) (event.Result, error)
	// Abandon cancels the child of a call nobody is waiting for any more, and all
	// that is below it. It doesn't wait for them.
	Abandon(ctx context.Context, call event.ToolCallID) error
	// TurnStopped cancels the children left waiting on a reply from the session's
	// turn, which was just stopped and won't be sending one.
	TurnStopped(ctx context.Context) error
	// Admit says whether the session may make another model call.
	Admit(ctx context.Context) error
	// AdmitEvent says whether something other than a person may start a turn here. The
	// top session of a tree has no limits for a person, and has them for this.
	AdmitEvent(ctx context.Context) error
	// AdmitCommand says whether a command may go in the background. If so, nothing else
	// in the tree is admitted until done is called, which the caller does once the
	// command is counted.
	AdmitCommand(ctx context.Context) (done func(), err error)
	// Parked says the session, a child, is stopped on a person's answer to approval,
	// so that its parent hears why it has gone quiet.
	Parked(ctx context.Context, approval event.ApprovalID) error
}

// LimitBudget is the Limit of a LimitError from a budget a person set, rather than a
// tree's limits.
const LimitBudget = "budget"

// LimitError is a limit refusing something, as opposed to something breaking. The
// log is kept: nothing but what was asked for has stopped.
type LimitError struct {
	Limit string // which one
	Text  string
	// Breaker says which cap of a person's budget it was, its limit and what had been
	// reached, for the notice. Nil for a tree's own limits.
	Breaker *event.Breaker
}

// Charger is a Nest that hears what each model call used, as its usage is logged:
// the daemon adds it to the day every session's spending is counted in.
type Charger interface {
	Charged(ctx context.Context, u event.Usage)
}

func (e *LimitError) Error() string { return e.Text }

// Spend is what a usage item counts for against a tree's budget. A cached read
// counts as a tenth, which is about what it costs: a long session mostly rereads
// what's cached, and that is not what a budget is there to stop.
func Spend(u event.Usage) int64 {
	if u.Scope != ModelCallScope {
		return 0
	}
	var total int64
	for _, m := range u.Models {
		total += ledger.BudgetTokens(m)
	}
	return total
}

// holdEvent is a turn nobody here asked for being refused. The messages stay in the
// inbox, for a person's next input, or a later event if there is room by then. This has
// to be on the log, or the log would go on saying there is work to do. See deliverable.
func (s *Session) holdEvent(err error) error {
	_, werr := s.notify("", "warn", NoticeEventHeld, "a message waits, as it can't start a turn now: "+err.Error())
	return werr
}

// overLimit stops a turn the daemon won't let make another call. Like every other
// way out before a model is asked, it fills a slot, or the input would look unseen
// and the next turn would stop here too.
func (s *Session) overLimit(ctx context.Context, turn event.TurnID, n int) (ending, bool) {
	err := s.admitted(ctx)
	if err == nil {
		return ending{}, false
	}
	if _, werr := s.add(turn, event.ItemID(fmt.Sprintf("out:%s:%d", turn, n)), event.ModelOutput{Family: s.family, Items: []json.RawMessage{}}); werr != nil {
		return failedTurn("%v", werr), true
	}
	return s.refused(turn, err), true
}

// admitted asks the daemon whether another model call can go ahead. A session being
// interrupted isn't told no: it is stopping anyway, and says so itself.
func (s *Session) admitted(ctx context.Context) error {
	if s.cfg.Nest == nil {
		return nil
	}
	err := s.cfg.Nest.Admit(ctx)
	if ctx.Err() != nil {
		return nil
	}
	s.unchecked = err != nil
	return err
}

// stillAdmitted goes before each attempt at a model call, and asks again if a call has
// ended since the last answer. One step can be a compaction and then the call itself,
// and either can be tried again, and each of those has already spent something that
// a limit should hear of. Most calls have nothing to ask about.
func (s *Session) stillAdmitted(ctx context.Context) error {
	if !s.unchecked {
		return nil
	}
	return s.admitted(ctx)
}

// refused ends a turn on the daemon's no, and says which limit that was.
func (s *Session) refused(turn event.TurnID, err error) ending {
	var limit *LimitError
	if errors.As(err, &limit) {
		code := NoticeTreeLimit
		if limit.Limit == LimitBudget {
			code = NoticeBudget
		}
		note := event.Notice{Level: "error", Code: code, Text: err.Error(), Breaker: limit.Breaker}
		if _, werr := s.add(turn, event.ItemID("note:"+randomID()), note); werr != nil {
			return failedTurn("%v", werr)
		}
	}
	return failedTurn("%v", err)
}

// ForkPoint says how much of a log a child forked from a call starts with: all of
// it up to the response that made the call. That response is unfinished, and what
// follows it is the parent's turn going on, none of which the child should take for
// its own.
func ForkPoint(entries []event.Entry, call event.ToolCallID) int {
	at := len(entries)
	for i, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok && c.ToolCallID == call {
			at = i
			break
		}
	}
	for i := at - 1; i >= 0; i-- {
		if _, ok := entries[i].Item.Body.(event.ModelOutput); ok {
			if first := slotOf(entries, entries[i].Item.ID); first < at {
				return first
			}
		}
	}
	return at
}

// CloseForkedTurn is what ends the parent's turn in a forked child's copy, or the
// child would take it for a turn of its own that a crash had left open, and carry on
// with it. A turn that wasn't open needs nothing.
func CloseForkedTurn(kept []event.Entry) (event.Item, bool) {
	t := openTurn(kept)
	if t == nil {
		return event.Item{}, false
	}
	return closeForked(t), true
}

// ForkCut is ForkPoint and CloseForkedTurn of a log taken an entry at a time, for a
// parent whose log is too long to hold. Add takes its entries in order until it says
// it has what it needs. A response's first entry is taken to be a response, as the
// loop writes them.
type ForkCut struct {
	call  event.ToolCallID
	found bool
	n     uint64       // the entries taken
	turn  *startedTurn // openTurn of the entries taken
	// slots are each response's first entry and the turn open before it, and last
	// the latest response before the call.
	slots   map[event.ItemID]forkSlot
	last    event.ItemID
	hasLast bool
}

type forkSlot struct {
	at   uint64
	turn *startedTurn
}

// NewForkCut cuts a fork for call.
func NewForkCut(call event.ToolCallID) *ForkCut {
	return &ForkCut{call: call, slots: map[event.ItemID]forkSlot{}}
}

// Add takes the next entry, and says whether the cut is settled: nothing after the
// call changes it.
func (c *ForkCut) Add(e event.Entry) bool {
	if c.found {
		return true
	}
	switch b := e.Item.Body.(type) {
	case event.ToolCall:
		if b.ToolCallID == c.call {
			c.found = true
			return true
		}
	case event.ModelOutput:
		if _, ok := c.slots[e.Item.ID]; !ok {
			c.slots[e.Item.ID] = forkSlot{at: c.n, turn: c.turn}
		}
		c.last, c.hasLast = e.Item.ID, true
	case event.Notice:
		switch b.Code {
		case NoticeTurnStarted:
			c.turn = &startedTurn{id: e.TurnID, seq: e.Seq}
		case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
			c.turn = nil
		}
	}
	c.n++
	return false
}

// Through is how many entries the fork keeps: ForkPoint of the log.
func (c *ForkCut) Through() uint64 {
	if c.hasLast {
		return c.slots[c.last].at
	}
	return c.n
}

// Close is CloseForkedTurn of the entries the fork keeps.
func (c *ForkCut) Close() (event.Item, bool) {
	t := c.turn
	if c.hasLast {
		t = c.slots[c.last].turn
	}
	if t == nil {
		return event.Item{}, false
	}
	return closeForked(t), true
}

func closeForked(t *startedTurn) event.Item {
	return event.Item{ID: forkedTurnItem, TurnID: t.id, Body: event.Notice{Level: "info", Code: NoticeTurnCompleted, Text: "the rest of this turn is the parent's"}}
}

// forkedTurnItem closes the parent's turn in a forked child's copy.
const forkedTurnItem = "forked:turn"

// ForkedTask is how a forked child gets its task. Everything before it looks like
// its own conversation, and a model will carry on with whatever was last asked
// unless it is told that isn't its job.
func ForkedTask(task string) string {
	return "The conversation above belongs to your parent session and is background only. " +
		"Don't carry on with anything asked there. You are a child session, and this is your whole assignment:\n\n" + task
}

// Outcome reads how a child's first task ended from its log. why is what stopped its
// run, if that wasn't the log's to say.
//
// A turn that ended without an answer isn't completed, though the turn was: an answer
// cut off or refused, or a last response with nothing in it, so that the last words
// are what it said before its tools ran. The summary keeps what text there is, and
// says what stopped it.
func Outcome(entries []event.Entry, why error) event.Result {
	var o Outcomes
	for _, e := range entries {
		o.Add(e)
	}
	return o.Result(why)
}

// Outcomes is Outcome an entry at a time, for someone following a log who wants the
// answer at its end without reading it again. Its zero value has seen nothing. It
// keeps the latest text and flags, never the conversation, and its fields are
// exported only so that it can be kept on disk.
type Outcomes struct {
	Summary string             `json:"summary,omitempty"`
	Status  event.ResultStatus `json:"status,omitempty"` // "" is failed
	Over    bool               `json:"over,omitempty"`
	Gone    bool               `json:"gone,omitempty"`
	Stopped string             `json:"stopped,omitempty"`
	Empty   bool               `json:"empty,omitempty"`
	Final   bool               `json:"final,omitempty"`
	Cut     string             `json:"cut,omitempty"` // background commands the child ended unfinished
	Ended   bool               `json:"ended,omitempty"`
	// Forked says the latest entry was a fork notice, so the next may be the parent's
	// turn closed in the copy, which isn't the child's own: see ownEntries.
	Forked bool `json:"forked,omitempty"`
}

// Add takes the next entry.
func (o *Outcomes) Add(e event.Entry) {
	if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeForked {
		// A fork's log starts with its parent's, and none of that says how the child did.
		*o = Outcomes{Forked: true}
		return
	}
	if o.Forked {
		o.Forked = false
		if e.Item.ID == forkedTurnItem {
			return // the parent's turn, closed in the copy
		}
	}
	switch b := e.Item.Body.(type) {
	case event.AssistantMessage:
		if text := partsText(b.Content); text != "" {
			o.Summary = text
			o.Final = b.Phase != event.PhaseCommentary
		}
	case event.Notice:
		switch b.Code {
		case NoticeCancelled:
			o.Ended = true
		case NoticeResumed:
			o.Ended = false
		case NoticeTreeLimit, NoticeBudget:
			o.Over = true
		case NoticeTurnStarted:
			o.Stopped, o.Empty, o.Final = "", false, false
		case NoticeTurnCompleted:
			o.Status = event.ResultCompleted
		case NoticeTurnInterrupted:
			o.Status = event.ResultInterrupted
		case NoticeInterrupt:
			// A stop between turns, while the child waited on its commands, ended
			// them and the child: it was interrupted, though no turn was.
			o.Status = event.ResultInterrupted
		case NoticeTurnFailed:
			o.Status = event.ResultFailed
			if !o.Gone {
				o.Summary = b.Text
			}
		case NoticeStopped:
			o.Stopped = b.Text
		case NoticeCommandsEnded:
			o.Cut = b.Text
		case NoticeEmptyAnswer:
			o.Empty = true
		case NoticeGatewayGone:
			o.Summary, o.Gone = b.Text, true
		case NoticeCannotRun, NoticeSandbox:
			o.Summary = b.Text
		}
	}
}

// Result is what Outcome says of the log so far.
func (o *Outcomes) Result(why error) event.Result {
	res := event.Result{Status: event.ResultFailed}
	if why != nil {
		res.Summary = why.Error()
		return res
	}
	res.Summary = o.Summary
	if o.Status != "" {
		res.Status = o.Status
	}
	switch {
	case o.Ended:
		res.Status = event.ResultCancelled
	case o.Over:
		res.Status = event.ResultOverBudget
	case res.Status != event.ResultCompleted:
	case o.Stopped != "":
		res.Status = event.ResultCutOff
		if refusedText(o.Stopped) {
			res.Status = event.ResultRefused
		}
		res.Summary = withNote(o.Final, res.Summary, o.Stopped)
	case o.Empty:
		res.Status = event.ResultNoAnswer
		if res.Summary != "" && !o.Final {
			res.Summary += "\n\n[this is what the child said before its last tool calls: its response after them was empty, so it gave no final answer]"
		} else {
			res.Summary = withNote(o.Final, res.Summary, "the child's last response was empty")
		}
	}
	if o.Cut != "" {
		res.Summary = withNote(true, res.Summary, o.Cut)
	}
	return res
}

// withNote is the text of the response that stopped, if it had any, with why.
func withNote(final bool, text, why string) string {
	if !final || text == "" {
		return why
	}
	return text + "\n\n[" + why + "]"
}

func partsText(parts []event.Part) string {
	text := ""
	for _, p := range parts {
		if p.Type == event.PartText {
			text += p.Text
		}
	}
	return text
}

// spawnTool starts a child and answers with what became of it. Its name, description
// and schema are in every frozen prefix, so they are never changed lightly.
type spawnTool struct{ s *Session }

func (spawnTool) Name() string { return "spawn" }

func (spawnTool) Render(string) tools.ToolSpec {
	return tools.ToolSpec{Name: "spawn", Description: spawnDescription, InputSchema: json.RawMessage(spawnSchema)}
}

func (spawnTool) Classify(json.RawMessage) tools.Effect { return tools.External }

type spawnInput struct {
	Task       string `json:"task"`
	Model      string `json:"model"`
	Fork       bool   `json:"fork"`
	Worktree   bool   `json:"worktree"`
	Background bool   `json:"background"`
	Wake       string `json:"wake"`
	// Browser is not in the schema, whose bytes are in every frozen prefix. A model
	// is told of it where it learns about browsers, and a call that sets it gets a
	// child the daemon confines.
	Browser bool `json:"browser"`
}

// wake is what the input asks a child to wake this session with.
func (in spawnInput) wake() (string, error) {
	switch {
	case !in.Background && in.Wake != "":
		return "", errors.New("wake is for a background child: set background too")
	case !in.Background:
		return "", nil
	case in.Wake == "":
		return event.WakeOnResult, nil
	case !inbox.ValidWake(in.Wake):
		return "", fmt.Errorf("no wake %q: on_result, on_event or silent", in.Wake)
	}
	return in.Wake, nil
}

// ChosenModel is the model a spawn call named. Models fill in "inherit" to mean no
// choice of their own, and it names none.
func ChosenModel(name string) string {
	if strings.EqualFold(name, "inherit") {
		return ""
	}
	return name
}

func (t spawnTool) Run(ctx context.Context, call tools.Call, env tools.Env) (tools.Result, error) {
	var in spawnInput
	err := json.Unmarshal(call.Input, &in)
	info := tools.CallInfo{Kind: event.ToolKindOther, Title: "spawn: " + event.Excerpt(in.Task, 60)}
	return tools.Report(call, env, info, func() (tools.Result, error) {
		switch {
		case err != nil:
			return spawnFailed(fmt.Sprintf("bad arguments: %v", err))
		case in.Task == "":
			return spawnFailed("task is empty")
		case t.s.cfg.Nest == nil:
			return spawnFailed("spawn is not available here: nothing is running this session that can start a child")
		}
		in.Model = ChosenModel(in.Model)
		wake, werr := in.wake()
		if werr != nil {
			return spawnFailed(werr.Error())
		}
		model := in.Model
		// A fork takes its parent's context with it, so it stays on its parent's model
		// unless asked: another may not fit that context, or be able to read it.
		if model == "" && !in.Fork {
			model = t.s.cfg.SubagentModel
		}
		var route *routing.Decision
		if model == "" {
			model = t.s.model
			route = t.s.route(in, env.Turn)
		}
		if route != nil {
			model = route.To
		}
		res, err := t.s.cfg.Nest.Spawn(ctx, Spawn{Call: call.ID, Task: in.Task, Model: model, Fork: in.Fork, Worktree: in.Worktree, Wake: wake, Browser: in.Browser, Route: route})
		return t.s.heardFrom(ctx, call.ID, res, err, env)
	})
}

// route asks whether a child that would run on this session's own model goes to
// another, by a route with an eval receipt. Only a fresh child is asked about: a fork
// carries this session's context and cache, a browser child is confined in ways its
// receipt didn't measure, and a person's or a call's choice of model stands. A route
// that was refused is said on this log, and the child stays on this model.
func (s *Session) route(in spawnInput, turn event.TurnID) *routing.Decision {
	if s.cfg.Route == nil || in.Fork || in.Browser || in.Model != "" || s.cfg.SubagentModel != "" {
		return nil
	}
	d, ok, refused := s.cfg.Route(routing.SegmentChild, s.model)
	for _, err := range refused {
		_, _ = s.notify(turn, "warn", NoticeRouteRefused, err.Error()+"; the child stays on "+s.model)
	}
	if !ok || d.To == "" || d.To == s.model {
		return nil
	}
	return &d
}

// heardFrom turns what a wait on a child came back with into a result. A provider
// won't take a response with its call left open, so a parent can only hear a question
// by this call ending: the question goes in behind it, and the reply is the next call
// to wait for the child. A stale signal is a question that has gone in already.
func (s *Session) heardFrom(ctx context.Context, call event.ToolCallID, res event.Result, err error, env tools.Env) (tools.Result, error) {
	for {
		switch {
		case ctx.Err() != nil:
			return spawnTool{s}.abandon(call)
		case err != nil:
			return spawnFailed(err.Error())
		case res.Status == event.ResultStatus(event.ChildRunning):
			return s.startedOutput(res)
		case res.Status != ResultAsked:
			return spawnOutput(res)
		}
		entries, rerr := s.cfg.Log.Read(s.logCtx, 0, 0)
		if rerr != nil {
			return spawnFailed(rerr.Error())
		}
		asks := slices.DeleteFunc(inbox.Pending(entries), func(m inbox.Message) bool {
			return m.From != string(res.SessionID) || inbox.Type(m.Type) != inbox.Ask
		})
		if len(asks) > 0 {
			if err := deliverNow(asks, env); err != nil {
				return spawnFailed(err.Error())
			}
			return askedOutput(res)
		}
		res, err = s.cfg.Nest.Await(ctx, call)
		if res.Status == "" && err == nil && ctx.Err() == nil {
			return spawnFailed("the child has ended: its result is on its way to your inbox")
		}
	}
}

// askedOutput is a child that is waiting on this session, as the model reads it.
func askedOutput(res event.Result) (tools.Result, error) {
	out, err := json.Marshal(struct {
		Session event.SessionID    `json:"session"`
		Status  event.ResultStatus `json:"status"`
		Summary string             `json:"summary"`
	}{res.SessionID, res.Status, "It has not finished. It is stopped until you reply to the question that follows, and sending that reply waits for this child as this call did."})
	return tools.Result{Output: out}, err
}

// startedOutput is a background child, as the model reads it. Nothing in the frozen
// prefix says all this, so this is where a model learns it.
func (s *Session) startedOutput(res event.Result) (tools.Result, error) {
	summary := "It runs by itself, and your turn goes on. What it asks and how it ends come as messages, which wait for your turn to end. message reaches it by this ID while it runs, and message with type stop stops it and what it is running, if its work is no longer wanted."
	if s.cfg.Meta.Parent != nil {
		summary += " You are a child yourself, so once your turn ends it carries on without you, and you won't hear how it ends."
	}
	out, err := json.Marshal(struct {
		Session event.SessionID    `json:"session"`
		Status  event.ResultStatus `json:"status"`
		Summary string             `json:"summary"`
	}{res.SessionID, res.Status, summary})
	return tools.Result{Output: out}, err
}

// abandon is a call that nobody is waiting for. A turn that was stopped takes its
// child with it, or a stopped parent would leave work running that nobody can see.
// A run that is ending isn't that: the daemon going stops everything anyway, and a
// parent that failed leaves its child to the daemon to detach.
func (t spawnTool) abandon(call event.ToolCallID) (tools.Result, error) {
	s := t.s
	if s.stopping() {
		return spawnFailed("the daemon stopped before its child finished: the child carries on from its log, and how it ends comes as a message")
	}
	if s.failure() == nil {
		if err := s.cfg.Nest.Abandon(s.logCtx, call); err != nil {
			return spawnFailed("the turn was interrupted, and its child could not be cancelled: " + err.Error())
		}
	}
	return spawnFailed("interrupted: the turn stopped before its child finished")
}

func spawnFailed(why string) (tools.Result, error) {
	out, err := json.Marshal(struct {
		Error string `json:"error"`
	}{why})
	return tools.Result{Output: out, IsError: true}, err
}

// Summary is as much of a child's answer as goes to its parent's model.
func Summary(res event.Result) string {
	if len(res.Summary) > maxResultBytes {
		return strings.ToValidUTF8(res.Summary[:maxResultBytes], "") + "\n[cut here: session " + string(res.SessionID) + " has the rest]"
	}
	return res.Summary
}

// spawnOutput is a result as the model reads it.
func spawnOutput(res event.Result) (tools.Result, error) {
	out, err := json.Marshal(struct {
		Session   event.SessionID    `json:"session"`
		Status    event.ResultStatus `json:"status"`
		Summary   string             `json:"summary"`
		Artifacts []string           `json:"artifacts,omitempty"`
	}{res.SessionID, res.Status, Summary(res), res.Artifacts})
	return tools.Result{Output: out, IsError: res.Status != event.ResultCompleted}, err
}
