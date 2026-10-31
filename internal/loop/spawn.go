package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// maxResultBytes is how much of a child's answer goes to its parent's model. All of
// it stays on the child's log.
const maxResultBytes = 32 << 10

// Spawn is what a session asks of a child.
type Spawn struct {
	Call     event.ToolCallID // the call asking, which the child is linked to
	Task     string
	Model    string // config's subagent model, or the session's own, if empty
	Fork     bool   // start from the parent's context, not from nothing
	Worktree bool   // work in its own git worktree, or not at all
}

// Nest is the daemon's side of a session's tree. It is an interface because the
// daemon imports this package, and because limits on a tree are nothing one
// session can check by itself.
type Nest interface {
	// Spawn starts a child and waits for its result, until ctx ends. A child that
	// never got going is an error, and a child that did is a Result, however it went.
	Spawn(ctx context.Context, req Spawn) (event.Result, error)
	// Abandon cancels the child of a call nobody is waiting for any more, and all
	// that is below it. It doesn't wait for them.
	Abandon(ctx context.Context, call event.ToolCallID) error
	// Admit says whether the session may make another model call.
	Admit(ctx context.Context) error
}

// LimitError is a limit refusing something, as opposed to something breaking. The
// log is kept: nothing but what was asked for has stopped.
type LimitError struct {
	Limit string // which one
	Text  string
}

func (e *LimitError) Error() string { return e.Text }

// Spend is what a usage item counts for against a tree's budget. A cached read
// counts as a tenth, which is about what it costs: a long session mostly rereads
// what's cached, and that is not what a budget is there to stop.
func Spend(u event.Usage) int64 {
	if u.Scope != "model_call" {
		return 0
	}
	var total int64
	for _, m := range u.Models {
		total += count(m.InputTokens) + count(m.OutputTokens) + count(m.CacheWriteTokens) + count(m.CacheReadTokens)/10
	}
	return total
}

func count(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// overLimit stops a turn the daemon won't let make another call. Like every other
// way out before a model is asked, it fills a slot, or the input would look unseen
// and the next turn would stop here too.
func (s *Session) overLimit(ctx context.Context, turn event.TurnID, n int) (ending, bool) {
	if s.cfg.Nest == nil {
		return ending{}, false
	}
	err := s.cfg.Nest.Admit(ctx)
	if err == nil || ctx.Err() != nil {
		return ending{}, false
	}
	if _, werr := s.add(turn, event.ItemID(fmt.Sprintf("out:%s:%d", turn, n)), event.ModelOutput{Family: s.family, Items: []json.RawMessage{}}); werr != nil {
		return failedTurn("%v", werr), true
	}
	var limit *LimitError
	if errors.As(err, &limit) {
		if _, werr := s.notify(turn, "error", NoticeTreeLimit, err.Error()); werr != nil {
			return failedTurn("%v", werr), true
		}
	}
	return failedTurn("%v", err), true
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
	return event.Item{ID: "forked:turn", TurnID: t.id, Body: event.Notice{Level: "info", Code: NoticeTurnCompleted, Text: "the rest of this turn is the parent's"}}, true
}

// ForkedTask is how a forked child gets its task. Everything before it looks like
// its own conversation, and a model will carry on with whatever was last asked
// unless it is told that isn't its job.
func ForkedTask(task string) string {
	return "The conversation above belongs to your parent session and is background only. " +
		"Don't carry on with anything asked there. You are a child session, and this is your whole assignment:\n\n" + task
}

// Outcome reads how a child's first task ended from its log. why is what stopped its
// run, if that wasn't the log's to say.
func Outcome(entries []event.Entry, why error) event.Result {
	res := event.Result{Status: event.ResultFailed}
	if why != nil {
		res.Summary = why.Error()
		return res
	}
	over := false
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.AssistantMessage:
			if text := partsText(b.Content); text != "" {
				res.Summary = text
			}
		case event.Notice:
			switch b.Code {
			case NoticeTreeLimit:
				over = true
			case NoticeTurnCompleted:
				res.Status = event.ResultCompleted
			case NoticeTurnInterrupted:
				res.Status = event.ResultInterrupted
			case NoticeTurnFailed:
				res.Status, res.Summary = event.ResultFailed, b.Text
			case NoticeStopped:
				res.Summary = b.Text
			case NoticeCannotRun, NoticeSandbox:
				res.Summary = b.Text
			}
		}
	}
	switch {
	case ended(entries):
		res.Status = event.ResultCancelled
	case over:
		res.Status = event.ResultOverBudget
	}
	return res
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
	Task     string `json:"task"`
	Model    string `json:"model"`
	Fork     bool   `json:"fork"`
	Worktree bool   `json:"worktree"`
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
		model := in.Model
		// A fork takes its parent's context with it, so it stays on its parent's model
		// unless asked: another may not fit that context, or be able to read it.
		if model == "" && !in.Fork {
			model = t.s.cfg.SubagentModel
		}
		if model == "" {
			model = t.s.model
		}
		res, err := t.s.cfg.Nest.Spawn(ctx, Spawn{Call: call.ID, Task: in.Task, Model: model, Fork: in.Fork, Worktree: in.Worktree})
		if ctx.Err() != nil {
			return t.abandon(call.ID)
		}
		if err != nil {
			return spawnFailed(err.Error())
		}
		return spawnOutput(res)
	})
}

// abandon is a call that nobody is waiting for. A turn that was stopped takes its
// child with it, or a stopped parent would leave work running that nobody can see.
// A run that is ending isn't that: the daemon going stops everything anyway, and a
// parent that failed leaves its child to the daemon to detach.
func (t spawnTool) abandon(call event.ToolCallID) (tools.Result, error) {
	s := t.s
	if s.failure() == nil && !s.stopping() {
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

// spawnOutput is a result as the model reads it.
func spawnOutput(res event.Result) (tools.Result, error) {
	summary := res.Summary
	if len(summary) > maxResultBytes {
		summary = strings.ToValidUTF8(summary[:maxResultBytes], "") + "\n[cut here: session " + string(res.SessionID) + " has the rest]"
	}
	out, err := json.Marshal(struct {
		Session   event.SessionID `json:"session"`
		Status    string          `json:"status"`
		Summary   string          `json:"summary"`
		Artifacts []string        `json:"artifacts,omitempty"`
	}{res.SessionID, res.Status, summary, res.Artifacts})
	return tools.Result{Output: out, IsError: res.Status != event.ResultCompleted}, err
}
