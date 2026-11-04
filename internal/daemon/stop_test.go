package daemon

import (
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

// A person's stop (BR-14) needs nothing from the model: the bottom session here is
// waiting on a model that never answers, and the stop ends every turn in the tree
// without one more request to it. The session stays, to be talked to again.
func TestAStopNeedsNothingFromTheModel(t *testing.T) {
	tr, root, first, second := threeLevels(t)
	asked := len(tr.backend.Requests())

	out := nativeCall[api.StopResult](t, tr.c, "session.stop", api.StopParams{SessionID: root, ClientMsgID: "stop"})
	if len(out.Interrupted) == 0 || out.Interrupted[0] != root || out.Browser != api.StopBrowserNone {
		t.Fatalf("stop: %+v", out)
	}
	for _, id := range out.Interrupted[1:] {
		if id != first && id != second {
			t.Fatalf("stopped a session outside the tree: %+v", out)
		}
	}
	entries := tr.waitFor(t, root, logHasNotice(loop.NoticeTurnInterrupted))
	if !slices.ContainsFunc(entries, func(e event.Entry) bool {
		n, ok := e.Item.Body.(event.Notice)
		return ok && n.Code == api.NoticeInterrupt && n.Text == api.StopText
	}) {
		t.Fatalf("the log doesn't say a person stopped it: %s", describe(entries))
	}
	for _, id := range []event.SessionID{first, second} {
		tr.waitFor(t, id, hasResult)
		waitForState(t, tr.c, id, func(s api.Session) bool { return s.State != api.StateRunning })
	}
	waitForState(t, tr.c, root, func(s api.Session) bool { return s.State == api.StateIdle })
	if got := len(tr.backend.Requests()); got != asked {
		t.Fatalf("the stop asked the model %d more times", got-asked)
	}

	// A stop of a session that is idle stops nothing, and isn't an error.
	again := nativeCall[api.StopResult](t, tr.c, "session.stop", api.StopParams{SessionID: root, ClientMsgID: "stop-2"})
	if len(again.Interrupted) == 0 || again.Interrupted[0] != root {
		t.Fatalf("again: %+v", again)
	}
}
