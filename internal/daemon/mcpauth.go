package daemon

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/ergonlabs-io/omni/internal/apikeys"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// NewMCPAuth is the daemon's credentials for MCP servers, in this machine's keychain:
// sign-ins for HTTP servers, and secrets for stdio ones. Making one reads nothing:
// the keychain waits until a server, or a person, needs it. Each stdio secret it
// hands out or is given goes to secrets, so that what sessions' tools say is
// redacted of it.
func NewMCPAuth(home string, logger *log.Logger, secrets *tools.Secrets, keys *apikeys.Store) *auth.Manager {
	return auth.New(mcpAuthOptions(home, logger, secrets, keys))
}

// mcpAuthOptions are NewMCPAuth's. Home is in them so a sign-in's callback is one of
// omni's own ports.
func mcpAuthOptions(home string, logger *log.Logger, secrets *tools.Secrets, keys *apikeys.Store) auth.Options {
	opts := auth.Options{
		Keychain:          auth.OSKeychain(),
		ClientMetadataURL: auth.DefaultClientMetadataURL,
		Home:              home,
		// A key a person added to omni is a provider key too, and can't be bound.
		KnownKeys: func() []string {
			held := heldKeys(home)
			if keys != nil {
				held = append(held, keys.Values()...)
			}
			return held
		},
		Logf: logger.Printf,
	}
	if secrets != nil {
		opts.Seen = func(value string) { secrets.Add(value) }
	}
	return opts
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

// StdioCommands finds the stdio servers a person binds secrets to, by a folder and a
// name, as a session in that folder would launch them.
type StdioCommands struct {
	Projects *project.Store
}

var _ api.MCPCommands = StdioCommands{}

// FindCommand implements api.MCPCommands. A secret is bound to a project, so a folder
// that isn't in one has nothing to bind to.
func (c StdioCommands) FindCommand(path, server string) (api.MCPCommand, error) {
	if !filepath.IsAbs(path) {
		return api.MCPCommand{}, errors.New("give the project's folder as an absolute path")
	}
	p, ok, err := c.Projects.Resolve(path)
	if err != nil {
		return api.MCPCommand{}, err
	}
	if !ok {
		return api.MCPCommand{}, errors.New("that folder isn't in a project yet: start a session there first")
	}
	s, err := loop.StdioServer(path, userSettings(), server)
	if err != nil {
		return api.MCPCommand{}, err
	}
	return api.MCPCommand{Project: string(p.ID), ProjectName: p.Name, Server: s.Name, Command: s.Launch(), Dir: s.LaunchDir()}, nil
}

// userSettings is the user's Claude Code settings, where sessions find the servers
// that are the user's own. Empty means there's no home to look in.
func userSettings() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude.json")
}
