package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// BenchmarkStepReads measures what one step of a turn asks of the log, on logs of
// growing length: whether input is unseen, the notice of waiting mail, whether the
// todo list is stale, the request, and the names of the response's calls. "whole"
// reads the whole log for each, as a step did; "folded" asks the session's view and
// projector, which read only the step's new entries.
//
// The log holds entries as JSON and decodes what each read returns, which is the
// cost a file log has once its pages are cached; building a file log this long
// would take minutes of fsyncs. A compaction every 50 turns keeps the request
// itself the size a real one is, so what grows is only the history behind it.
//
// The request is the conversation since the latest compaction, so a step costs more
// late in a cycle than early: run with -benchtime=50x, one cycle, for an average
// that compares across lengths, and -run=^$ to keep the tests out. "whole" takes
// seconds a step at these lengths, so -bench 'StepReads/.*/folded' runs the rest.
func BenchmarkStepReads(b *testing.B) {
	for _, turns := range []int{1000, 4000, 16000} {
		b.Run(fmt.Sprint(turns), func(b *testing.B) { benchmarkStepReads(b, turns) })
	}
}

func benchmarkStepReads(b *testing.B, turns int) {
	b.Setenv("HOME", b.TempDir())
	ctx := context.Background()
	log := &jsonLog{}
	prefix, err := project.Freeze(project.Spec{Family: provider.FamilyOpenAI, Model: "test", System: "You are a coding assistant.", Params: []byte(`{"max_tokens":1000}`)})
	if err != nil {
		b.Fatal(err)
	}
	log.add(b, prefix)
	output, _ := json.Marshal(map[string]string{"output": strings.Repeat("source line\n", 1500)})
	// turn adds a turn and says where its second step's request reads to: its
	// tool's result, before the slot of the response that answers it.
	turn := func(t int) (through uint64) {
		id := event.TurnID(fmt.Sprintf("turn_%d", t))
		call := fmt.Sprintf("call_%d", t)
		first, last := event.ItemID(fmt.Sprintf("out:%s:1", id)), event.ItemID(fmt.Sprintf("out:%s:2", id))
		for _, item := range []event.Item{
			{ID: event.ItemID(fmt.Sprintf("human_%d", t)), Body: event.UserMessage{Source: event.SourceHuman, Content: []event.Part{{Type: event.PartText, Text: "Inspect the code and explain the next change."}}}},
			{ID: event.ItemID(fmt.Sprintf("started_%d", t)), Body: event.Notice{Code: NoticeTurnStarted}},
			{ID: first, Body: event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{}}},
			{ID: event.ItemID(fmt.Sprintf("call_item_%d_1", t)), Body: event.ModelCall{Model: "test", ThreadID: project.MainThread, ThreadKind: event.ThreadMain}},
			{ID: first, Body: event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":"read","arguments":"{}"}`, call))}}},
			{ID: event.ItemID(fmt.Sprintf("usage_%d_1", t)), Body: event.Usage{Scope: ModelCallScope}},
			{ID: event.ItemID("tool:" + call), Body: event.ToolCall{ToolCallID: event.ToolCallID(call), Tool: "read", Status: event.ToolInProgress}},
			{ID: event.ItemID("tool:" + call), Body: event.ToolCall{ToolCallID: event.ToolCallID(call), Tool: "read", Status: event.ToolCompleted, RawOutput: output}},
			{ID: last, Body: event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{}}},
			{ID: last, Body: event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}`)}}},
			{ID: event.ItemID(fmt.Sprintf("done_%d", t)), Body: event.Notice{Code: NoticeTurnCompleted}},
		} {
			if item.ID == last && through == 0 {
				through = uint64(len(log.lines))
			}
			log.add(b, item)
		}
		if t%50 == 49 {
			log.add(b, event.Item{ID: event.ItemID(fmt.Sprintf("compaction_%d", t)), Body: event.Compaction{Summary: "What happened so far.", Summarises: event.SeqRange{From: 1, To: uint64(len(log.lines))}}})
		}
		return through
	}
	for t := range turns {
		turn(t)
	}
	report := func(b *testing.B) {
		b.ReportMetric(float64(log.bytes)/(1<<20), "log-MiB")
		b.ReportMetric(float64(len(log.lines)), "entries")
	}

	// asks is one step's questions; step adds the step's entries and asks them.
	type asks func(through uint64) error
	n := turns
	run := func(b *testing.B, ask asks) {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		for range b.N {
			b.StopTimer()
			through := turn(n)
			n++
			b.StartTimer()
			if err := ask(through); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/float64(b.N)/(1<<20), "alloc-MiB/step")
		report(b)
	}

	b.Run("whole", func(b *testing.B) {
		run(b, func(through uint64) error {
			for range 4 { // turn.go, dispatch.go, waiting.go and Build each read it all
				entries, err := log.Read(ctx, 0, 0)
				if err != nil {
					return err
				}
				_ = unseenInput(entries)
				_, _ = waitingNotice(entries, 0)
				_ = todoStale(entries)
				_, _ = project.CallNames(entries)
				_ = project.ShowsImages(entries)
			}
			_, err := project.Build(ctx, log, 0, project.Policy{Through: through})
			return err
		})
	})

	// The folded side starts from a view and projector that have read the log, as a
	// session's have by its second step.
	var v view
	var pr project.Projector
	if err := v.catchUp(ctx, log); err != nil {
		b.Fatal(err)
	}
	if _, err := pr.CallNames(ctx, log); err != nil {
		b.Fatal(err)
	}
	b.Run("folded", func(b *testing.B) {
		run(b, func(through uint64) error {
			if _, err := pr.Build(ctx, log, 0, project.Policy{Through: through}); err != nil {
				return err
			}
			if err := v.catchUp(ctx, log); err != nil {
				return err
			}
			_ = v.work.UnseenInput()
			_, _ = v.waiting(0)
			_ = v.todo.stale()
			if _, err := pr.CallNames(ctx, log); err != nil {
				return err
			}
			_, err := pr.ShowsImages(ctx, log)
			return err
		})
	})
}

// jsonLog keeps entries as the JSON a file log holds and decodes each read.
type jsonLog struct {
	lines [][]byte
	bytes int
}

func (l *jsonLog) add(b *testing.B, item event.Item) {
	data, err := json.Marshal(event.Entry{Seq: uint64(len(l.lines) + 1), Item: item})
	if err != nil {
		b.Fatal(err)
	}
	l.lines = append(l.lines, data)
	l.bytes += len(data) + 1
}

func (l *jsonLog) Read(_ context.Context, from uint64, limit int) ([]event.Entry, error) {
	from = max(from, 1)
	if from > uint64(len(l.lines)) {
		return nil, nil
	}
	lines := l.lines[from-1:]
	if limit > 0 && limit < len(lines) {
		lines = lines[:limit]
	}
	out := make([]event.Entry, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal(line, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (l *jsonLog) Append(_ context.Context, _ uint64, item event.Item) (event.Entry, error) {
	return event.Entry{Seq: uint64(len(l.lines) + 1), Item: item}, nil
}
