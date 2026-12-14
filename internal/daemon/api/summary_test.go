package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

func notice(level, code string) event.Notice {
	return event.Notice{Level: level, Code: code, Text: code}
}

func logOf(bodies ...event.Body) []event.Entry {
	entries := make([]event.Entry, len(bodies))
	for i, b := range bodies {
		entries[i] = event.Entry{Seq: uint64(i + 1), EmittedAtMs: int64(100 * (i + 1)), Item: event.Item{Body: b}}
	}
	return entries
}

func humanSays(text string) event.UserMessage {
	return event.UserMessage{Content: textParts(text), Source: event.SourceHuman}
}

func TestLastTurnSaysHowTheLatestTurnEnded(t *testing.T) {
	started := notice("info", loop.NoticeTurnStarted)
	stopped := notice("warn", loop.NoticeStopped)
	for _, tc := range []struct {
		name string
		log  []event.Body
		want *LastTurn
	}{
		{"nothing yet", nil, nil},
		{"input and no turn", []event.Body{humanSays("hi")}, nil},
		{"completed", []event.Body{started, notice("info", loop.NoticeTurnCompleted)}, &LastTurn{TurnCompleted, 200}},
		{"interrupted", []event.Body{started, notice("info", loop.NoticeTurnInterrupted)}, &LastTurn{TurnInterrupted, 200}},
		{"failed", []event.Body{started, notice("error", loop.NoticeTurnFailed)}, &LastTurn{TurnFailed, 200}},
		{"recovery closed it", []event.Body{started, notice("warn", loop.NoticeTurnFailed)}, &LastTurn{TurnStopped, 200}},
		{"the response was cut off", []event.Body{started, stopped, notice("info", loop.NoticeTurnCompleted)}, &LastTurn{TurnStopped, 300}},
		{"a cut-off response is forgotten by the next turn", []event.Body{
			started, stopped, notice("info", loop.NoticeTurnCompleted),
			started, notice("info", loop.NoticeTurnCompleted),
		}, &LastTurn{TurnCompleted, 500}},
		{"the latest one counts", []event.Body{
			started, notice("error", loop.NoticeTurnFailed),
			started, notice("info", loop.NoticeTurnCompleted),
		}, &LastTurn{TurnCompleted, 400}},
		{"a turn in progress doesn't count yet", []event.Body{
			started, notice("error", loop.NoticeTurnFailed), started,
		}, &LastTurn{TurnFailed, 200}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := foldOf(logOf(tc.log...))
			f.running = false // the turn in progress is being run by nobody but this test
			f.turnOpen = false
			got := f.session(event.SessionMeta{Kind: nativeKind}, true, "").LastTurn
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("lastTurn = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestATurnNothingIsRunningHasStopped(t *testing.T) {
	log := logOf(notice("info", loop.NoticeTurnStarted), humanSays("hi"))
	native := event.SessionMeta{Kind: nativeKind}

	f := foldOf(log)
	want := &LastTurn{TurnStopped, 200}
	if got := f.session(native, false, "").LastTurn; !reflect.DeepEqual(got, want) {
		t.Errorf("seen from the files: lastTurn = %+v", got)
	}
	if got := f.session(native, true, "").LastTurn; got != nil {
		t.Errorf("while it runs: lastTurn = %+v", got)
	}
	if got := f.session(event.SessionMeta{Kind: "wrapped:claude"}, false, "").LastTurn; got != nil {
		t.Errorf("a process this daemon can't see may still be running it: lastTurn = %+v", got)
	}
	f.running = false // what a writer shows of a session nothing drives
	if got := f.session(native, true, "").LastTurn; !reflect.DeepEqual(got, want) {
		t.Errorf("seen from a writer: lastTurn = %+v", got)
	}
}

func TestAForkIsNotInsideItsSourcesTurn(t *testing.T) {
	f := foldOf(logOf(notice("info", loop.NoticeTurnStarted), notice("info", noticeForked)))
	if got := f.session(event.SessionMeta{Kind: nativeKind}, false, "").LastTurn; got != nil {
		t.Errorf("lastTurn = %+v", got)
	}
}

func TestTitle(t *testing.T) {
	long := strings.Repeat("word ", 100)
	wantLong := strings.TrimRight(long[:titleLength-1], " ") + "…"
	for _, tc := range []struct {
		name  string
		meta  string
		log   []event.Body
		title Title
	}{
		{"nothing yet", "", nil, Title{"", TitleNone}},
		{"the name wins", "orders", []event.Body{humanSays("hi")}, Title{"orders", TitleName}},
		{"the first human prompt", "", []event.Body{humanSays("fix it"), humanSays("no, this")}, Title{"fix it", TitlePrompt}},
		{"nothing but a human prompt", "", []event.Body{
			event.UserMessage{Content: textParts("instructions"), Source: event.SourceSystem},
			event.UserMessage{Content: textParts("from the parent"), Source: event.SourceParent},
		}, Title{"", TitleNone}},
		{"one line", "", []event.Body{humanSays("  fix\n\n\tthe   bug\n")}, Title{"fix the bug", TitlePrompt}},
		{"nothing for a terminal to act on", "", []event.Body{humanSays("\x1b[31mred‮")}, Title{"[31mred", TitlePrompt}},
		{"a long one is cut", "", []event.Body{humanSays(long)}, Title{wantLong, TitlePrompt}},
		{"a blank prompt says nothing", "", []event.Body{humanSays(" \n\x07"), humanSays("next")}, Title{"next", TitlePrompt}},
		{"its parts are joined", "", []event.Body{event.UserMessage{
			Content: []event.Part{{Type: event.PartText, Text: "one"}, {Type: "image"}, {Type: event.PartText, Text: "two"}},
			Source:  event.SourceHuman,
		}}, Title{"one two", TitlePrompt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := foldOf(logOf(tc.log...)).session(event.SessionMeta{Name: tc.meta}, false, "").Title
			if got != tc.title {
				t.Errorf("title = %+v, want %+v", got, tc.title)
			}
		})
	}
}

func TestATitleIsAlwaysOnTheWire(t *testing.T) {
	data, err := json.Marshal(foldOf(nil).session(event.SessionMeta{}, false, ""))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["title"]); got != `{"text":"","source":"none"}` {
		t.Errorf("title = %s", got)
	}
	if _, ok := fields["lastTurn"]; ok {
		t.Error("lastTurn is there before any turn ended")
	}
}

func TestLastActivity(t *testing.T) {
	meta := event.SessionMeta{CreatedAtMs: 50}
	if got := foldOf(nil).session(meta, false, "").LastActivityAtMs; got != 50 {
		t.Errorf("an empty session: lastActivityAtMs = %d", got)
	}
	log := logOf(humanSays("a"), notice("info", "something"), event.Taint{Reason: "r"})
	if got := foldOf(log).session(meta, false, "").LastActivityAtMs; got != 300 {
		t.Errorf("lastActivityAtMs = %d", got)
	}
	log[2].EmittedAtMs = 10 // a clock that went back doesn't reorder the list
	if got := foldOf(log).session(meta, false, "").LastActivityAtMs; got != 200 {
		t.Errorf("lastActivityAtMs = %d", got)
	}
}

// One daemon looks at a session with a writer and another without. A client can't
// be able to tell which.
func TestSummaryIsTheSameWithOrWithoutAWriter(t *testing.T) {
	summary := func(s Session) [3]any { return [3]any{s.Title, s.LastActivityAtMs, *s.LastTurn} }

	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)
	h.seed(s.ID, humanSays("what now"), notice("info", loop.NoticeTurnStarted), notice("error", loop.NoticeTurnFailed))

	files := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if files.Title != (Title{"what now", TitlePrompt}) || files.LastTurn == nil || files.LastTurn.Outcome != TurnFailed {
		t.Fatalf("session = %+v", files)
	}
	if files.LastActivityAtMs != files.LastTurn.AtMs {
		t.Errorf("lastActivityAtMs = %d, lastTurn = %+v", files.LastActivityAtMs, files.LastTurn)
	}

	sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if !reflect.DeepEqual(summary(sub.Session), summary(files)) {
		t.Errorf("held and not written: %+v, want %+v", sub.Session, files)
	}

	say(t, c, s.ID, "m", "more") // the first write makes it a real writer
	written := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	files.LastActivityAtMs = written.LastActivityAtMs
	if !reflect.DeepEqual(summary(written), summary(files)) {
		t.Errorf("written: %+v, want %+v", written, files)
	}
	if written.LastActivityAtMs < files.LastTurn.AtMs {
		t.Errorf("lastActivityAtMs = %d didn't move", written.LastActivityAtMs)
	}
}

func TestATurnThatDiedReadsAsStoppedHoweverItIsSeen(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)
	h.seed(s.ID, notice("info", loop.NoticeTurnStarted))

	files := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if files.LastTurn == nil || files.LastTurn.Outcome != TurnStopped {
		t.Fatalf("from the files: lastTurn = %+v", files.LastTurn)
	}
	sub := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if !reflect.DeepEqual(sub.Session.LastTurn, files.LastTurn) {
		t.Errorf("from a hold: lastTurn = %+v, want %+v", sub.Session.LastTurn, files.LastTurn)
	}
}

func TestARunningTurnIsNotAFinishedOne(t *testing.T) {
	native := newFakeNative()
	h := newNativeHarness(t, native)
	c := h.client("c")
	s := h.session(c, "s")
	say(t, c, s.ID, "m", "go")
	<-native.started
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if got.State != StateRunning || got.LastTurn != nil || got.Title != (Title{"go", TitlePrompt}) {
		t.Errorf("session = %+v", got)
	}
	native.finish <- nil
}
