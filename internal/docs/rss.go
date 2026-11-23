package docs

import "github.com/ergonlabs-io/omni/internal/procmem"

// groupRSS adds up the resident memory of every process in a group.
func groupRSS(pgid int) int64 { return procmem.GroupRSS(pgid) }

// memoryOf is what a call's memory cap reads: groupMemory, never the resident set
// alone (see where client.go samples it). A test holds it to that.
var memoryOf = groupMemory
