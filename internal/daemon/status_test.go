package daemon

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

func readiness(t *testing.T, conf string) *Readiness {
	t.Helper()
	return &Readiness{Models: modelsIn(t, conf), Sandbox: func() error { return nil }}
}

const statusKey = "sk-status-test-key"

func rewrite(t *testing.T, m Models, conf string) {
	t.Helper()
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
}

const usingLocal = "[native]\nbackend = \"local\"\n" + localBackend

func TestStatusSaysWhyASessionWouldNotRun(t *testing.T) {
	for name, c := range map[string]struct {
		conf, code, model string
	}{
		"nothing set":        {"", api.ReasonNoModel, ""},
		"broken config":      {"[native]\nallow_real_credentials = \"yes\"\n", api.ReasonConfig, ""},
		"a real model":       {"[native]\nmodel = \"claude-test\"\n", api.ReasonNoCredential, "claude-test"},
		"remote":             {"[native]\nbackend = \"far\"\nmodel = \"m\"\n" + `[backends.far]` + "\nbase_url = \"https://api.example.com\"\napi_style = \"openai\"\n", api.ReasonHeld, "m"},
		"no such backend":    {"[native]\nbackend = \"gone\"\nmodel = \"m\"\n", api.ReasonProvider, "m"},
		"an unknown model":   {"[native]\nmodel = \"mystery\"\n", api.ReasonProvider, "mystery"},
		"overridden, no key": {"[native]\nmodel = \"claude-test\"\nallow_real_credentials = true\n", api.ReasonNoCredential, "claude-test"},
	} {
		t.Run(name, func(t *testing.T) {
			got := readiness(t, c.conf).Status()
			if got.Ready || got.Model.Ready {
				t.Fatalf("ready: %+v", got)
			}
			if got.Model.ReasonCode != c.code || got.Model.Default != c.model || got.Model.Problem == "" {
				t.Fatalf("got %+v", got.Model)
			}
		})
	}
}

func TestStatusIsReadyOnALoopbackBackend(t *testing.T) {
	got := readiness(t, usingLocal).Status()
	if !got.Ready || !got.Model.Ready || got.Model.Default != "from-backend" || got.Model.Problem != "" {
		t.Fatalf("%+v", got)
	}
}

// Ready has to mean what a run will find, or it's a promise a turn then breaks.
func TestStatusAgreesWithARun(t *testing.T) {
	for name, conf := range map[string]string{
		"nothing":    "",
		"a backend":  usingLocal,
		"held":       "[native]\nmodel = \"claude-test\"\n",
		"no backend": "[native]\nbackend = \"gone\"\nmodel = \"m\"\n",
		"override":   "[native]\nmodel = \"claude-test\"\nallow_real_credentials = true\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := readiness(t, conf)
			got := r.Status()
			_, _, err := r.Models.Provider(event.SessionMeta{Model: r.Models.Default()})
			if got.Model.Ready != (err == nil) {
				t.Fatalf("status says %+v, and a run says %v", got.Model, err)
			}
		})
	}
}

func TestStatusNeedsASandboxToo(t *testing.T) {
	r := readiness(t, usingLocal)
	r.Sandbox = func() error { return errors.New("install bubblewrap") }
	got := r.Status()
	if got.Ready || !got.Model.Ready {
		t.Fatalf("%+v", got)
	}
	if got.Sandbox.State != api.SandboxUnavailable || got.Sandbox.Detail != "install bubblewrap" {
		t.Fatalf("%+v", got.Sandbox)
	}
}

func TestStatusAsksTheSandboxOnlyNowAndThen(t *testing.T) {
	asked := 0
	r := readiness(t, usingLocal)
	r.Sandbox = func() error { asked++; return nil }
	for range 5 {
		r.Status()
	}
	if asked != 1 {
		t.Fatalf("asked %d times", asked)
	}
}

func provided(t *testing.T, list []api.ProviderStatus, name string) api.ProviderStatus {
	t.Helper()
	for _, p := range list {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("%s is not in %+v", name, list)
	return api.ProviderStatus{}
}

func TestStatusListsProviders(t *testing.T) {
	r := readiness(t, usingLocal+`
[backends.far]
base_url = "https://secret-host.example.com/path"
api_style = "openai"
api_key_env = "FAR_KEY"

[backends.keyed]
base_url = "https://keyed.example.com"
api_style = "openai"
api_key_env = "KEYED_KEY"
headers = { "X-Team" = "secret-header" }
`)
	t.Setenv("KEYED_KEY", statusKey)
	t.Setenv(provider.OpenAIKeyEnv, statusKey)
	list := r.Status().Providers

	for name, want := range map[string]api.ProviderStatus{
		"local":                  {Kind: "backend", Active: true, State: api.ProviderReady},
		"far":                    {Kind: "backend", State: api.ProviderNoCredential},
		"keyed":                  {Kind: "backend", State: api.ProviderHeld},
		provider.FamilyAnthropic: {Kind: "family", State: api.ProviderNoCredential},
		provider.FamilyOpenAI:    {Kind: "family", State: api.ProviderHeld},
	} {
		got := provided(t, list, name)
		if got.Kind != want.Kind || got.Active != want.Active || got.State != want.State {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
	for _, p := range list {
		for _, secret := range []string{statusKey, "secret-host", "keyed.example", "secret-header"} {
			if strings.Contains(p.Detail, secret) {
				t.Errorf("%s says %q", p.Name, p.Detail)
			}
		}
	}
}

func TestStatusShowsTheOverride(t *testing.T) {
	r := readiness(t, "[native]\nmodel = \"gpt-test\"\nallow_real_credentials = true\n")
	t.Setenv(provider.OpenAIKeyEnv, statusKey)
	got := r.Status()
	if !got.Model.Ready {
		t.Fatalf("%+v", got.Model)
	}
	if p := provided(t, got.Providers, provider.FamilyOpenAI); !p.Active || p.State != api.ProviderReady {
		t.Fatalf("%+v", p)
	}
}

func TestStatusSeesConfigChange(t *testing.T) {
	r := readiness(t, "")
	if r.Status().Model.ReasonCode != api.ReasonNoModel {
		t.Fatal("expected no model")
	}
	rewrite(t, r.Models, usingLocal)
	if got := r.Status(); !got.Ready {
		t.Fatalf("%+v", got)
	}
}

func TestSandboxProbeSaysSomething(t *testing.T) {
	if err := sandboxProbe(t.TempDir())(); err != nil && err.Error() == "" {
		t.Fatal("a refusal with nothing to say")
	}
}

// With sandbox.external a session runs on a host that can't sandbox, so status says
// ready, and says how, rather than reading as available or unavailable.
func TestStatusUnderExternalSandbox(t *testing.T) {
	r := readiness(t, usingLocal+"\n[sandbox]\nexternal = true\n")
	r.Sandbox = func() error { return errors.New("sandbox unavailable: no user namespaces") }
	got := r.Status()
	if !got.Ready || got.Sandbox.State != api.SandboxExternal || !strings.Contains(got.Sandbox.Detail, "isn't sandboxing") {
		t.Fatalf("%+v", got)
	}
	s := NewSettings(t.TempDir(), r).Settings().Sandbox
	if s.State != api.SandboxExternal || s.Kind != "" || len(s.Rules) == 0 || !strings.Contains(s.Rules[0], "doesn't sandbox") {
		t.Fatalf("%+v", s)
	}
	for _, rule := range s.Rules {
		if strings.Contains(rule, "no network") {
			t.Errorf("a rule that doesn't hold: %q", rule)
		}
	}

	// Off again, the probe's answer is back.
	rewrite(t, r.Models, usingLocal)
	if got := r.Status(); got.Ready || got.Sandbox.State != api.SandboxUnavailable {
		t.Fatalf("%+v", got)
	}
}
