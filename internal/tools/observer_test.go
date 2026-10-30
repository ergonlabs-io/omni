//go:build unix

package tools_test

import (
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
)

// The edit ledger learns what was read through this hook. tools can't import
// edit, so this is what keeps the two in step.
var _ tools.ReadObserver = (*edit.Ledger)(nil)
