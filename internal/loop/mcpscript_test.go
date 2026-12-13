package loop

import (
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/edit"
)

// A session has mcp_script as a tool of its own only when native.mcp_script gave it a
// runner, and nothing else in its tools changes either way.
func TestMCPScriptIsAToolOnlyWhenTurnedOn(t *testing.T) {
	t.Parallel()
	tool := func(runner *mcp.ScriptRunner) map[string]tools.Tool {
		s := &Session{cfg: Config{MCPScript: runner}, ledger: edit.NewLedger(), procs: &tools.Processes{}}
		s.mcp = mcp.New(mcp.Options{Script: s.cfg.MCPScript})
		t.Cleanup(s.mcp.Close)
		return s.build()
	}
	off := tool(nil)
	if _, ok := off["mcp_script"]; ok {
		t.Fatalf("mcp_script is a tool with the setting off")
	}
	on := tool(&mcp.ScriptRunner{})
	if _, ok := on["mcp_script"]; !ok {
		t.Fatalf("mcp_script isn't a tool with the setting on")
	}
	if len(on) != len(off)+1 {
		t.Errorf("turning it on changed other tools: %d against %d", len(on), len(off))
	}
	if spec := on["mcp_script"].Render(""); spec.Name != "mcp_script" || len(spec.Description) == 0 {
		t.Errorf("its spec: %+v", spec)
	}
}
