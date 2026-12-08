package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// BenchmarkRunEndChecks measures the three checks after a native run finishes.
func BenchmarkRunEndChecks(b *testing.B) {
	for _, turns := range []int{100, 1000} {
		b.Run(fmt.Sprint(turns), func(b *testing.B) { benchmarkRunEndChecks(b, turns) })
	}
}

func benchmarkRunEndChecks(b *testing.B, turns int) {
	b.Setenv("HOME", b.TempDir())
	ctx := context.Background()
	root := filepath.Join(b.TempDir(), "sessions")
	store := sessionlog.NewStore(root)
	id := event.SessionID("ses_bench")
	l, lease, err := store.Create(ctx, event.SessionMeta{ID: id, Kind: nativeKind})
	if err != nil {
		b.Fatal(err)
	}
	w, err := newWriter(ctx, id, l, lease, emptySummary())
	if err != nil {
		b.Fatal(err)
	}
	defer w.close()
	prefix, err := project.Freeze(project.Spec{Family: provider.FamilyOpenAI, Model: "test", System: "You are a coding assistant.", Params: []byte(`{}`)})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := w.Append(ctx, 0, prefix); err != nil {
		b.Fatal(err)
	}
	output, _ := json.Marshal(map[string]string{"output": strings.Repeat("source line\n", 1500)})
	for turn := range turns {
		response := event.ItemID(fmt.Sprintf("response_%d", turn))
		call := event.ToolCallID(fmt.Sprintf("call_%d", turn))
		bodies := []event.Body{
			humanSays("Inspect the code and explain the next change."),
			event.Notice{Code: loop.NoticeTurnStarted},
			event.ModelOutput{Family: provider.FamilyOpenAI},
			event.ToolCall{ToolCallID: call, Tool: "read", Status: event.ToolInProgress},
			event.ToolCall{ToolCallID: call, Tool: "read", Status: event.ToolCompleted, RawOutput: output},
			event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{json.RawMessage(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}`)}},
			event.Notice{Code: loop.NoticeTurnCompleted},
		}
		for i, body := range bodies {
			item := event.Item{ID: event.ItemID(fmt.Sprintf("item_%d_%d", turn, i)), Body: body}
			if i == 2 || i == 5 {
				item.ID = response
			}
			if _, err := w.Append(ctx, 0, item); err != nil {
				b.Fatal(err)
			}
		}
	}
	s := &Server{cfg: Config{Sessions: store, Native: newFakeNative()}, runs: ctx}
	live := &live{id: id, w: w}
	info, err := os.Stat(filepath.Join(root, string(id), "log", "000001.seg"))
	if err != nil {
		b.Fatal(err)
	}
	state := w.fold.work.State()
	warm := state.Work()
	runtime.GC()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	restored := state.Work()
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(warm)
	runtime.KeepAlive(restored)
	runtime.KeepAlive(state)
	report := func(b *testing.B) {
		b.ReportMetric(float64(info.Size())/(1<<20), "log-MiB")
		b.ReportMetric(float64(turns*7+1), "history-entries")
		b.ReportMetric(float64(len(state.Input.Slots)), "retained-IDs")
		if after.HeapAlloc > before.HeapAlloc {
			b.ReportMetric(float64(after.HeapAlloc-before.HeapAlloc), "work-state-B")
		}
	}
	b.Run("server", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			b.StopTimer()
			if _, err := w.Append(ctx, 0, event.Item{ID: "end", Body: event.Notice{Code: loop.NoticeTurnCompleted}}); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
			if s.hasWork(live) || s.canCarryOn(live) {
				b.Fatal("completed log has work")
			}
			s.unanswered(live, nil)
		}
		b.StopTimer()
		report(b)
	})
	b.Run("writer", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			checks, err := w.runChecks(ctx)
			if err != nil || checks.hasWork || checks.recovery || checks.compact {
				b.Fatalf("checks = %+v, %v", checks, err)
			}
			w.compactionWanted()
		}
		b.StopTimer()
		report(b)
	})
}
