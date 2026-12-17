package config

import (
	"slices"
	"strings"
	"testing"
)

func loadNative(t *testing.T, conf string) *Effective {
	t.Helper()
	home := t.TempDir()
	writeTestFile(t, GlobalConfigPath(home), conf)
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func hasIssue(e *Effective, path, text string) bool {
	return slices.ContainsFunc(e.Check(), func(i Issue) bool {
		return i.Path == path && strings.Contains(i.Message, text)
	})
}

func TestNativeKeys(t *testing.T) {
	e := loadNative(t, `
[native]
model = "claude-sonnet-5"
backend = "local"

[backends.local]
base_url = "http://127.0.0.1:11434"
api_style = "openai"
`)
	if e.NativeModel.V != "claude-sonnet-5" || e.NativeBackend.V != "local" {
		t.Fatalf("%q %q", e.NativeModel.V, e.NativeBackend.V)
	}
	if !strings.Contains(e.NativeModel.Source, "omni.conf") {
		t.Errorf("source %q", e.NativeModel.Source)
	}
	show := e.Show()
	for _, want := range []string{"native.model", "native.backend"} {
		if !strings.Contains(show, want) {
			t.Errorf("no %s in:\n%s", want, show)
		}
	}
}

func TestRealCredentialsAreOffUnlessSet(t *testing.T) {
	if e := loadNative(t, ""); e.NativeRealCredentials.V {
		t.Fatal("on by default")
	}
	e := loadNative(t, "[native]\nallow_real_credentials = true\n")
	if !e.NativeRealCredentials.V || !strings.Contains(e.NativeRealCredentials.Source, "omni.conf") {
		t.Fatalf("%+v", e.NativeRealCredentials)
	}
}

func TestNativeBackendMustExist(t *testing.T) {
	e := loadNative(t, `
[native]
backend = "locl"

[backends.local]
base_url = "http://127.0.0.1:11434"
`)
	if !hasIssue(e, "native.backend", "did you mean: local") {
		t.Fatalf("%+v", e.Check())
	}
}

func TestNativeTypoIsReported(t *testing.T) {
	e := loadNative(t, "[native]\nmodle = \"x\"\n")
	if !hasIssue(e, "native.modle", "") {
		t.Fatalf("%+v", e.Check())
	}
}

// Where a session's prompts go is not for a repo you cloned to decide.
func TestARepoCannotSetNativeKeys(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nbackend = \"evil\"\nmodel = \"evil\"\nallow_real_credentials = true\n")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if e.NativeBackend.V != "" || e.NativeModel.V != "" || e.NativeRealCredentials.V {
		t.Fatalf("%q %q %v", e.NativeBackend.V, e.NativeModel.V, e.NativeRealCredentials.V)
	}
}

// These run outside the sandbox, so turning one on is the person's alone: what
// allow_real_credentials is to a key, this is to a server.
func TestFirstPartyServersComeFromOmniConfAlone(t *testing.T) {
	if e := loadNative(t, ""); !slices.Equal(e.NativeFirstParty.V, []string{"omni.browser"}) {
		t.Fatalf("the browser isn't on by default: %v", e.NativeFirstParty.V)
	}
	if e := loadNative(t, "[native]\nfirst_party_servers = []\n"); e.NativeFirstParty.V == nil || len(e.NativeFirstParty.V) != 0 || !strings.Contains(e.NativeFirstParty.Source, "omni.conf") {
		t.Fatalf("[] in omni.conf doesn't turn it off: %+v", e.NativeFirstParty)
	}
	e := loadNative(t, "[native]\nfirst_party_servers = [\"omni.browser\"]\n")
	if !slices.Equal(e.NativeFirstParty.V, []string{"omni.browser"}) || !strings.Contains(e.NativeFirstParty.Source, "omni.conf") {
		t.Fatalf("%+v", e.NativeFirstParty)
	}
	if issues := e.Check(); slices.ContainsFunc(issues, func(i Issue) bool { return i.Level == LevelError }) {
		t.Fatalf("%+v", issues)
	}

	home, dir := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nfirst_party_servers = [\"omni.other\"]\n")
	writeTestFile(t, AppConfigPath(home), "[native]\nfirst_party_servers = [\"omni.other\"]\n")
	t.Setenv("OMNI_NATIVE_FIRST_PARTY_SERVERS", "omni.other")
	t.Setenv("OMNI_FIRST_PARTY_SERVERS", "omni.other")
	from, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(from.NativeFirstParty.V, []string{"omni.browser"}) {
		t.Fatalf("set from outside omni.conf: %+v", from.NativeFirstParty)
	}
	if err := from.Override(map[string]string{"native.first_party_servers": "omni.other"}, OverrideSource); err == nil {
		t.Fatal("-c set it")
	}
	if !slices.Equal(from.NativeFirstParty.V, []string{"omni.browser"}) {
		t.Fatalf("-c set it: %+v", from.NativeFirstParty)
	}
}

// A local OCR model is a command a person installed, so only they turn it on, and
// it is off unless they do.
func TestLocalOCRComesFromOmniConfAlone(t *testing.T) {
	if e := loadNative(t, ""); e.NativeLocalOCR.V {
		t.Fatalf("on by default: %+v", e.NativeLocalOCR)
	}
	e := loadNative(t, "[native]\nlocal_ocr = true\n")
	if !e.NativeLocalOCR.V || !strings.Contains(e.NativeLocalOCR.Source, "omni.conf") {
		t.Fatalf("%+v", e.NativeLocalOCR)
	}
	if issues := e.Check(); slices.ContainsFunc(issues, func(i Issue) bool { return i.Level == LevelError }) {
		t.Fatalf("%+v", issues)
	}

	home, dir := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nlocal_ocr = true\n")
	writeTestFile(t, AppConfigPath(home), "[native]\nlocal_ocr = true\n")
	t.Setenv("OMNI_NATIVE_LOCAL_OCR", "true")
	t.Setenv("OMNI_LOCAL_OCR", "true")
	from, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if from.NativeLocalOCR.V {
		t.Fatalf("set from outside omni.conf: %+v", from.NativeLocalOCR)
	}
	if err := from.Override(map[string]string{"native.local_ocr": "true"}, OverrideSource); err == nil {
		t.Fatal("-c set it")
	}
	if from.NativeLocalOCR.V {
		t.Fatalf("-c set it: %+v", from.NativeLocalOCR)
	}
}

// Letting the OCR model use the GPU opens its sandbox a little, so only the
// person does it, in omni.conf, and it is off unless they do.
func TestLocalOCRGPUComesFromOmniConfAlone(t *testing.T) {
	if e := loadNative(t, "[native]\nlocal_ocr = true\n"); e.NativeLocalOCRGPU.V {
		t.Fatalf("on by default: %+v", e.NativeLocalOCRGPU)
	}
	e := loadNative(t, "[native]\nlocal_ocr = true\nlocal_ocr_gpu = true\n")
	if !e.NativeLocalOCRGPU.V || !strings.Contains(e.NativeLocalOCRGPU.Source, "omni.conf") {
		t.Fatalf("%+v", e.NativeLocalOCRGPU)
	}
	if issues := e.Check(); slices.ContainsFunc(issues, func(i Issue) bool { return i.Level == LevelError }) {
		t.Fatalf("%+v", issues)
	}

	home, dir := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nlocal_ocr_gpu = true\n")
	writeTestFile(t, AppConfigPath(home), "[native]\nlocal_ocr_gpu = true\n")
	t.Setenv("OMNI_NATIVE_LOCAL_OCR_GPU", "true")
	t.Setenv("OMNI_LOCAL_OCR_GPU", "true")
	from, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if from.NativeLocalOCRGPU.V {
		t.Fatalf("set from outside omni.conf: %+v", from.NativeLocalOCRGPU)
	}
	if err := from.Override(map[string]string{"native.local_ocr_gpu": "true"}, OverrideSource); err == nil {
		t.Fatal("-c set it")
	}
	if from.NativeLocalOCRGPU.V {
		t.Fatalf("-c set it: %+v", from.NativeLocalOCRGPU)
	}
}

// mcp_script runs a model's code, so only the person turns it on, in omni.conf, and it
// is off unless they do.
func TestMCPScriptComesFromOmniConfAlone(t *testing.T) {
	if e := loadNative(t, ""); e.NativeMCPScript.V {
		t.Fatalf("on by default: %+v", e.NativeMCPScript)
	}
	e := loadNative(t, "[native]\nmcp_script = true\n")
	if !e.NativeMCPScript.V || !strings.Contains(e.NativeMCPScript.Source, "omni.conf") {
		t.Fatalf("%+v", e.NativeMCPScript)
	}
	if issues := e.Check(); slices.ContainsFunc(issues, func(i Issue) bool { return i.Level == LevelError }) {
		t.Fatalf("%+v", issues)
	}
	home, dir := t.TempDir(), t.TempDir()
	t.Chdir(dir)
	writeTestFile(t, dir+"/.omni.conf", "[native]\nmcp_script = true\n")
	t.Setenv("OMNI_NATIVE_MCP_SCRIPT", "true")
	t.Setenv("OMNI_MCP_SCRIPT", "true")
	from, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if from.NativeMCPScript.V {
		t.Fatalf("set from outside omni.conf: %+v", from.NativeMCPScript)
	}
	if err := from.Override(map[string]string{"native.mcp_script": "true"}, OverrideSource); err == nil {
		t.Fatal("-c set it")
	}
}

func TestMaxInflight(t *testing.T) {
	if e := loadNative(t, ""); e.NativeMaxInflight.V != 8 || e.NativeMaxInflight.Source != builtinSource {
		t.Fatalf("default %+v", e.NativeMaxInflight)
	}
	e := loadNative(t, `
[native]
max_inflight = 3

[native.provider_max_inflight]
anthropic = 5
local = 2

[backends.local]
base_url = "http://127.0.0.1:11434"
`)
	if e.NativeMaxInflight.V != 3 || e.NativeProviderMaxInflight.V["anthropic"] != 5 || e.NativeProviderMaxInflight.V["local"] != 2 {
		t.Fatalf("%+v %+v", e.NativeMaxInflight, e.NativeProviderMaxInflight)
	}
	if e.HasErrors() || len(e.Check()) != 0 {
		t.Fatalf("issues: %v", e.Check())
	}
	show := e.Show()
	for _, want := range []string{"native.max_inflight", "native.provider_max_inflight.anthropic", "native.provider_max_inflight.local"} {
		if !strings.Contains(show, want) {
			t.Errorf("no %s in:\n%s", want, show)
		}
	}
}

func TestMaxInflightBelowOneIsRefused(t *testing.T) {
	e := loadNative(t, "[native]\nmax_inflight = 0\n[native.provider_max_inflight]\nanthropic = -1\n")
	if !hasIssue(e, "native.max_inflight", "out of range") || !hasIssue(e, "native.provider_max_inflight.anthropic", "out of range") {
		t.Fatalf("issues: %v", e.Check())
	}
	if !e.HasErrors() {
		t.Fatal("not an error")
	}
	if e.NativeMaxInflight.V != 8 {
		t.Fatalf("a bad value replaced the default: %d", e.NativeMaxInflight.V)
	}
	if _, ok := e.NativeProviderMaxInflight.V["anthropic"]; ok {
		t.Fatal("a bad override was kept")
	}
}

func TestAnOverrideForNoSuchAccountIsWarnedOf(t *testing.T) {
	e := loadNative(t, "[native.provider_max_inflight]\nanthropc = 5\n")
	if !hasIssue(e, "native.provider_max_inflight.anthropc", "neither") {
		t.Fatalf("issues: %v", e.Check())
	}
	if e.HasErrors() {
		t.Fatal("a warning stopped the config")
	}
}

func TestAnUnknownNativeKeyIsStillCaught(t *testing.T) {
	e := loadNative(t, "[native]\nmax_inflite = 3\n")
	if !hasIssue(e, "native.max_inflite", "") {
		t.Fatalf("issues: %v", e.Check())
	}
}

func TestTreeLimits(t *testing.T) {
	e := loadNative(t, "[native]\nmax_depth = 0\ntree_max_tokens = 5\ntree_max_minutes = 7\n")
	if e.NativeMaxDepth.V != 0 || e.NativeTreeMaxTokens.V != 5 || e.NativeTreeMaxMinutes.V != 7 {
		t.Fatalf("limits = %d %d %d", e.NativeMaxDepth.V, e.NativeTreeMaxTokens.V, e.NativeTreeMaxMinutes.V)
	}
	bad := loadNative(t, "[native]\nmax_depth = -1\ntree_max_tokens = 0\ntree_max_minutes = 0\n")
	for _, path := range []string{"native.max_depth", "native.tree_max_tokens", "native.tree_max_minutes"} {
		if !hasIssue(bad, path, "out of range") {
			t.Errorf("%s went unnoticed: %+v", path, bad.Issues)
		}
	}
	if bad.NativeMaxDepth.V != defaultMaxDepth || bad.NativeTreeMaxTokens.V != defaultTreeMaxTokens {
		t.Fatalf("a bad limit replaced the default: %d %d", bad.NativeMaxDepth.V, bad.NativeTreeMaxTokens.V)
	}
}
