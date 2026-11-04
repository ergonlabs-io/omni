package firstparty

// ProcessOf is the server a lease reaches, for tests to look at.
func ProcessOf(c *Lease) *Process { return c.p }
