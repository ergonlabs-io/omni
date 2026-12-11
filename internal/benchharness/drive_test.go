package benchharness

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

func TestARunFollowsTheTurnsItsBackgroundWorkStarts(t *testing.T) {
	was, settle := followWait, followSettle
	followWait, followSettle = 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { followWait, followSettle = was, settle })

	started := event.Notice{Code: api.NoticeTurnStarted}
	done := event.Notice{Code: api.NoticeTurnCompleted}
	running := event.Task{TaskID: "t", State: event.TaskRunning}
	ended := event.Task{TaskID: "t", State: event.TaskCompleted}
	child := event.ChildSession{SessionID: "c", State: event.ChildRunning}

	for _, tc := range []struct {
		name   string
		bodies []event.Body
		left   int // entries the run doesn't get to
	}{
		{"no background work ends with its turn", []event.Body{started, done, started}, 1},
		{"a task's end starts a turn that is waited for", []event.Body{started, running, done, ended, started, done}, 0},
		{"so does a child's", []event.Body{started, child, done, event.ChildSession{SessionID: "c", State: "completed"}, started, done}, 0},
		{"a task that never ends isn't waited for for ever", []event.Body{started, running, done}, 0},
		{"a failed turn ends the run", []event.Body{started, running, event.Notice{Code: api.NoticeTurnInterrupted}, started}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notes := make(chan api.Notification, len(tc.bodies))
			for i, body := range tc.bodies {
				params, err := json.Marshal(map[string]any{"entry": event.Entry{Seq: uint64(i + 1), Item: event.Item{ID: "x", Version: event.Version, Body: body}}})
				if err != nil {
					t.Fatal(err)
				}
				notes <- api.Notification{Method: api.NotifyEntry, Params: params}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var result DriveResult
			if err := awaitTurn(ctx, nil, notes, "s", 0, &background{}, &result, nil); err != nil {
				t.Fatal(err)
			}
			if len(notes) != tc.left {
				t.Errorf("%d entries unread, want %d", len(notes), tc.left)
			}
		})
	}
}

// A watched server starts a turn for what it prints, and none of them may put off the
// end of the run.
func TestTurnsThatKeepComingDoNotKeepARunGoing(t *testing.T) {
	was, settle := followWait, followSettle
	followWait, followSettle = 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { followWait, followSettle = was, settle })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	notes := make(chan api.Notification)
	go func() {
		bodies := []event.Body{event.Task{TaskID: "t", State: event.TaskRunning}}
		for seq := uint64(1); ; seq++ {
			body := event.Body(event.Notice{Code: api.NoticeTurnStarted})
			switch {
			case seq == 1:
				body = bodies[0]
			case seq%2 == 1:
				body = event.Notice{Code: api.NoticeTurnCompleted}
			}
			params, err := json.Marshal(map[string]any{"entry": event.Entry{Seq: seq, Item: event.Item{ID: "x", Version: event.Version, Body: body}}})
			if err != nil {
				return
			}
			select {
			case notes <- api.Notification{Method: api.NotifyEntry, Params: params}:
			case <-ctx.Done():
				return
			}
			time.Sleep(40 * time.Millisecond) // sleep: paces a stream of turns that never stops, to see the run cut it off
		}
	}()
	var result DriveResult
	if err := awaitTurn(ctx, nil, notes, "s", 0, &background{}, &result, nil); err != nil {
		t.Fatal(err)
	}
}
