package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/loop/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func wholeRunChecks(entries []event.Entry) runChecks {
	return runChecks{loop.HasWork(entries), loop.CompactionWanted(entries), loop.NeedsRecovery(entries)}
}

func runCheckPrefix(t *testing.T) event.Item {
	t.Helper()
	item, err := project.Freeze(project.Spec{Family: provider.FamilyOpenAI, Model: "test", System: "Help with code.", Params: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestRunChecksMatchWholeLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(t.TempDir(), "sessions"))
	for seed := range 24 {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			id := event.SessionID(fmt.Sprintf("ses_%d", seed))
			log, lease, err := store.Create(ctx, event.SessionMeta{ID: id, Kind: nativeKind})
			if err != nil {
				t.Fatal(err)
			}
			count := &readsFrom{Log: log}
			w, err := newWriter(ctx, id, count, lease, emptySummary())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { w.close() })
			var entries []event.Entry
			checkpoint := emptySummary()
			rng := rand.New(rand.NewPCG(uint64(seed), 19))
			for step := range 160 {
				item := generatedRunItem(rng, step)
				if step == 0 || step == 75 {
					item = runCheckPrefix(t)
				}
				e, err := w.Append(ctx, 0, item)
				if err != nil {
					t.Fatal(err)
				}
				entries = append(entries, e)
				count.lowest.Store(0)
				got, err := w.runChecks(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if want := wholeRunChecks(entries); got != want {
					t.Fatalf("step %d (%T): got %+v, want %+v", step, item.Body, got, want)
				}
				checkPeerAnswers(t, fmt.Sprintf("step %d", step), w.fold, entries)
				if got := count.lowest.Load(); got != 0 {
					t.Fatalf("step %d: checks read from %d", step, got)
				}
				count.lowest.Store(0)
				if again, err := w.runChecks(ctx); err != nil || again != got || w.compactionWanted() != got.compact {
					t.Fatalf("repeated checks = %+v, %v", again, err)
				}
				if count.lowest.Load() != 0 {
					t.Fatal("unchanged checks read the log")
				}
				if step%40 == 10 {
					// Persist a checkpoint that the next writer must catch up from.
					data, err := json.Marshal(w.fold.file())
					if err != nil {
						t.Fatal(err)
					}
					var saved foldFile
					if err := json.Unmarshal(data, &saved); err != nil {
						t.Fatal(err)
					}
					checkpoint = &summary{fold: saved.fold(), seen: map[event.ItemID]uint64{}}
				}
				if step%40 != 39 {
					continue
				}
				w.close()
				// Rebuild through Scan too, which skips bodies the fold doesn't read.
				scanned, err := newSummaries(store, "", nil).latest(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				want := wholeRunChecks(entries)
				if scanned.fold.work.HasWork() != want.hasWork || scanned.fold.work.Needed() != want.recovery || scanned.fold.work.CompactionWanted() != want.compact {
					t.Fatalf("rebuilt fold disagrees at step %d", step)
				}
				checkPeerAnswers(t, fmt.Sprintf("rebuilt at step %d", step), scanned.fold, entries)
				lease, err = store.Acquire(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				log, err = store.Open(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				count = &readsFrom{Log: log}
				start := checkpoint
				if step == 79 {
					start = emptySummary()
				} else if step == 119 {
					start = scanned
				}
				w, err = newWriter(ctx, id, count, lease, start)
				if err != nil {
					t.Fatal(err)
				}
				count.lowest.Store(0)
				if got, err := w.runChecks(ctx); err != nil || got != want {
					t.Fatalf("restart at step %d: got %+v, %v, want %+v", step, got, err, want)
				}
				if count.lowest.Load() != 0 {
					t.Fatal("reopened writer checks read the log")
				}
				checkPeerAnswers(t, fmt.Sprintf("restart at step %d", step), w.fold, entries)
			}
		})
	}
}

func generatedRunItem(rng *rand.Rand, step int) event.Item {
	id := event.ItemID(fmt.Sprintf("item_%d", step))
	call := event.ToolCallID(fmt.Sprintf("call_%d", rng.IntN(5)))
	task := event.TaskID(fmt.Sprintf("task_%d", rng.IntN(4)))
	peer := event.ItemID(fmt.Sprintf("peer_%d", rng.IntN(5)))
	codes := []string{loop.NoticeTurnStarted, loop.NoticeTurnCompleted, loop.NoticeTurnInterrupted,
		loop.NoticeTurnFailed, loop.NoticeInterrupt, loop.NoticeCancelled, loop.NoticeResumed,
		loop.NoticeForked, loop.NoticeEventHeld, loop.NoticeCompactionRequested,
		loop.NoticeCompactionFailed, loop.NoticeCompactionSkipped, NoticeEnded}
	var body event.Body
	switch rng.IntN(19) {
	case 0, 1:
		body = event.Notice{Code: codes[rng.IntN(len(codes))]}
	case 2:
		body = event.UserMessage{Source: []event.MessageSource{event.SourceHuman, event.SourceSystem, event.SourcePeer}[rng.IntN(3)], Content: []event.Part{{Type: event.PartText, Text: "input"}}}
	case 3:
		id = inbox.DeliveryID(peer)
		body = event.UserMessage{Source: event.SourcePeer, Content: []event.Part{{Type: event.PartText, Text: "delivered"}}}
	case 4:
		id = inbox.WithdrawalID(peer)
		body = event.Notice{Code: event.NoticeWithdrawn}
	case 5:
		id = peer
		body = event.PeerMessage{From: "ses_child", Authority: inbox.AuthorityChild, Quiet: rng.IntN(2) == 0, Urgent: rng.IntN(2) == 0, Body: json.RawMessage(`{}`)}
	case 6:
		body = event.ToolCall{ToolCallID: call, Tool: "read", Status: []event.ToolStatus{event.ToolInProgress, event.ToolCompleted, event.ToolFailed, event.ToolCancelled, event.ToolUnknown}[rng.IntN(5)]}
	case 7:
		body = event.Task{TaskID: task, State: []event.TaskState{event.TaskRunning, event.TaskLost, event.TaskCompleted}[rng.IntN(3)]}
	case 8:
		id = event.ItemID(fmt.Sprintf("response_%d", rng.IntN(6)))
		outputs := []string{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}`, `{"type":"function_call","call_id":"call_0","name":"read","arguments":"{}"}`, `{"type":"message","role":"user","content":[]}`}
		body = event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{json.RawMessage(outputs[rng.IntN(len(outputs))])}}
	case 9:
		body = event.Compaction{Summary: "summary", Summarises: event.SeqRange{To: uint64(rng.IntN(step + 1))}}
	case 10:
		body = event.NetworkGrant{Allow: rng.IntN(2) == 0}
	case 11:
		body = event.ModelOutput{Family: provider.FamilyAnthropic}
	case 12:
		id = event.ItemID(fmt.Sprintf("response_%d", rng.IntN(6)))
		body = event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: "preview"}}}
	case 13:
		id = event.ItemID(fmt.Sprintf("response_%d", rng.IntN(6)))
		body = event.ModelCall{}
	case 14:
		id = resultItem
		body = event.Result{Status: event.ResultCompleted, Summary: fmt.Sprint("result ", step)}
		if rng.IntN(3) == 0 {
			body = event.Notice{Code: loop.NoticeTurnCompleted}
		}
	case 15:
		id = peer
		body = event.PeerMessage{From: "ses_peer", Hop: int64(rng.IntN(4)), Body: json.RawMessage(`{}`)}
	case 16:
		body = event.UserMessage{Source: []event.MessageSource{event.SourceHuman, event.SourcePeer, event.SourceParent}[rng.IntN(3)], Hop: int64(rng.IntN(4)), Content: []event.Part{{Type: event.PartText, Text: "hop"}}}
	case 17:
		ends := []string{loop.NoticeStopped, loop.NoticeEmptyAnswer, loop.NoticeGatewayGone, loop.NoticeCommandsEnded, loop.NoticeBudget, loop.NoticeCannotRun}
		body = event.Notice{Code: ends[rng.IntN(len(ends))], Text: []string{"refusal", "why"}[rng.IntN(2)]}
	case 18:
		body = event.AssistantMessage{Content: []event.Part{{Type: event.PartText, Text: fmt.Sprint("said ", step)}}, Phase: []event.MessagePhase{event.PhaseCommentary, event.PhaseFinalAnswer}[rng.IntN(2)]}
	}
	return event.Item{ID: id, TurnID: "turn", Body: body}
}

func TestRunChecksConcurrentAppend(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(t.TempDir(), "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_concurrent", Kind: nativeKind})
	if err != nil {
		t.Fatal(err)
	}
	w, err := newWriter(ctx, "ses_concurrent", log, lease, emptySummary())
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	var wg sync.WaitGroup
	for worker := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(worker), 12))
			for step := range 80 {
				if worker == 0 {
					if _, err := w.Append(ctx, 0, generatedRunItem(rng, step)); err != nil {
						t.Error(err)
					}
				} else {
					if _, err := w.runChecks(ctx); err != nil {
						t.Error(err)
					}
					w.compactionWanted()
					w.view()
				}
			}
		})
	}
	wg.Wait()
	entries, err := w.Read(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := w.runChecks(ctx); err != nil || !reflect.DeepEqual(got, wholeRunChecks(entries)) {
		t.Fatalf("checks = %+v, %v", got, err)
	}
}

func TestRunChecksForkAndCompaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	store := sessionlog.NewStore(filepath.Join(t.TempDir(), "sessions"))
	log, lease, err := store.Create(ctx, event.SessionMeta{ID: "ses_fork", Kind: nativeKind})
	if err != nil {
		t.Fatal(err)
	}
	count := &readsFrom{Log: log}
	w, err := newWriter(ctx, "ses_fork", count, lease, emptySummary())
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	source := []event.Item{
		runCheckPrefix(t),
		{ID: "user", Body: humanSays("continue")},
		{ID: "started", Body: event.Notice{Code: loop.NoticeTurnStarted}},
		{ID: "response", Body: event.ModelOutput{Family: provider.FamilyOpenAI}},
		{ID: "compact", Body: event.Notice{Code: loop.NoticeCompactionRequested}},
		{ID: "cancel", Body: event.Notice{Code: loop.NoticeCancelled}},
	}
	var entries []event.Entry
	for i, item := range source {
		entries = append(entries, event.Entry{Seq: uint64(i + 1), Item: item})
	}
	done := event.Item{ID: "forked", Body: event.Notice{Code: loop.NoticeForked}}
	if err := w.copyIn(ctx, entries, nil, done); err != nil {
		t.Fatal(err)
	}
	entries = append(entries, event.Entry{Seq: uint64(len(entries) + 1), Item: done})
	check := func() {
		t.Helper()
		count.lowest.Store(0)
		if got, err := w.runChecks(ctx); err != nil || got != wholeRunChecks(entries) {
			t.Fatalf("checks = %+v, %v, want %+v", got, err, wholeRunChecks(entries))
		}
		if count.lowest.Load() != 0 {
			t.Fatal("checks read the log")
		}
	}
	check()
	if w.compactionWanted() {
		t.Fatal("fork inherited the compaction request")
	}
	snapshot := w.fold.view()
	before := snapshot.work.State()
	for _, item := range []event.Item{
		{ID: "compact_again", Body: event.Notice{Code: loop.NoticeCompactionRequested}},
		{ID: "summary", Body: event.Compaction{Summary: "summary", Summarises: event.SeqRange{To: 6}, Keep: []uint64{2}}},
		{ID: "response", Body: event.ModelOutput{Family: provider.FamilyOpenAI, Items: []json.RawMessage{json.RawMessage(`{"type":"message","role":"assistant","content":[]}`)}}},
	} {
		e, err := w.Append(ctx, 0, item)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
		check()
	}
	if !reflect.DeepEqual(before, snapshot.work.State()) {
		t.Fatal("append changed a snapshot")
	}
}

// checkPeerAnswers compares what the fold tells the sessions around this one with a
// reading of the whole log: how its run ended, its result item, and its mail's hop.
func checkPeerAnswers(t *testing.T, at string, f *fold, entries []event.Entry) {
	t.Helper()
	if got, want := f.ending.Result(nil), loop.Outcome(entries, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: outcome %+v, want %+v", at, got, want)
	}
	i := slices.IndexFunc(entries, func(e event.Entry) bool { return e.Item.ID == resultItem })
	if f.resulted != (i >= 0) {
		t.Fatalf("%s: resulted %v, want %v", at, f.resulted, i >= 0)
	}
	var want *event.Result
	if i >= 0 {
		if r, ok := entries[i].Item.Body.(event.Result); ok {
			want = &r
		}
	}
	if !reflect.DeepEqual(f.result, want) {
		t.Fatalf("%s: result %+v, want %+v", at, f.result, want)
	}
	var hop int64
	for _, e := range entries {
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			if b.Source == event.SourceHuman {
				hop = 0
			} else if (b.Source == event.SourcePeer || b.Source == event.SourceParent) && b.Hop >= hop {
				hop = b.Hop + 1
			}
		case event.PeerMessage:
			if b.Hop >= hop {
				hop = b.Hop + 1
			}
		}
	}
	if f.hop.hop != hop || deliveryHop(entries, "") != hop {
		t.Fatalf("%s: hop %d, want %d", at, f.hop.hop, hop)
	}
}
