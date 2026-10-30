package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectCodexAuth(t *testing.T) {
	cases := []struct {
		name, body string
		want       CodexAuth
	}{
		{"chatgpt mode", `{"auth_mode":"chatgpt","tokens":{"access_token":"x"}}`, CodexAuthChatGPT},
		{"externally supplied chatgpt tokens", `{"auth_mode":"chatgptAuthTokens"}`, CodexAuthChatGPT},
		{"api key mode", `{"auth_mode":"apikey","OPENAI_API_KEY":"x"}`, CodexAuthAPIKey},
		{"mode wins over a stray key field", `{"auth_mode":"chatgpt","OPENAI_API_KEY":"x"}`, CodexAuthChatGPT},
		{"older file with tokens", `{"tokens":{"access_token":"x"},"OPENAI_API_KEY":null}`, CodexAuthChatGPT},
		{"older file with a key", `{"OPENAI_API_KEY":"x"}`, CodexAuthAPIKey},
		{"a mode we have not met", `{"auth_mode":"someday"}`, CodexAuthUnknown},
		{"empty object", `{}`, CodexAuthUnknown},
		{"not json", `nope`, CodexAuthUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := DetectCodexAuth(dir); got != c.want {
				t.Errorf("DetectCodexAuth = %v, want %v", got, c.want)
			}
		})
	}
}

// Credentials in the OS keyring leave no auth.json. That is "cannot tell", not
// "API key": the warning must not claim a cause it did not observe.
func TestDetectCodexAuthWithNoFileIsUnknown(t *testing.T) {
	if got := DetectCodexAuth(t.TempDir()); got != CodexAuthUnknown {
		t.Errorf("DetectCodexAuth = %v, want unknown", got)
	}
	if got := DetectCodexAuth(""); got != CodexAuthUnknown {
		t.Errorf("DetectCodexAuth(\"\") = %v, want unknown", got)
	}
}

func TestCodexHomeResolution(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	t.Setenv("CODEX_HOME", "")
	if got := CodexHome(nil); got != filepath.Join("/home/me", ".codex") {
		t.Errorf("default = %q", got)
	}
	t.Setenv("CODEX_HOME", "/env/codex")
	if got := CodexHome(nil); got != "/env/codex" {
		t.Errorf("environment = %q", got)
	}
	// [env] is what the child actually receives, so it has to win here too.
	if got := CodexHome(map[string]string{"CODEX_HOME": "/conf/codex"}); got != "/conf/codex" {
		t.Errorf("[env] = %q", got)
	}
}

// Each of these is load-bearing. Without supports_websockets=false the traffic
// is a WebSocket omni cannot record; without requires_openai_auth Codex does
// not present its ChatGPT login.
func TestCodexChatGPTArgs(t *testing.T) {
	const proxy = "http://127.0.0.1:54312"
	args := CodexChatGPTArgs(proxy)
	if len(args) != 4 || args[0] != "-c" || args[2] != "-c" {
		t.Fatalf("args = %v, want two -c overrides", args)
	}
	if args[1] != "model_provider="+codexChatGPTProvider {
		t.Errorf("provider selection = %q", args[1])
	}
	for _, want := range []string{
		"model_providers." + codexChatGPTProvider + "=",
		`base_url="` + proxy + `"`,
		`wire_api="responses"`,
		"requires_openai_auth=true",
		"supports_websockets=false",
	} {
		if !strings.Contains(args[3], want) {
			t.Errorf("override %q does not contain %q", args[3], want)
		}
	}
}
