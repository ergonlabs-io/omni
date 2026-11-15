package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"regexp"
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

// asked as a person reads it: everything but the IDs, which are each call's own.
func questions(rs []event.ApprovalRequest) []event.ApprovalRequest {
	out := make([]event.ApprovalRequest, len(rs))
	for i, r := range rs {
		r.ApprovalID, r.ToolCallID = "", ""
		// The call's arguments as values: a script keeps its object's key order, and
		// Go's map doesn't.
		if tool, args, ok := strings.Cut(r.Subject.Command, " "); ok {
			var v any
			if json.Unmarshal([]byte(args), &v) == nil {
				norm, _ := json.Marshal(v)
				r.Subject.Command = tool + " " + string(norm)
			}
		}
		out[i] = r
	}
	return out
}

// The same steps, taken as separate mcp_script calls and through Step, ask the same
// questions, in the same words, about the same actions: Step is the per-step path a
// script takes, and no other.
func TestStepAsksAsMCPScriptDoes(t *testing.T) {
	refOf := func(t *testing.T, read, name string) string {
		m := regexp.MustCompile(regexp.QuoteMeta(name) + `\\?" \[ref=(e\d+)\]`).FindStringSubmatch(read)
		if m == nil {
			t.Fatalf("no %q in %s", name, read)
		}
		return m[1]
	}
	url := firstpartytest.SiteOrigin + "/account"

	script := newMCPScripting(t, testRunner(t))
	for _, code := range []string{`await _browser.navigate('` + url + `'); return 1`} {
		if _, res := script.script(code); res.IsError {
			t.Fatal(res.Output)
		}
	}
	read, _ := script.script(`return await _browser.read()`)
	for _, code := range []string{
		`return await _browser.click('` + refOf(t, read, "Save") + `')`,
		`return await _browser.type('` + refOf(t, read, "Search") + `', 'widgets', { submit: true })`,
	} {
		script.script(code)
	}

	step := newMCPScripting(t, testRunner(t))
	if r := step.stepOn(shippedName, "navigate", map[string]any{"url": url}); r.Refusal != "" {
		t.Fatal(r.Refusal)
	}
	read2 := step.stepOn(shippedName, "read", map[string]any{}).Text
	step.stepOn(shippedName, "click", map[string]any{"ref": refOf(t, read2, "Save")})
	step.stepOn(shippedName, "type", map[string]any{"ref": refOf(t, read2, "Search"), "text": "widgets", "submit": true})

	a, b := questions(script.asked()), questions(step.asked())
	if len(a) == 0 {
		t.Fatal("nothing was asked")
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("mcp_script asked\n%+v\nStep asked\n%+v", a, b)
	}
	for _, q := range a {
		t.Logf("asked: %s", q.Title)
	}
}

// The practice browser is a recorded skill's alone: the mcp tool and mcp_script are
// refused it, with nothing started, and only Step reaches it.
func TestPracticeBrowserIsTheInterpretersAlone(t *testing.T) {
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
