package firstparty

import (
	"fmt"
	"testing"

	"github.com/ergonlabs-io/omni/internal/enablement"
)

// RefuseForTest refuses level, on top of what enablement refuses, until the test ends
// or it calls what this returns: so a test can still show a view asking for a level
// enablement now allows.
func RefuseForTest(t testing.TB, level enablement.Level) (restore func()) {
	was := checkLevel
	restore = func() { checkLevel = was }
	t.Cleanup(restore)
	checkLevel = func(l enablement.Level) error {
		if l == level {
			return fmt.Errorf("omni can't offer %s yet: refused in this test, and no setting turns this on", l.Title())
		}
		return was(l)
	}
	return restore
}

// ProcessOf is the server a lease reaches, for tests to look at.
func ProcessOf(c *Lease) *Process { return c.p }

// MaxSocketPath and SocketRoom are maxSocketPath and socketRoom, for tests.
const (
	MaxSocketPath = maxSocketPath
	SocketRoom    = socketRoom
)
