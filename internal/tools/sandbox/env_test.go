package sandbox

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func envNames(env []string) []string {
	var names []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

func envMap(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

// This is what a command gets with no [sandbox.env]. It was the whole of what commands
// inherited before there was one, and changing it is a decision about credentials.
func TestWhatACommandInheritsByDefault(t *testing.T) {
	t.Parallel()
	inherited := []string{
		"PATH", "USER", "LOGNAME", "SHELL", "TZ",
		"TERM", "COLORTERM", "NO_COLOR", "LANG", "LC_ALL", "LC_CTYPE",
		"PAGER", "MANPAGER", "GIT_PAGER", "GH_PAGER",
		"EDITOR", "VISUAL", "GIT_EDITOR", "GIT_TERMINAL_PROMPT",
	}
	own := []string{
		envMarker, "HOME", "TMPDIR", "XDG_CACHE_HOME", "GOCACHE", "npm_config_cache", "PIP_CACHE_DIR", "GIT_CONFIG_GLOBAL",
	}
	var env []string
	for _, name := range slices.Concat(inherited, own) {
		env = append(env, name+"=from-the-daemon")
	}
	env = append(env, "ANYTHING_ELSE=x", "JAVA_HOME=/x")

	s := &Sandbox{scratch: "/scratch", gitConfig: "/gitconfig"}
	got := s.stripEnv(env)
	if want := slices.Sorted(slices.Values(slices.Concat(inherited, own))); !slices.Equal(envNames(got), want) {
		t.Fatalf("got %v\nwant %v", envNames(got), want)
	}
	vars := envMap(got)
	for _, name := range inherited {
		if vars[name] != "from-the-daemon" {
			t.Errorf("%s = %q", name, vars[name])
		}
	}
	for _, name := range own {
		if vars[name] == "from-the-daemon" {
			t.Errorf("%s came from the caller", name)
		}
	}
}

// config refuses a setting that names one of omni's own, so it has to know them all.
func TestConfigKnowsWhatTheSandboxSets(t *testing.T) {
	t.Parallel()
	s := &Sandbox{scratch: "/scratch", gitConfig: "/gitconfig"}
	for _, name := range envNames(s.stripEnv(nil)) {
		if config.RefusedCommandEnv(name) == "" {
			t.Errorf("a setting could replace %s", name)
		}
	}
	for _, name := range keptEnv {
		if why := config.RefusedCommandEnv(name); why != "" {
			t.Errorf("%s is kept, and refused: %s", name, why)
		}
	}
}

func TestSandboxEnvOrder(t *testing.T) {
	t.Parallel()
	s := &Sandbox{scratch: "/scratch", env: config.SandboxEnv{
		Inherit: []string{"KEPT", "DROPPED", "UNSET"},
		Exclude: []string{"DROP*", "LC_?LL", "EDITOR", "RESET"},
		Set:     map[string]string{"NEW": "1", "PATH": "/set", "RESET": "back", "KEPT2": ""},
	}}
	got := envMap(s.stripEnv([]string{
		"KEPT=k", "DROPPED=d", "OTHER=o", "PATH=/caller", "LC_ALL=C", "LANG=C", "EDITOR=true", "RESET=r",
	}))
	want := map[string]string{"KEPT": "k", "NEW": "1", "PATH": "/set", "LANG": "C", "RESET": "back", "KEPT2": ""}
	for k, v := range want {
		if have, ok := got[k]; !ok || have != v {
			t.Errorf("%s = %q, %v, want %q", k, have, ok, v)
		}
	}
	for _, k := range []string{"DROPPED", "OTHER", "LC_ALL", "EDITOR", "UNSET"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s reached the command", k)
		}
	}
}

// Everything can be excluded except what confines a command.
func TestExcludingEverythingLeavesOmnisOwn(t *testing.T) {
	t.Parallel()
	s := &Sandbox{scratch: "/scratch", gitConfig: "/gitconfig", env: config.SandboxEnv{Exclude: []string{"*"}}}
	got := s.stripEnv([]string{"PATH=/x", "TERM=dumb"})
	if !slices.Equal(envNames(got), envNames(s.stripEnv(nil))) {
		t.Fatalf("%v", got)
	}
	if v := envMap(got)["HOME"]; v != filepath.Join("/scratch", "home") {
		t.Fatalf("HOME = %q", v)
	}
}

// The floor holds for whatever gets here, not only what came through config's checks.
func TestTheFloorHoldsWithoutConfig(t *testing.T) {
	t.Parallel()
	refused := []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OPENAI_API_KEY", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES",
		"BASH_ENV", "OMNI_HOME", "HOME", "GIT_CONFIG_GLOBAL",
	}
	set := map[string]string{}
	var env []string
	for _, name := range refused {
		set[name] = "smuggled"
		env = append(env, name+"=smuggled")
	}
	s := &Sandbox{scratch: "/scratch", gitConfig: "/gitconfig", env: config.SandboxEnv{Inherit: refused, Set: set}}
	for _, kv := range s.stripEnv(env) {
		if strings.Contains(kv, "smuggled") {
			t.Errorf("%s reached the command", kv)
		}
	}
}

func TestAKeyUnderAnotherNameIsNotInherited(t *testing.T) {
	t.Parallel()
	s := &Sandbox{scratch: "/scratch", env: config.SandboxEnv{Inherit: []string{"PLAIN", "FINE"}}}
	got := envMap(s.stripEnv([]string{"PLAIN=sk-ant-api03-abcdefghijklmnop", "FINE=value"}))
	if _, ok := got["PLAIN"]; ok {
		t.Error("a value shaped like a key was inherited")
	}
	if got["FINE"] != "value" {
		t.Errorf("%v", got)
	}
}

// The test the setting has to pass, run the whole way: omni.conf and -c through config,
// and a real command in a real sandbox reporting what it can see. The daemon's
// environment holds fake keys under every name below.
func TestNoSettingLetsAProviderCredentialReachACommand(t *testing.T) {
	credentialNamed := func(name string) bool {
		return config.RefusedCommandEnv(name) != "" || name == "GATEWAY_LOGIN"
	}
	secrets := map[string]string{
		"ANTHROPIC_API_KEY":     "fake-anthropic-key-value",
		"ANTHROPIC_AUTH_TOKEN":  "fake-anthropic-token-value",
		"OPENAI_API_KEY":        "fake-openai-key-value",
		"OPENROUTER_API_KEY":    "fake-openrouter-key-value",
		"AWS_SECRET_ACCESS_KEY": "fake-aws-secret-value",
		// Names no pattern would catch: a backend names one, and the file holds another.
		"GATEWAY_LOGIN": "fake-gateway-login-value",
		// The same keys, copied to names that say nothing.
		"COPIED":  "fake-anthropic-key-value",
		"SHAPED":  "sk-ant-api03-abcdefghijklmnop",
		"BUILDER": "from-the-credentials-file",
	}
	const filed = "FILED_LOGIN=from-the-credentials-file\n"
	const backend = "[backends.gw]\nbase_url = \"http://127.0.0.1:1\"\napi_key_env = \"GATEWAY_LOGIN\"\n"
	names := slices.Sorted(maps.Keys(secrets))
	quoted := `"` + strings.Join(names, `", "`) + `", "FILED_LOGIN"`
	var setAll strings.Builder
	for _, name := range names {
		setAll.WriteString(name + " = \"replaced\"\n")
	}
	everyone := strings.Join(names, ",") + ",FILED_LOGIN"

	cases := []struct {
		name      string
		conf      string
		overrides map[string]string
	}{
		{name: "nothing set"},
		{name: "inherit names them", conf: "[sandbox.env]\ninherit = [" + quoted + ", \"FINE\"]\n"},
		{name: "set names them", conf: "[sandbox.env.set]\n" + setAll.String()},
		{name: "set copies one", conf: "[sandbox.env.set]\nHARMLESS = \"fake-gateway-login-value\"\nFILED = \"from-the-credentials-file\"\n"},
		{name: "exclude matches nothing", conf: "[sandbox.env]\nexclude = []\ninherit = [" + quoted + "]\n"},
		{name: "-c inherit", overrides: map[string]string{"sandbox.env.inherit": everyone}},
		{name: "-c set", overrides: map[string]string{"sandbox.env.set.OPENAI_API_KEY": "replaced", "sandbox.env.set.GATEWAY_LOGIN": "replaced"}},
	}
	b := newBox(t)
	for name, v := range secrets {
		t.Setenv(name, v)
	}
	t.Setenv("FINE", "this-one-is-allowed")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Chdir(t.TempDir())
			if err := os.WriteFile(config.GlobalConfigPath(home), []byte(backend+tc.conf), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(config.CredentialsPath(home), []byte(filed), 0o600); err != nil {
				t.Fatal(err)
			}
			eff, err := config.LoadFrom(home, "native", config.AgentDefaults{})
			if err != nil {
				t.Fatal(err)
			}
			if err := eff.Override(tc.overrides, config.OverrideSource); err != nil {
				t.Fatal(err)
			}
			b.sb.env = eff.SandboxEnv()
			t.Cleanup(func() { b.sb.env = config.SandboxEnv{} })

			out, code := b.exec(t, tools.EscalateNone, os.Environ(), bash(t), "-c", "env")
			if code != 0 {
				t.Fatal(out)
			}
			if !strings.Contains(out, envMarker+"=1\n") {
				t.Fatalf("the command saw no environment, so this proves nothing:\n%s", out)
			}
			for _, v := range secrets {
				if strings.Contains(out, v) {
					t.Errorf("%q reached the command", v)
				}
			}
			// A copy's name says nothing, so set may use it, with a value of its own.
			for _, name := range names {
				if credentialNamed(name) && strings.Contains(out, name+"=") {
					t.Errorf("%s reached the command", name)
				}
			}
			if strings.Contains(tc.name, "inherit names") && !strings.Contains(out, "FINE=this-one-is-allowed\n") {
				t.Errorf("inherit did nothing, so this proves nothing:\n%s", out)
			}
		})
	}
}
