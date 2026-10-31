package daemon

import (
	"log"
	"os"
	"strings"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
)

// NewMCPAuth is the daemon's sign-ins for HTTP MCP servers, in this machine's
// keychain. Making one reads nothing: the keychain waits until an HTTP server, or a
// person, needs it.
func NewMCPAuth(home string, logger *log.Logger) *auth.Manager {
	return auth.New(auth.Options{
		Keychain:          auth.OSKeychain(),
		ClientMetadataURL: auth.DefaultClientMetadataURL,
		KnownKeys:         func() []string { return heldKeys(home) },
		Logf:              logger.Printf,
	})
}

// heldKeys are the provider keys this machine holds, wherever a provider would look
// for one. They're for comparing against, so that none can be bound to a server.
func heldKeys(home string) []string {
	keys := config.CredentialValues(home)
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if !strings.HasSuffix(name, "_API_KEY") && !strings.HasSuffix(name, "_AUTH_TOKEN") {
			continue
		}
		for _, provider := range providerEnvPrefixes {
			if strings.HasPrefix(name, provider) {
				keys = append(keys, value)
			}
		}
	}
	return keys
}

// providerEnvPrefixes start the names providers' tools read keys from. A key for
// anything else in the environment is the person's to give to a server.
var providerEnvPrefixes = []string{
	"ANTHROPIC_", "CLAUDE_", "OPENAI_", "CODEX_", "OPENROUTER_", "GEMINI_", "GOOGLE_", "XAI_",
	"MISTRAL_", "COHERE_", "GROQ_", "DEEPSEEK_", "TOGETHER_", "PERPLEXITY_", "FIREWORKS_",
}
