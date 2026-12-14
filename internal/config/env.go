package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// envLayers scans the process environment for OMNI_* variables and splits
// them into two patches for agent: one that behaves like omni.conf's
// [defaults] table (unscoped keys, e.g. OMNI_MODE, OMNI_RECORD__REDACT),
// and one that behaves like an [agents.<agent>] table
// (OMNI_AGENTS__<AGENT>__..., matched case-insensitively against agent;
// env vars scoped to a different agent are ignored here).
//
// Nesting uses "__" (e.g. OMNI_RECORD__REDACT -> record.redact); a single
// "_" is part of a key's own name (e.g. all_traffic, idle_timeout) and is
// never treated as a separator, matching every multi-word key in the TOML
// schema. route and env (the list- and map-valued fields) cannot be set this
// way — model names routinely contain characters environment variable
// naming can't carry unambiguously — and produce a warning Issue if
// attempted.
//
// The two returned source maps record, per local dotted path successfully
// applied, the exact "$ENV_VAR_NAME" that set it — used for provenance in
// `omni config show`.
func envLayers(agent string) (d rawDefaults, a rawAgent, srcDefaults, srcAgent map[string]string, issues []Issue) {
	srcDefaults = map[string]string{}
	srcAgent = map[string]string{}
	agentLower := strings.ToLower(agent)

	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(k, "OMNI_") || notASetting(k) {
			continue
		}
		rest := strings.TrimPrefix(k, "OMNI_")
		if rest == "" {
			continue
		}
		segs := strings.Split(rest, "__")
		for i := range segs {
			segs[i] = strings.ToLower(segs[i])
		}
		envSrc := "$" + k

		if segs[0] == "agents" {
			if len(segs) < 3 {
				continue // e.g. bare OMNI_AGENTS__CLAUDE — nothing to set
			}
			name, local := segs[1], strings.Join(segs[2:], ".")
			if name != agentLower {
				continue // scoped to a different agent
			}
			known, err := setRawAgentField(&a, local, v)
			if known && err == nil {
				srcAgent[local] = envSrc
			}
			issues = append(issues, envIssue(k, "agents."+name+"."+local, envSrc, local, known, err)...)
			continue
		}

		local := strings.Join(segs, ".")
		known, err := setRawDefaultsField(&d, local, v)
		if known && err == nil {
			srcDefaults[local] = envSrc
		}
		issues = append(issues, envIssue(k, local, envSrc, local, known, err)...)
	}
	return d, a, srcDefaults, srcAgent, issues
}

// otherEnv are the OMNI_* variables that aren't settings: omni's own, and the
// installer's, which stay set in the shell that ran it.
var otherEnv = []string{
	HomeEnvVar, "OMNI_EXPERIMENTAL", "OMNI_SANDBOX", "OMNI_DOC_FD",
	"OMNI_VERSION", "OMNI_INSTALL_DIR", "OMNI_NO_INIT", "OMNI_SKIP_CHECKSUM", "OMNI_DOWNLOAD_BASE", "OMNI_REPO",
}

// notASetting also covers the variable a gateway's key is read from (GatewayKeyEnv).
func notASetting(name string) bool {
	return slices.Contains(otherEnv, name) ||
		(strings.HasPrefix(name, "OMNI_GATEWAY_") && strings.HasSuffix(name, "_KEY"))
}

func envIssue(envVar, path, source, local string, known bool, err error) []Issue {
	if known && err == nil {
		return nil
	}
	if !known {
		return []Issue{{
			Path: path,
			Message: fmt.Sprintf(
				"environment variable %s does not map to a known config key %q (route and env cannot be set via environment variables)",
				envVar, local,
			),
			Source: source,
			Level:  LevelWarning,
		}}
	}
	return []Issue{{
		Path:    path,
		Message: fmt.Sprintf("environment variable %s: %s", envVar, err),
		Source:  source,
		Level:   LevelError,
	}}
}

// setRawDefaultsField sets the field of d named by the dotted, defaults-
// relative path to v, coercing to the field's type. known reports whether
// path names a real key; err reports a coercion failure (e.g. a non-boolean
// value for a bool field).
//
// This is also how Override applies CLI flags — see Load's doc comment for
// why layer 6 is a separate call.
func setRawDefaultsField(d *rawDefaults, path, v string) (known bool, err error) {
	switch path {
	case "mode":
		d.Mode = &v
	case "redact":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		d.Redact = &b
	case "record.enabled":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		d.Record.Enabled = &b
	default:
		return false, nil
	}
	return true, nil
}

// These are the [native] and [sandbox] keys with no setter below: they are read from omni.conf and
// nowhere else. See Effective.NativeRealCredentials and Effective.NativeFirstParty.
const (
	realCredentialsKey = "native.allow_real_credentials"
	firstPartyKey      = "native.first_party_servers"
	browserHeadedKey   = "native.browser_headed"
	localOCRKey        = "native.local_ocr"
	localOCRGPUKey     = "native.local_ocr_gpu"
	mcpScriptKey       = "native.mcp_script"
	recordedSkillsKey  = "native.recorded_skills"
	sandboxExternalKey = "sandbox.external"
)

// omniConfOnly reports whether a key can only be set in omni.conf. A backend's helper
// is here because it runs a command: nothing that can reach a -c gets to choose one.
func omniConfOnly(path string) bool {
	return path == realCredentialsKey || path == firstPartyKey || path == browserHeadedKey || path == localOCRKey || path == localOCRGPUKey || path == mcpScriptKey || path == recordedSkillsKey || path == sandboxExternalKey ||
		(strings.HasPrefix(path, "backends.") && strings.HasSuffix(path, ".api_key_helper"))
}

// setRawNativeField is setRawDefaultsField's counterpart for [native], for -c.
// OMNI_* doesn't reach these: envLayers only looks for defaults and agent keys.
func setRawNativeField(n *rawNative, path, v string) (known bool, err error) {
	if name, ok := strings.CutPrefix(path, "provider_max_inflight."); ok && name != "" {
		i, e := strconv.Atoi(v)
		if e != nil {
			return true, e
		}
		if n.ProviderMaxInflight == nil {
			n.ProviderMaxInflight = map[string]int{}
		}
		n.ProviderMaxInflight[name] = i
		return true, nil
	}
	ints := map[string]**int{
		"max_inflight":       &n.MaxInflight,
		"max_depth":          &n.MaxDepth,
		"tree_max_minutes":   &n.TreeMaxMinutes,
		"tree_max_tasks":     &n.TreeMaxTasks,
		"max_steps":          &n.MaxSteps,
		"compact_at_percent": &n.CompactAtPercent,
		"max_skills":         &n.MaxSkills,
		"max_skill_bytes":    &n.MaxSkillBytes,
		"image_long_edge":    &n.ImageLongEdge,
	}
	if p, ok := ints[path]; ok {
		i, e := strconv.Atoi(v)
		if e != nil {
			return true, e
		}
		*p = &i
		return true, nil
	}
	switch path {
	case "model":
		n.Model = &v
	case "backend":
		n.Backend = &v
	case "subagent_model":
		n.SubagentModel = &v
	case "tree_max_tokens":
		i, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			return true, e
		}
		n.TreeMaxTokens = &i
	default:
		return false, nil
	}
	return true, nil
}

// setRawSandboxField is setRawDefaultsField's counterpart for [sandbox], for -c. A list
// is comma-separated, and replaces what lower layers said. OMNI_* doesn't reach these.
func setRawSandboxField(s *rawSandbox, path, v string) (known bool, err error) {
	if name, ok := strings.CutPrefix(path, "env.set."); ok && name != "" {
		if s.Env.Set == nil {
			s.Env.Set = map[string]string{}
		}
		s.Env.Set[name] = v
		return true, nil
	}
	switch path {
	case "env.inherit":
		s.Env.Inherit = splitList(v)
	case "env.exclude":
		s.Env.Exclude = splitList(v)
	case "network":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		s.Network = &b
	default:
		return false, nil
	}
	return true, nil
}

// setRawMCPField is setRawDefaultsField's counterpart for a [mcp.<id>] table, for -c.
// A list is comma-separated, and replaces what lower layers said. OMNI_* doesn't reach
// these.
func setRawMCPField(m *rawMCP, path, v string) (known bool, err error) {
	switch path {
	case "enabled":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		m.Enabled = &b
	case "enabled_tools":
		m.EnabledTools = splitList(v)
	case "disabled_tools":
		m.DisabledTools = splitList(v)
	case "tool_timeout":
		m.ToolTimeout = &v
	default:
		return false, nil
	}
	return true, nil
}

// setRawBudgetField is setRawDefaultsField's counterpart for [budget], for -c. OMNI_*
// doesn't reach these.
func setRawBudgetField(b *rawBudget, path, v string) (known bool, err error) {
	tokens := map[string]**int64{
		"message_max_hops":         &b.MessageMaxHops,
		"wake_day_max_wakes":       &b.WakeDayMaxWakes,
		"wake_day_max_tokens":      &b.WakeDayMaxTokens,
		"channel_day_max_messages": &b.ChannelDayMaxMessages,
		"channel_day_max_tokens":   &b.ChannelDayMaxTokens,
		"message_max_bytes":        &b.MessageMaxBytes,
		"session_max_tokens":       &b.SessionMaxTokens,
		"day_max_tokens":           &b.DayMaxTokens,
		"session_max_minutes":      &b.SessionMaxMinutes,
	}
	if p, ok := tokens[path]; ok {
		i, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			return true, e
		}
		*p = &i
		return true, nil
	}
	dollars := map[string]**float64{
		"session_max_dollars": &b.SessionMaxDollars,
		"day_max_dollars":     &b.DayMaxDollars,
	}
	if p, ok := dollars[path]; ok {
		f, e := strconv.ParseFloat(v, 64)
		if e != nil {
			return true, e
		}
		*p = &f
		return true, nil
	}
	return false, nil
}

// splitList reads a comma-separated list. It is never nil, as an empty list is a setting.
func splitList(v string) []string {
	out := []string{}
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// setRawModelField is setRawDefaultsField's counterpart for a [models.<glob>] table.
func setRawModelField(m *rawModel, path, v string) (known bool, err error) {
	switch path {
	case "context_window":
		i, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			return true, e
		}
		m.ContextWindow = &i
	case "max_output_tokens":
		i, e := strconv.Atoi(v)
		if e != nil {
			return true, e
		}
		m.MaxOutputTokens = &i
	case "reasoning_effort":
		m.ReasoningEffort = &v
	case "thinking":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		m.Thinking = &b
	case "images":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		m.Images = &b
	case "price_input", "price_output", "price_cache_read", "price_cache_write":
		f, e := strconv.ParseFloat(v, 64)
		if e != nil {
			return true, e
		}
		*map[string]**float64{
			"price_input":       &m.PriceInput,
			"price_output":      &m.PriceOutput,
			"price_cache_read":  &m.PriceCacheRead,
			"price_cache_write": &m.PriceCacheWrite,
		}[path] = &f
	default:
		return false, nil
	}
	return true, nil
}

// setRawBackendField is setRawDefaultsField's counterpart for a [backends.<name>]
// table, for -c. It takes a backend's limits and nothing else: the rest says where
// prompts go and what they go with. OMNI_* doesn't reach any of it.
func setRawBackendField(b *rawBackend, path, v string) (known bool, err error) {
	switch path {
	case "max_attempts":
		i, e := strconv.Atoi(v)
		if e != nil {
			return true, e
		}
		b.MaxAttempts = &i
	case "retry_budget":
		b.RetryBudget = &v
	case "stream_idle_timeout":
		b.StreamIdleTimeout = &v
	default:
		return false, nil
	}
	return true, nil
}

// setRawAgentField is setRawDefaultsField's counterpart for agent-shaped
// (per-agent) keys.
func setRawAgentField(a *rawAgent, path, v string) (known bool, err error) {
	switch path {
	case "mode":
		a.Mode = &v
	case "redact":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		a.Redact = &b
	case "record.enabled":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		a.Record.Enabled = &b
	case "binary":
		a.Binary = &v
	case "upstream":
		a.Upstream = &v
	case "listen_port":
		n, e := strconv.Atoi(v)
		if e != nil {
			return true, e
		}
		a.ListenPort = &n
	case "chatgpt_routing":
		b, e := strconv.ParseBool(v)
		if e != nil {
			return true, e
		}
		a.ChatGPTRouting = &b
	default:
		return false, nil
	}
	return true, nil
}
