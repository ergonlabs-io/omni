package firstparty

// ProcessOf is the server a lease reaches, for tests to look at.
func ProcessOf(c *Lease) *Process { return c.p }

// MaxSocketPath and SocketRoom are maxSocketPath and socketRoom, for tests.
const (
	MaxSocketPath = maxSocketPath
	SocketRoom    = socketRoom
)
