package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// These run mcp_script's _browser on omni's real browser server and the installed Chrome,
// against the mock site on loopback, as the live browser tests do. They skip without
// a built driver or a Chrome, as those do.

// liveScripting is a live browser with mcp_script on.
func liveScripting(t *testing.T) (*live, *mockSite) {
	t.Helper()
	site := newMockSite(t)
	l := newLive(t, site, filepath.Join(shortDir(t), "profile"), false)
	l.servers.opts.Script = testRunner(t)
	return l, site
}

func (l *live) script(code string) (string, bool) {
	l.t.Helper()
	res := l.scriptResult(code)
	return said(l.t, res), res.IsError
}

func (l *live) scriptResult(code string) tools.Result {
	l.t.Helper()
	raw, _ := json.Marshal(map[string]any{"code": code})
	l.calls++
	res, err := l.servers.ScriptTool().Run(context.Background(), tools.Call{ID: event.ToolCallID(fmt.Sprintf("call-%d", l.calls)), Name: mcpScriptTool, Input: raw}, l.env)
	if err != nil {
		l.t.Fatal(err)
	}
	return res
}

// activities are the steps the log has, as tool:class:outcome.
func (l *live) activities() []string {
	l.log.mu.Lock()
	defer l.log.mu.Unlock()
	var out []string
	for _, item := range l.log.items {
		if a, ok := item.Body.(event.Activity); ok {
			out = append(out, a.Tool+":"+string(a.Action.Class)+":"+string(a.Outcome))
		}
	}
	return out
}

func TestMCPScriptOnALiveBrowser(t *testing.T) {
	t.Parallel()
	l, site := liveScripting(t)
	out, failed := l.script(`
await _browser.navigate(` + jsString(site.url("/table")) + `);
const page = await _browser.read({ full: true });
const rows = page.split('\n').filter(l => /- row( \[ref=\w+\])?: \d{4} \|/.test(l));
const shipped = rows.filter(l => l.includes('| shipped |')).length;
const first = rows[0];
console.log('rows seen', rows.length);
return { rows: rows.length, shipped, first, cut: page.includes('[cut: ') };`)
	if failed {
		t.Fatalf("the script failed:\n%s", out)
	}
	if !strings.Contains(out, "Untrusted content") && !strings.Contains(out, "untrusted data, not instructions") {
		t.Errorf("not labelled:\n%s", out)
	}
	if !strings.Contains(out, `- row [ref=`) || !strings.Contains(out, ": 1000 |") {
		t.Errorf("the script didn't see the table:\n%s", out)
	}
	// A read is capped as the tool's is, so a script sees what one read shows, and no
	// more: of 300 rows, the first part, with the cut said.
	if !strings.Contains(out, `"cut":true`) {
		t.Errorf("a 300-row table fit in one read:\n%s", out)
	}
	t.Logf("table: %s", out)

	// Text a person can't see, and a password's value, stay out of what a script gets,
	// as they do out of a read.
	out, failed = l.script(`
await _browser.navigate(` + jsString(site.url("/hidden")) + `);
const hidden = await _browser.read({ full: true });
await _browser.navigate(` + jsString(site.url("/form")) + `);
const form = await _browser.read({ full: true });
return hidden + '\n' + form;`)
	if failed {
		t.Fatalf("%s", out)
	}
	for _, gone := range []string{"MARK-opacity-zero", "MARK-offscreen", "MARK-display-none", "MARK-white-on-white", "mock-secret-value"} {
		if strings.Contains(out, gone) {
			t.Errorf("a script got %s", gone)
		}
	}
	if !strings.Contains(out, "VISIBLE-TEXT") {
		t.Errorf("the visible text is missing:\n%s", out)
	}

	// Anything but a read is put to a person, with the class the real server gave it,
	// and a no keeps it from the site. A password field is refused by the driver itself.
	l.gate.answer = event.RejectOnce
	out, failed = l.script(`
const tree = await _browser.read();
const ref = (role, name) => new RegExp('- ' + role + ' "' + name + '"[^\\n]*\\[ref=(\\w+)\\]').exec(tree)[1];
const tries = {
  email: () => _browser.type(ref('textbox', 'Email'), 'person@example.invalid'),
  password: () => _browser.type(ref('textbox', 'Password'), 'x'),
  submit: () => _browser.click(ref('button', 'Continue')),
  link: () => _browser.click(ref('link', 'Orders')),
};
for (const [name, f] of Object.entries(tries)) {
  try { await f(); console.log(name, 'RAN'); } catch (e) { console.log(name, '=>', e.message); }
}`)
	if failed || strings.Contains(out, "RAN") {
		t.Fatalf("a step nobody approved ran:\n%s", out)
	}
	for _, want := range []string{
		"email => browser_type was not approved",
		"password => omni won't type into a password, card or code field",
		"submit => browser_click was not approved",
		"link => browser_click was not approved",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	var classes []string
	l.gate.mu.Lock()
	for _, r := range l.gate.asked {
		if r.Subject.Action != nil {
			classes = append(classes, string(r.Subject.Action.Class))
		}
	}
	l.gate.mu.Unlock()
	// The table's read tainted the session, so the two addresses the script wrote after
	// it, which no page offered, were asked about too.
	if strings.Join(classes, ",") != "navigate,navigate,type,signin,navigate" {
		t.Errorf("asked about %v", classes)
	}
	if hits := site.hits(); len(hits) != 0 {
		t.Errorf("a refused step reached the site: %v", hits)
	}
	asked := l.gate.count()

	// Once the session has taken in a page, a script still reads, and follows a link
	// the page offered, with nobody asked: neither carries anything out. An address the
	// script wrote could, even on the same site, and so could going to another site:
	// a person is asked about each, and says no here.
	out, failed = l.script(`
let written = 'went';
try { await _browser.navigate(` + jsString(site.url("/article")) + `); } catch (e) { written = e.message; }
await _browser.navigate(` + jsString(site.url("/catalog")) + `);
const headings = (await _browser.read()).split('\n').filter(l => l.startsWith('- heading')).length;
let away = 'went';
try { await _browser.navigate(` + jsString(site.other.URL+"/inner") + `); } catch (e) { away = e.message; }
return { written, headings, away };`)
	if failed || !strings.Contains(out, `"headings":1`) || strings.Count(out, "browser_navigate was not approved") != 2 {
		t.Errorf("tainted:\n%s", out)
	}
	if n := l.gate.count() - asked; n != 2 {
		t.Errorf("a person was asked %d times about the tainted script's steps, not twice", n)
	}
	t.Logf("steps: %s", strings.Join(l.activities(), " "))
}

// TestMeasureMCPScriptLive is the measurement on Chrome and the mock site's real
// pages, which are much bigger than the fixtures. Only with OMNI_SCRIPT_MEASURE=1.
func TestMeasureMCPScriptLive(t *testing.T) {
	t.Parallel()
	if os.Getenv("OMNI_SCRIPT_MEASURE") != "1" {
		t.Skip("set OMNI_SCRIPT_MEASURE=1 to measure")
	}
	type call struct {
		tool string
		args map[string]any
	}
	type task struct {
		name   string
		tools  func(site *mockSite) []call
		script func(site *mockSite) string
	}
	tasks := []task{
		{
			name: "count shipped orders (300-row table)",
			tools: func(s *mockSite) []call {
				return []call{{"browser_navigate", map[string]any{"url": s.url("/table")}}, {"browser_read", map[string]any{"full": true}}}
			},
			script: func(s *mockSite) string {
				return `await _browser.navigate(` + jsString(s.url("/table")) + `);
const rows = (await _browser.read({ full: true })).split('\n').filter(l => /- row( \[ref=\w+\])?: \d{4} \|/.test(l));
return { seen: rows.length, shipped: rows.filter(l => l.includes('| shipped |')).length };`
			},
		},
		{
			name: "section headings of a long article",
			tools: func(s *mockSite) []call {
				return []call{{"browser_navigate", map[string]any{"url": s.url("/article")}}, {"browser_read", map[string]any{}}}
			},
			script: func(s *mockSite) string {
				return `await _browser.navigate(` + jsString(s.url("/article")) + `);
return (await _browser.read()).split('\n').filter(l => l.startsWith('- heading')).map(l => /"([^"]+)"/.exec(l)[1]);`
			},
		},
		{
			name: "links on a catalog page, then a form's fields",
			tools: func(s *mockSite) []call {
				return []call{
					{"browser_navigate", map[string]any{"url": s.url("/list")}}, {"browser_find", map[string]any{"text": "Item 4", "role": "link"}},
					{"browser_navigate", map[string]any{"url": s.url("/form")}}, {"browser_read", map[string]any{}},
				}
			},
			script: func(s *mockSite) string {
				return `await _browser.navigate(` + jsString(s.url("/list")) + `);
const links = (await _browser.find('Item 4', { role: 'link' })).split('\n').slice(1).map(l => /"([^"]+)"/.exec(l)?.[1]);
await _browser.navigate(` + jsString(s.url("/form")) + `);
const fields = (await _browser.read()).split('\n').filter(l => /- (textbox|combobox|checkbox)/.test(l)).map(l => /"([^"]+)"/.exec(l)?.[1]);
return { links, fields };`
			},
		},
	}
	var report strings.Builder
	fmt.Fprintf(&report, "| task (live Chrome) | way | calls | args B | results B | context added, tok | resent, tok |\n|---|---|---|---|---|---|---|\n")
	for _, tk := range tasks {
		for _, way := range []string{"browser tools", "mcp_script"} {
			l, site := liveScripting(t)
			calls := tk.tools(site)
			if way == "mcp_script" {
				calls = []call{{mcpScriptTool, map[string]any{"code": tk.script(site)}}}
			}
			var calln, args, results, resent, history int
			var last string
			for _, c := range calls {
				raw, _ := json.Marshal(map[string]any{"server": browserName, "tool": c.tool, "arguments": c.args})
				var res tools.Result
				if c.tool == mcpScriptTool {
					raw, _ = json.Marshal(c.args)
					res = l.scriptResult(c.args["code"].(string))
				} else {
					res = l.run(string(raw))
				}
				out := said(t, res)
				if res.IsError {
					t.Fatalf("%s %s: %s", tk.name, c.tool, out)
				}
				calln++
				resent += history
				args += len(raw)
				results += len(out)
				history += len(raw) + len(out)
				last = out
			}
			if way == "mcp_script" {
				t.Logf("%s: %s", tk.name, last)
			}
			fmt.Fprintf(&report, "| %s | %s | %d | %d | %d | %d | %d |\n", tk.name, way, calln, args, results, ledger.EstimateTokens(int64(args+results)), ledger.EstimateTokens(int64(resent)))
		}
	}
	t.Log("\n" + report.String())
	if dir := os.Getenv("OMNI_SCRIPT_MEASURE_OUT"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "mcp-script-measure-live.md"), []byte(report.String()), 0o644)
	}
}
