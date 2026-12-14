package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The config schema is small enough to be written out longhand, which means
// the same key is named in five places: the raw structs, applyDefaults /
// applyAgent, the known-path sets, the environment setters, and Rows. Four
// of those five fail *silently* when a key is missing from them — a key
// absent from knownAgentPaths is reported to the user as a typo, one absent
// from setRawAgentField is quietly ignored by OMNI_* — so the tests here,
// not the reader, are what keep them in step.
//
// They work off reflection over the raw structs, which are the wire format,
// and drive the real functions rather than any description of them.

// nonScalarKeys are carried by the raw structs but are not scalar settings:
// their merge, validation, and display rules are per-key. See applyRoutes,
// applyEnv, and backend.go.
var nonScalarKeys = map[string]bool{"route": true, "env": true, "provider_max_inflight": true, "headers": true, "models": true, "env.set": true}

// probes gives each scalar key a value that is valid and different from its
// built-in default, so "it round-tripped" cannot be confused with "it was
// never touched".
var probes = map[string]string{
	"mode":            "off",
	"redact":          "false",
	"record.enabled":  "true",
	"binary":          "/probe/binary",
	"upstream":        "https://probe.example",
	"listen_port":     "8787",
	"chatgpt_routing": "true",
}

// nativeProbes and modelProbes are probes for [native] and a [models.<glob>] table.
var nativeProbes = map[string]string{
	"model":              "probe-model",
	"backend":            "probe-backend",
	"max_inflight":       "3",
	"max_depth":          "4",
	"tree_max_tokens":    "5",
	"tree_max_minutes":   "6",
	"tree_max_tasks":     "6",
	"max_steps":          "7",
	"image_long_edge":    "1000",
	"compact_at_percent": "8",
	"max_skills":         "9",
	"max_skill_bytes":    "10",
	"subagent_model":     "probe-child",
}

var modelProbes = map[string]string{
	"context_window":    "1000",
	"max_output_tokens": "10",
	"reasoning_effort":  "high",
	"thinking":          "false",
	"images":            "true",
	"price_input":       "2.5",
	"price_output":      "12.5",
	"price_cache_read":  "0.25",
	"price_cache_write": "3.125",
}

// backendProbes are probes for what -c can set of a [backends.<name>] table. Every
// other key of one says where prompts go, or what with, so nothing but a file sets it.
var backendProbes = map[string]string{
	"max_attempts":        "9",
	"retry_budget":        "7m0s",
	"stream_idle_timeout": "8m0s",
}

// mcpProbes are probes for a [mcp.<id>] table. The value is what -c takes.
var mcpProbes = map[string]string{
	"enabled":        "false",
	"enabled_tools":  "probe_one,probe_two",
	"disabled_tools": "probe_three",
	"tool_timeout":   "7m0s",
}

// budgetProbes are probes for [budget].
var budgetProbes = map[string]string{
	"wake_day_max_wakes":       "3",
	"wake_day_max_tokens":      "99",
	"message_max_hops":         "12",
	"channel_day_max_messages": "90",
	"channel_day_max_tokens":   "999",
	"message_max_bytes":        "4096",
	"session_max_tokens":       "11",
	"session_max_dollars":      "1.5",
	"day_max_tokens":           "12",
	"day_max_dollars":          "2.5",
	"session_max_minutes":      "13",
}

// sandboxProbes are probes for [sandbox]. The value is what -c takes.
var sandboxProbes = map[string]string{
	"env.inherit": "PROBE_ONE,PROBE_TWO",
	"env.exclude": "PROBE_*",
	"network":     "true",
}

// tomlLeafPaths walks a raw config struct the way BurntSushi/toml decodes
// into it and returns every dotted key it can carry.
func tomlLeafPaths(t *testing.T, typ reflect.Type, prefix string) []string {
	t.Helper()
	var out []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		tag := f.Tag.Get("toml")
		if tag == "" || tag == "-" {
			t.Fatalf("%s.%s has no toml tag", typ.Name(), f.Name)
		}
		path := tag
		if prefix != "" {
			path = prefix + "." + tag
		}
		if f.Type.Kind() == reflect.Struct {
			out = append(out, tomlLeafPaths(t, f.Type, path)...)
			continue
		}
		out = append(out, path)
	}
	return out
}

func scalarKeys(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	var out []string
	for _, p := range tomlLeafPaths(t, typ, "") {
		if !nonScalarKeys[p] {
			out = append(out, p)
		}
	}
	return out
}

// TestSchemaIsConsistent fails if a key exists on the wire but some
// derivation has not heard about it — or if a derivation names a key the
// wire format does not have.
func TestSchemaIsConsistent(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawDefaults{}))
		for _, k := range keys {
			if !knownDefaultsPaths[k] {
				t.Errorf("rawDefaults carries %q but knownDefaultsPaths omits it — "+
					"the user would be told it is an unknown key", k)
			}
			var d rawDefaults
			if known, err := setRawDefaultsField(&d, k, probes[k]); !known || err != nil {
				t.Errorf("setRawDefaultsField(%q) known=%v err=%v — OMNI_%s and CLI "+
					"overrides would silently ignore it", k, known, err, strings.ToUpper(k))
			}
		}
		for k := range knownDefaultsPaths {
			if !contains(keys, k) {
				t.Errorf("knownDefaultsPaths names %q but rawDefaults has no such field", k)
			}
		}
	})

	t.Run("agent", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawAgent{}))
		for _, k := range keys {
			if !knownAgentPaths[k] {
				t.Errorf("rawAgent carries %q but knownAgentPaths omits it", k)
			}
			var a rawAgent
			if known, err := setRawAgentField(&a, k, probes[k]); !known || err != nil {
				t.Errorf("setRawAgentField(%q) known=%v err=%v", k, known, err)
			}
		}
		for k := range knownAgentPaths {
			if !contains(keys, k) {
				t.Errorf("knownAgentPaths names %q but rawAgent has no such field", k)
			}
		}
	})

	t.Run("native", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawNative{}))
		for _, k := range keys {
			if !knownNativePaths[k] {
				t.Errorf("rawNative carries %q but knownNativePaths omits it", k)
			}
			var n rawNative
			known, err := setRawNativeField(&n, k, nativeProbes[k])
			if omniConfOnly("native." + k) {
				if known {
					t.Errorf("%s can be set from the command line", k)
				}
				continue
			}
			if !known || err != nil {
				t.Errorf("setRawNativeField(%q) known=%v err=%v", k, known, err)
			}
		}
		for k := range knownNativePaths {
			if !contains(keys, k) {
				t.Errorf("knownNativePaths names %q but rawNative has no such field", k)
			}
		}
	})

	t.Run("models", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawModel{}))
		for _, k := range keys {
			if !knownModelPaths[k] {
				t.Errorf("rawModel carries %q but knownModelPaths omits it", k)
			}
			var m rawModel
			if known, err := setRawModelField(&m, k, modelProbes[k]); !known || err != nil {
				t.Errorf("setRawModelField(%q) known=%v err=%v", k, known, err)
			}
		}
		for k := range knownModelPaths {
			if !contains(keys, k) {
				t.Errorf("knownModelPaths names %q but rawModel has no such field", k)
			}
		}
	})

	t.Run("backends", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawBackend{}))
		for _, k := range keys {
			if !knownBackendPaths[k] {
				t.Errorf("rawBackend carries %q but knownBackendPaths omits it", k)
			}
			var b rawBackend
			known, err := setRawBackendField(&b, k, backendProbes[k])
			probe, settable := backendProbes[k]
			if !settable {
				if known {
					t.Errorf("%s can be set from the command line", k)
				}
				continue
			}
			if !known || err != nil {
				t.Errorf("setRawBackendField(%q, %q) known=%v err=%v", k, probe, known, err)
			}
		}
		for k := range knownBackendPaths {
			if !contains(keys, k) {
				t.Errorf("knownBackendPaths names %q but rawBackend has no such field", k)
			}
		}
	})

	t.Run("sandbox", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawSandbox{}))
		for _, k := range keys {
			if !knownSandboxPaths[k] {
				t.Errorf("rawSandbox carries %q but knownSandboxPaths omits it", k)
			}
			var s rawSandbox
			known, err := setRawSandboxField(&s, k, sandboxProbes[k])
			if omniConfOnly("sandbox." + k) {
				if known {
					t.Errorf("%s can be set from the command line", k)
				}
			} else if !known || err != nil {
				t.Errorf("setRawSandboxField(%q) known=%v err=%v", k, known, err)
			}
			if !NativeKey("sandbox." + k) {
				t.Errorf("sandbox.%s isn't a key the daemon takes", k)
			}
		}
		for k := range knownSandboxPaths {
			if !contains(keys, k) {
				t.Errorf("knownSandboxPaths names %q but rawSandbox has no such field", k)
			}
		}
		for _, w := range knownSandboxWildcards {
			if !contains(tomlLeafPaths(t, reflect.TypeOf(rawSandbox{}), ""), w) {
				t.Errorf("knownSandboxWildcards names %q but rawSandbox has no such field", w)
			}
		}
	})

	t.Run("mcp", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawMCP{}))
		for _, k := range keys {
			if !knownMCPPaths[k] {
				t.Errorf("rawMCP carries %q but knownMCPPaths omits it", k)
			}
			var m rawMCP
			if known, err := setRawMCPField(&m, k, mcpProbes[k]); !known || err != nil {
				t.Errorf("setRawMCPField(%q) known=%v err=%v", k, known, err)
			}
			if !NativeKey("mcp.x." + k) {
				t.Errorf("mcp.x.%s isn't a key the daemon takes", k)
			}
		}
		for k := range knownMCPPaths {
			if !contains(keys, k) {
				t.Errorf("knownMCPPaths names %q but rawMCP has no such field", k)
			}
		}
	})

	t.Run("budget", func(t *testing.T) {
		keys := scalarKeys(t, reflect.TypeOf(rawBudget{}))
		for _, k := range keys {
			if !knownBudgetPaths[k] {
				t.Errorf("rawBudget carries %q but knownBudgetPaths omits it", k)
			}
			var b rawBudget
			if known, err := setRawBudgetField(&b, k, budgetProbes[k]); !known || err != nil {
				t.Errorf("setRawBudgetField(%q) known=%v err=%v", k, known, err)
			}
			if !NativeKey("budget." + k) {
				t.Errorf("budget.%s isn't a key the daemon takes", k)
			}
		}
		for k := range knownBudgetPaths {
			if !contains(keys, k) {
				t.Errorf("knownBudgetPaths names %q but rawBudget has no such field", k)
			}
		}
	})

	t.Run("every key has a probe", func(t *testing.T) {
		for _, typ := range []reflect.Type{reflect.TypeOf(rawDefaults{}), reflect.TypeOf(rawAgent{})} {
			for _, k := range scalarKeys(t, typ) {
				if _, ok := probes[k]; !ok {
					t.Errorf("no probe value for %q — add one when adding a key", k)
				}
			}
		}
	})
}

// TestSchemaRoundTrips drives each key through the textual path environment
// variables and CLI flags use, and checks the value arrives in Effective and
// is displayed. It also checks that setting one key moves *only* that key:
// an apply branch that assigns to a neighbouring field of the same type is a
// copy-paste error the compiler cannot catch, and every bool here has the
// same type.
func TestSchemaRoundTrips(t *testing.T) {
	loc := func(string) string { return "(probe)" }

	check := func(t *testing.T, shape, key string, e *Effective, issues []Issue) {
		t.Helper()
		for _, is := range issues {
			t.Fatalf("%s: unexpected issue setting %s: %s", shape, key, is)
		}
		var moved []Row
		for _, r := range e.Rows() {
			if r.Source == "(probe)" {
				moved = append(moved, r)
			}
		}
		if len(moved) == 0 {
			t.Fatalf("%s: setting %s changed nothing that `config show` reports", shape, key)
		}
		if len(moved) > 1 {
			t.Fatalf("%s: setting %s moved %d keys (%v) — an apply branch writes to the wrong field",
				shape, key, len(moved), moved)
		}
		if moved[0].Path != key {
			t.Fatalf("%s: setting %s moved %q instead", shape, key, moved[0].Path)
		}
		if !strings.Contains(moved[0].Value, probes[key]) {
			t.Errorf("%s: %s = %s, want a value derived from %q",
				shape, key, moved[0].Value, probes[key])
		}
	}

	for _, k := range scalarKeys(t, reflect.TypeOf(rawDefaults{})) {
		t.Run("defaults/"+k, func(t *testing.T) {
			var d rawDefaults
			if _, err := setRawDefaultsField(&d, k, probes[k]); err != nil {
				t.Fatalf("setRawDefaultsField: %v", err)
			}
			e := builtinDefaults("claude")
			var issues []Issue
			applyDefaults(e, d, loc, &issues)
			check(t, "defaults", k, e, issues)
		})
	}

	for _, k := range scalarKeys(t, reflect.TypeOf(rawAgent{})) {
		t.Run("agent/"+k, func(t *testing.T) {
			var a rawAgent
			if _, err := setRawAgentField(&a, k, probes[k]); err != nil {
				t.Fatalf("setRawAgentField: %v", err)
			}
			e := builtinDefaults("claude")
			var issues []Issue
			applyAgent(e, a, loc, &issues)
			check(t, "agent", k, e, issues)
		})
	}

	// These go by a different path in Rows from the one a probe is under, so each
	// checks by name.
	moved := func(t *testing.T, e *Effective, issues []Issue, want, probe string) {
		t.Helper()
		var got []Row
		for _, r := range e.Rows() {
			if r.Source == "(probe)" {
				got = append(got, r)
			}
		}
		if len(issues) != 0 || len(got) != 1 || got[0].Path != want || !strings.Contains(got[0].Value, probe) {
			t.Fatalf("setting %s moved %+v (issues %v)", want, got, issues)
		}
	}
	for _, k := range scalarKeys(t, reflect.TypeOf(rawNative{})) {
		if omniConfOnly("native." + k) {
			continue
		}
		t.Run("native/"+k, func(t *testing.T) {
			var n rawNative
			if _, err := setRawNativeField(&n, k, nativeProbes[k]); err != nil {
				t.Fatal(err)
			}
			e := builtinDefaults("native")
			var issues []Issue
			applyNative(e, n, loc, &issues)
			moved(t, e, issues, "native."+k, nativeProbes[k])
		})
	}
	for k, probe := range backendProbes {
		t.Run("backends/"+k, func(t *testing.T) {
			var b rawBackend
			if _, err := setRawBackendField(&b, k, probe); err != nil {
				t.Fatal(err)
			}
			e := builtinDefaults("native")
			e.Backends.V = map[string]Backend{"b": {Name: "b", BaseURL: "http://127.0.0.1:1", Source: "(file)"}}
			var issues []Issue
			if err := applyBackendOverrides(e, map[string]rawBackend{"b": b}, loc); err != nil {
				t.Fatal(err)
			}
			moved(t, e, issues, "backends.b."+k, probe)
		})
	}
	for k, probe := range mcpProbes {
		t.Run("mcp/"+k, func(t *testing.T) {
			var m rawMCP
			if _, err := setRawMCPField(&m, k, probe); err != nil {
				t.Fatal(err)
			}
			e := builtinDefaults("native")
			var issues []Issue
			applyMCP(e, map[string]rawMCP{"s": m}, loc, &issues)
			moved(t, e, issues, "mcp.s."+k, strings.ReplaceAll(probe, ",", ", "))
		})
	}
	for k, probe := range budgetProbes {
		t.Run("budget/"+k, func(t *testing.T) {
			var b rawBudget
			if _, err := setRawBudgetField(&b, k, probe); err != nil {
				t.Fatal(err)
			}
			e := builtinDefaults("native")
			var issues []Issue
			applyBudget(e, b, loc, &issues)
			moved(t, e, issues, "budget."+k, probe)
		})
	}
	for k, probe := range sandboxProbes {
		t.Run("sandbox/"+k, func(t *testing.T) {
			var s rawSandbox
			if _, err := setRawSandboxField(&s, k, probe); err != nil {
				t.Fatal(err)
			}
			e := builtinDefaults("native")
			var issues []Issue
			applySandbox(e, s, loc, &issues)
			moved(t, e, issues, "sandbox."+k, strings.ReplaceAll(probe, ",", ", "))
		})
	}
	t.Run("sandbox/env.set", func(t *testing.T) {
		var s rawSandbox
		if _, err := setRawSandboxField(&s, "env.set.PROBE", "value"); err != nil {
			t.Fatal(err)
		}
		e := builtinDefaults("native")
		var issues []Issue
		applySandbox(e, s, loc, &issues)
		moved(t, e, issues, "sandbox.env.set.PROBE", "value")
	})
	for _, k := range scalarKeys(t, reflect.TypeOf(rawModel{})) {
		t.Run("models/"+k, func(t *testing.T) {
			var m rawModel
			if _, err := setRawModelField(&m, k, modelProbes[k]); err != nil {
				t.Fatal(err)
			}
			e := builtinDefaults("native")
			var issues []Issue
			applyModels(e, map[string]rawModel{"g*": m}, loc, &issues)
			moved(t, e, issues, "models.g*."+k, modelProbes[k])
		})
	}
}

// TestProjectScopeIsMinimal pins the ./.omni.conf allowlist. The project
// layer is untrusted input — a repo you cd into and did not write — so
// widening it is a security decision that must be made deliberately. If this
// fails, read loadProjectConfig before changing the expectation.
func TestProjectScopeIsMinimal(t *testing.T) {
	for _, allowed := range []string{"read_only", "policy"} {
		if !projectAllowedPath(allowed) {
			t.Errorf("%q should be settable from ./.omni.conf", allowed)
		}
	}
	// Everything else the schema has must stay out.
	for _, k := range scalarKeys(t, reflect.TypeOf(rawAgent{})) {
		if projectAllowedPath(k) {
			t.Errorf("%q is writable from ./.omni.conf — this is the untrusted-input boundary", k)
		}
	}
	// Named explicitly because they are security-sensitive. record.enabled is here
	// because a repo that could switch recording on would be deciding to
	// write your prompts — its own source included — to disk for you.
	for _, forbidden := range []string{"binary", "upstream", "redact", "record.enabled", "chatgpt_routing", "mode", "route", "route.0.model"} {
		if projectAllowedPath(forbidden) {
			t.Errorf("%q is writable from ./.omni.conf", forbidden)
		}
	}
}

func contains(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

func TestLoadProjectReadOnly(t *testing.T) {
	dir := t.TempDir()
	if got, err := LoadProjectReadOnly(dir); got != nil || err != nil {
		t.Errorf("no file: %v, %v", got, err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(ProjectConfigPath(dir), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("mode = \"off\"\n")
	if got, err := LoadProjectReadOnly(dir); got != nil || err != nil {
		t.Errorf("no key: %v, %v", got, err)
	}
	write("mode = \"off\"\nread_only = [\"vendor\", \"docs\"]\n")
	got, err := LoadProjectReadOnly(dir)
	if err != nil || !slices.Equal(got, []string{"vendor", "docs"}) {
		t.Errorf("got %v, %v", got, err)
	}
	write("read_only = \"vendor\"\n")
	if _, err := LoadProjectReadOnly(dir); err == nil {
		t.Error("a string was accepted")
	}
}

// read_only is allowed in the file, so `omni config check` must not warn about
// it, and must report a value that can't be used.
func TestProjectReadOnlyInConfigCheck(t *testing.T) {
	for _, tc := range []struct {
		content string
		bad     bool
	}{
		{"read_only = [\"vendor\"]\n", false},
		{"read_only = 7\n", true},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, ProjectConfigName)
		if err := os.WriteFile(path, []byte(tc.content), 0o644); err != nil {
			t.Fatal(err)
		}
		_, fl, err := loadProjectConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(fl.issues) != 0; got != tc.bad {
			t.Errorf("%q: issues = %+v", tc.content, fl.issues)
		}
	}
}

// Only the one list is ever looked at, however it is misused.
func TestLoadProjectPolicy(t *testing.T) {
	dir := t.TempDir()
	if got, err := LoadProjectPolicy(dir); got != nil || err != nil {
		t.Fatalf("no file: %v, %v", got, err)
	}
	path := ProjectConfigPath(dir)
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("read_only = [\"tool bash * deny\"]\n")
	if got, err := LoadProjectPolicy(dir); got != nil || err != nil {
		t.Fatalf("only read_only: %v, %v", got, err)
	}
	write("policy = [\"tool bash * deny\", \"peer * * ask\"]\n")
	got, err := LoadProjectPolicy(dir)
	if err != nil || len(got) != 2 || got[1] != "peer * * ask" {
		t.Fatalf("%v, %v", got, err)
	}
	write("policy = \"tool bash * deny\"\n")
	if _, err := LoadProjectPolicy(dir); err == nil {
		t.Fatal("no error for a policy that isn't a list, so the rules in it are lost")
	}
}
