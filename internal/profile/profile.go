// Package profile is the agent registry: how to launch each supported coding
// agent, and how to steer its HTTP traffic into omni's proxy.
//
// Adding an agent should be a struct literal.
package profile

import (
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/suggest"
)

// APIStyle names the wire schema an agent speaks. It determines whether omni
// can decode (and therefore rewrite) request bodies, or must treat them as
// opaque bytes.
type APIStyle string

const (
	// StyleAnthropic is the Anthropic Messages API. The only style omni can
	// rewrite in v1.
	StyleAnthropic APIStyle = "anthropic"
	// StyleOpenAI is the OpenAI Chat Completions API. Recorded, not rewritten.
	StyleOpenAI APIStyle = "openai"
	// StylePassthrough means the wire format is unmodeled: record bytes, never
	// decode. The correct default for any agent we have not studied.
	StylePassthrough APIStyle = "passthrough"
)

// CanRewrite reports whether omni can decode and mutate bodies in this style.
//
// Both styles omni models put the model name in a top-level "model" string,
// which is the only field routing touches — see proxy.modelField, which
// splices that one value and leaves every other byte alone. Passthrough is
// excluded because an unmodeled body is exactly the one omni promised not
// to decode.
func (s APIStyle) CanRewrite() bool {
	return s == StyleAnthropic || s == StyleOpenAI
}

// Profile describes one supported agent.
type Profile struct {
	// Name is the canonical agent name, as typed: `omni <name>`.
	Name string
	// Aliases are alternative names resolving to this profile.
	Aliases []string
	// Binary is the executable looked up on PATH.
	Binary string
	// Desc is a short human label for --help.
	Desc string

	// BaseURLEnv is the environment variable that redirects this agent's API
	// calls at omni's proxy (Tier 1 interception). Empty means the agent cannot
	// be steered by environment alone and requires Shim.
	BaseURLEnv string
	// Upstream is the real endpoint omni forwards to.
	Upstream string
	// APIStyle is the wire schema for bodies on Upstream.
	APIStyle APIStyle

	// TrustEnv lists environment variables that make this agent's runtime trust
	// omni's CA (Tier 2 full MITM). Empty means Tier 2 is unsupported for this
	// agent — omni must say so rather than silently leaving traffic
	// unintercepted.
	TrustEnv []string

	// Login is the command a person runs in their own terminal to sign in. omni
	// shows it and never runs it. Empty for an agent with no sign-in to report.
	Login string
	// StatusArgs read the agent's sign-in state, changing nothing and calling no
	// model, and Status makes sense of what they print. Fixed here: nothing a
	// client sends reaches them.
	StatusArgs []string
	Status     func(output string) SignIn

	// AddServer returns the arguments that add stdio MCP servers to this launch of the
	// agent, without touching the user's own configuration. Servers added together go
	// in one set of flags, as a flag given twice may only keep its last value. Nil means
	// the agent has no way to, so it goes without the bridge and omni's browser.
	AddServer func(...MCPServer) ([]string, error)

	// Limit returns the arguments that give this launch a session's folders and keep
	// its tools out of the paths it must not reach, without touching the user's own
	// configuration, and says what the agent can't be told. Nil means the agent can be
	// told none of it.
	Limit func(Reach) (Limits, error)

	// Gate returns what puts omni's taint gate in front of every tool call this
	// launch makes, without touching the person's own configuration, or refuses with
	// a Refused. Nil means the agent has no hook to carry it, so it goes without
	// the bridge.
	Gate func(GateSpec) (GateLaunch, error)

	// Idle returns the settings that make this agent report when its turns start, end
	// and wait for a permission, to omni, without touching the person's own
	// configuration, or refuses with a Refused. Nil means the agent has no hooks
	// omni trusts for this, so it is never nudged and its owner is only notified.
	Idle func(IdleSpec) (IdleLaunch, error)

	// Safe checks this launch can have the bridge, and returns the flags that hold off
	// interactive shells and web search for the whole session, or refuses with a
	// Refused when the person typed, or configured, a way around the gate: skipping
	// permission checks, or full access. Nil means the agent can't be launched safely
	// with the bridge.
	Safe func(SafeSpec) ([]string, error)

	// Shim optionally writes a temporary config file for agents that cannot be
	// steered by environment alone, returning extra env and a cleanup func.
	// Nil for env-steerable agents.
	Shim func(LaunchContext) (env []string, cleanup func(), err error)
}

// LaunchContext is what a Shim needs to write its config.
type LaunchContext struct {
	// ProxyURL is omni's listening address, e.g. "http://127.0.0.1:54312".
	ProxyURL string
	// CAPath is the PEM path for Tier 2, or "" when Tier 2 is not active.
	CAPath string
	// OmniHome is the resolved $OMNI_HOME (or ~/.omni).
	OmniHome string
}

// MCPServer is a server to add to one launch.
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	// Dir is a private directory that lasts as long as the launch, for an agent that
	// reads its servers from a file.
	Dir string
	// Tools are the server's tools the agent may call without asking, by exact name.
	// Nothing else of the server's, and nothing of anyone else's, is let through.
	Tools []string
	// Instructions is told to the agent as instructions of its own, as a server's
	// alone reach some models less surely.
	Instructions string
	// Env is the user's [env] config the agent is launched with, which can say where
	// the agent keeps its own config (CODEX_HOME).
	Env map[string]string
	// Launch is what the person typed after the agent's name, so that a launch adds to
	// their flags and never takes the place of one.
	Launch []string
	// CallTimeout is how long the agent should wait on one of the server's calls,
	// for a server whose calls can wait on a person. Zero leaves the agent's own.
	CallTimeout time.Duration
}

// SupportsTier2 reports whether full-MITM interception is possible for this
// agent. When false, --all-traffic must fail loudly rather than degrade.
func (p *Profile) SupportsTier2() bool { return len(p.TrustEnv) > 0 }

// Env returns the environment additions that steer this agent into omni.
// caPath is empty when Tier 2 is not active.
//
// These values always win over user-supplied [env] config: omni cannot do its
// job if the agent is pointed somewhere else.
func (p *Profile) Env(proxyURL, caPath string) []string {
	var env []string
	if p.BaseURLEnv != "" {
		env = append(env, p.BaseURLEnv+"="+proxyURL)
	}
	if caPath != "" {
		for _, k := range p.TrustEnv {
			env = append(env, k+"="+caPath)
		}
	}
	return env
}

// Resolve looks up the agent binary on PATH.
func (p *Profile) Resolve() (string, error) {
	path, err := exec.LookPath(p.Binary)
	if err != nil {
		return "", fmt.Errorf("agent %q: binary %q not found on PATH", p.Name, p.Binary)
	}
	return path, nil
}

// Locate finds the binary a launch would run, for reporting on it: the one config
// names if it names one, and otherwise the one on PATH.
func (p *Profile) Locate(configured string) (string, error) {
	if configured == "" {
		return p.Resolve()
	}
	path, err := exec.LookPath(configured)
	if err != nil {
		return "", fmt.Errorf("agent %q: binary %q not found", p.Name, configured)
	}
	return path, nil
}

// Reserved names can never be agent names; they always resolve as subcommands.
var Reserved = []string{
	"init", "config", "ca", "version", "help", "completions", "session", "sessions", "attach", "chat", "revert", "todo", "approve", "ask", "acp", "inbox", "escalation", "escalations", "tasks", "schedule", "memory", "device", "run", "serve", "mcp", "bridge", "gate", "idle-hook",
	"status", "agents", "models", "gateway", "stop", "activity", "report", "breaker", "browser", "doc", "key", "whoami", "peers", "eval", "route", "project", "unlock", "ocr", "setup", "skill", "daemon",
}

// IsReserved reports whether name collides with the subcommand namespace.
func IsReserved(name string) bool {
	for _, r := range Reserved {
		if name == r {
			return true
		}
	}
	return false
}

var registry = map[string]*Profile{}

func register(p *Profile) {
	registry[p.Name] = p
	for _, a := range p.Aliases {
		registry[a] = p
	}
}

// Lookup returns the profile for name, or nil.
func Lookup(name string) *Profile { return registry[name] }

// All returns every registered profile, deduplicated and sorted by name.
func All() []*Profile {
	seen := map[string]bool{}
	var out []*Profile
	for _, p := range registry {
		if !seen[p.Name] {
			seen[p.Name] = true
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Names returns all canonical profile names, sorted.
func Names() []string {
	var out []string
	for _, p := range All() {
		out = append(out, p.Name)
	}
	return out
}

// Suggest returns the profile names close enough to input to be worth
// offering as a correction. Matching is case-insensitive: agent names are
// lowercase, and `omni Claude` is a typo worth catching.
func Suggest(input string) []string {
	return suggest.Near(strings.ToLower(input), Names())
}
