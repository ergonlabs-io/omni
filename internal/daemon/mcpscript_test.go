package daemon

import (
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/documentengine"
)

// native.mcp_script off is no runner, and a session no tool. On, a run gets the runner
// on the stage's Node, or, where that can't be staged, says why.
func TestScriptRunnerFollowsTheSetting(t *testing.T) {
	home := t.TempDir()
	stage := docs.NewStage(documentengine.Bundle{}, home)
	t.Cleanup(func() { stage.Close() })
	on := false
	runner := scriptRunner(func() bool { return on }, stage, home, nil)
	if r, err := runner(); r != nil || err != nil {
		t.Fatalf("off: %v, %v", r, err)
	}
	on = true
	if r, err := runner(); r != nil || err == nil || !strings.Contains(err.Error(), "isn't installed") {
		t.Fatalf("on, with no Node to stage: %v, %v", r, err)
	}
	if r, err := scriptRunner(func() bool { return true }, nil, home, nil)(); r != nil || err == nil {
		t.Fatalf("on, with no stage: %v, %v", r, err)
	}
}
