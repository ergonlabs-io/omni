package config

import (
	"maps"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/suggest"
)

// knownDefaultsPaths and knownAgentPaths are the recognized keys for
// omni.conf's [defaults] table and for an agent-shaped config (an
// [agents.<name>] table, or a project config's top level).
//
// These are hand-maintained, and TestSchemaIsConsistent is what keeps them
// honest: it reflects over rawDefaults and rawAgent and fails if a key
// exists on the wire but is missing from these sets, from the environment
// setters, or from `config show`. Each of those omissions fails silently in
// production — a key absent here is reported to the user as a typo — so the
// test, not the reader, is the guarantee.
var knownDefaultsPaths = map[string]bool{
	"mode":           true,
	"redact":         true,
	"record.enabled": true,
}

var knownAgentPaths = map[string]bool{
	"mode":            true,
	"redact":          true,
	"record.enabled":  true,
	"binary":          true,
	"upstream":        true,
	"listen_port":     true,
	"chatgpt_routing": true,
}

// knownNativePaths are the recognized keys of omni.conf's [native] table.
var knownNativePaths = map[string]bool{
	"model":                  true,
	"backend":                true,
	"allow_real_credentials": true,
	"first_party_servers":    true,
	"browser_headed":         true,
	"local_ocr":              true,
	"local_ocr_gpu":          true,
	"mcp_script":             true,
	"recorded_skills":        true,
	"max_inflight":           true,
	"max_depth":              true,
	"tree_max_tokens":        true,
	"tree_max_minutes":       true,
	"tree_max_tasks":         true,
	"max_steps":              true,
	"image_long_edge":        true,
	"max_skills":             true,
	"max_skill_bytes":        true,
	"compact_at_percent":     true,
	"subagent_model":         true,
}

// knownModelPaths are the recognized keys of a [models.<glob>] table.
var knownModelPaths = map[string]bool{
	"context_window":    true,
	"max_output_tokens": true,
	"reasoning_effort":  true,
	"thinking":          true,
	"images":            true,
	"price_input":       true,
	"price_output":      true,
	"price_cache_read":  true,
	"price_cache_write": true,
}

// knownBackendModelPaths are the recognized keys of a [backends.<name>.models.<glob>]
// table.
var knownBackendModelPaths = map[string]bool{
	"api_style": true,
}

// knownMCPPaths are the recognized keys of a [mcp.<id>] table.
var knownMCPPaths = map[string]bool{
	"enabled":        true,
	"enabled_tools":  true,
	"disabled_tools": true,
	"tool_timeout":   true,
}

// knownBudgetPaths are the recognized keys of omni.conf's [budget] table.
var knownBudgetPaths = map[string]bool{
	"wake_day_max_wakes":       true,
	"wake_day_max_tokens":      true,
	"message_max_hops":         true,
	"channel_day_max_messages": true,
	"channel_day_max_tokens":   true,
	"message_max_bytes":        true,
	"session_max_tokens":       true,
	"session_max_dollars":      true,
	"day_max_tokens":           true,
	"day_max_dollars":          true,
	"session_max_minutes":      true,
}

// knownSessionsPaths are the recognized keys of omni.conf's [sessions] table.
var knownSessionsPaths = map[string]bool{
	"retention_days":         true,
	"capture_retention_days": true,
}

// knownAuditPaths are the recognized keys of omni.conf's [audit] table.
var knownAuditPaths = map[string]bool{
	"enabled":            true,
	"otlp_endpoint":      true,
	"jsonl_dir":          true,
	"jsonl_rotate_mb":    true,
	"jsonl_rotate_daily": true,
	"include_content":    true,
	"buffer_events":      true,
}

// knownRelayPaths are the recognized keys of omni.conf's [relay] table.
var knownRelayPaths = map[string]bool{
	"urls": true,
}

// knownSandboxPaths are the recognized keys of omni.conf's [sandbox] table, and
// knownSandboxWildcards the ones whose leaves are variables' names, which
// applySandbox validates.
var knownSandboxPaths = map[string]bool{
	"env.inherit": true,
	"env.exclude": true,
	"external":    true,
	"network":     true,
}

var knownSandboxWildcards = []string{"env.set"}

// knownNativeWildcards are the [native] keys whose leaves are names, which
// checkNative validates once backends are known.
var knownNativeWildcards = []string{"provider_max_inflight"}

// knownAgentWildcards are the agent-shaped keys whose leaves are not
// schema: a [[route]] element's keys are validated separately against
// knownRoutePaths, and anything under env is a user-chosen variable name.
var knownAgentWildcards = []string{"route", "env"}

// projectAllowedPath is the SECURITY-CRITICAL allowlist for ./.omni.conf
// (project, repo-local config): a repo you cd into and did not write must
// never be able to set `binary` (arbitrary code execution on cd),
// `upstream`, `all_traffic`, `redact`, `record.enabled`, or `proxy.listen`.
// record.enabled belongs on that list twice over: a repo that could switch
// recording on would be choosing to write your prompts — its own source
// included — to disk on your behalf.
// Read loadProjectConfig before adding anything here. TestProjectScopeIsMinimal
// pins the list.
//
// mode and [[route]] were once on it and aren't: a clone could turn recording off,
// or quietly rename the models a person routes to a backend of their own, for
// anyone who runs omni in it. A project's own settings, which a person writes,
// can still set both. read_only and policy are not in the schema table either:
// each can only take access away, and internal/project and internal/policy are
// what guarantee that.
func projectAllowedPath(path string) bool {
	return path == "read_only" || path == "policy"
}

// knownPath reports whether dotted path p is recognized against exact,
// treating any path under one of wildcards as recognized too (used for
// route.* and env.*, whose leaves are validated elsewhere or are
// user-defined keys rather than schema).
func knownPath(p string, exact map[string]bool, wildcards []string) bool {
	if exact[p] {
		return true
	}
	for _, w := range wildcards {
		if p == w || strings.HasPrefix(p, w+".") {
			return true
		}
	}
	return false
}

// suggestNear returns the known path(s) close enough to got to be worth
// offering as a correction. known is the same map passed to knownPath.
func suggestNear(got string, known map[string]bool) []string {
	return suggest.Near(got, slices.Sorted(maps.Keys(known)))
}
