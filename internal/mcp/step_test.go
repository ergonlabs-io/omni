package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/scriptrun"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// stepOn takes one step through Servers.Step, as a recorded skill's interpreter does.
func (s *mcpScripting) stepOn(server, op string, args map[string]any) scriptrun.Reply {
	s.t.Helper()
	raw, _ := json.Marshal(args)
	s.calls++
	reply, err := s.servers.Step(context.Background(), tools.Call{ID: event.ToolCallID("step-" + op), Name: "skillrun"}, server, scriptrun.Step{N: s.calls, Object: "_browser", Op: op, Args: raw}, s.env)
	if err != nil {
		s.t.Fatal(err)
	}
	return reply
}

// The shipped browser stays on the mcp tool and mcp_script paths: Step refuses it
// before starting a server or asking about an action.
func TestStepRefusesTheShippedBrowser(t *testing.T) {
	t.Parallel()
	shop := newShop(t, "site")
	s := &mcpScripting{scripting: &scripting{bench: newBench(t, Shipped(shop.launcher)...), gate: &tally{answer: event.AllowOnce}}}
	s.env.Gate = s.gate
	if r := s.stepOn(shippedName, "navigate", map[string]any{"url": firstpartytest.SiteOrigin + "/"}); r.Refusal != "Recorded skills can only step on the practice browser." {
		t.Fatalf("Step: %+v", r)
	}
	if shop.ran() || shop.launches(t) != 0 {
		t.Error("Step started the shipped browser")
	}
	if len(s.gate.asked) != 0 {
		t.Errorf("Step asked about an action: %+v", s.gate.asked)
	}
}

// The practice browser is a recorded skill's alone: the mcp tool and mcp_script are
// refused it, with nothing started, and only Step reaches it.
func TestPracticeBrowserIsTheInterpretersAlone(t *testing.T) {
	t.Parallel()
	shop := newShop(t, "site")
	def := shop.def
	def.Tier = event.TierPractice
	launcher := firstparty.New(firstparty.Options{Dir: shop.dir, Root: shop.root, Catalog: []firstparty.Definition{def},
		Enabled: func() []string { return []string{shippedName} }})
	t.Cleanup(launcher.Close)
	s := &mcpScripting{scripting: &scripting{bench: newBench(t, Shipped(launcher)...), gate: &tally{answer: event.AllowOnce}}}
	s.servers.opts.Script = testRunner(t)
	s.env.Gate = s.gate
	s.tool = s.servers.ScriptTool()

	if out := said(t, s.call("browser_read", map[string]any{})); !strings.Contains(out, "recorded skill's alone") {
		t.Errorf("the mcp tool: %s", out)
	}
	if out, _ := s.script(`return await _browser.read()`); !strings.Contains(out, "recorded skill's alone") {
		t.Errorf("mcp_script: %s", out)
	}
	if r := s.stepOn(shippedName, "navigate", map[string]any{"url": firstpartytest.SiteOrigin + "/"}); r.Refusal != "" {
		t.Errorf("Step: %s", r.Refusal)
	}
	// Step reaches a browser's tools only.
	if r := s.stepOn("notes", "anything", nil); r.Refusal == "" {
		t.Error("Step reached a server that isn't a browser")
	}
}
