package api

import (
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
)

// The audit export follows the logs through this hook, so a session that is written
// has to be reported to it.
func TestChangedHearsOfASessionThatIsWritten(t *testing.T) {
	var mu sync.Mutex
	heard := map[event.SessionID]bool{}
	h := unstartedHarness(t, nil)
	h.changed = func(id event.SessionID) { mu.Lock(); heard[id] = true; mu.Unlock() }
	h.start()
	c := h.client("t")
	s := h.session(c, "m1")
	say(t, c, s.ID, "m2", "hello")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := heard[s.ID]
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("Changed was never told of the session")
}
