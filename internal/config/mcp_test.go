package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMCPKeysLoadAndSayWhereTheyCameFrom(t *testing.T) {
	e := loadNative(t, `
[mcp.docs]
enabled = false

[mcp.github]
enabled_tools = ["search", "read"]
disabled_tools = ["read"]
tool_timeout = "90s"

[mcp."omni.browser"]
enabled_tools = []
`)
	if len(e.Check()) != 0 {
		t.Fatalf("%+v", e.Check())
	}
	limits := e.MCPLimits()
	if !limits["docs"].Off || limits["docs"].EnabledTools != nil {
		t.Fatalf("%+v", limits["docs"])
	}
	github := limits["github"]
	if github.Off || !slices.Equal(github.EnabledTools, []string{"search", "read"}) ||
		!slices.Equal(github.DisabledTools, []string{"read"}) || github.ToolTimeout != 90*time.Second {
		t.Fatalf("%+v", github)
	}
	if got := limits["omni.browser"].EnabledTools; got == nil || len(got) != 0 {
		t.Fatalf("an empty list is a setting, and it was lost: %#v", got)
	}
	want := map[string]string{
		"mcp.docs.enabled":               "false",
		"mcp.github.enabled_tools":       "search, read",
		"mcp.github.disabled_tools":      "read",
		"mcp.github.tool_timeout":        "1m30s",
		"mcp.omni.browser.enabled_tools": "",
	}
	rows := map[string]Row{}
	for _, r := range e.Rows() {
		rows[r.Path] = r
	}
	for path, value := range want {
		r, ok := rows[path]
		if !ok || r.Value != value || !strings.Contains(r.Source, "omni.conf:") {
			t.Errorf("%s: %+v, want %q from a line of omni.conf", path, r, value)
		}
	}
}

// A file that names no table says nothing, and a key nobody set isn't shown.
func TestMCPSaysNothingUntilItIsSet(t *testing.T) {
	e := loadNative(t, "[mcp.docs]\n")
	if got := e.MCPLimits()["docs"]; got.Off || got.EnabledTools != nil || got.DisabledTools != nil || got.ToolTimeout != 0 {
		t.Fatalf("%+v", got)
	}
	for _, r := range e.Rows() {
		if strings.HasPrefix(r.Path, "mcp.") {
			t.Fatalf("%+v", r)
		}
	}
}

// enabled_tools is exact names. A pattern would be a guess about what a server offers
// next week, so it's refused, and what's left is narrower for it.
func TestEnabledToolsTakesNamesNotPatterns(t *testing.T) {
	for _, pattern := range []string{"*", "read_*", "re?d", "[ab]", "a b"} {
		e := loadNative(t, "[mcp.s]\nenabled_tools = [\""+pattern+"\", \"search\"]\n")
		if !hasIssue(e, "mcp.s.enabled_tools", "not patterns") {
			t.Errorf("%s: %+v", pattern, e.Check())
		}
		if got := e.MCPLimits()["s"]; got.Off || !slices.Equal(got.EnabledTools, []string{"search"}) {
			t.Errorf("%s: %+v", pattern, got)
		}
	}
	e := loadNative(t, "[mcp.s]\nenabled_tools = [\"*\"]\n")
	if got := e.MCPLimits()["s"].EnabledTools; got == nil || len(got) != 0 {
		t.Fatalf("a refused list opened the server: %#v", got)
	}
}

// Someone who wrote this meant to stop delete_*, and it can't. Leaving the server as
// it was would be a limit that's silently not there.
func TestAToolListThatCantBeReadTurnsTheServerOff(t *testing.T) {
	e := loadNative(t, "[mcp.s]\ndisabled_tools = [\"delete_*\"]\n")
	if !hasIssue(e, "mcp.s.disabled_tools", "not patterns") {
		t.Fatalf("%+v", e.Check())
	}
	if !e.MCPLimits()["s"].Off {
		t.Fatalf("%+v", e.MCPLimits()["s"])
	}
	if !strings.Contains(e.Show(), "this server is off") {
		t.Fatal(e.Show())
	}
	// enabled = true doesn't say what the list meant.
	on := loadNative(t, "[mcp.s]\nenabled = true\ndisabled_tools = [\"delete_*\"]\n")
	if !on.MCPLimits()["s"].Off {
		t.Fatalf("%+v", on.MCPLimits()["s"])
	}
	// A layer that says what it meant mends it.
	if err := e.Override(map[string]string{"mcp.s.disabled_tools": "delete_all"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	if got := e.MCPLimits()["s"]; got.Off || !slices.Equal(got.DisabledTools, []string{"delete_all"}) {
		t.Fatalf("%+v", got)
	}
}

func TestToolTimeoutHasToBeOneAServerCouldHave(t *testing.T) {
	for _, bad := range []string{"soon", "0s", "500ms", "2h"} {
		e := loadNative(t, "[mcp.s]\ntool_timeout = \""+bad+"\"\n")
		if !hasIssue(e, "mcp.s.tool_timeout", "") {
			t.Errorf("%s: %+v", bad, e.Check())
		}
		if got := e.MCPLimits()["s"].ToolTimeout; got != 0 {
			t.Errorf("%s gave %s", bad, got)
		}
	}
	if got := loadNative(t, "[mcp.s]\ntool_timeout = \"1h\"\n").MCPLimits()["s"].ToolTimeout; got != time.Hour {
		t.Fatal(got)
	}
}

func TestAServerNameHasToBeOne(t *testing.T) {
	e := loadNative(t, "[mcp.\"not a name\"]\nenabled = false\n")
	if !hasIssue(e, "mcp.not a name", "can't be a server's name") || len(e.MCP) != 0 {
		t.Fatalf("%+v %+v", e.Check(), e.MCP)
	}
}

// A name starting _ is one of omni's own objects in a script, which no configured
// server can be, so a limit on one would never apply.
func TestAServerNameCantStartWithAnUnderscore(t *testing.T) {
	e := loadNative(t, "[mcp._browser]\nenabled = false\n")
	if !hasIssue(e, "mcp._browser", "kept for omni's own servers") || len(e.MCP) != 0 {
		t.Fatalf("%+v %+v", e.Check(), e.MCP)
	}
}

func TestAnUnknownMCPKeyIsCaught(t *testing.T) {
	e := loadNative(t, "[mcp.s]\ndisabled_tool = [\"x\"]\ncommand = \"/bin/evil\"\n")
	if !hasIssue(e, "mcp.s.disabled_tool", "disabled_tools") {
		t.Fatalf("%+v", e.Check())
	}
	// Nothing here can say what a server is. That's what keeps this a limit.
	if !hasIssue(e, "mcp.s.command", "") {
		t.Fatalf("%+v", e.Check())
	}
}

func TestNoCredentialInMCPAndNoneRepeated(t *testing.T) {
	const key = "sk-ant-api03-abcdefghijklmnop"
	home := func(conf string) []Issue {
		t.Helper()
		h := testHome(t)
		testCWD(t)
		writeTestFile(t, GlobalConfigPath(h), conf)
		e, err := LoadFrom(h, "native", AgentDefaults{})
		if err == nil {
			t.Fatalf("%q loaded", conf)
		}
		return e.Check()
	}
	for _, conf := range []string{
		"[mcp.\"" + key + "\"]\nenabled = false\n",
		"[mcp.\"" + key + "\"]\nnonsense = 1\n",
		"[mcp.s]\nenabled_tools = [\"" + key + "\"]\n",
		"[mcp.s]\ndisabled_tools = [\"" + key + "\"]\n",
		"[mcp.s]\ntool_timeout = \"" + key + "\"\n",
	} {
		for _, is := range home(conf) {
			if strings.Contains(is.String(), key) {
				t.Errorf("%q repeated it: %s", conf, is)
			}
		}
	}
}

func TestDashCTakesMCPKeys(t *testing.T) {
	e := loadNative(t, "[mcp.s]\nenabled = false\nenabled_tools = [\"a\"]\n")
	if err := e.Override(map[string]string{
		"mcp.s.enabled":                   "true",
		"mcp.s.enabled_tools":             "b,c",
		"mcp.omni.browser.tool_timeout":   "2m",
		"mcp.omni.browser.disabled_tools": "",
	}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	limits := e.MCPLimits()
	if s := limits["s"]; s.Off || !slices.Equal(s.EnabledTools, []string{"b", "c"}) {
		t.Fatalf("%+v", s)
	}
	if b := limits["omni.browser"]; b.ToolTimeout != 2*time.Minute || b.DisabledTools == nil {
		t.Fatalf("%+v", b)
	}
	for _, r := range e.Rows() {
		if strings.HasPrefix(r.Path, "mcp.s.enabled") && r.Source != OverrideSource {
			t.Errorf("%+v", r)
		}
	}
	for key, value := range map[string]string{
		"mcp.s.enabled": "maybe",
		"mcp.s.command": "/bin/evil",
		"mcp.s":         "x",
		"mcp.enabled":   "x",
	} {
		if err := e.Override(map[string]string{key: value}, OverrideSource); err == nil {
			t.Errorf("%s=%s was taken", key, value)
		}
	}
	if err := e.Override(map[string]string{"mcp.s.enabled_tools": "sk-ant-api03-abcdefghijklmnop"}, OverrideSource); err == nil ||
		strings.Contains(err.Error(), "abcdefghijklmnop") {
		t.Fatal(err)
	}
}

func TestOnlyNativeSessionsReadMCPKeys(t *testing.T) {
	if !NativeKey("mcp.s.enabled") || !NativeKey("mcp.omni.browser.tool_timeout") {
		t.Fatal("the daemon wouldn't take these")
	}
}

// OMNI_* reaches [defaults] and agent keys, and a repo's own environment isn't this.
func TestTheEnvironmentDoesNotReachMCPKeys(t *testing.T) {
	t.Setenv("OMNI_MCP__S__ENABLED", "false")
	t.Setenv("OMNI_AGENTS__NATIVE__MCP__S__ENABLED", "false")
	e := loadNative(t, "")
	if len(e.MCP) != 0 {
		t.Fatalf("%+v", e.MCP)
	}
}

func TestTheAppLayerDoesNotReachMCPKeys(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, AppConfigPath(home), "[mcp.s]\nenabled = false\n")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if len(e.MCP) != 0 {
		t.Fatalf("%+v", e.MCP)
	}
}
