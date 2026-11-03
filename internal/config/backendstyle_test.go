package config

import (
	"strings"
	"testing"
)

const mixedGateway = `
[backends.work]
base_url  = "https://gateway.example.com"
api_style = "anthropic"
api_key_env = "WORK_KEY"
model = "claude-x"

[backends.work.models."gpt-*"]
api_style = "openai"

[backends.work.models."gpt-4.1-legacy"]
api_style = "anthropic"
`

func loadMixed(t *testing.T, conf string) *Effective {
	t.Helper()
	home := t.TempDir()
	writeTestFile(t, GlobalConfigPath(home), conf)
	testCWD(t)
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAModelOverridesItsBackendsAPIStyle(t *testing.T) {
	b := loadMixed(t, mixedGateway).Backends.V["work"]
	for model, want := range map[string]string{
		"claude-x":        "anthropic",
		"gpt-5":           "openai",
		"gpt-4.1-legacy":  "anthropic", // the more specific glob wins
		"gpt-4.1-legacy2": "openai",
	} {
		if got, source := b.StyleFor(model); got != want || source == "" {
			t.Errorf("%s: %q from %q, want %q", model, got, source, want)
		}
	}
	if b.APIStyle != "anthropic" {
		t.Fatalf("the backend's own style moved: %q", b.APIStyle)
	}
}

func TestBackendStyleDefaultsToAnthropic(t *testing.T) {
	b := loadMixed(t, "[backends.w]\nbase_url = \"https://g.example.com\"\n[backends.w.models.\"gpt-*\"]\napi_style = \"openai\"\n").Backends.V["w"]
	if s, _ := b.StyleFor("claude-x"); s != "anthropic" {
		t.Fatalf("got %q", s)
	}
	if s, _ := b.StyleFor("gpt-5"); s != "openai" {
		t.Fatalf("got %q", s)
	}
}

func TestShowGivesEachOverrideItsProvenance(t *testing.T) {
	rows := loadMixed(t, mixedGateway+"[native]\nbackend = \"work\"\nmodel = \"gpt-5\"\n").Rows()
	got := map[string]Row{}
	for _, r := range rows {
		got[r.Path] = r
	}
	for path, want := range map[string]string{
		"backends.work.models.gpt-*.api_style":          `"openai"`,
		"backends.work.models.gpt-4.1-legacy.api_style": `"anthropic"`,
		"native.api_style":                              `"openai"`,
	} {
		r, ok := got[path]
		if !ok || r.Value != want || !strings.Contains(r.Source, "omni.conf") {
			t.Errorf("%s: %+v", path, r)
		}
	}
}

func TestABadStyleOrGlobIsACheckError(t *testing.T) {
	for name, c := range map[string]struct{ table, want string }{
		"style":    {"[backends.work.models.\"gpt-*\"]\napi_style = \"vertex\"\n", "invalid api_style"},
		"no style": {"[backends.work.models.\"gpt-*\"]\n", "needs api_style"},
		"glob":     {"[backends.work.models.\"gpt 5!\"]\napi_style = \"openai\"\n", "can't be a model's name"},
		"key":      {"[backends.work.models.\"gpt-*\"]\napi_stlye = \"openai\"\n", "unknown config key"},
	} {
		t.Run(name, func(t *testing.T) {
			e := loadMixed(t, "[backends.work]\nbase_url = \"https://g.example.com\"\n"+c.table)
			var found bool
			for _, iss := range e.Check() {
				found = found || (iss.Level >= LevelError && strings.Contains(iss.Message, c.want))
			}
			if !found {
				t.Fatalf("no error mentioning %q: %v", c.want, e.Check())
			}
		})
	}
}

// A repo you cloned has no say in which API a model speaks.
func TestARepoCannotSetAModelsAPIStyle(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, GlobalConfigPath(home), "[backends.b]\nbase_url = \"http://127.0.0.1:1\"\n")
	dir := testCWD(t)
	writeTestFile(t, dir+"/"+ProjectConfigName, "[backends.b.models.\"*\"]\napi_style = \"openai\"\n")
	e, err := LoadFrom(home, "native", AgentDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	b := e.Backends.V["b"]
	if len(b.Models) != 0 {
		t.Fatalf("the repo set %+v", b.Models)
	}
	if s, _ := b.StyleFor("gpt-5"); s != "anthropic" {
		t.Fatalf("got %q", s)
	}
	if projectAllowedPath("backends.b.models.gpt-5.api_style") {
		t.Fatal("writable from ./.omni.conf")
	}
}

// omni routes and doesn't translate: a wrapped agent's own style must be the style
// the backend would speak for what it sends.
func TestAnOverrideOfAnotherStyleIsAMismatchForAWrappedAgent(t *testing.T) {
	e := loadMixed(t, mixedGateway+"[agents.claude]\n[[agents.claude.route]]\nmatch = \"*\"\nbackend = \"work\"\n")
	b := e.Backends.V["work"]
	b.Model = "" // the agent's own model goes through, and could be any
	e.Backends.V["work"] = b
	e.Routes.V = []Rule{{Match: "*", Backend: "work"}}
	if _, issues := e.Resolve("anthropic"); !anyError(issues, `speaks "openai"`) {
		t.Fatalf("an openai override passed for an anthropic agent: %v", issues)
	}
	e.Routes.V = []Rule{{Match: "*", Backend: "work", Model: "claude-x"}}
	if _, issues := e.Resolve("anthropic"); anyError(issues, "translate") {
		t.Fatalf("a fixed model that speaks the agent's style was refused: %v", issues)
	}
	e.Routes.V = []Rule{{Match: "*", Backend: "work", Model: "gpt-5"}}
	if _, issues := e.Resolve("anthropic"); !anyError(issues, `speaks "openai"`) {
		t.Fatalf("a fixed openai model passed for an anthropic agent: %v", issues)
	}
}

func anyError(issues []Issue, want string) bool {
	for _, i := range issues {
		if i.Level >= LevelError && strings.Contains(i.Message, want) {
			return true
		}
	}
	return false
}
