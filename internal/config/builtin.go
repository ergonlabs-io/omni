package config

// builtinSource labels layer 1 (compiled-in defaults) in provenance output.
const builtinSource = "(built-in default)"

// defaultMaxInflight is how many model requests a provider account takes at once,
// until the benchmarks say otherwise.
const defaultMaxInflight = 8

// The limits on a tree of nested sessions. The budgets are guesses, set far above a
// real task and far below a runaway.
const (
	defaultMaxDepth       = 2
	defaultTreeMaxTokens  = 10_000_000
	defaultTreeMaxMinutes = 60
	defaultTreeMaxTasks   = 8
)

// What a native session runs with until config says otherwise. These restate the
// loop's defaults, which a test in internal/daemon holds them to.
const (
	defaultMaxSteps = 200
	// DefaultRetentionDays is how long the daemon keeps a session nothing has touched
	// before it deletes it on its own.
	DefaultRetentionDays = 90
	// DefaultCaptureRetentionDays is how long a browser's captures are kept when
	// nothing says otherwise: a stated default, short on purpose.
	DefaultCaptureRetentionDays = 7
	defaultCompactAtPercent     = 90
	defaultMaxSkills            = 100
	defaultMaxSkillBytes        = 8 << 10
	// DefaultContextWindow is the window of a model no [models] table describes.
	DefaultContextWindow = 200_000
)

// builtinDefaults returns layer 1: the compiled-in defaults. These must match
// the values `omni init` writes into omni.conf.
func builtinDefaults(agent string) *Effective {
	e := &Effective{Agent: agent, Audit: builtinAudit()}

	e.Mode = Value[Mode]{ModeRecord, builtinSource}
	// Recording is opt-in. See Effective.RecordEnabled for why this default
	// is not symmetric with Mode's.
	e.RecordEnabled = Value[bool]{false, builtinSource}
	e.Redact = Value[bool]{true, builtinSource}

	// Binary and Upstream are unset by default: the agent's profile.Profile
	// supplies them unless config overrides. The empty source is what makes
	// `config show` omit them rather than print an empty override.
	e.Binary = Value[string]{"", ""}
	e.Upstream = Value[string]{"", ""}

	// Opt-in: it changes how the official Codex binary reaches its own
	// backend. See Effective.ChatGPTRouting.
	e.ChatGPTRouting = Value[bool]{false, builtinSource}

	e.Routes = Value[[]Rule]{nil, builtinSource}
	e.Backends = Value[map[string]Backend]{map[string]Backend{}, builtinSource}
	e.Env = Value[map[string]string]{map[string]string{}, builtinSource}

	e.NativeMaxInflight = Value[int]{defaultMaxInflight, builtinSource}
	// omni's browser is on for native sessions unless omni.conf turns it off, with
	// first_party_servers = []. See Effective.NativeFirstParty.
	e.NativeFirstParty = Value[[]string]{[]string{"omni.browser"}, builtinSource}
	e.NativeProviderMaxInflight = Value[map[string]int]{map[string]int{}, builtinSource}
	e.NativeMaxDepth = Value[int]{defaultMaxDepth, builtinSource}
	e.NativeTreeMaxTokens = Value[int64]{defaultTreeMaxTokens, builtinSource}
	e.NativeTreeMaxMinutes = Value[int]{defaultTreeMaxMinutes, builtinSource}
	e.NativeTreeMaxTasks = Value[int]{defaultTreeMaxTasks, builtinSource}
	e.NativeMaxSteps = Value[int]{defaultMaxSteps, builtinSource}
	e.SessionsRetentionDays = Value[int]{DefaultRetentionDays, builtinSource}
	e.SessionsCaptureRetentionDays = Value[int]{DefaultCaptureRetentionDays, builtinSource}
	e.NativeCompactAtPercent = Value[int]{defaultCompactAtPercent, builtinSource}
	e.NativeMaxSkills = Value[int]{defaultMaxSkills, builtinSource}
	e.NativeMaxSkillBytes = Value[int]{defaultMaxSkillBytes, builtinSource}
	e.Models = map[string]ModelRule{}
	e.MCP = map[string]MCPRule{}
	e.SandboxInherit = Value[[]string]{nil, builtinSource}
	e.SandboxExclude = Value[[]string]{nil, builtinSource}
	e.SandboxSet = map[string]Value[string]{}
	e.SandboxNetwork = Value[bool]{false, builtinSource}
	// A wrapped session has the bridge, and the gate that comes with it, unless a
	// person turns it off for a session or a project.
	e.Bridge = Value[bool]{true, builtinSource}
	e.Nudge = Value[bool]{false, builtinSource}

	return e
}
