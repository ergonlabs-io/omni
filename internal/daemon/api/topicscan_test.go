package api

import (
	"fmt"
	"testing"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
)

// The contract-change scan keeps how far it read only for the sessions touched most
// lately, not every session the daemon ever touched.
func TestTheContractScanKeepsALimitedNumberOfCursors(t *testing.T) {
	h := newHarness(t)
	topics := h.srv.topics
	topics.scanned = newScanCursors(2)
	topics.start(artifacts.NewProjectStore(h.home))
	var ids []event.SessionID
	for i := range 4 {
		id := event.SessionID(fmt.Sprintf("ses_scan%d", i))
		newSession(t, h, id)
		ids = append(ids, id)
		topics.touch(id)
		waitFor(t, func() bool { return topics.scanned.has(id) })
		if n := topics.scanned.len(); n > 2 {
			t.Fatalf("%d cursors kept", n)
		}
	}
	if topics.scanned.has(ids[0]) || topics.scanned.has(ids[1]) || !topics.scanned.has(ids[3]) {
		t.Error("kept the wrong sessions")
	}
}

func TestScanCursorsDropTheLeastLatelySet(t *testing.T) {
	c := newScanCursors(2)
	c.set("a", 1)
	c.set("b", 2)
	c.set("a", 3) // a is now the latest
	c.set("c", 4)
	if c.has("b") || c.get("a") != 3 || c.get("c") != 4 || c.len() != 2 {
		t.Errorf("a=%d b=%v c=%d len=%d", c.get("a"), c.has("b"), c.get("c"), c.len())
	}
}
