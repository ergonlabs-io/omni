package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
)

// CodexChatGPTUpstream is where Codex sends model traffic when signed in with
// ChatGPT. It is Codex's own default, not a documented API, so it can move in
// any release; the `upstream` config key overrides it without a new omni.
const CodexChatGPTUpstream = config.CodexChatGPTUpstream

// codexChatGPTProvider names the per-run provider. It is distinct from "omni",
// the name our docs suggest for a hand-written provider, so that an entry in
// the user's own config.toml is not replaced.
const codexChatGPTProvider = "omni_chatgpt"

// CodexAuth is how a Codex install is signed in.
type CodexAuth int

const (
	// CodexAuthUnknown means omni could not tell: no auth.json (credentials
	// may be in the OS keyring), or one it could not read.
	CodexAuthUnknown CodexAuth = iota
	// CodexAuthAPIKey is an OpenAI API key.
	CodexAuthAPIKey
	// CodexAuthChatGPT is a ChatGPT account login.
	CodexAuthChatGPT
)

// CodexHome resolves Codex's state directory for the child omni will launch:
// a CODEX_HOME in the user's [env] config wins, as it does in childEnv.
func CodexHome(userEnv map[string]string) string {
	if v := userEnv["CODEX_HOME"]; v != "" {
		return v
	}
	if v := os.Getenv("CODEX_HOME"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// DetectCodexAuth reports how Codex under codexHome is signed in.
//
// auth.json holds live credentials, so this decodes the one field that names
// the mode and keeps the others as opaque bytes that are only tested for
// presence. None of them can reach a diagnostic. Older files have no
// auth_mode, hence the fallback.
func DetectCodexAuth(codexHome string) CodexAuth {
	if codexHome == "" {
		return CodexAuthUnknown
	}
	data, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil {
		return CodexAuthUnknown
	}
	var f struct {
		Mode   string          `json:"auth_mode"`
		APIKey json.RawMessage `json:"OPENAI_API_KEY"`
		Tokens json.RawMessage `json:"tokens"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return CodexAuthUnknown
	}
	switch mode := strings.ToLower(f.Mode); {
	case strings.HasPrefix(mode, "chatgpt"):
		return CodexAuthChatGPT
	case mode == "apikey":
		return CodexAuthAPIKey
	case mode != "":
		return CodexAuthUnknown
	}
	switch {
	case present(f.APIKey):
		return CodexAuthAPIKey
	case present(f.Tokens):
		return CodexAuthChatGPT
	}
	return CodexAuthUnknown
}

func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null" && string(raw) != `""`
}

// CodexChatGPTArgs returns the per-run overrides that send a ChatGPT-login
// Codex through omni. They are global options, so they go before anything the
// user typed, which stays verbatim and can still override them. Nothing is
// written to ~/.codex/config.toml.
//
// requires_openai_auth keeps Codex presenting its own ChatGPT login.
// supports_websockets=false is what makes the traffic visible: omni records
// HTTP exchanges, and over a WebSocket it would see nothing.
func CodexChatGPTArgs(proxyURL string) []string {
	return []string{
		"-c", "model_provider=" + codexChatGPTProvider,
		"-c", "model_providers." + codexChatGPTProvider + `={name="omni",base_url="` + proxyURL +
			`",wire_api="responses",requires_openai_auth=true,supports_websockets=false}`,
	}
}

// codexAddServer adds a server with -c, which lasts for this run. Nothing is written to
// ~/.codex/config.toml. These go on a command line anyone can read, so what goes in
// Args must be nothing secret. A JSON string is a TOML basic string, and a JSON array
// of them a TOML array.
func codexAddServer(s MCPServer) ([]string, error) {
	command, err := json.Marshal(s.Command)
	if err != nil {
		return nil, err
	}
	args, err := json.Marshal(s.Args)
	if err != nil {
		return nil, err
	}
	key := "mcp_servers." + s.Name
	return []string{"-c", key + ".command=" + string(command), "-c", key + ".args=" + string(args)}, nil
}
