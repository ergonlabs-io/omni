package config

import (
	"slices"
	"strings"
	"testing"
)

func layer(settings string) *ProjectLayer {
	return &ProjectLayer{ID: "prj_TEST", Name: "shop", Settings: settings}
}

// TestSevenLayers stacks every layer for one key and checks each higher one wins,
// with the project layer below OMNI_*. A repo's file can't set mode, so it is no
// step here.
func TestSevenLayers(t *testing.T) {
	home := testHome(t)
	cwd := testCWD(t)
	testUnsetEnv(t, "OMNI_MODE")
	load := func(step string, ps *ProjectLayer) *Effective {
		t.Helper()
		e, err := LoadFromWith(home, "claude", AgentDefaults{}, LoadOptions{Project: ps})
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return e
	}
	want := func(step string, e *Effective, mode Mode, source string) {
		t.Helper()
		if e.Mode.V != mode || !strings.Contains(e.Mode.Source, source) {
			t.Fatalf("%s: mode = %+v, want %s from %q", step, e.Mode, mode, source)
		}
	}

	want("1 built-in", load("1", nil), ModeRecord, builtinSource)

	writeTestFile(t, GlobalConfigPath(home), "[defaults]\nmode = \"off\"\n")
	want("2 global", load("2", nil), ModeOff, "omni.conf")

	writeTestFile(t, GlobalConfigPath(home), "[defaults]\nmode = \"off\"\n\n[agents.claude]\nmode = \"record\"\n")
	e := load("3", nil)
	want("3 per-agent", e, ModeRecord, "omni.conf")

	writeTestFile(t, ProjectConfigPath(cwd), "mode = \"off\"\n")
	want("4 repo, ignored", load("4", nil), ModeRecord, "omni.conf")

	e = load("5", layer("mode = \"off\"\n"))
	want("5 project", e, ModeOff, "project settings of shop (prj_TEST)")

	t.Setenv("OMNI_MODE", "off")
	t.Setenv("OMNI_MODE", "record")
	e = load("6", layer("mode = \"off\"\n"))
	want("6 env", e, ModeRecord, "$OMNI_MODE")

	if err := e.Override(map[string]string{"mode": "off"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	want("7 command line", e, ModeOff, OverrideSource)
}

// TestRepoAndProjectDisagree: a repo's file says mode and routes, which it can't,
// and the project's settings, which a person wrote, say routes. Only theirs count.
func TestRepoAndProjectDisagree(t *testing.T) {
	home := testHome(t)
	cwd := testCWD(t)
	writeTestFile(t, ProjectConfigPath(cwd), `
mode = "off"

[[route]]
match = "claude-opus-*"
model = "claude-haiku-4"
`)
	e, err := LoadFromWith(home, "claude", AgentDefaults{}, LoadOptions{Project: layer(`
[[route]]
match = "claude-opus-*"
model = "claude-sonnet-5"
`)})
	if err != nil {
		t.Fatal(err)
	}
	if e.Mode.V != ModeRecord || strings.Contains(e.Mode.Source, ".omni.conf") {
		t.Errorf("mode = %+v, want the default: a repo can't set mode", e.Mode)
	}
	if len(e.Routes.V) != 1 || e.Routes.V[0].Model != "claude-sonnet-5" || !IsProjectSource(e.Routes.V[0].Source) {
		t.Errorf("routes = %+v, want only the project's rule", e.Routes.V)
	}
}

// TestProjectNativeSettings checks native keys go between omni.conf and -c, and that
// explain names the project.
func TestProjectNativeSettings(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[native]\nmodel = \"global-model\"\nmax_steps = 50\n\n[budget]\nsession_max_dollars = 2\n")
	e, err := LoadFromWith(home, NativeAgentName, AgentDefaults{}, LoadOptions{Project: layer(`
[native]
model = "project-model"
subagent_model = "child-model"

[budget]
session_max_dollars = 5
`)})
	if err != nil {
		t.Fatal(err)
	}
	if e.NativeModel.V != "project-model" || e.NativeModel.Source != "project settings of shop (prj_TEST)" {
		t.Errorf("native.model = %+v", e.NativeModel)
	}
	if e.NativeMaxSteps.V != 50 {
		t.Errorf("native.max_steps = %+v, want omni.conf's, which the project doesn't set", e.NativeMaxSteps)
	}
	if e.BudgetSessionDollars.V != 5 {
		t.Errorf("budget = %+v", e.BudgetSessionDollars)
	}
	if !strings.Contains(e.Show(), "project settings of shop (prj_TEST)") {
		t.Errorf("config show doesn't name the project:\n%s", e.Show())
	}
	if err := e.Override(map[string]string{"native.model": "flag-model"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	if e.NativeModel.V != "flag-model" {
		t.Errorf("-c lost to the project: %+v", e.NativeModel)
	}
}

// TestProjectCantTurnNetworkBackOn is a global network-off holding.
func TestProjectCantTurnNetworkBackOn(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	ps := layer("[sandbox]\nnetwork = true\n")

	e, err := LoadFromWith(home, NativeAgentName, AgentDefaults{}, LoadOptions{Project: ps})
	if err != nil {
		t.Fatal(err)
	}
	if !e.SandboxNetwork.V {
		t.Fatalf("with nothing in omni.conf the project can turn the network on: %+v", e.SandboxNetwork)
	}

	writeTestFile(t, GlobalConfigPath(home), "[sandbox]\nnetwork = false\n")
	e, err = LoadFromWith(home, NativeAgentName, AgentDefaults{}, LoadOptions{Project: ps})
	if err != nil {
		t.Fatal(err)
	}
	if e.SandboxNetwork.V || !strings.Contains(e.SandboxNetwork.Source, "omni.conf") {
		t.Fatalf("network = %+v, want omni.conf's off", e.SandboxNetwork)
	}
	if len(e.Tightened) != 1 || e.Tightened[0].Path != "sandbox.network" {
		t.Fatalf("tightened = %+v", e.Tightened)
	}
	if !strings.Contains(e.Show(), "kept tighter") {
		t.Errorf("explain doesn't say the project's value lost:\n%s", e.Show())
	}
}

// TestProjectCantUndoDeniedTools is a global table's denied tools and turned-off
// server holding.
func TestProjectCantUndoDeniedTools(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), `
[mcp.docs]
disabled_tools = ["delete"]
enabled_tools = ["read", "delete", "search"]

[mcp.web]
enabled = false
`)
	e, err := LoadFromWith(home, NativeAgentName, AgentDefaults{}, LoadOptions{Project: layer(`
[mcp.docs]
disabled_tools = ["write"]
enabled_tools = ["read", "write"]

[mcp.web]
enabled = true
`)})
	if err != nil {
		t.Fatal(err)
	}
	limits := e.MCPLimits()
	if got := limits["docs"].DisabledTools; !slices.Equal(got, []string{"delete", "write"}) {
		t.Errorf("disabled = %v, want both layers' tools", got)
	}
	if got := limits["docs"].EnabledTools; !slices.Equal(got, []string{"read"}) {
		t.Errorf("enabled = %v, want only what both allow", got)
	}
	if !limits["web"].Off {
		t.Error("the project turned back on a server omni.conf turned off")
	}
	if len(e.Tightened) != 3 {
		t.Errorf("tightened = %v", e.Tightened)
	}
}

func TestParseProjectSettingsRefuses(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"[native]\nmodle = \"x\"\n", "did you mean: native.model"},
		{"[backends.mine]\nbase_url = \"http://x\"\n", "[backends] tables"},
		{"[native]\nallow_real_credentials = true\n", "read from ~/.omni/omni.conf and nowhere else"},
		{"[native]\nfirst_party_servers = [\"browser\"]\n", "nowhere else"},
		{"[sandbox]\nexternal = true\n", "nowhere else"},
		{"[native]\nmax_inflight = 3\n", "provider account"},
		{"[sessions]\nretention_days = 3\n", "[sessions] table"},
		{"[audit]\nenabled = true\n", "[audit] table"},
		{"binary = \"/tmp/claude\"\n", "[agents.<name>]"},
		{"[budget]\nmessage_max_hops = 3\n", "messages between sessions"},
		{"[native]\nmodel = \"sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789\"\n", "credential"},
		{"[native]\nmax_steps = 0\n", "out of range"},
		{"[native]\nmax_steps = \"lots\"\n", "max_steps"},
		{"[sandbox]\nwritable = [\"relative/path\"]\n", "not an absolute path"},
		{"[schedule]\non_missed = \"later\"\n", "run or skip"},
		{"nonsense = 1\n", "unknown config key"},
		{"[models.m]\nprice_input = 1\nprice_output = 2\n", "same in every project"},
	} {
		_, err := ParseProjectSettings(c.text)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want %q", c.text, err, c.want)
		}
	}
	ok := `
mode = "record"
bridge = true
nudge = true
read_only = ["vendor"]
policy = ["tool bash * ask"]

[[route]]
match = "a*"
backend = "mine"

[native]
model = "m"
max_depth = 1

[models."gpt-5.1*"]
context_window = 1000

[sandbox]
network = true
writable = ["/tmp/x"]

[sandbox.env]
inherit = ["LANG"]

[sandbox.env.set]
LC_ALL = "C"

[mcp."my.server"]
disabled_tools = ["x"]

[budget]
session_max_dollars = 3

[schedule]
time_zone = "Europe/London"
on_missed = "skip"
expires_in = "48h"
`
	ps, err := ParseProjectSettings(ok)
	if err != nil {
		t.Fatal(err)
	}
	if !ps.Bridge() || !ps.Nudge() || ps.Model() != "m" || !slices.Equal(ps.ReadOnly(), []string{"vendor"}) {
		t.Errorf("parsed = %+v", ps.raw)
	}
}

func TestSetAndUnsetProjectSetting(t *testing.T) {
	text, err := SetProjectSetting("", "native.model", "claude-sonnet-5")
	if err != nil {
		t.Fatal(err)
	}
	if text, err = SetProjectSetting(text, "budget.session_max_dollars", "2.5"); err != nil {
		t.Fatal(err)
	}
	if text, err = SetProjectSetting(text, "models.gpt-5.1*.context_window", "1000"); err != nil {
		t.Fatal(err)
	}
	if text, err = SetProjectSetting(text, "read_only", `["vendor", "docs"]`); err != nil {
		t.Fatal(err)
	}
	ps, err := ParseProjectSettings(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if ps.Model() != "claude-sonnet-5" || *ps.raw.Budget.SessionMaxDollars != 2.5 || *ps.raw.Models["gpt-5.1*"].ContextWindow != 1000 {
		t.Errorf("settings = %s", text)
	}
	if _, err := SetProjectSetting(text, "native.max_inflight", "3"); err == nil {
		t.Error("set a key that stays global")
	}
	if _, err := SetProjectSetting(text, "models.m.price_input", "3"); err == nil {
		t.Error("set a price for one project")
	}
	if text, err = UnsetProjectSetting(text, "models.gpt-5.1*.context_window"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "models") {
		t.Errorf("an emptied table stayed:\n%s", text)
	}
	if v, ok, _ := ProjectSettingValue(text, "native.model"); !ok || v != "claude-sonnet-5" {
		t.Errorf("value = %v %v", v, ok)
	}
}

func TestProjectLoosenings(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	paths := func(old, new string) []string {
		t.Helper()
		got, err := ProjectLoosenings(home, old, new)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range got {
			out = append(out, l.Path)
		}
		return out
	}
	for _, c := range []struct {
		old, new string
		want     []string
	}{
		// The bridge is on by default: off takes the gate away, and back on lets sessions
		// message others, so either way is a loosening, and saying what's already so isn't.
		{"", "bridge = true\n", nil},
		{"bridge = true\n", "", nil},
		{"", "bridge = false\n", []string{"bridge"}},
		{"bridge = false\n", "", []string{"bridge"}},
		{"bridge = false\n", "bridge = true\n", []string{"bridge"}},
		{"", "[sandbox]\nnetwork = true\n", []string{"sandbox.network"}},
		{"", "[sandbox]\nwritable = [\"/tmp/a\"]\n", []string{"sandbox.writable"}},
		{"[budget]\nsession_max_dollars = 2\n", "[budget]\nsession_max_dollars = 5\n", []string{"budget.session_max_dollars"}},
		{"[budget]\nsession_max_dollars = 2\n", "", []string{"budget.session_max_dollars"}},
		{"[budget]\nsession_max_dollars = 5\n", "[budget]\nsession_max_dollars = 2\n", nil},
		{"", "policy = [\"tool bash * allow\"]\n", []string{"policy"}},
		{"policy = [\"tool bash * deny\"]\n", "", []string{"policy"}},
		{"read_only = [\"vendor\"]\n", "", []string{"read_only"}},
		{"", "[native]\nmax_depth = 5\n", []string{"native.max_depth"}},
		{"", "[native]\nmodel = \"other\"\n", nil},
	} {
		if got := paths(c.old, c.new); !slices.Equal(got, c.want) {
			t.Errorf("%q → %q: loosens %v, want %v", c.old, c.new, got, c.want)
		}
	}

	// A network omni.conf keeps off can't be turned on, so asking isn't loosening.
	writeTestFile(t, GlobalConfigPath(home), "[sandbox]\nnetwork = false\n")
	if got := paths("", "[sandbox]\nnetwork = true\n"); len(got) != 0 {
		t.Errorf("loosens %v under omni.conf's network off", got)
	}
}
