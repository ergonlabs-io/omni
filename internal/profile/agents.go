package profile

// Built-in agent profiles.
//
// Several fields here are marked [ASSUMED] in internal-docs/03-agent-profiles.md
// and must be confirmed against real captured traffic in Phase 0. Where a value
// is unconfirmed it is left conservative (Tier 2 unsupported, passthrough
// style) so omni fails loudly rather than silently mis-handling traffic.

func init() {
	register(&Profile{
		Name:       "claude",
		Aliases:    []string{"claude-code", "cc"},
		Binary:     "claude",
		Desc:       "Claude Code",
		Login:      "claude auth login",
		Status:     parseClaudeStatus,
		StatusArgs: []string{"auth", "status", "--json"},
		BaseURLEnv: "ANTHROPIC_BASE_URL",
		Upstream:   "https://api.anthropic.com",
		APIStyle:   StyleAnthropic,
		// Node reads NODE_EXTRA_CA_CERTS. Reliable.
		TrustEnv:  []string{"NODE_EXTRA_CA_CERTS"},
		AddServer: claudeAddServer,
		Limit:     claudeLimit,
		Gate:      claudeGate,
		Idle:      claudeIdle,
		Safe:      claudeSafe,
	})

	register(&Profile{
		Name:       "codex",
		Binary:     "codex",
		Desc:       "Codex",
		Login:      "codex login",
		Status:     parseCodexStatus,
		StatusArgs: []string{"login", "status"},
		AddServer:  codexAddServer,
		Limit:      codexLimit,
		Gate:       codexGate,
		Safe:       codexSafe,
		// OPENAI_BASE_URL is observed, not assumed — and it is not enough.
		// Codex reads it, but under ChatGPT auth it redirects only the
		// ancillary endpoints (plugins, analytics, MCP, settings). The model
		// call follows the base_url of the [model_providers.*] entry in
		// Codex's own config, and nothing else moves it. `chatgpt_base_url`
		// does not move it either. Verified against codex 0.163.0: the model
		// call is a WebSocket to wss://chatgpt.com/backend-api/codex/responses.
		//
		// An API-key login does not follow it for model calls either: 0.163.0
		// went straight to https://api.openai.com/v1/responses with it set.
		// It is kept because it costs nothing, but it must not be read as
		// "codex is intercepted". An API-key login needs a provider the user
		// aims at a pinned listen_port; codex.go has the opt-in for ChatGPT.
		BaseURLEnv: "OPENAI_BASE_URL",
		Upstream:   "https://api.openai.com",
		APIStyle:   StyleOpenAI,
		// Confirmed Rust, and the binary carries rustls and its own webpki
		// trust anchors, which is the case that ignores every CA env var.
		// Tier 2 stays unsupported: SupportsTier2() == false makes
		// --all-traffic error clearly instead of silently not intercepting.
		TrustEnv: nil,
	})
}
