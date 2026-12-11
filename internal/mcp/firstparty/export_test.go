package firstparty

// ProcessOf is the server a lease reaches, for tests to look at.
func ProcessOf(c *Lease) *Process { return c.p }

// PrivateTemp and MaxSocketPath are privateTemp and maxSocketPath, for tests.
var PrivateTemp = privateTemp

const MaxSocketPath = maxSocketPath
