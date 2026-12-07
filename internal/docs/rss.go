package docs

import "github.com/ergonlabs-io/omni/internal/procmem"

// memoryOf includes compressed pages so memory pressure cannot hide allocations
// from either the document worker's cap or the OCR server's cap.
var memoryOf = procmem.GroupMemory
