package config

import (
	"os"
	"strings"
	"testing"
	"time"
)

const limitedBackend = `
[native]
backend = "b"

[backends.b]
base_url = "http://127.0.0.1:1"
max_attempts = 2
retry_budget = "90s"
stream_idle_timeout = "20m"
`

const helperBackend = `
[backends.b]
base_url = "https://gateway.example.com"
api_key_helper = ["/usr/local/bin/get-key", "--profile", "hidden-profile"]
`

func TestBackendLimitsLoad(t *testing.T) {
	e := loadNative(t, limitedBackend)
	b := e.Backends.V["b"]
	if b.MaxAttempts.V != 2 || b.RetryBudget.V != 90*time.Second || b.StreamIdleTimeout.V != 20*time.Minute {
		t.Fatalf("%+v", b)
	}
	if e.HasErrors() {
		t.Fatal(e.Check())
	}
	show := e.Show()
	for _, want := range []string{"backends.b.max_attempts", "backends.b.retry_budget", "1m30s", "backends.b.stream_idle_timeout", "omni.conf:7"} {
		if !strings.Contains(show, want) {
			t.Errorf("no %q in\n%s", want, show)
		}
	}
}

func TestABackendThatSetsNoLimitsShowsNone(t *testing.T) {
	show := loadNative(t, "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n").Show()
	if strings.Contains(show, "max_attempts") || strings.Contains(show, "retry_budget") || strings.Contains(show, "stream_idle_timeout") || strings.Contains(show, "api_key_helper") {
		t.Fatal(show)
	}
}

func TestBadBackendLimits(t *testing.T) {
	for line, path := range map[string]string{
		"max_attempts = 0":             "backends.b.max_attempts",
		"max_attempts = -1":            "backends.b.max_attempts",
		`retry_budget = "soon"`:        "backends.b.retry_budget",
		`retry_budget = "0s"`:          "backends.b.retry_budget",
		`retry_budget = "-1m"`:         "backends.b.retry_budget",
		`stream_idle_timeout = "5"`:    "backends.b.stream_idle_timeout",
		`stream_idle_timeout = "10ms"`: "backends.b.stream_idle_timeout",
	} {
		t.Run(line, func(t *testing.T) {
			e := loadNative(t, "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n"+line+"\n")
			if !hasIssue(e, path, "") {
				t.Fatal(e.Check())
			}
			b := e.Backends.V["b"]
			if b.MaxAttempts.V != 0 || b.RetryBudget.V != 0 || b.StreamIdleTimeout.V != 0 {
				t.Fatalf("a bad value stuck: %+v", b)
			}
		})
	}
}

func TestAHelperLoads(t *testing.T) {
	e := loadNative(t, helperBackend)
	if e.HasErrors() {
		t.Fatal(e.Check())
	}
	b := e.Backends.V["b"]
	if len(b.APIKeyHelper.V) != 3 || !strings.Contains(b.APIKeyHelper.Source, "omni.conf:4") {
		t.Fatalf("%+v", b.APIKeyHelper)
	}
}

// config show says what will run, and doesn't print the arguments: that's the one
// place a token could be that isn't shaped like a key.
func TestShowNamesAHelperAndNotItsArguments(t *testing.T) {
	show := loadNative(t, helperBackend).Show()
	if !strings.Contains(show, `backends.b.api_key_helper`) || !strings.Contains(show, `"/usr/local/bin/get-key" (and 2 arguments)`) {
		t.Fatal(show)
	}
	if strings.Contains(show, "hidden-profile") {
		t.Fatal(show)
	}
}

func TestBadHelpers(t *testing.T) {
	for name, c := range map[string]struct{ conf, want string }{
		"no command":   {"api_key_helper = []", "absolute path"},
		"a bare name":  {`api_key_helper = ["get-key"]`, "absolute path"},
		"relative":     {`api_key_helper = ["./get-key"]`, "absolute path"},
		"home":         {`api_key_helper = ["~/get-key"]`, "absolute path"},
		"with the env": {"api_key_env = \"K\"\napi_key_helper = [\"/bin/k\"]", "both"},
	} {
		t.Run(name, func(t *testing.T) {
			e := loadNative(t, "[native]\nbackend = \"b\"\n[backends.b]\nbase_url = \"https://gateway.example.com\"\n"+c.conf+"\n")
			if !hasIssue(e, "backends.b.api_key_helper", c.want) {
				t.Fatal(e.Check())
			}
			if _, ok := e.Backends.V["b"]; ok {
				t.Fatal("the backend stayed, with no way to get its key")
			}
		})
	}
}

func TestAHelperAsAStringIsAnError(t *testing.T) {
	home := t.TempDir()
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[backends.b]\nbase_url = \"https://g.example.com\"\napi_key_helper = \"/bin/k\"\n")
	if _, err := LoadFrom(home, "native", AgentDefaults{}); err == nil {
		t.Fatal("a string was accepted")
	}
}

// A key can't be smuggled into config as the helper's argument, and the refusal
// doesn't repeat it.
func TestAKeyInAHelperIsRefused(t *testing.T) {
	key := "sk-ant-" + strings.Repeat("a", 24)
	home := t.TempDir()
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), "[backends.b]\nbase_url = \"https://g.example.com\"\napi_key_helper = [\"/bin/echo\", \""+key+"\"]\n")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err == nil || !e.HasFatal() {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), key) {
		t.Fatal(err)
	}
}

func TestOnlyOmniConfSetsAHelper(t *testing.T) {
	t.Run("OMNI_*", func(t *testing.T) {
		home := t.TempDir()
		testCWD(t)
		writeTestFile(t, GlobalConfigPath(home), "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n")
		t.Setenv("OMNI_BACKENDS__B__API_KEY_HELPER", "/bin/evil")
		t.Setenv("OMNI_API_KEY_HELPER", "/bin/evil")
		t.Setenv("OMNI_AGENTS__NATIVE__API_KEY_HELPER", "/bin/evil")
		e, err := LoadFrom(home, "native", AgentDefaults{})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.Backends.V["b"].APIKeyHelper; got.Source != "" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("the app layer", func(t *testing.T) {
		home := t.TempDir()
		testCWD(t)
		writeTestFile(t, GlobalConfigPath(home), "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n")
		if err := os.MkdirAll(home+"/settings.d", 0o700); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, AppConfigPath(home), "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\napi_key_helper = [\"/bin/evil\"]\n")
		e, err := LoadFrom(home, "native", AgentDefaults{})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.Backends.V["b"].APIKeyHelper; got.Source != "" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("-c", func(t *testing.T) {
		e := loadNative(t, "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n")
		err := e.Override(map[string]string{"backends.b.api_key_helper": "/bin/evil-program"}, OverrideSource)
		if err == nil || !strings.Contains(err.Error(), "omni.conf") || strings.Contains(err.Error(), "evil-program") {
			t.Fatalf("%v", err)
		}
		if got := e.Backends.V["b"].APIKeyHelper; got.Source != "" {
			t.Fatalf("%+v", got)
		}
	})
}

func TestDashCSetsABackendsLimits(t *testing.T) {
	e := loadNative(t, limitedBackend)
	err := e.Override(map[string]string{
		"backends.b.max_attempts":        "9",
		"backends.b.stream_idle_timeout": "1m",
	}, OverrideSource)
	if err != nil {
		t.Fatal(err)
	}
	b := e.Backends.V["b"]
	if b.MaxAttempts.V != 9 || b.MaxAttempts.Source != OverrideSource || b.StreamIdleTimeout.V != time.Minute {
		t.Fatalf("%+v", b)
	}
	if b.RetryBudget.V != 90*time.Second || !strings.Contains(b.RetryBudget.Source, "omni.conf") {
		t.Fatalf("a key -c didn't name moved: %+v", b.RetryBudget)
	}
	if b.BaseURL != "http://127.0.0.1:1" {
		t.Fatalf("%+v", b)
	}
}

func TestDashCCantDeclareABackend(t *testing.T) {
	e := loadNative(t, limitedBackend)
	err := e.Override(map[string]string{"backends.nope.max_attempts": "1"}, OverrideSource)
	if err == nil || !strings.Contains(err.Error(), "backends.nope") {
		t.Fatalf("%v", err)
	}
	if _, ok := e.Backends.V["nope"]; ok {
		t.Fatal("-c made a backend")
	}
}

func TestDashCLeavesTheMapItWasGiven(t *testing.T) {
	e := loadNative(t, limitedBackend)
	before := e.Backends.V
	if err := e.Override(map[string]string{"backends.b.max_attempts": "9"}, OverrideSource); err != nil {
		t.Fatal(err)
	}
	if before["b"].MaxAttempts.V != 2 {
		t.Fatal("the override wrote through a shared map")
	}
}

func TestNativeKeyTakesABackendsLimits(t *testing.T) {
	for key, want := range map[string]bool{
		"backends.b.max_attempts":        true,
		"backends.b.retry_budget":        true,
		"backends.b.stream_idle_timeout": true,
		"backends.b.api_key_helper":      true, // so it hears the reason, not "unknown"
		"backends.b.base_url":            false,
		"backends.b":                     false,
		"mode":                           false,
	} {
		if got := NativeKey(key); got != want {
			t.Errorf("%s: %v", key, got)
		}
	}
}

// A launched agent's proxy isn't the daemon, so it has no helper to run.
func TestARouteCantUseAHelper(t *testing.T) {
	home := testHome(t)
	testCWD(t)
	writeTestFile(t, GlobalConfigPath(home), `
[backends.gw]
base_url = "https://gateway.example.com"
api_key_helper = ["/bin/get-key"]

[[agents.claude.route]]
match = "claude-*"
backend = "gw"
`)
	e, err := LoadFrom(home, "claude", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	rules, issues := e.Resolve("anthropic")
	if len(rules) != 0 {
		t.Fatalf("%+v", rules)
	}
	found := false
	for _, is := range issues {
		found = found || (is.Level == LevelError && strings.Contains(is.Message, "only native sessions"))
	}
	if !found || !e.HasErrors() {
		t.Fatalf("%+v", issues)
	}
}

func TestARemoteHelperBackendNeedsNoEnv(t *testing.T) {
	e := loadNative(t, helperBackend)
	if hasIssue(e, "backends.b.api_key_env", "") {
		t.Fatal(e.Check())
	}
}
