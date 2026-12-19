package loop

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// errEnough stops a Stream that has read as far as it needs.
var errEnough = errors.New("loop: read enough")

// readPage is how many entries a reader that streams a log holds at once.
const readPage = 256

// Stream calls fn on each entry of a log with seq >= from, oldest first, a page at a
// time, so a reader that keeps only what it needs holds a page of the log and not
// all of it. It returns the seq to go on from.
func Stream(ctx context.Context, log project.Log, from uint64, fn func(event.Entry) error) (uint64, error) {
	for {
		page, err := log.Read(ctx, from, readPage)
		if err != nil || len(page) == 0 {
			return from, err
		}
		for _, e := range page {
			if err := fn(e); err != nil {
				return from, err
			}
			from = e.Seq + 1
		}
	}
}

// LastGatewayOf names the gateway a session last called, unless it has been told that
// gateway has gone. That's said once: after it, a person who sends another message has
// heard, and the session goes where omni is set to go now. It reads the log a page at
// a time.
func LastGatewayOf(ctx context.Context, log project.Log) (string, error) {
	var name string
	_, err := Stream(ctx, log, 0, func(e event.Entry) error {
		switch b := e.Item.Body.(type) {
		case event.ModelCall:
			name = b.Gateway
		case event.Notice:
			if b.Code == NoticeGatewayGone {
				name = ""
			}
		}
		return nil
	})
	return name, err
}

// GrantsOf is the folder grants of a log, which is all of it that WithGrants reads.
func GrantsOf(ctx context.Context, log project.Log) ([]event.Entry, error) {
	var grants []event.Entry
	_, err := Stream(ctx, log, 0, func(e event.Entry) error {
		if _, ok := e.Item.Body.(event.FolderGrant); ok {
			grants = append(grants, e)
		}
		return nil
	})
	return grants, err
}

// opening is what starting a run needs to know of a log, read an entry at a time and
// kept up as it goes, so that a long log is never held. Each field says the same as
// the function over the whole log that it stands for. It is caught up again after
// the run writes, from where it got to.
type opening struct {
	next uint64            // the seq to read from
	also func(event.Entry) // if set, is shown each entry as well

	last   uint64               // lastSeq
	over   bool                 // ended
	prefix *event.ContextPrefix // the latest
	// answered says the latest prefix's model has answered since that prefix, and since
	// the latest fork's copy: the session's model is pinned then (see prepare).
	answered bool
	// switched is the model a person last chose since the latest fork, if any.
	switched string
	turn     *startedTurn // openTurn
	compact  bool         // CompactionWanted
	// compactEpoch is the epoch the latest request to compact was logged in.
	compactEpoch uint64

	// Unanswered, as it has it.
	unanswered []event.ApprovalRequest
	decided    map[event.ApprovalID]bool
	inTurn     map[event.ApprovalID]bool

	blocks   map[string]string // prior, by the prefixes refresh logs under
	skills   string            // lastNotice of NoticeSkills
	memory   string            // lastNotice of NoticeMemory
	// reverts are the NoticeReverted since the model was last told of any, oldest
	// first: two put backs between turns are two things it needs to know.
	reverts []event.Entry
	// documents are the document checks with findings since the model was last
	// told of any.
	documents []event.DocumentCheck

	// What recover closes. Only calls still open are kept, with the latest of each and
	// where it was first seen, which is where it was started: a call that has ended
	// isn't started again, as the log names each call once. A call's process is dropped
	// once a fork follows it, as what the fork copied is its source's to stop.
	calls     map[event.ToolCallID]openCall
	processes map[event.ToolCallID]*event.ProcessRef // the latest call's, for the tasks it started
	tasks     map[event.TaskID]openTask
	taskOrder []event.TaskID

	// The MCP servers recorded as running and not yet as stopped, in the order they
	// were first seen. A fork drops their processes for the same reason as a call's.
	servers map[event.ItemID]openServer
}

type openServer struct {
	id     event.ItemID
	server event.MCPServer
	first  uint64
}

type openCall struct {
	call  event.ToolCall
	turn  event.TurnID
	first uint64
}

type openTask struct {
	task   event.Task
	turn   event.TurnID
	forked bool // a fork followed its latest entry
}

// refreshed are the prefixes whose latest block refresh compares with.
var refreshed = []string{environmentItem, instructionsItem, mcpItem, skillsItem, memoryItem, revertItem}

func newOpening() *opening {
	return &opening{
		decided:   map[event.ApprovalID]bool{},
		inTurn:    map[event.ApprovalID]bool{},
		blocks:    map[string]string{},
		calls:     map[event.ToolCallID]openCall{},
		processes: map[event.ToolCallID]*event.ProcessRef{},
		tasks:     map[event.TaskID]openTask{},
		servers:   map[event.ItemID]openServer{},
	}
}

// catchUp reads what the log has added since the last time.
func (o *opening) catchUp(ctx context.Context, log project.Log) error {
	next, err := Stream(ctx, log, o.next, func(e event.Entry) error {
		o.add(e)
		return nil
	})
	o.next = next
	return err
}

func (o *opening) add(e event.Entry) {
	if o.also != nil {
		o.also(e)
	}
	o.last = e.Seq
	if _, answered := AnswerToCompaction(e); answered {
		o.compact = false
	}
	switch b := e.Item.Body.(type) {
	case event.ContextPrefix:
		o.prefix, o.answered = &b, false
	case event.ModelOutput:
		if len(b.Items) > 0 {
			o.answered = true
		}
	case event.DocumentCheck:
		o.documents = append(o.documents, b)
	case event.UserMessage:
		if strings.HasPrefix(string(e.Item.ID), documentsItem) {
			o.documents = nil
		}
		if strings.HasPrefix(string(e.Item.ID), revertItem) {
			o.reverts = nil
		}
		for _, p := range refreshed {
			if strings.HasPrefix(string(e.Item.ID), p) && len(b.Content) > 0 {
				o.blocks[p] = b.Content[0].Text
			}
		}
	case event.ApprovalRequest:
		if !o.decided[b.ApprovalID] {
			o.unanswered = append(o.unanswered, b)
			o.inTurn[b.ApprovalID] = e.TurnID != ""
		}
	case event.ApprovalDecision:
		o.decided[b.ApprovalID] = true
		o.unanswered = slices.DeleteFunc(o.unanswered, func(r event.ApprovalRequest) bool { return r.ApprovalID == b.ApprovalID })
	case event.ToolCall:
		if b.Process != nil {
			o.processes[b.ToolCallID] = b.Process
		} else {
			delete(o.processes, b.ToolCallID)
		}
		if !open(b.Status) {
			delete(o.calls, b.ToolCallID)
			break
		}
		first := e.Seq
		if c, ok := o.calls[b.ToolCallID]; ok {
			first = c.first
		}
		o.calls[b.ToolCallID] = openCall{call: b, turn: e.TurnID, first: first}
	case event.MCPServer:
		if b.State != event.ServerRunning {
			delete(o.servers, e.Item.ID)
			break
		}
		first := e.Seq
		if v, ok := o.servers[e.Item.ID]; ok {
			first = v.first
		}
		o.servers[e.Item.ID] = openServer{id: e.Item.ID, server: b, first: first}
	case event.Task:
		if _, seen := o.tasks[b.TaskID]; !seen {
			o.taskOrder = append(o.taskOrder, b.TaskID)
		}
		o.tasks[b.TaskID] = openTask{task: b, turn: e.TurnID}
	case event.Notice:
		o.notice(e, b)
	}
}

func (o *opening) notice(e event.Entry, n event.Notice) {
	o.switched = SwitchedBy(o.switched, n)
	switch n.Code {
	case NoticeCancelled:
		o.over = true
	case NoticeResumed:
		o.over = false
	case NoticeForked:
		o.over, o.compact, o.answered = false, false, false
		o.unanswered = nil // a fork isn't waiting on a question asked of its source
		for id, c := range o.calls {
			c.call.Process = nil
			o.calls[id] = c
		}
		clear(o.processes)
		for id, v := range o.servers {
			v.server.Process = nil
			o.servers[id] = v
		}
		for id, t := range o.tasks {
			t.forked = true
			o.tasks[id] = t
		}
	case NoticeCompactionRequested:
		o.compact, o.compactEpoch = true, e.Epoch
	case NoticeSkills:
		o.skills = n.Text
	case NoticeMemory:
		o.memory = n.Text
	case NoticeReverted:
		o.reverts = append(o.reverts, e)
	}
	if EndsTurn(n.Code) {
		o.unanswered = slices.DeleteFunc(o.unanswered, func(r event.ApprovalRequest) bool { return o.inTurn[r.ApprovalID] })
	}
	switch n.Code {
	case NoticeTurnStarted:
		o.turn = &startedTurn{id: e.TurnID, seq: e.Seq}
	case NoticeTurnCompleted, NoticeTurnInterrupted, NoticeTurnFailed:
		o.turn = nil
	}
}

// openCalls is the calls still open, in the order they were first seen.
func (o *opening) openCalls() []openCall {
	out := make([]openCall, 0, len(o.calls))
	for _, c := range o.calls {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b openCall) int {
		switch {
		case a.first < b.first:
			return -1
		case a.first > b.first:
			return 1
		}
		return 0
	})
	return out
}

// openServers is the MCP servers still recorded as running, in the order they were
// first seen.
func (o *opening) openServers() []openServer {
	out := make([]openServer, 0, len(o.servers))
	for _, v := range o.servers {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b openServer) int { return cmp.Compare(a.first, b.first) })
	return out
}

// taskProcess is what started a background command, if the log says.
func (o *opening) taskProcess(id event.TaskID) *event.ProcessRef {
	return o.processes[tools.TaskCall(id)]
}

// abandoned is abandoned for the log so far. Whether a turn ends in input is a
// question for the projection, which needs the log, so it is read whole only when
// the log stops inside a turn: then the run goes on into that turn, and a turn reads
// the whole log anyway.
func (o *opening) abandoned(ctx context.Context, log project.Log) (bool, error) {
	if o.turn == nil {
		return false, nil
	}
	entries, err := log.Read(ctx, 0, 0)
	if err != nil {
		return false, err
	}
	return abandoned(entries), nil
}
