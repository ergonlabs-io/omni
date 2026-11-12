package docs

import "github.com/ergonlabs-io/omni/internal/procmem"

// groupRSS adds up the resident memory of every process in a group.
func groupRSS(pgid int) int64 { return procmem.GroupRSS(pgid) }
