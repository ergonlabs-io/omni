package config

import (
	"fmt"
	"os"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// Mode controls how much omni does to a session's intercepted traffic.
//
// There is deliberately no separate "route" mode: routing is on whenever
// [[route]] rules exist and Mode is not off. A rule you wrote is a rule you
// meant, and a third mode would only add a state where rules are configured,
// valid, shown by `config show`, and silently doing nothing.
type Mode string

const (
	// ModeOff is passthrough: forward only. Nothing is recorded and no rule
	// is applied.
	ModeOff Mode = "off"
	// ModeRecord captures all traffic to ~/.omni/sessions, and applies any
	// [[route]] rules. Default.
	ModeRecord Mode = "record"
)

// validModes is used both for enum validation and for building a readable
// error message.
var validModes = []Mode{ModeOff, ModeRecord}

func (m Mode) valid() bool {
	for _, v := range validModes {
		if m == v {
			return true
		}
	}
	return false
}

// convMode validates the mode enum.
func convMode(s string) (Mode, error) {
	m := Mode(s)
	if !m.valid() {
		return "", fmt.Errorf("invalid mode %q (want %q or %q)", s, ModeOff, ModeRecord)
	}
	return m, nil
}

// Level classifies a validation Issue by what it does to the run. The three
// values are ordered by severity, so a comparison is enough to ask "is this
// at least an error?".
type Level int

const (
	// LevelWarning is reported and otherwise ignored: it does not fail
	// `omni config check` and does not stop a launch.
	LevelWarning Level = iota
	// LevelError fails `omni config check` with a nonzero exit and aborts a
	// launch before the agent starts, but still lets Load return a usable
	// configuration for `config show` to report.
	LevelError
	// LevelFatal additionally refuses to hand back a usable configuration
	// at all: Load and Override both return an error. Reserved for the one
	// category: a credential-shaped value anywhere in config.
	LevelFatal
)

func (l Level) String() string {
	switch l {
	case LevelFatal:
		return "fatal"
	case LevelError:
		return "error"
	default:
		return "warning"
	}
}

// Issue is a single problem found while loading or validating config.
type Issue struct {
	// Path is the dotted config key the issue concerns, e.g. "proxy.listen"
	// or "record.retention". Empty for issues that are not key-specific.
	Path string
	// Message is a human-readable, actionable description.
	Message string
	// Source is where the offending value came from: "file:line", a layer
	// label such as "(built-in default)" or "(env: OMNI_MODE)", or "(cli
	// flag)".
	Source string
	Level  Level
}

func (i Issue) String() string {
	loc := i.Source
	if loc == "" {
		loc = "(unknown source)"
	}
	if i.Path == "" {
		return fmt.Sprintf("%s: %s [%s]", i.Level, i.Message, loc)
	}
	return fmt.Sprintf("%s: %s: %s [%s]", i.Level, i.Path, i.Message, loc)
}

// Value pairs a resolved config value with provenance: which layer set it.
type Value[T any] struct {
	V      T
	Source string
}

// Effective is the fully merged, per-agent configuration, with per-field
// provenance. It is the output of Load and the input to `omni config show`.
type Effective struct {
	// Agent is the agent name this configuration was resolved for.
	Agent string

	Mode Value[Mode]
	// RecordEnabled turns session recording on. It is orthogonal to Mode
	// and defaults to OFF: interception and routing are cheap and invisible,
	// but recording writes prompts — which routinely contain source code and
	// secrets from the working directory — to ~/.omni/sessions, and that is
	// not something to start doing to someone by default. Recording still
	// requires Mode to be something other than ModeOff, since ModeOff is
	// pure passthrough with no tee to record from.
	RecordEnabled Value[bool]
	// Redact strips credential headers (Authorization, x-api-key,
	// *-api-key) from recorded traffic. Only meaningful when recording.
	Redact Value[bool]
	// Binary overrides the agent's profile.Binary when V is non-empty.
	Binary Value[string]
	// Upstream overrides the agent's profile.Upstream when V is non-empty.
	Upstream Value[string]

	// ListenPort pins the proxy's loopback port. Zero means an ephemeral
	// port, which is the default and what every env-steered agent wants:
	// omni tells the child where it landed. It is pinned only for an agent
	// configured by hand against a URL the user wrote down.
	ListenPort Value[int]

	// ChatGPTRouting opts a Codex signed in with ChatGPT into reaching its
	// backend through omni, using per-run overrides on the codex command
	// line. Without it that traffic is a WebSocket to chatgpt.com that omni
	// never sees. Defaults to OFF: it replaces the WebSocket with HTTP and
	// relies on a backend path Codex does not document, which is the user's
	// call to make and not a default to impose. Global and per-agent only: a
	// repo must not be able to change how a credential travels.
	ChatGPTRouting Value[bool]

	// Routes is the ordered routing rule list, first match wins. Per-agent.
	// See Resolve to pair it with Backends.
	Routes Value[[]Rule]
	// ListedPrices are what gateways' model lists said their models cost.
	ListedPrices map[string]ListedPrice

	// Backends are the declared destinations a rule can target, keyed by
	// name. Global config only.
	Backends Value[map[string]Backend]
	// Env is extra environment injected into the child process.
	Env Value[map[string]string]

	// NativeModel is the model of a native session that names none, and whose
	// project doesn't either. Global config only.
	NativeModel Value[string]
	// NativeBackend names the backend native sessions call. Without one, the
	// model's name picks its provider's own API. Global config only.
	NativeBackend Value[string]
	// NativeRealCredentials lets native sessions use a real provider's
	// credentials, which they are otherwise refused. It is read from omni.conf
	// and nowhere else: no repo, environment variable or client can set it.
	NativeRealCredentials Value[bool]
	// NativeFirstParty names the servers omni ships that are turned on. omni's browser
	// is on by default; first_party_servers in omni.conf replaces the list, so [] turns
	// it off. Like NativeRealCredentials it is read from omni.conf and nowhere else, as
	// these run outside the sandbox: a repo can narrow what one does, and never turn one
	// on.
	NativeFirstParty Value[[]string]
	// NativeBrowserHeaded shows omni's own browser in a window, where a person can see
	// it and take it over, rather than running it with none. A browser that keeps no
	// sign-ins runs with none anyway, as a person could sign in in the window. Read
	// from omni.conf only.
	NativeBrowserHeaded Value[bool]
	// NativeLocalOCR lets `omni doc look` read untrustworthy PDF pages with an OCR
	// model the person installed on this machine, instead of showing pictures of them
	// to the session's model. Off by default: omni ships only the reader for
	// PDFs a computer made. Read from omni.conf only, as it runs a command.
	NativeLocalOCR Value[bool]
	// NativeMCPScript gives native sessions mcp_script: one tool whose argument is
	// JavaScript that calls any of the session's MCP servers and omni's documents,
	// each call judged as one of its own, run on omni's pinned Node in a sandbox of
	// its own. Off by default. Read from omni.conf only, as it runs a program.
	NativeMCPScript Value[bool]
	// NativeRecordedSkills turns on recorded skills (teach by demonstration): the
	// practice browser, skillrun sessions that run a skill's steps with no model, and
	// the omni skill commands. Off by default, and with it off none of them exists.
	// Read from omni.conf only, as it starts a browser.
	NativeRecordedSkills Value[bool]
	// NativeLocalOCRGPU lets that model use the GPU, through Metal on a Mac, which
	// its sandbox otherwise keeps from it: it reads a page in about a quarter of the
	// time, at the price of two more things it may reach, the GPU's driver and
	// Apple's shader compiler, which runs outside the sandbox.
	// Off by default, read from omni.conf only, and only for the OCR model's server.
	NativeLocalOCRGPU Value[bool]
	// NativeMaxInflight limits a provider account's model requests at once, across
	// every native session. NativeProviderMaxInflight overrides it for one account,
	// named by family or backend. Global config only: a repo has no say in how an
	// account is shared.
	NativeMaxInflight         Value[int]
	NativeProviderMaxInflight Value[map[string]int]
	// NativeMaxDepth is how many levels of sessions a session can have below it.
	// NativeTreeMaxTokens is what a tree may spend, and NativeTreeMaxMinutes how long
	// its nested work may run without a break. NativeTreeMaxTasks is how many child
	// sessions and background commands it can run at once. Global config only: these are what stop a repo's
	// instructions from starting a runaway tree.
	NativeMaxDepth       Value[int]
	NativeTreeMaxTokens  Value[int64]
	NativeTreeMaxMinutes Value[int]
	NativeTreeMaxTasks   Value[int]
	// NativeMaxSteps is how many model calls a turn can make. NativeCompactAtPercent
	// is how full of a model's context window a session can get before it has to
	// compact, and NativeSubagentModel what a new child runs on if the call that
	// starts it names no model. Global config only.
	NativeMaxSteps Value[int]
	// NativeImageLongEdge is what a picture's longer side is scaled down to before a
	// model is shown it. Zero is the default.
	NativeImageLongEdge    Value[int]
	NativeCompactAtPercent Value[int]
	NativeSubagentModel    Value[string]
	// NativeMaxSkills and NativeMaxSkillBytes bound the skills a session is told
	// about, which go with every request. Global config only: what a repository may
	// add to the prompt isn't the repository's to say.
	NativeMaxSkills     Value[int]
	NativeMaxSkillBytes Value[int]

	// SandboxInherit, SandboxExclude and SandboxSet are [sandbox.env], which says what
	// reaches a command a native session runs. Read them through SandboxEnv. Global
	// config only.
	SandboxInherit Value[[]string]
	SandboxExclude Value[[]string]
	SandboxSet     map[string]Value[string]
	// SandboxExternal is sandbox.external: native sessions started while it is on run
	// their commands with no sandbox of omni's, because a person has said this machine
	// is already isolated, such as a container without user namespaces. The env strip
	// and the read and edit checks still apply. Like NativeRealCredentials it is read
	// from omni.conf and nowhere else: no repo, environment variable, -c or client can
	// set it, and nothing turns it on because the sandbox failed.
	SandboxExternal Value[bool]

	// SandboxNetwork is sandbox.network: whether a native session's commands start with
	// the network on. Off unless a layer turns it on. omni.conf turning it off is a
	// floor a project's settings can't lift.
	SandboxNetwork Value[bool]
	// SandboxWritable is sandbox.writable, folders outside the project's that its
	// sessions start able to write. Project settings only.
	SandboxWritable Value[[]string]
	// ProjectReadOnly and ProjectPolicy are read_only and policy from project settings.
	// They add to a repo's, which can only narrow, and never replace them.
	ProjectReadOnly Value[[]string]
	ProjectPolicy   Value[[]string]
	// Bridge and Nudge turn the bridge and nudging on for wrapped agents in the project.
	// Project settings only: no file a repository could hold says either.
	Bridge Value[bool]
	Nudge  Value[bool]
	// Schedule* are what a schedule made in the project starts with when its spec says
	// nothing. Project settings only.
	ScheduleTimeZone           Value[string]
	ScheduleOnMissed           Value[string]
	ScheduleExpiresIn          Value[string]
	ScheduleMaxTokensPerFiring Value[int64]
	ScheduleMaxTokensTotal     Value[int64]
	// Project names the project whose settings were applied, or nil for none.
	Project *ProjectInfo
	// Tightened lists project settings a tighter lower layer kept from applying.
	Tightened []Tightening

	// MCP are the [mcp.<id>] tables, keyed by server name. Read them through MCPLimits.
	// Global config only.
	MCP map[string]MCPRule

	// BudgetSessionTokens, BudgetSessionDollars, BudgetDayTokens and BudgetDayDollars are
	// [budget], which says what a session or a day of native sessions may spend. Read
	// them through Budget. Global config only: a repo has no say in what an account spends.
	BudgetSessionTokens  Value[int64]
	BudgetSessionDollars Value[float64]
	BudgetDayTokens      Value[int64]
	BudgetDayDollars     Value[float64]
	// BudgetSessionMinutes is how long a wrapped agent may run, from when omni started it.
	BudgetSessionMinutes     Value[int64]
	BudgetMessageMaxHops     Value[int64]
	BudgetWakeDayWakes       Value[int64]
	BudgetWakeDayTokens      Value[int64]
	BudgetChannelDayMessages Value[int64]
	BudgetChannelDayTokens   Value[int64]
	// BudgetMessageMaxBytes bounds one message between sessions. Global config only.
	BudgetMessageMaxBytes Value[int64]
	// SessionsRetentionDays is how long what a session wrote is kept after it last
	// changed: what the daemon deletes past, on its own, and `omni session gc` too.
	// 0 means never on its own. Global config only.
	SessionsRetentionDays Value[int]
	// SessionsCaptureRetentionDays is how long a capture is kept after it was taken:
	// page text and pictures of pages from omni's browser, and the stored requests
	// that carried them to a model. 0 removes a session's captures as soon as nothing
	// runs it. It is never longer than a SessionsRetentionDays above 0. Global config only.
	SessionsCaptureRetentionDays Value[int]

	// Audit is the [audit] table: where an organization's audit trail goes. Global
	// config only, and off unless omni.conf turns it on.
	Audit Audit

	// Relay is the [relay] table: the relays the daemon keeps a connection to. Global
	// config only, and none unless omni.conf lists some.
	Relay Relay

	// Models are the [models.<glob>] tables, keyed by glob. Read them through
	// ModelSettings. Global config only.
	Models map[string]ModelRule

	// Issues accumulates the problems found while *merging* layers: unknown
	// keys, bad enums, unparsable durations. Each is discovered once, when
	// the layer that caused it is read.
	Issues []Issue

	// checkIssues holds the problems derived from the fully merged state
	// (credential scan, route resolution). Unlike Issues these
	// are recomputed from scratch every time runChecks runs — Override
	// re-runs it, and a check that appended would report the same problem
	// once per invocation. See allIssues.
	checkIssues   []Issue
	agentDefaults AgentDefaults

	// creds holds the secrets read from ~/.omni/credentials. It is
	// deliberately unexported and deliberately not a Value[T]: it is not a
	// configuration layer, it has no provenance to report, and nothing that
	// renders an Effective may reach it. Read it through SecretFor.
	creds Credentials
	// home is the omni home this was loaded from, where a client key has to be. Empty
	// for an Effective that wasn't built by LoadFrom, which refuses any key.
	home string
	// org is the organization's policy, which applyOrg narrows everything to.
	org org.Status
}

// OmniHome is the omni home this configuration was loaded from.
func (e *Effective) OmniHome() string { return e.home }

// SecretFor resolves the credential a backend's api_key_env names, and
// reports where it came from.
//
// The environment wins over the credentials file, matching how every other
// layer in this package resolves: the file is the stored value, the
// environment is the deliberate override, and `OPENROUTER_API_KEY=... omni
// claude` has to be a usable way to try a new key without editing anything.
//
// source is suitable for a diagnostic — "$OPENROUTER_API_KEY" or the file's
// path — and never contains the secret.
func (e *Effective) SecretFor(envName string) (value, source string, ok bool) {
	if envName == "" {
		return "", "", false
	}
	if v := os.Getenv(envName); v != "" {
		return v, "$" + envName, true
	}
	if v, found := e.creds.Lookup(envName); found && v != "" {
		return v, e.creds.Path(), true
	}
	return "", "", false
}

// BackendSecret resolves a backend's own key. A gateway's is the one it was given,
// which goes when the gateway moves, so only the credentials file counts: a variable
// that happens to have its name was never given for this server, and nothing could
// drop it.
func (e *Effective) BackendSecret(b Backend) (value, source string, ok bool) {
	if !b.Gateway {
		return e.SecretFor(b.APIKeyEnv)
	}
	if v, found := e.creds.Lookup(b.APIKeyEnv); found && v != "" {
		return v, e.creds.Path(), true
	}
	return "", "", false
}

// CredentialsPath returns the path of the credentials file this
// configuration was loaded against, for use in error messages. Empty for an
// Effective that was not built by Load.
func (e *Effective) CredentialsPath() string { return e.creds.Path() }

// allIssues returns the merge-time and derived problems as one slice.
func (e *Effective) allIssues() []Issue {
	if len(e.checkIssues) == 0 {
		return e.Issues
	}
	out := make([]Issue, 0, len(e.Issues)+len(e.checkIssues))
	out = append(out, e.Issues...)
	return append(out, e.checkIssues...)
}

// HasFatal reports whether any accumulated Issue is LevelFatal — a
// credential-shaped value anywhere in config.
func (e *Effective) HasFatal() bool { return e.hasAtLeast(LevelFatal) }

// HasErrors reports whether any accumulated Issue is LevelError or worse.
// Used by `omni config check` to decide its exit code.
func (e *Effective) HasErrors() bool { return e.hasAtLeast(LevelError) }

func (e *Effective) hasAtLeast(l Level) bool {
	for _, is := range e.allIssues() {
		if is.Level >= l {
			return true
		}
	}
	return false
}
