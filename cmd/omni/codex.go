package main

import (
	"fmt"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// codexRouting is the per-launch outcome of the chatgpt_routing setting.
type codexRouting struct {
	// auth is how Codex is signed in. Only meaningful for the codex profile.
	auth profile.CodexAuth
	// active means this launch passes the overrides.
	active bool
	// reason says why a requested routing is not active, for --dry-run and
	// for the warning at launch. Empty when active or not requested.
	reason string
	// warning says something the user should know about an active routing,
	// in the same two places.
	warning string
}

// planCodexRouting decides whether this launch routes a ChatGPT login through
// omni, and if so moves the upstream to match.
//
// Moving the upstream here, before anything reads it, keeps one answer to
// "where would this agent have gone?". The credential boundary asks exactly
// that question, and a rule aimed at api.openai.com must not be treated as the
// agent's own host once the agent is presenting a ChatGPT token.
//
// An API-key login is left alone even with the setting on: it has no account on
// the ChatGPT backend, so the overrides would only break it.
func planCodexRouting(p *profile.Profile, eff *config.Effective) codexRouting {
	if p.Name != "codex" {
		return codexRouting{}
	}
	r := codexRouting{auth: profile.DetectCodexAuth(profile.CodexHome(eff.Env.V))}
	if !eff.ChatGPTRouting.V {
		return r
	}
	switch {
	case eff.Mode.V == config.ModeOff:
		r.reason = `mode is "off"`
	case r.auth == profile.CodexAuthAPIKey:
		r.reason = "it applies to a ChatGPT login, and codex is signed in with an API key"
	case r.auth == profile.CodexAuthUnknown:
		r.reason = "omni cannot tell how codex is signed in (no readable auth.json)"
	default:
		r.active = true
		eff.DeriveUpstream(profile.CodexChatGPTUpstream, "chatgpt_routing")
		r.warning = eff.ChatGPTUpstreamWarning()
	}
	return r
}

// agentArgs returns the arguments for the agent: omni's overrides, when there
// are any, ahead of the user's, which are passed through verbatim.
func (r codexRouting) agentArgs(proxyURL string, userArgs []string) []string {
	if !r.active {
		return userArgs
	}
	return append(profile.CodexChatGPTArgs(proxyURL), userArgs...)
}

// emptyRecordingHints explains a recording with no exchanges in it. It names
// the actual cause when omni can tell, and the generic possibilities when it
// cannot.
func emptyRecordingHints(p *profile.Profile, r codexRouting) []string {
	if p.Name == "codex" && r.auth == profile.CodexAuthChatGPT && !r.active {
		return []string{
			"codex is signed in with ChatGPT, so its model calls go over a WebSocket to " +
				"chatgpt.com, which never passes through omni; " + p.BaseURLEnv + " does not move them",
			"to capture them, set chatgpt_routing = true under [agents.codex] in " +
				"~/.omni/omni.conf (this switches codex to HTTP for the run), or sign codex " +
				"in with an API key",
		}
	}
	if p.BaseURLEnv == "" {
		return nil
	}
	return []string{fmt.Sprintf("%s is launched with %s pointed at omni; an agent that ignores it,"+
		" or that authenticates a way that uses a different endpoint, talks to its"+
		" provider directly and omni never sees it", p.Name, p.BaseURLEnv)}
}
