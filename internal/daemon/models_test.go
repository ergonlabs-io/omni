package daemon

import (
	"os"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

func modelsIn(t *testing.T, conf string) Models {
	t.Helper()
	for _, name := range []string{provider.AnthropicKeyEnv, provider.AnthropicTokenEnv, provider.OpenAIKeyEnv} {
		t.Setenv(name, "")
	}
	home := t.TempDir()
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return Models{Home: home}
}

const localBackend = `
[backends.local]
base_url = "http://127.0.0.1:1"
api_style = "openai"
model = "from-backend"
`

func TestDefaultModel(t *testing.T) {
	for name, c := range map[string]struct{ conf, want string }{
		"nothing":      {"", ""},
		"native.model": {"[native]\nmodel = \"from-native\"\n", "from-native"},
		"the backend":  {"[native]\nbackend = \"local\"\n" + localBackend, "from-backend"},
		"both":         {"[native]\nmodel = \"from-native\"\nbackend = \"local\"\n" + localBackend, "from-native"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := modelsIn(t, c.conf).Default(); got != c.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestProviderIsTheBackendConfigNames(t *testing.T) {
	m := modelsIn(t, "[native]\nbackend = \"local\"\n"+localBackend)
	p, _, err := m.Provider(event.SessionMeta{Model: "anything"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Family() != provider.FamilyOpenAI {
		t.Fatalf("family %q", p.Family())
	}
}

// What these return is what a person reads in the session's log.
func TestProviderSaysWhatIsMissing(t *testing.T) {
	for name, c := range map[string]struct {
		conf, model string
		want        []string
	}{
		"no model":        {"", "", []string{"no model", "native.model"}},
		"no key":          {"[native]\n" + allowReal, "claude-test", []string{"ANTHROPIC_API_KEY", "credentials"}},
		"no key, openai":  {"[native]\n" + allowReal, "gpt-test", []string{"OPENAI_API_KEY"}},
		"unknown model":   {"", "mystery", []string{"mystery", "native.backend"}},
		"unknown backend": {"[native]\nbackend = \"gone\"\n", "m", []string{"gone", "backends"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := modelsIn(t, c.conf).Provider(event.SessionMeta{Model: c.model})
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("no %q in %q", want, err)
				}
			}
		})
	}
}

// The daemon outlives an edit to the file.
func TestConfigIsReadEachTime(t *testing.T) {
	m := modelsIn(t, "")
	if got := m.Default(); got != "" {
		t.Fatalf("got %q", got)
	}
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[native]\nmodel = \"later\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.Default(); got != "later" {
		t.Fatalf("got %q", got)
	}
}
