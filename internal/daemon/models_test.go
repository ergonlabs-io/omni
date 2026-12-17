package daemon

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/tools"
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

func TestAccount(t *testing.T) {
	for name, c := range map[string]struct {
		conf string
		name string
		max  int
	}{
		"nothing set":     {"", provider.FamilyAnthropic, capacity.DefaultMaxInflight},
		"a default":       {"[native]\nmax_inflight = 3\n", provider.FamilyAnthropic, 3},
		"an override":     {"[native]\nmax_inflight = 3\n[native.provider_max_inflight]\nanthropic = 5\n", provider.FamilyAnthropic, 5},
		"another's":       {"[native]\nmax_inflight = 3\n[native.provider_max_inflight]\nopenai = 5\n", provider.FamilyAnthropic, 3},
		"a backend":       {"[native]\nbackend = \"local\"\nmax_inflight = 3\n" + localBackend, "local", 3},
		"a backend's own": {"[native]\nbackend = \"local\"\n[native.provider_max_inflight]\nlocal = 2\n" + localBackend, "local", 2},
	} {
		t.Run(name, func(t *testing.T) {
			got, limit := modelsIn(t, c.conf).Account(provider.FamilyAnthropic)
			if got != c.name || limit != c.max {
				t.Fatalf("got %s at %d, want %s at %d", got, limit, c.name, c.max)
			}
		})
	}
}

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

func TestFirstPartyServersAreReadFromConfigEveryTime(t *testing.T) {
	home := t.TempDir()
	m := Models{Home: home}
	conf := config.GlobalConfigPath(home)
	if err := os.WriteFile(conf, []byte("[native]\nfirst_party_servers = [\"omni.fake\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.FirstParty(); !slices.Equal(got, []string{"omni.fake"}) {
		t.Fatalf("got %v", got)
	}
	if err := os.WriteFile(conf, []byte("[native]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.FirstParty(); !slices.Equal(got, []string{"omni.browser"}) {
		t.Fatalf("after taking the line out: %v", got)
	}
	if err := os.WriteFile(conf, []byte("[native]\nfirst_party_servers = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := m.FirstParty(); len(got) != 0 {
		t.Fatalf("after turning it off: %v", got)
	}
}

// A setting can't be honoured from a file that can't be read, and off is the safe way
// to be wrong about one.
func TestABrokenConfigTurnsOnNoFirstPartyServer(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(config.GlobalConfigPath(home), []byte("[native\nfirst_party_servers = [\"omni.fake\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (Models{Home: home}).FirstParty(); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestKnownHoldsTheKeysThisMachineHas(t *testing.T) {
	const stored, viaBackend = "stored-fake-value-9d2", "backend-fake-value-3a1"
	t.Setenv("PLAIN_BACKEND_VAR", viaBackend)
	m := modelsIn(t, backendAt("https://api.example.com", "PLAIN_BACKEND_VAR"))
	m.Secrets = tools.NewSecrets(nil)
	if err := os.WriteFile(config.CredentialsPath(m.Home), []byte("ANYTHING="+stored+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hide := m.Known().FileLines("a.go")
	if got := hide(stored + " " + viaBackend); got != tools.RedactedText+" "+tools.RedactedText {
		t.Fatalf("%q", got)
	}
}

// A fork asks config which style a model speaks, without a credential.
func TestAPIStyleIsWhatConfigSays(t *testing.T) {
	if style, ok := modelsIn(t, "").APIStyle("", "claude-test"); !ok || style != provider.FamilyAnthropic {
		t.Errorf("by name: %q %v", style, ok)
	}
	if _, ok := modelsIn(t, "").APIStyle("", "mystery"); ok {
		t.Error("an unknown model was placed")
	}
	m := modelsIn(t, "[native]\nbackend = \"local\"\n"+localBackend)
	if style, ok := m.APIStyle("", "anything"); !ok || style != provider.FamilyOpenAI {
		t.Errorf("by backend: %q %v", style, ok)
	}
	if _, ok := modelsIn(t, "[native]\nbackend = \"gone\"\n").APIStyle("", "m"); ok {
		t.Error("a missing backend placed a model")
	}
}

// A price omni.conf sets is the one a dollar budget goes by, from the next read of it,
// so a model omni has no price for can run under a cap.
func TestAPriceInConfigIsTheBudgetsPrice(t *testing.T) {
	t.Cleanup(func() { ledger.UseConfigPrices(nil) })
	m := modelsIn(t, "[models.\"qwen/*\"]\nprice_input = 0.5\nprice_output = 2\n")
	now := time.Now()
	if ledger.DefaultPrices().Priced("qwen/qwen3-coder", now) {
		t.Fatal("priced before config was read")
	}
	if _, err := m.Budget(); err != nil {
		t.Fatal(err)
	}
	if !ledger.DefaultPrices().Priced("qwen/qwen3-coder", now) {
		t.Fatal("omni.conf's price isn't the ledger's")
	}
	if err := os.WriteFile(config.GlobalConfigPath(m.Home), []byte("[native]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Budget(); err != nil {
		t.Fatal(err)
	}
	if ledger.DefaultPrices().Priced("qwen/qwen3-coder", now) {
		t.Fatal("a price taken out of omni.conf stayed")
	}
}
