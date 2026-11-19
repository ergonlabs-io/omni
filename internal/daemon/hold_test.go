package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

const (
	fakeKey    = "sk-fake-not-a-real-key"
	holdReason = "independent review"
	addReason  = "omni key add"
	allowReal  = "allow_real_credentials = true\n"
)

func backendAt(url, keyEnv string) string {
	conf := "[native]\nbackend = \"b\"\n\n[backends.b]\napi_style = \"openai\"\nbase_url = \"" + url + "\"\n"
	if keyEnv != "" {
		conf += "api_key_env = \"" + keyEnv + "\"\n"
	}
	return conf
}

func storeKey(t *testing.T, m Models, name string) {
	t.Helper()
	if err := os.WriteFile(config.CredentialsPath(m.Home), []byte(name+"="+fakeKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, m Models, model string) {
	t.Helper()
	p, reach, err := m.Provider(event.SessionMeta{Model: model})
	if err == nil || p != nil || reach.Overridden {
		t.Fatalf("not refused: %v %v %v", p, reach, err)
	}
	// A provider's own API asks for a key added to omni. Anything else is still
	// held, and says so.
	if !strings.Contains(err.Error(), holdReason) && !strings.Contains(err.Error(), addReason) {
		t.Errorf("doesn't say why: %q", err)
	}
	if strings.Contains(err.Error(), fakeKey) {
		t.Error("the key is in the message")
	}
}

// Every way to a credential, including having none yet: what a person is told to do
// has to be the same before they go and get a key.
func TestNativeSessionsAreRefusedRealCredentials(t *testing.T) {
	for name, c := range map[string]struct {
		conf, model, env, stored string
	}{
		"no key":                  {model: "claude-test"},
		"no key, openai":          {model: "gpt-test"},
		"environment":             {model: "claude-test", env: provider.AnthropicKeyEnv},
		"environment token":       {model: "claude-test", env: provider.AnthropicTokenEnv},
		"environment, openai":     {model: "gpt-test", env: provider.OpenAIKeyEnv},
		"credentials file":        {model: "claude-test", stored: provider.AnthropicKeyEnv},
		"credentials file token":  {model: "claude-test", stored: provider.AnthropicTokenEnv},
		"credentials, openai":     {model: "gpt-test", stored: provider.OpenAIKeyEnv},
		"backend, environment":    {conf: backendAt("https://api.example.com", "HOLD_KEY"), model: "m", env: "HOLD_KEY"},
		"backend, credentials":    {conf: backendAt("https://api.example.com", "HOLD_KEY"), model: "m", stored: "HOLD_KEY"},
		"loopback that takes key": {conf: backendAt("http://127.0.0.1:1", "HOLD_KEY"), model: "m", env: "HOLD_KEY"},
		"loopback, stored key":    {conf: backendAt("http://[::1]:1", provider.OpenAIKeyEnv), model: "m", stored: provider.OpenAIKeyEnv},
		"backend with no key":     {conf: backendAt("https://api.example.com", ""), model: "m"},
	} {
		t.Run(name, func(t *testing.T) {
			m := modelsIn(t, c.conf)
			if c.env != "" {
				t.Setenv(c.env, fakeKey)
			}
			if c.stored != "" {
				storeKey(t, m, c.stored)
			}
			refused(t, m, c.model)
		})
	}
}

// Only an address is loopback. A name goes wherever the resolver sends it.
func TestOnlyALoopbackAddressIsLoopback(t *testing.T) {
	for _, url := range []string{
		"https://localhost",
		"https://localhost.example.com",
		"https://127.0.0.1.example.com",
		"https://127.0.0.1@example.com",
		"https://127.0.0.1:443@example.com",
		"https://example.com/127.0.0.1",
		"https://example.com#127.0.0.1",
		"https://0.0.0.0",
		"https://[::]",
		"https://10.0.0.1",
	} {
		t.Run(url, func(t *testing.T) {
			refused(t, modelsIn(t, backendAt(url, "")), "m")
		})
	}
	if onLoopback("") {
		t.Error("no URL at all means a provider's own API")
	}
}

func TestALoopbackBackendRuns(t *testing.T) {
	for _, url := range []string{
		"http://127.0.0.1:1",
		"http://127.0.0.2:1",
		"http://[::1]:1",
		"http://[::ffff:127.0.0.1]:1",
		"https://127.0.0.1:1",
	} {
		t.Run(url, func(t *testing.T) {
			t.Setenv(provider.AnthropicKeyEnv, fakeKey) // a key about isn't one in use
			for _, conf := range []string{
				backendAt(url, ""),
				strings.Replace(backendAt(url, ""), "[native]\n", "[native]\n"+allowReal, 1),
			} {
				p, reach, err := keepingKeys(t, conf).Provider(event.SessionMeta{Model: "claude-test"})
				if err != nil || p == nil {
					t.Fatalf("%v %v", p, err)
				}
				if reach.Overridden {
					t.Error("nothing was overridden, so nothing should be logged")
				}
				// What a keyless loopback backend forwards to is its own business: omni
				// can't tell, and real_model's status says so.
				if reach.Hosted {
					t.Error("a keyless loopback backend is taken as a hosted model")
				}
			}
		})
	}
}

// keepingKeys is modelsIn for a test that has already set a key.
func keepingKeys(t *testing.T, conf string) Models {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return Models{Home: home}
}

func TestTheOverrideSaysItWasUsed(t *testing.T) {
	for name, c := range map[string]struct{ conf, model, env string }{
		"provider's API": {"[native]\n" + allowReal, "claude-test", provider.AnthropicKeyEnv},
		"remote backend": {strings.Replace(backendAt("https://api.example.com", "HOLD_KEY"), "[native]\n", "[native]\n"+allowReal, 1), "m", "HOLD_KEY"},
		"backend key":    {strings.Replace(backendAt("http://127.0.0.1:1", "HOLD_KEY"), "[native]\n", "[native]\n"+allowReal, 1), "m", "HOLD_KEY"},
	} {
		t.Run(name, func(t *testing.T) {
			m := modelsIn(t, c.conf)
			t.Setenv(c.env, fakeKey)
			p, reach, err := m.Provider(event.SessionMeta{Model: c.model})
			if err != nil || p == nil || !reach.Overridden || !reach.Hosted {
				t.Fatalf("%v %v %v", p, reach, err)
			}
		})
	}
}

func TestTheOverrideIsOffIfSetFalse(t *testing.T) {
	m := modelsIn(t, "[native]\nallow_real_credentials = false\n")
	t.Setenv(provider.AnthropicKeyEnv, fakeKey)
	refused(t, m, "claude-test")
}

// Neither a repo nor the environment gets a say.
func TestOnlyOmniConfSetsTheOverride(t *testing.T) {
	for name, repo := range map[string]string{
		"table":     "[native]\n" + allowReal,
		"top level": allowReal,
		"dotted":    "native.allow_real_credentials = true\n",
	} {
		t.Run(name, func(t *testing.T) {
			m := modelsIn(t, "")
			t.Setenv(provider.AnthropicKeyEnv, fakeKey)
			t.Setenv("OMNI_NATIVE_ALLOW_REAL_CREDENTIALS", "true")
			t.Setenv("OMNI_ALLOW_REAL_CREDENTIALS", "true")
			dir := t.TempDir()
			t.Chdir(dir)
			if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte(repo), 0o600); err != nil {
				t.Fatal(err)
			}
			refused(t, m, "claude-test")
		})
	}
}

// A client says which model it wants, and no model is a way past.
func TestAModelNameIsNoWayPast(t *testing.T) {
	m := modelsIn(t, backendAt("https://api.example.com", "HOLD_KEY"))
	t.Setenv("HOLD_KEY", fakeKey)
	for _, model := range []string{"local", "127.0.0.1", "http://127.0.0.1:1", "claude-test"} {
		refused(t, m, model)
	}
}

// A config that can't be read is no override.
func TestABrokenConfigIsNoOverride(t *testing.T) {
	m := modelsIn(t, "[native]\nallow_real_credentials = \"yes\"\n")
	t.Setenv(provider.AnthropicKeyEnv, fakeKey)
	if p, reach, err := m.Provider(event.SessionMeta{Model: "claude-test"}); err == nil || p != nil || reach.Overridden {
		t.Fatalf("%v %v %v", p, reach, err)
	}
}

func TestShowSaysTheOverrideIsOn(t *testing.T) {
	m := modelsIn(t, "[native]\n"+allowReal)
	eff, err := config.LoadFrom(m.Home, NativeAgent, config.AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(eff.Show(), "native.allow_real_credentials") {
		t.Fatal(eff.Show())
	}
}

// A local OCR model reads pages only once the person turns native.local_ocr on in
// omni.conf (D80); a repo can't, and a config that can't be read says no.
func TestLocalOCRIsOffUnlessOmniConfTurnsItOn(t *testing.T) {
	if modelsIn(t, "").LocalOCR() {
		t.Fatal("on by default")
	}
	if !modelsIn(t, "[native]\nlocal_ocr = true\n").LocalOCR() {
		t.Fatal("omni.conf didn't turn it on")
	}
	if modelsIn(t, "[native]\nlocal_ocr = \"yes\"\n").LocalOCR() {
		t.Fatal("a config that can't be read turned it on")
	}
	m := modelsIn(t, "")
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(filepath.Join(dir, ".omni.conf"), []byte("[native]\nlocal_ocr = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m.LocalOCR() {
		t.Fatal("a repo turned it on")
	}
}

// A keyless backend on this computer that, by its config, passes what it gets on is a
// hosted model for the browser, though nothing holds it: a gateway, which is a router
// by definition, and a backend that sets headers of its own, which may carry a
// credential (BR-22 review of BR-40).
func TestALoopbackBackendThatForwardsIsHosted(t *testing.T) {
	const url = "http://127.0.0.1:1"
	t.Run("headers", func(t *testing.T) {
		// Config refuses a value shaped like a key or bearer token; one it can't tell
		// from any other value loads, and may be a team's token all the same.
		conf := backendAt(url, "") + "\n[backends.b.headers]\nX-Proxy-Team = \"team-a\"\n"
		p, reach, err := keepingKeys(t, conf).Provider(event.SessionMeta{Model: "m"})
		if err != nil || p == nil {
			t.Fatalf("%v %v", p, err)
		}
		if !reach.Hosted || reach.Overridden {
			t.Errorf("a backend with headers: %+v", reach)
		}
	})
	t.Run("gateway", func(t *testing.T) {
		m := keepingKeys(t, "[native]\nbackend = \"gw\"\n")
		if err := config.SaveGateways(m.Home, map[string]config.Gateway{"gw": {BaseURL: url, APIStyle: "openai", Model: "m"}}); err != nil {
			t.Fatal(err)
		}
		p, reach, err := m.Provider(event.SessionMeta{Model: "m"})
		if err != nil || p == nil {
			t.Fatalf("%v %v", p, err)
		}
		if !reach.Hosted || reach.Overridden {
			t.Errorf("a keyless gateway on loopback: %+v", reach)
		}
	})
}
