package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/firstpartytest"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// TestMeasureMCPScript does a few browser tasks both ways, with a scripted model
// on the fixture pages, and says what each cost the context. It only measures, and
// runs only when OMNI_SCRIPT_MEASURE=1. Tokens are ledger.EstimateTokens' estimate.
//
// A scripted model makes the calls a good model would, and no more: one per step with
// the browser's tools, or one mcp_script. What it costs is what the model sends (arguments)
// and what comes back (results), and every later turn sends all of that again: resent
// is the sum, over the calls, of the context the call's turn starts with, past the
// fixed prefix, which caching would mostly save but a model still reads.
func TestMeasureMCPScript(t *testing.T) {
	t.Parallel()
	if os.Getenv("OMNI_SCRIPT_MEASURE") != "1" {
		t.Skip("set OMNI_SCRIPT_MEASURE=1 to measure")
	}
	runner := testRunner(t)
	o := firstpartytest.SiteOrigin
	type call struct {
		tool string
		args map[string]any
	}
	type task struct {
		name    string
		tools   []call
		script  string
		correct func(tools, script string) bool
	}
	nav := func(path string) call { return call{"browser_navigate", map[string]any{"url": o + path}} }
	full := call{"browser_read", map[string]any{"full": true}}
	tasks := []task{
		{
			name:  "table across 3 pages",
			tools: []call{nav("/products?page=1"), full, nav("/products?page=2"), full, nav("/products?page=3"), full},
			script: `const rows = [];
for (let p = 1; p <= 3; p++) {
  await _browser.navigate('` + o + `/products?page=' + p);
  for (const l of (await _browser.read({ full: true })).split('\n')) {
    const m = /- row: (Widget [^|]+) \| (SKU-\d+) \| ([\d.]+)/.exec(l);
    if (m) rows.push([m[1].trim(), m[2], +m[3]]);
  }
}
return rows;`,
			correct: func(_, s string) bool {
				return strings.Contains(s, `"Widget 30"`) && strings.Contains(s, `"Widget 01"`)
			},
		},
		{
			name:  "cheap products across 3 pages",
			tools: []call{nav("/products?page=1"), full, nav("/products?page=2"), full, nav("/products?page=3"), full},
			script: `const cheap = [];
for (let p = 1; p <= 3; p++) {
  await _browser.navigate('` + o + `/products?page=' + p);
  for (const l of (await _browser.read({ full: true })).split('\n')) {
    const m = /- row: (Widget [^|]+) \| SKU-\d+ \| ([\d.]+)/.exec(l);
    if (m && +m[2] < 5) cheap.push(m[1].trim());
  }
}
return cheap;`,
			correct: func(_, s string) bool { return strings.Contains(s, "Widget 17") },
		},
		{
			name:  "find a link, read its target",
			tools: []call{nav("/news"), {"browser_find", map[string]any{"text": "report", "role": "link"}}, {"browser_read", map[string]any{"urls": true}}, nav("/article/2"), full},
			script: `await _browser.navigate('` + o + `/news');
const tree = await _browser.read({ urls: true });
const href = /link "[^"]*report[^"]*" \[ref=e\d+\] -> (\S+)/i.exec(tree)[1];
await _browser.navigate(href);
const page = await _browser.read({ full: true });
return { href, paragraphs: page.split('\n').filter(l => l.startsWith('- text: ')).map(l => l.slice(8)) };`,
			correct: func(_, s string) bool { return strings.Contains(s, "Paragraph 6 of article 2") },
		},
	}

	type cost struct{ calls, args, results, resent int }
	run := func(s *mcpScripting, calls []call) (cost, string) {
		var c cost
		var all strings.Builder
		history := 0
		for _, cl := range calls {
			raw, _ := json.Marshal(map[string]any{"server": shippedName, "tool": cl.tool, "arguments": cl.args})
			var res tools.Result
			if cl.tool == mcpScriptTool {
				raw, _ = json.Marshal(cl.args)
				_, res = s.script(cl.args["code"].(string))
			} else {
				res = s.run(string(raw))
			}
			if res.IsError {
				t.Fatalf("%s: %s", cl.tool, res.Output)
			}
			out := said(t, res)
			c.calls++
			c.resent += history
			c.args += len(raw)
			c.results += len(out)
			history += len(raw) + len(out)
			all.WriteString(out)
		}
		return c, all.String()
	}

	var report strings.Builder
	fmt.Fprintf(&report, "| task | way | calls | args B | results B | context added, tok | resent, tok |\n|---|---|---|---|---|---|---|\n")
	for _, tk := range tasks {
		tc, tout := run(newMCPScripting(t, runner), tk.tools)
		sc, sout := run(newMCPScripting(t, runner), []call{{mcpScriptTool, map[string]any{"code": tk.script}}})
		if !tk.correct(tout, sout) {
			t.Errorf("%s: the script's answer is wrong:\n%s", tk.name, sout)
		}
		for _, row := range []struct {
			way string
			c   cost
		}{{"browser tools", tc}, {"mcp_script", sc}} {
			added := ledger.EstimateTokens(int64(row.c.args + row.c.results))
			fmt.Fprintf(&report, "| %s | %s | %d | %d | %d | %d | %d |\n", tk.name, row.way, row.c.calls, row.c.args, row.c.results, added, ledger.EstimateTokens(int64(row.c.resent)))
		}
	}

	// What the tool costs: its whole definition, which is the same in every session.
	def := len(mcpScriptTool) + len(mcpScriptDescription) + len(mcpScriptSchema)
	fmt.Fprintf(&report, "\nmcp_script: definition %d B (%d tok)\n", def, ledger.EstimateTokens(int64(def)))
	if defs, err := sevenTools(t); err == nil {
		fmt.Fprintf(&report, "the seven tools, from browser.js: names %d B, definitions %d B (%d tok)\n", defs[0], defs[1], ledger.EstimateTokens(int64(defs[1])))
	} else {
		fmt.Fprintf(&report, "the seven tools: %v\n", err)
	}
	t.Log("\n" + report.String())
	if dir := os.Getenv("OMNI_SCRIPT_MEASURE_OUT"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "mcp-script-measure.md"), []byte(report.String()), 0o644)
	}
}

// sevenTools measures the real server's tool list: the bytes of the names and of the
// definitions as omni keeps them. It reads TOOLS out of browser.js with Node, as data.
func sevenTools(t *testing.T) ([2]int, error) {
	node, _ := scriptNode(t)
	src, err := filepath.Abs(filepath.Join("firstparty", "driver", "server", "browser.js"))
	if err != nil {
		return [2]int{}, err
	}
	prog := `const s = require('fs').readFileSync(process.argv[1], 'utf8');
const i = s.indexOf('const TOOLS = ['), j = s.indexOf('\n];\n', i);
console.log(JSON.stringify(new Function('return ' + s.slice(i + 14, j + 2))()));`
	out, err := exec.Command(node, "-e", prog, src).Output()
	if err != nil {
		return [2]int{}, err
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(out, &tools); err != nil {
		return [2]int{}, err
	}
	var names, defs int
	for _, raw := range tools {
		var tool struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &tool)
		names += len(tool.Name)
		defs += len(raw)
	}
	return [2]int{names, defs}, nil
}
