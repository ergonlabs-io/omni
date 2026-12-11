package daemon

import (
	"errors"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// scriptRunner is what a session's mcp_script runs scripts on while native.mcp_script
// is on, and nil while it is off: omni's pinned Node, staged once from the document
// stage's runtime and checked as it is, in a sandbox of its own, with the runner's
// memory set aside from the budget the document workers share, so scripts and
// documents together stay under it.
func scriptRunner(on func() bool, stage *docs.Stage, omniHome string, helpers *tools.Helpers) func() (*mcp.ScriptRunner, error) {
	return func() (*mcp.ScriptRunner, error) {
		if on == nil || !on() {
			return nil, nil
		}
		if stage == nil {
			return nil, errNoStage
		}
		node, err := stage.Node()
		if err != nil {
			return nil, err
		}
		runner := mcp.NodeRunner(node, "", omniHome)
		runner.Reserve = stage.ReserveMemory
		runner.Helpers = helpers
		return runner, nil
	}
}

var errNoStage = errors.New("this daemon has no document stage to take omni's Node runtime from")
