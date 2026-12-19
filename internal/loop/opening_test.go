package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// randomLog is a log of what opening reads, in nearly any order, which is more than a
// real log would do and so a stricter test. What it keeps to is that a call that has
// ended is never started again.
func randomLog(r *rand.Rand, n int) []event.Entry {
	notices := []string{NoticeCancelled, NoticeResumed, NoticeForked, NoticeTurnStarted, NoticeTurnCompleted,
		NoticeTurnInterrupted, NoticeTurnFailed, NoticeCompactionRequested, NoticeCompactionSkipped,
		NoticeCompactionFailed, NoticeSkills, NoticeMemory, NoticeReverted, NoticeOutcomeUnknown}
	statuses := []event.ToolStatus{event.ToolPending, event.ToolInProgress, event.ToolCompleted, event.ToolFailed, event.ToolCancelled, ""}
	states := []event.TaskState{event.TaskRunning, event.TaskCompleted, event.TaskLost}
	blocks := []string{environmentItem, instructionsItem, mcpItem, skillsItem, memoryItem, revertItem, "context:other:"}
	var out []event.Entry
	closed := map[event.ToolCallID]bool{}
	for seq := uint64(1); seq <= uint64(n); seq++ {
		turn := event.TurnID(fmt.Sprintf("t%d", r.IntN(3)))
		if r.IntN(3) == 0 {
			turn = ""
		}
		var item event.Item
		switch r.IntN(8) {
		case 0, 1:
			code := notices[r.IntN(len(notices))]
			item = event.Item{ID: event.ItemID(fmt.Sprintf("note:%d", seq)), Body: event.Notice{Level: "info", Code: code, Text: fmt.Sprint("text ", seq)}}
		case 2, 3:
			id := event.ToolCallID(fmt.Sprintf("c%d", r.IntN(6)))
			if r.IntN(4) == 0 {
				id = tools.TaskCall(event.TaskID(fmt.Sprintf("task_c%d", r.IntN(6))))
			}
			// A call that has ended doesn't start again: a log names each call once.
			if closed[id] {
				id = event.ToolCallID(fmt.Sprintf("c%d", 100+seq))
			}
			c := event.ToolCall{ToolCallID: id, Tool: "bash", Status: statuses[r.IntN(len(statuses))], RawInput: json.RawMessage(fmt.Sprintf(`{"n":%d}`, seq))}
			closed[id] = !open(c.Status)
			if r.IntN(2) == 0 {
				c.Process = &event.ProcessRef{PGID: int(seq)}
			}
			item = event.Item{ID: tools.CallItemID(id), Body: c}
		case 4:
			id := event.TaskID(fmt.Sprintf("task_c%d", r.IntN(6)))
			item = event.Item{ID: tools.TaskItemID(id), Body: event.Task{TaskID: id, State: states[r.IntN(len(states))]}}
		case 5:
			id := event.ApprovalID(fmt.Sprintf("a%d", r.IntN(4)))
			if r.IntN(2) == 0 {
				item = event.Item{ID: event.ItemID("req:" + id), Body: event.ApprovalRequest{ApprovalID: id, ToolCallID: event.ToolCallID(fmt.Sprintf("c%d", r.IntN(6)))}}
			} else {
				item = event.Item{ID: event.ItemID("dec:" + id), Body: event.ApprovalDecision{ApprovalID: id}}
			}
		case 6:
			prefix := blocks[r.IntN(len(blocks))]
			var content []event.Part
			if r.IntN(4) != 0 {
				content = []event.Part{{Type: event.PartText, Text: fmt.Sprint("block ", seq)}}
			}
			item = event.Item{ID: event.ItemID(fmt.Sprint(prefix, seq)), Body: event.UserMessage{Content: content, Source: event.SourceSystem}}
		case 7:
			item = event.Item{ID: event.ItemID(fmt.Sprint("cmp:", seq)), Body: event.Compaction{Summary: "s", Summarises: event.SeqRange{From: 1, To: seq - 1}}}
		}
		out = append(out, event.Entry{Seq: seq, TurnID: turn, Item: item})
	}
	return out
}

// sliceLog is a log a test has whole.
type sliceLog []event.Entry

func (l sliceLog) Read(_ context.Context, from uint64, limit int) ([]event.Entry, error) {
	from = max(from, 1)
	if from > uint64(len(l)) {
		return nil, nil
	}
	out := l[from-1:]
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return slices.Clone(out), nil
}

func (sliceLog) Append(context.Context, uint64, event.Item) (event.Entry, error) {
	panic("read only")
}

// wholeLogCalls is what recover used to find in the whole log: the open calls, in
// the order first seen, with what a fork copied stripped of its process.
func wholeLogCalls(entries []event.Entry) (calls []openCall, procs map[event.TaskID]*event.ProcessRef, tasks []openTask) {
	forked := -1
	for i, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeForked {
			forked = i
		}
	}
	latest := map[event.ToolCallID]openCall{}
	var order []event.ToolCallID
	taskLatest := map[event.TaskID]openTask{}
	var taskOrder []event.TaskID
	for i, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.ToolCall:
			if _, seen := latest[b.ToolCallID]; !seen {
				order = append(order, b.ToolCallID)
			}
			if i < forked {
				b.Process = nil
			}
			latest[b.ToolCallID] = openCall{call: b, turn: e.TurnID}
		case event.Task:
			if _, seen := taskLatest[b.TaskID]; !seen {
				taskOrder = append(taskOrder, b.TaskID)
			}
			taskLatest[b.TaskID] = openTask{task: b, turn: e.TurnID, forked: i < forked}
		}
	}
	for _, id := range order {
		if c := latest[id]; open(c.call.Status) {
			calls = append(calls, c)
		}
	}
	procs = map[event.TaskID]*event.ProcessRef{}
	for _, id := range taskOrder {
		tasks = append(tasks, taskLatest[id])
		procs[id] = latest[tools.TaskCall(id)].call.Process
	}
	return calls, procs, tasks
}

func TestOpeningSaysWhatTheWholeLogSays(t *testing.T) {
	t.Parallel()
	for i := range 400 {
		r := rand.New(rand.NewPCG(uint64(i), 9))
		entries := randomLog(r, 1+r.IntN(600))
		o := newOpening()
		// In pieces, as a run catches up after writing.
		cut := r.IntN(len(entries) + 1)
		if err := o.catchUp(context.Background(), sliceLog(entries[:cut])); err != nil {
			t.Fatal(err)
		}
		if err := o.catchUp(context.Background(), sliceLog(entries)); err != nil {
			t.Fatal(err)
		}
		check := func(what string, got, want any) {
			t.Helper()
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("log %d, %s: got %+v, want %+v", i, what, got, want)
			}
		}
		check("last", o.last, lastSeq(entries))
		check("ended", o.over, ended(entries))
		check("open turn", o.turn, openTurn(entries))
		check("compaction wanted", o.compact, CompactionWanted(entries))
		check("unanswered", o.unanswered, Unanswered(entries))
		for _, p := range refreshed {
			check("block "+p, o.blocks[p], prior(entries, p))
		}
		check("skills notice", o.skills, lastNotice(entries, NoticeSkills))
		check("memory notice", o.memory, lastNotice(entries, NoticeMemory))
		var reverts []event.Entry
		for _, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == NoticeReverted {
				reverts = append(reverts, e)
			}
			if strings.HasPrefix(string(e.Item.ID), revertItem) {
				reverts = nil
			}
		}
		check("reverts", o.reverts, reverts)

		calls, procs, tasks := wholeLogCalls(entries)
		got := o.openCalls()
		for j := range got {
			got[j].first = 0
		}
		if len(calls) == 0 {
			calls = []openCall{}
		}
		check("open calls", got, calls)
		var gotTasks []openTask
		for _, id := range o.taskOrder {
			gotTasks = append(gotTasks, o.tasks[id])
			check("process of "+string(id), o.taskProcess(id), procs[id])
		}
		check("tasks", gotTasks, tasks)
	}
}

// lastNotice is the text of the latest notice with this code.
func lastNotice(entries []event.Entry, code string) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if n, ok := entries[i].Item.Body.(event.Notice); ok && n.Code == code {
			return n.Text
		}
	}
	return ""
}

func items(entries []event.Entry) []event.Item {
	out := make([]event.Item, len(entries))
	for i, e := range entries {
		out[i] = e.Item
	}
	return out
}

// A fork copies its source's log, so a put back the source's model wasn't told of yet
// is still to tell in the fork, and one it was told of is in the fork's history.
func TestAForkCarriesThePutBack(t *testing.T) {
	t.Parallel()
	notice := func(seq uint64, code string) event.Entry {
		return event.Entry{Seq: seq, Item: event.Item{ID: event.ItemID(fmt.Sprint("n", seq)), Body: event.Notice{Code: code, Text: "You put back 1 file: a.txt."}}}
	}
	told := event.Entry{Seq: 2, Item: event.Item{ID: revertItem + "2", Body: event.UserMessage{Source: event.SourceSystem, Content: []event.Part{{Type: event.PartText, Text: "told"}}}}}

	o := newOpening()
	for _, e := range []event.Entry{notice(1, NoticeReverted), notice(2, NoticeForked)} {
		o.add(e)
	}
	if len(o.reverts) != 1 {
		t.Errorf("untold, the fork has %d to tell", len(o.reverts))
	}

	o = newOpening()
	for _, e := range []event.Entry{notice(1, NoticeReverted), told, notice(3, NoticeForked)} {
		o.add(e)
	}
	if len(o.reverts) != 0 || o.blocks[revertItem] != "told" {
		t.Errorf("told, the fork has %d to tell and holds %q", len(o.reverts), o.blocks[revertItem])
	}
}
