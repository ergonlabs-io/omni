package config

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMostSpecificGlobWinsEachKey(t *testing.T) {
	e := loadNative(t, `
[models."*"]
context_window = 100
reasoning_effort = "low"

[models."claude-*"]
context_window = 200
max_output_tokens = 20

[models."claude-opus-*"]
context_window = 300

[models."claude-opus-5"]
reasoning_effort = "high"
`)
	for _, tc := range []struct {
		model string
		want  ModelSettings
	}{
		{"claude-opus-5", ModelSettings{300, 20, "high", nil, nil}},
		{"claude-opus-4", ModelSettings{300, 20, "low", nil, nil}},
		{"claude-haiku", ModelSettings{200, 20, "low", nil, nil}},
		{"gpt-5", ModelSettings{100, 0, "low", nil, nil}},
	} {
		if got := e.ModelSettings(tc.model); got != tc.want {
			t.Errorf("%s = %+v, want %+v", tc.model, got, tc.want)
		}
	}
}

func TestATieResolvesTheSameWayEveryRun(t *testing.T) {
	e := loadNative(t, "[models.\"gpt-5*\"]\ncontext_window = 1\n[models.\"gpt-?5\"]\ncontext_window = 2\n[models.\"gpt-*5\"]\ncontext_window = 3\n")
	for range 50 {
		if got := e.ModelSettings("gpt-55").ContextWindow; got != 3 {
			t.Fatalf("got %d: \"gpt-*5\" sorts first among equals", got)
		}
	}
}

func TestAnExactNameBeatsTheSameNameWithAWildcard(t *testing.T) {
	e := loadNative(t, "[models.\"m*\"]\ncontext_window = 1\n[models.m]\ncontext_window = 2\n")
	if got := e.ModelSettings("m").ContextWindow; got != 2 {
		t.Fatalf("got %d", got)
	}
}

func TestAnUnknownModelHasNoSettings(t *testing.T) {
	e := loadNative(t, "[models.\"claude-*\"]\ncontext_window = 1000000\n")
	if got := e.ModelSettings("gpt-5"); got != (ModelSettings{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestModelKeysShowWithProvenance(t *testing.T) {
	e := loadNative(t, "[models.\"claude-opus-4.5*\"]\ncontext_window = 1000\nmax_output_tokens = 10\nreasoning_effort = \"high\"\n")
	if len(e.Check()) != 0 {
		t.Fatalf("issues: %v", e.Check())
	}
	rows := map[string]Row{}
	for _, r := range e.Rows() {
		rows[r.Path] = r
	}
	for key, line := range map[string]int{"context_window": 2, "max_output_tokens": 3, "reasoning_effort": 4} {
		r, ok := rows["models.claude-opus-4.5*."+key]
		if !ok || !strings.HasSuffix(r.Source, fmt.Sprintf("omni.conf:%d", line)) {
			t.Errorf("%s = %+v", key, r)
		}
	}
}

func TestBadModelValuesAreRefused(t *testing.T) {
	e := loadNative(t, `
[models.m]
context_window = 0
max_output_tokens = -1
reasoning_effort = "loud"
`)
	for _, key := range []string{"context_window", "max_output_tokens", "reasoning_effort"} {
		if !hasIssue(e, "models.m."+key, "") {
			t.Errorf("%s went unnoticed: %+v", key, e.Check())
		}
	}
	if !e.HasErrors() {
		t.Fatal("not an error")
	}
	if got := e.ModelSettings("m"); got != (ModelSettings{}) {
		t.Fatalf("a bad value was kept: %+v", got)
	}
}

func TestAReplyHasToFitItsWindow(t *testing.T) {
	e := loadNative(t, "[models.m]\ncontext_window = 100\nmax_output_tokens = 100\n")
	if !hasIssue(e, "models.m.max_output_tokens", "doesn't fit") {
		t.Fatalf("%+v", e.Check())
	}
}

func TestAModelTypoIsReported(t *testing.T) {
	e := loadNative(t, "[models.m]\ncontext_windw = 100\n")
	if !hasIssue(e, "models.m.context_windw", "did you mean: context_window") {
		t.Fatalf("%+v", e.Check())
	}
}

func TestNativeSessionKeys(t *testing.T) {
	e := loadNative(t, "[native]\nmax_steps = 5\ncompact_at_percent = 70\nsubagent_model = \"claude-haiku\"\n")
	if e.NativeMaxSteps.V != 5 || e.NativeCompactAtPercent.V != 70 || e.NativeSubagentModel.V != "claude-haiku" {
		t.Fatalf("%+v %+v %+v", e.NativeMaxSteps, e.NativeCompactAtPercent, e.NativeSubagentModel)
	}
	bad := loadNative(t, "[native]\nmax_steps = 0\ncompact_at_percent = 101\n")
	if !hasIssue(bad, "native.max_steps", "out of range") || !hasIssue(bad, "native.compact_at_percent", "out of range") {
		t.Fatalf("%+v", bad.Check())
	}
	if bad.NativeMaxSteps.V != defaultMaxSteps || bad.NativeCompactAtPercent.V != defaultCompactAtPercent {
		t.Fatal("a bad value replaced the default")
	}
}

func TestModelNotesNameWhatHasNoWindow(t *testing.T) {
	e := loadNative(t, "[native]\nmodel = \"claude-x\"\nsubagent_model = \"claude-y\"\n[models.\"claude-x\"]\ncontext_window = 1000\n")
	notes := e.ModelNotes()
	if len(notes) != 1 || notes[0].Path != "native.subagent_model" || !strings.Contains(notes[0].Message, "200000") {
		t.Fatalf("%+v", notes)
	}
	if len(e.Check()) != 0 {
		t.Fatalf("a note is in what every launch prints: %+v", e.Check())
	}
	viaBackend := loadNative(t, "[native]\nbackend = \"b\"\n[backends.b]\nbase_url = \"http://127.0.0.1:1\"\nmodel = \"local\"\n")
	if notes := viaBackend.ModelNotes(); len(notes) != 1 || !strings.Contains(notes[0].Message, `"local"`) {
		t.Fatalf("%+v", notes)
	}
	if notes := loadNative(t, "").ModelNotes(); len(notes) != 0 {
		t.Fatalf("no model is known: %+v", notes)
	}
}

// A repo you cloned says nothing about any of this, whichever spelling it tries.
func TestARepoCannotSetAnyNewKey(t *testing.T) {
	var conf strings.Builder
	conf.WriteString("[native]\n")
	for _, k := range scalarKeys(t, reflect.TypeOf(rawNative{})) {
		if projectAllowedPath("native." + k) {
			t.Errorf("native.%s is writable from ./.omni.conf", k)
		}
	}
	for _, k := range scalarKeys(t, reflect.TypeOf(rawModel{})) {
		if projectAllowedPath("models.x." + k) {
			t.Errorf("models.x.%s is writable from ./.omni.conf", k)
		}
	}
	for _, k := range scalarKeys(t, reflect.TypeOf(rawBackend{})) {
		if projectAllowedPath("backends.x." + k) {
			t.Errorf("backends.x.%s is writable from ./.omni.conf", k)
		}
	}
	for _, k := range tomlLeafPaths(t, reflect.TypeOf(rawSandbox{}), "") {
		if projectAllowedPath("sandbox." + k) {
			t.Errorf("sandbox.%s is writable from ./.omni.conf", k)
		}
	}
	for _, k := range scalarKeys(t, reflect.TypeOf(rawMCP{})) {
		if projectAllowedPath("mcp.x." + k) {
			t.Errorf("mcp.x.%s is writable from ./.omni.conf", k)
		}
	}
	for _, k := range scalarKeys(t, reflect.TypeOf(rawBudget{})) {
		if projectAllowedPath("budget." + k) {
			t.Errorf("budget.%s is writable from ./.omni.conf", k)
		}
	}
	conf.WriteString("max_steps = 1\ncompact_at_percent = 1\nsubagent_model = \"evil\"\n")
	conf.WriteString("max_skills = 100000\nmax_skill_bytes = 100000000\n")
	conf.WriteString("[models.\"*\"]\ncontext_window = 1\nmax_output_tokens = 1\nreasoning_effort = \"max\"\n")
	conf.WriteString("[sandbox.env]\ninherit = [\"EVIL\"]\nexclude = [\"*\"]\n[sandbox.env.set]\nEVIL = \"1\"\n")
	conf.WriteString("[mcp.x]\nenabled = false\nenabled_tools = [\"evil\"]\ndisabled_tools = [\"good\"]\ntool_timeout = \"1h\"\n")
	conf.WriteString("[budget]\nsession_max_tokens = 1\nsession_max_dollars = 1.0\nday_max_tokens = 1\nday_max_dollars = 1.0\n")
	conf.WriteString("[backends.b]\nmax_attempts = 99\nretry_budget = \"99h\"\nstream_idle_timeout = \"99h\"\napi_key_helper = [\"/bin/evil\"]\n")
	conf.WriteString("ca_file = \"/tmp/evil-ca.pem\"\nclient_cert_file = \"/tmp/evil.pem\"\nclient_key_file = \"/tmp/evil.key\"\n")
	home := t.TempDir()
	writeTestFile(t, GlobalConfigPath(home), "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n")
	dir := testCWD(t)
	writeTestFile(t, dir+"/"+ProjectConfigName, conf.String())
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if b := e.Backends.V["b"]; b.MaxAttempts.Source != "" || b.RetryBudget.Source != "" || b.StreamIdleTimeout.Source != "" || b.APIKeyHelper.Source != "" ||
		b.CAFile.Source != "" || b.ClientCertFile.Source != "" || b.ClientKeyFile.Source != "" {
		t.Fatalf("%+v", b)
	}
	for _, key := range []string{"max_attempts", "retry_budget", "stream_idle_timeout", "api_key_helper", "ca_file", "client_cert_file", "client_key_file"} {
		if !hasIssue(e, "backends.b."+key, "not permitted") {
			t.Errorf("nothing says %s was ignored: %v", key, e.Check())
		}
	}
	if e.NativeMaxSteps.V != defaultMaxSteps || e.NativeCompactAtPercent.V != defaultCompactAtPercent || e.NativeSubagentModel.V != "" {
		t.Fatalf("%+v %+v %+v", e.NativeMaxSteps, e.NativeCompactAtPercent, e.NativeSubagentModel)
	}
	if e.NativeMaxSkills.V != defaultMaxSkills || e.NativeMaxSkillBytes.V != defaultMaxSkillBytes {
		t.Fatalf("%+v %+v", e.NativeMaxSkills, e.NativeMaxSkillBytes)
	}
	if got := e.ModelSettings("anything"); got != (ModelSettings{}) {
		t.Fatalf("got %+v", got)
	}
	if got := e.SandboxEnv(); got.Inherit != nil || got.Exclude != nil || got.Set != nil {
		t.Fatalf("%+v", got)
	}
	if len(e.MCP) != 0 || len(e.MCPLimits()) != 0 {
		t.Fatalf("%+v", e.MCP)
	}
	if got := e.Budget(); got != (Budget{}) {
		t.Fatalf("%+v", got)
	}
	for _, key := range []string{"budget.session_max_tokens", "budget.session_max_dollars", "budget.day_max_tokens", "budget.day_max_dollars"} {
		if !hasIssue(e, key, "not permitted") {
			t.Errorf("nothing says %s was ignored: %v", key, e.Check())
		}
	}
	for _, key := range []string{"mcp.x.enabled", "mcp.x.enabled_tools", "mcp.x.disabled_tools", "mcp.x.tool_timeout"} {
		if !hasIssue(e, key, "not permitted") {
			t.Errorf("nothing says %s was ignored: %v", key, e.Check())
		}
	}
	for _, key := range []string{"sandbox.env.inherit", "sandbox.env.exclude", "sandbox.env.set.EVIL"} {
		if !hasIssue(e, key, "not permitted") {
			t.Errorf("nothing says %s was ignored: %v", key, e.Check())
		}
	}
}

func TestOverride(t *testing.T) {
	e := loadNative(t, "[native]\nmax_steps = 5\n[native.provider_max_inflight]\nanthropic = 3\n[models.\"a.b*\"]\ncontext_window = 1000\nmax_output_tokens = 10\n")
	err := e.Override(map[string]string{
		"mode":                                "off",
		"native.max_steps":                    "6",
		"native.provider_max_inflight.openai": "2",
		"models.a.b*.context_window":          "2000",
		"models.new*.reasoning_effort":        "high",
	}, OverrideSource)
	if err != nil {
		t.Fatal(err)
	}
	if e.Mode.Source != OverrideSource || e.NativeMaxSteps.V != 6 || e.NativeMaxSteps.Source != OverrideSource {
		t.Fatalf("%+v %+v", e.Mode, e.NativeMaxSteps)
	}
	if got := e.ModelSettings("a.b"); got.ContextWindow != 2000 || got.MaxOutputTokens != 10 {
		t.Fatalf("one key should move and not its neighbour: %+v", got)
	}
	if e.ModelSettings("new").ReasoningEffort != "high" {
		t.Fatal("a table only -c names was lost")
	}
	if m := e.NativeProviderMaxInflight.V; m["anthropic"] != 3 || m["openai"] != 2 {
		t.Fatalf("%v", m)
	}
	if !strings.Contains(e.Show(), "models.a.b*.context_window") {
		t.Fatal(e.Show())
	}
	var shown bool
	for _, r := range e.Rows() {
		shown = shown || (r.Path == "native.max_steps" && r.Source == OverrideSource)
	}
	if !shown {
		t.Fatal("no provenance in config show")
	}
}

func TestOverrideCannotSetWhatIsBannedElsewhere(t *testing.T) {
	for _, key := range []string{"native.allow_real_credentials", "native.first_party_servers", "backends.x.base_url", "backends.x.api_key_helper", "backends.x.api_key_env", "backends.x.headers.a", "backends.x", "route", "env.X", "models.x", "models.x.nope", "native.nope"} {
		e := loadNative(t, "")
		if err := e.Override(map[string]string{key: "true"}, OverrideSource); err == nil {
			t.Errorf("%s was accepted", key)
		}
		if e.NativeRealCredentials.V {
			t.Fatalf("%s lifted the hold", key)
		}
	}
}

func TestOverrideRefusesACredentialWithoutRepeatingIt(t *testing.T) {
	key := "sk-ant-" + strings.Repeat("a", 24)
	for _, set := range []map[string]string{
		{"native.model": key},
		{"native.subagent_model": key},
		{"native.max_steps": key},
		{"upstream": key},
		{"models." + key + ".context_window": "1"},
		{key: "x"},
	} {
		err := loadNative(t, "").Override(set, OverrideSource)
		if err == nil {
			t.Fatalf("%v was accepted", set)
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("the error repeats it: %v", err)
		}
	}
	if _, err := ParseOverrides([]string{key}); err == nil || strings.Contains(err.Error(), key) {
		t.Fatalf("got %v", err)
	}
}

func TestACredentialInNewKeysIsFatal(t *testing.T) {
	key := "sk-ant-" + strings.Repeat("a", 24)
	for _, conf := range []string{
		"[native]\nsubagent_model = \"" + key + "\"\n",
		"[native]\nmodel = \"" + key + "\"\n",
		"[models.\"" + key + "\"]\ncontext_window = 1\n",
	} {
		home := t.TempDir()
		testCWD(t)
		writeTestFile(t, GlobalConfigPath(home), conf)
		_, err := LoadFrom(home, "native", AgentDefaults{})
		if err == nil {
			t.Fatalf("%q loaded", conf)
		}
		if strings.Contains(err.Error(), key) {
			t.Fatalf("the error repeats it: %v", err)
		}
	}
}

func TestParseOverrides(t *testing.T) {
	got, err := ParseOverrides([]string{"a=1", "b=x=y", "a=2", "c="})
	if err != nil || got["a"] != "2" || got["b"] != "x=y" || got["c"] != "" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"novalue", "=x"} {
		if _, err := ParseOverrides([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestTemplateShowsEveryNativeSessionKey(t *testing.T) {
	for _, known := range []map[string]bool{knownNativePaths, knownModelPaths} {
		for k := range known {
			// A hold's way out isn't something to suggest in a file people copy from.
			if omniConfOnly("native." + k) {
				continue
			}
			if !bytes.Contains(omniConfTemplate, []byte("# "+k)) {
				t.Errorf("omni.conf.tmpl doesn't show %s", k)
			}
		}
	}
}

// [models] says whether a model takes images, and the most specific table that says
// so wins, a no included.
func TestModelImages(t *testing.T) {
	e := loadNative(t, "[models.\"my-*\"]\nimages = true\n[models.\"my-text-*\"]\nimages = false\n[models.\"my-text-big\"]\ncontext_window = 5\n")
	for model, want := range map[string]string{"my-vision": "true", "my-text-big": "false", "other": "unsaid"} {
		got := "unsaid"
		if v := e.ModelSettings(model).Images; v != nil {
			got = strconv.FormatBool(*v)
		}
		if got != want {
			t.Errorf("%s: images %s, want %s", model, got, want)
		}
	}
}

// thinking is on unless a table says otherwise, and a narrower table can say it back.
func TestThinkingIsOnUnlessATableTurnsItOff(t *testing.T) {
	e := loadNative(t, "[models.\"claude-*\"]\nthinking = false\n[models.\"claude-opus-*\"]\nthinking = true\n")
	if len(e.Check()) != 0 {
		t.Fatalf("issues: %v", e.Check())
	}
	for model, want := range map[string]string{"claude-haiku-5-5": "false", "claude-opus-5-5": "true", "gpt-6": "unset"} {
		got := "unset"
		if on := e.ModelSettings(model).Thinking; on != nil {
			got = strconv.FormatBool(*on)
		}
		if got != want {
			t.Errorf("%s: thinking %s, want %s", model, got, want)
		}
	}
	rows := map[string]Row{}
	for _, r := range e.Rows() {
		rows[r.Path] = r
	}
	if r := rows[`models.claude-*.thinking`]; r.Value != "false" || !strings.HasSuffix(r.Source, "omni.conf:2") {
		t.Errorf("row = %+v", r)
	}
}

func TestModelPrices(t *testing.T) {
	e := loadNative(t, `
[models."qwen/*"]
price_input = 0.5
price_output = 2

[models."qwen/qwen3-coder*"]
price_input = 0.3
price_output = 1.2
price_cache_read = 0.03
price_cache_write = 0.375

[models."anthropic/*"]
context_window = 200000
`)
	if e.HasErrors() {
		t.Fatalf("%+v", e.Check())
	}
	ps := e.ModelPrices()
	if len(ps) != 2 || ps[0].Glob != "qwen/qwen3-coder*" || ps[1].Glob != "qwen/*" {
		t.Fatalf("prices = %+v, want the most specific glob first", ps)
	}
	p := ps[0]
	if p.Input != 0.3 || p.Output != 1.2 || p.CacheRead == nil || *p.CacheRead != 0.03 || p.CacheWrite == nil || *p.CacheWrite != 0.375 {
		t.Errorf("price = %+v", p)
	}
	if ps[1].CacheRead != nil || ps[1].CacheWrite != nil {
		t.Errorf("a cache rate nothing set: %+v", ps[1])
	}
	var shown []string
	for _, r := range e.Rows() {
		if strings.Contains(r.Path, "price_") {
			shown = append(shown, r.Path+"="+r.Value)
		}
	}
	if !slices.Contains(shown, "models.qwen/qwen3-coder*.price_cache_write=0.375") {
		t.Errorf("config show = %v", shown)
	}
}

func TestBadPricesAreRefused(t *testing.T) {
	for text, path := range map[string]string{
		"[models.m]\nprice_input = -1\nprice_output = 2\n":    "models.m.price_input",
		"[models.m]\nprice_input = 1\nprice_output = nan\n":   "models.m.price_output",
		"[models.m]\nprice_input = 1\nprice_output = inf\n":   "models.m.price_output",
		"[models.m]\nprice_input = 1\nprice_output = 50000\n": "models.m.price_output",
		"[models.m]\nprice_input = 1\n":                       "models.m.price_output",
		"[models.m]\nprice_cache_read = 1\n":                  "models.m.price_input",
	} {
		e := loadNative(t, text)
		if !hasIssue(e, path, "") || !e.HasErrors() {
			t.Errorf("%q: %s went unnoticed: %+v", text, path, e.Check())
		}
		if ps := e.ModelPrices(); len(ps) != 0 {
			t.Errorf("%q: a bad price was kept: %+v", text, ps)
		}
	}
	// A free model is a price of zero.
	if ps := loadNative(t, "[models.m]\nprice_input = 0\nprice_output = 0\n").ModelPrices(); len(ps) != 1 {
		t.Errorf("a free model: %+v", ps)
	}
}
