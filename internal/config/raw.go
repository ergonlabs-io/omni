package config

// This file defines the Go shapes that mirror omni.conf's TOML layout
// exactly, for use with github.com/BurntSushi/toml. Every field is a
// pointer (or, for maps, left nil) so "not present in this file" is
// distinguishable from "present with the zero value" — that distinction is
// what makes per-key provenance and deep merge possible.

// rawGlobal mirrors the top level of ~/.omni/omni.conf.
type rawGlobal struct {
	Defaults rawDefaults           `toml:"defaults"`
	Agents   map[string]rawAgent   `toml:"agents"`
	Backends map[string]rawBackend `toml:"backends"`
	Native   rawNative             `toml:"native"`
	Models   map[string]rawModel   `toml:"models"`
	Sandbox  rawSandbox            `toml:"sandbox"`
	MCP      map[string]rawMCP     `toml:"mcp"`
	Budget   rawBudget             `toml:"budget"`
	Sessions rawSessions           `toml:"sessions"`
	Audit    rawAudit              `toml:"audit"`
	Relay    rawRelay              `toml:"relay"`
}

// rawRelay mirrors omni.conf's [relay] table. Like [audit] it is global only: which
// servers this device keeps a connection to is not a repo's to decide.
type rawRelay struct {
	URLs []string `toml:"urls"`
}

// rawSessions mirrors omni.conf's [sessions] table. Like [budget] it is global only:
// how long this machine keeps what sessions wrote is not a repo's to decide.
type rawSessions struct {
	RetentionDays        *int `toml:"retention_days"`
	CaptureRetentionDays *int `toml:"capture_retention_days"`
}

// rawAudit mirrors omni.conf's [audit] table. Like [budget] it is global only: whether
// this machine's messages, approvals and costs leave it, and where they go, is not
// something a repo gets a say in.
type rawAudit struct {
	Enabled        *bool   `toml:"enabled"`
	OTLPEndpoint   *string `toml:"otlp_endpoint"`
	JSONLDir       *string `toml:"jsonl_dir"`
	JSONLRotateMB  *int64  `toml:"jsonl_rotate_mb"`
	JSONLDaily     *bool   `toml:"jsonl_rotate_daily"`
	IncludeContent *bool   `toml:"include_content"`
	BufferEvents   *int    `toml:"buffer_events"`
}

// rawBudget mirrors omni.conf's [budget] table. Like [native] it is global only: a repo
// has no say in what an account spends.
type rawBudget struct {
	WakeDayMaxWakes       *int64   `toml:"wake_day_max_wakes"`
	WakeDayMaxTokens      *int64   `toml:"wake_day_max_tokens"`
	MessageMaxHops        *int64   `toml:"message_max_hops"`
	ChannelDayMaxMessages *int64   `toml:"channel_day_max_messages"`
	ChannelDayMaxTokens   *int64   `toml:"channel_day_max_tokens"`
	MessageMaxBytes       *int64   `toml:"message_max_bytes"`
	SessionMaxTokens      *int64   `toml:"session_max_tokens"`
	SessionMaxDollars     *float64 `toml:"session_max_dollars"`
	DayMaxTokens          *int64   `toml:"day_max_tokens"`
	DayMaxDollars         *float64 `toml:"day_max_dollars"`
	SessionMaxMinutes     *int64   `toml:"session_max_minutes"`
}

// rawMCP mirrors one [mcp.<id>] table. Like [native] it is global only: this is a
// person limiting a server, and a repo has nothing to say about that. The lists are
// nil unless a layer set them, and an empty one means something.
type rawMCP struct {
	Enabled       *bool    `toml:"enabled"`
	EnabledTools  []string `toml:"enabled_tools"`
	DisabledTools []string `toml:"disabled_tools"`
	ToolTimeout   *string  `toml:"tool_timeout"`
}

// rawSandbox mirrors omni.conf's [sandbox] table, which holds the one [sandbox.env]
// table. Like [native] it is global only: what reaches a command is not a repo's to
// decide. The lists are nil unless a layer set them, and an empty one means something.
type rawSandbox struct {
	Env rawSandboxEnv `toml:"env"`
	// External says this machine is itself the boundary. See Effective.SandboxExternal.
	External *bool `toml:"external"`
	// Network says whether native sessions' commands start with the network on. See
	// Effective.SandboxNetwork.
	Network *bool `toml:"network"`
}

type rawSandboxEnv struct {
	Inherit []string          `toml:"inherit"`
	Exclude []string          `toml:"exclude"`
	Set     map[string]string `toml:"set"`
}

// rawModel mirrors one [models.<glob>] table. Like [native] it is global only.
type rawModel struct {
	ContextWindow   *int64  `toml:"context_window"`
	MaxOutputTokens *int    `toml:"max_output_tokens"`
	ReasoningEffort *string `toml:"reasoning_effort"`
	Thinking        *bool   `toml:"thinking"`
	Images          *bool   `toml:"images"`
	// The price keys are dollars per million tokens. See ModelPrice.
	PriceInput      *float64 `toml:"price_input"`
	PriceOutput     *float64 `toml:"price_output"`
	PriceCacheRead  *float64 `toml:"price_cache_read"`
	PriceCacheWrite *float64 `toml:"price_cache_write"`
}

// rawNative mirrors omni.conf's [native] table. It is global only, for the same
// reason a backend is: where a session's prompts go is not a repo's to decide.
type rawNative struct {
	Model   *string `toml:"model"`
	Backend *string `toml:"backend"`
	// AllowRealCredentials lifts the hold on real provider credentials. See
	// Effective.NativeRealCredentials.
	AllowRealCredentials *bool `toml:"allow_real_credentials"`
	// FirstPartyServers turns on servers omni ships. See Effective.NativeFirstParty.
	FirstPartyServers []string `toml:"first_party_servers"`
	// BrowserHeaded shows omni's browser in a window. See Effective.NativeBrowserHeaded.
	BrowserHeaded *bool `toml:"browser_headed"`
	// LocalOCR lets omni doc look use an OCR model installed on this machine. See
	// Effective.NativeLocalOCR.
	LocalOCR *bool `toml:"local_ocr"`
	// LocalOCRGPU lets that model use the GPU. See Effective.NativeLocalOCRGPU.
	LocalOCRGPU *bool `toml:"local_ocr_gpu"`
	// ImageLongEdge is what a picture's longer side is scaled down to before a
	// model is shown it.
	ImageLongEdge *int `toml:"image_long_edge"`
	// MCPScript gives sessions mcp_script. See Effective.NativeMCPScript.
	MCPScript *bool `toml:"mcp_script"`
	// RecordedSkills turns on recorded skills. See Effective.NativeRecordedSkills.
	RecordedSkills *bool `toml:"recorded_skills"`
	// MaxInflight limits a provider account's model requests at once, and
	// ProviderMaxInflight sets it for one account, by family or backend name.
	MaxInflight         *int           `toml:"max_inflight"`
	ProviderMaxInflight map[string]int `toml:"provider_max_inflight"`
	// MaxDepth, TreeMaxTokens, TreeMaxMinutes and TreeMaxTasks limit a tree of nested
	// sessions.
	MaxDepth       *int   `toml:"max_depth"`
	TreeMaxTokens  *int64 `toml:"tree_max_tokens"`
	TreeMaxMinutes *int   `toml:"tree_max_minutes"`
	TreeMaxTasks   *int   `toml:"tree_max_tasks"`
	// MaxSteps limits model calls in a turn, CompactAtPercent is how full a session's
	// context can get, and SubagentModel is what a child runs on if nothing names one.
	MaxSteps         *int    `toml:"max_steps"`
	CompactAtPercent *int    `toml:"compact_at_percent"`
	SubagentModel    *string `toml:"subagent_model"`
	// MaxSkills and MaxSkillBytes bound the skills a session is told about.
	MaxSkills     *int `toml:"max_skills"`
	MaxSkillBytes *int `toml:"max_skill_bytes"`
}

// rawDefaults mirrors omni.conf's [defaults] table.
type rawDefaults struct {
	Mode   *string `toml:"mode"`
	Redact *bool   `toml:"redact"`

	Record rawRecord `toml:"record"`
}

// rawRecord mirrors the [record] sub-table. It is a value, not a pointer,
// because the decoder only ever needs "did this file set record.enabled" —
// which the inner pointer already answers — and because TestSchemaIsConsistent
// walks nested structs to derive the dotted paths every derivation must know.
type rawRecord struct {
	Enabled *bool `toml:"enabled"`
}

// rawAgent mirrors the [agents.<name>] table in omni.conf. The project
// layer (./.omni.conf) decodes into the same shape, with its keys at the
// top level and filtered down to the allowlist — see loadProjectConfig.
type rawAgent struct {
	Mode     *string `toml:"mode"`
	Redact   *bool   `toml:"redact"`
	Binary   *string `toml:"binary"`
	Upstream *string `toml:"upstream"`
	// ListenPort pins omni's loopback port for this agent. Only the port is
	// configurable: the host stays 127.0.0.1, so this cannot put a
	// credential-bearing proxy on the network.
	ListenPort *int `toml:"listen_port"`
	// ChatGPTRouting opts a ChatGPT-signed-in Codex into reaching its backend
	// through omni, over HTTP. Off by default; see Effective.ChatGPTRouting.
	ChatGPTRouting *bool      `toml:"chatgpt_routing"`
	Route          []rawRoute `toml:"route"`

	Record rawRecord `toml:"record"`

	Env map[string]string `toml:"env"`
}
