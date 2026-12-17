package config

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// Row is one printable line of `omni config show`: a dotted key, its
// effective value (already formatted as it should appear in the table),
// and where it came from. Experimental says the key is outside the 1.0
// promise (see ExperimentalKey).
type Row struct {
	Path         string
	Value        string
	Source       string
	Experimental bool
}

// experimentalKeys are the settings of features outside the first release's
// promise: they may be renamed, moved or dropped in a minor release. Local OCR,
// recorded skills and mcp_script are experiments; the wake and channel caps are
// for paired devices and channels, which are hidden at 1.0.
var experimentalKeys = []string{
	localOCRKey,
	localOCRGPUKey,
	mcpScriptKey,
	recordedSkillsKey,
	"budget.wake_day_max_wakes",
	"budget.wake_day_max_tokens",
	"budget.channel_day_max_messages",
	"budget.channel_day_max_tokens",
}

// ExperimentalKey says a dotted key is experimental.
func ExperimentalKey(path string) bool { return slices.Contains(experimentalKeys, path) }

// Rows renders every effective value as a Row, in a stable, readable
// order: the scalar schema in the order fields declares it, then backends,
// routes, and env. Unset optional fields (the binary/upstream overrides, no
// routes, no backends, an empty env) are omitted rather than shown empty.
func (e *Effective) Rows() []Row {
	var rows []Row
	add := func(path, val, source string) { rows = append(rows, Row{path, val, source, ExperimentalKey(path)}) }

	if st := e.org; st.Enrolled {
		switch {
		case st.Policy != nil:
			add("org.policy", st.Policy.Label(), OrgSourcePrefix+" ("+st.Policy.Path+")")
		default:
			add("org.policy", "none it can trust: nothing runs", OrgSourcePrefix+" ("+org.SystemDir+")")
		}
	}
	add("mode", fmt.Sprintf("%q", string(e.Mode.V)), e.Mode.Source)
	add("record.enabled", fmt.Sprintf("%v", e.RecordEnabled.V), e.RecordEnabled.Source)
	add("redact", fmt.Sprintf("%v", e.Redact.V), e.Redact.Source)
	if e.Binary.V != "" {
		add("binary", fmt.Sprintf("%q", e.Binary.V), e.Binary.Source)
	}
	if e.Upstream.V != "" {
		add("upstream", fmt.Sprintf("%q", e.Upstream.V), e.Upstream.Source)
	}
	if e.ListenPort.V != 0 {
		add("listen_port", fmt.Sprintf("%d", e.ListenPort.V), e.ListenPort.Source)
	}
	if e.ChatGPTRouting.Source != builtinSource {
		add("chatgpt_routing", fmt.Sprintf("%v", e.ChatGPTRouting.V), e.ChatGPTRouting.Source)
	}
	for _, name := range sortedBackendNames(e.Backends.V) {
		b := e.Backends.V[name]
		add("backends."+name, fmt.Sprintf("%s (%s, $%s)", b.BaseURL, b.APIStyle, b.APIKeyEnv), b.Source)
		for _, pattern := range slices.Sorted(maps.Keys(b.Models)) {
			style := b.Models[pattern].APIStyle
			add("backends."+name+".models."+pattern+".api_style", fmt.Sprintf("%q", style.V), style.Source)
		}
		if b.VertexProject.Source != "" {
			add("backends."+name+".vertex_project", fmt.Sprintf("%q", b.VertexProject.V), b.VertexProject.Source)
			location := b.VertexLocationOf()
			source := b.VertexLocation.Source
			if source == "" {
				source = builtinSource
			}
			add("backends."+name+".vertex_location", fmt.Sprintf("%q", location), source)
		}
		if b.MaxAttempts.Source != "" {
			add("backends."+name+".max_attempts", fmt.Sprintf("%d", b.MaxAttempts.V), b.MaxAttempts.Source)
		}
		if b.RetryBudget.Source != "" {
			add("backends."+name+".retry_budget", b.RetryBudget.V.String(), b.RetryBudget.Source)
		}
		if b.StreamIdleTimeout.Source != "" {
			add("backends."+name+".stream_idle_timeout", b.StreamIdleTimeout.V.String(), b.StreamIdleTimeout.Source)
		}
		if b.APIKeyHelper.Source != "" {
			add("backends."+name+".api_key_helper", formatHelper(b.APIKeyHelper.V), b.APIKeyHelper.Source)
		}
	}
	if e.NativeModel.V != "" {
		add("native.model", fmt.Sprintf("%q", e.NativeModel.V), e.NativeModel.Source)
	}
	if e.NativeBackend.V != "" {
		add("native.backend", fmt.Sprintf("%q", e.NativeBackend.V), e.NativeBackend.Source)
	}
	if b, ok := e.Backends.V[e.NativeBackend.V]; ok && len(b.Models) > 0 {
		// What the session of the default model will speak, which a table above can change.
		if model := cmp.Or(e.NativeModel.V, b.Model); model != "" {
			style, source := b.StyleFor(model)
			add("native.api_style", fmt.Sprintf("%q", style), source)
		}
	}
	if e.NativeRealCredentials.V {
		add("native.allow_real_credentials", "true", e.NativeRealCredentials.Source)
	}
	if len(e.NativeFirstParty.V) > 0 {
		add("native.first_party_servers", strings.Join(e.NativeFirstParty.V, ", "), e.NativeFirstParty.Source)
	} else {
		add("native.first_party_servers", "[] (omni's browser is off)", e.NativeFirstParty.Source)
	}
	if e.NativeBrowserHeaded.V {
		add("native.browser_headed", "true", e.NativeBrowserHeaded.Source)
	}
	if e.NativeLocalOCR.V {
		add(localOCRKey, "true", e.NativeLocalOCR.Source)
	}
	if e.NativeLocalOCRGPU.V {
		add(localOCRGPUKey, "true", e.NativeLocalOCRGPU.Source)
	}
	if e.NativeMCPScript.V {
		add(mcpScriptKey, "true", e.NativeMCPScript.Source)
	}
	if e.NativeRecordedSkills.V {
		add(recordedSkillsKey, "true", e.NativeRecordedSkills.Source)
	}
	add("native.max_inflight", fmt.Sprintf("%d", e.NativeMaxInflight.V), e.NativeMaxInflight.Source)
	for _, name := range slices.Sorted(maps.Keys(e.NativeProviderMaxInflight.V)) {
		add("native.provider_max_inflight."+name, fmt.Sprintf("%d", e.NativeProviderMaxInflight.V[name]), e.NativeProviderMaxInflight.Source)
	}
	add("native.max_depth", fmt.Sprintf("%d", e.NativeMaxDepth.V), e.NativeMaxDepth.Source)
	add("native.tree_max_tokens", fmt.Sprintf("%d", e.NativeTreeMaxTokens.V), e.NativeTreeMaxTokens.Source)
	add("native.tree_max_minutes", fmt.Sprintf("%d", e.NativeTreeMaxMinutes.V), e.NativeTreeMaxMinutes.Source)
	add("native.tree_max_tasks", fmt.Sprintf("%d", e.NativeTreeMaxTasks.V), e.NativeTreeMaxTasks.Source)
	if e.NativeImageLongEdge.V != 0 {
		add("native.image_long_edge", fmt.Sprintf("%d", e.NativeImageLongEdge.V), e.NativeImageLongEdge.Source)
	}
	add("native.max_steps", fmt.Sprintf("%d", e.NativeMaxSteps.V), e.NativeMaxSteps.Source)
	add("native.compact_at_percent", fmt.Sprintf("%d", e.NativeCompactAtPercent.V), e.NativeCompactAtPercent.Source)
	add("native.max_skills", fmt.Sprintf("%d", e.NativeMaxSkills.V), e.NativeMaxSkills.Source)
	add("native.max_skill_bytes", fmt.Sprintf("%d", e.NativeMaxSkillBytes.V), e.NativeMaxSkillBytes.Source)
	if e.NativeSubagentModel.V != "" {
		add("native.subagent_model", fmt.Sprintf("%q", e.NativeSubagentModel.V), e.NativeSubagentModel.Source)
	}
	for _, pattern := range slices.Sorted(maps.Keys(e.Models)) {
		r := e.Models[pattern]
		base := "models." + pattern + "."
		if r.ContextWindow.Source != "" {
			add(base+"context_window", fmt.Sprintf("%d", r.ContextWindow.V), r.ContextWindow.Source)
		}
		if r.MaxOutputTokens.Source != "" {
			add(base+"max_output_tokens", fmt.Sprintf("%d", r.MaxOutputTokens.V), r.MaxOutputTokens.Source)
		}
		if r.ReasoningEffort.Source != "" {
			add(base+"reasoning_effort", fmt.Sprintf("%q", r.ReasoningEffort.V), r.ReasoningEffort.Source)
		}
		if r.Thinking.Source != "" {
			add(base+"thinking", fmt.Sprintf("%t", r.Thinking.V), r.Thinking.Source)
		}
		if r.Images.Source != "" {
			add(base+"images", fmt.Sprintf("%t", r.Images.V), r.Images.Source)
		}
		for _, p := range r.prices() {
			if p.v.Source != "" {
				add(base+p.key, strconv.FormatFloat(p.v.V, 'g', -1, 64), p.v.Source)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(e.MCP)) {
		r := e.MCP[id]
		base := "mcp." + id + "."
		if r.Enabled.Source != "" {
			add(base+"enabled", fmt.Sprintf("%v", r.Enabled.V), r.Enabled.Source)
		}
		if r.EnabledTools.Source != "" {
			add(base+"enabled_tools", strings.Join(r.EnabledTools.V, ", "), r.EnabledTools.Source)
		}
		if r.DisabledTools.Source != "" {
			shown := strings.Join(r.DisabledTools.V, ", ")
			if r.unreadable {
				shown = "can't be read, so this server is off"
			}
			add(base+"disabled_tools", shown, r.DisabledTools.Source)
		}
		if r.ToolTimeout.Source != "" {
			add(base+"tool_timeout", r.ToolTimeout.V.String(), r.ToolTimeout.Source)
		}
	}
	add("sessions.retention_days", fmt.Sprintf("%d", e.SessionsRetentionDays.V), e.SessionsRetentionDays.Source)
	add("sessions.capture_retention_days", fmt.Sprintf("%d", e.SessionsCaptureRetentionDays.V), e.SessionsCaptureRetentionDays.Source)
	if e.Audit.Source != "" {
		add("audit.enabled", fmt.Sprintf("%v", e.Audit.Enabled), e.Audit.Source)
		add("audit.include_content", fmt.Sprintf("%v", e.Audit.IncludeContent), e.Audit.Source)
	}
	if e.Relay.Source != "" {
		add(relayURLsKey, strings.Join(e.Relay.URLs, ", "), e.Relay.Source)
	}
	if e.BudgetSessionTokens.Source != "" {
		add("budget.session_max_tokens", fmt.Sprintf("%d", e.BudgetSessionTokens.V), e.BudgetSessionTokens.Source)
	}
	if e.BudgetSessionDollars.Source != "" {
		add("budget.session_max_dollars", fmt.Sprintf("%g", e.BudgetSessionDollars.V), e.BudgetSessionDollars.Source)
	}
	if e.BudgetDayTokens.Source != "" {
		add("budget.day_max_tokens", fmt.Sprintf("%d", e.BudgetDayTokens.V), e.BudgetDayTokens.Source)
	}
	if e.BudgetDayDollars.Source != "" {
		add("budget.day_max_dollars", fmt.Sprintf("%g", e.BudgetDayDollars.V), e.BudgetDayDollars.Source)
	}
	for _, v := range []struct {
		path  string
		value Value[int64]
	}{
		{"budget.message_max_hops", e.BudgetMessageMaxHops},
		{"budget.wake_day_max_wakes", e.BudgetWakeDayWakes},
		{"budget.wake_day_max_tokens", e.BudgetWakeDayTokens},
		{"budget.channel_day_max_messages", e.BudgetChannelDayMessages},
		{"budget.channel_day_max_tokens", e.BudgetChannelDayTokens},
		{"budget.message_max_bytes", e.BudgetMessageMaxBytes},
	} {
		if v.value.Source != "" {
			add(v.path, fmt.Sprint(v.value.V), v.value.Source)
		}
	}
	if e.BudgetSessionMinutes.Source != "" {
		add("budget.session_max_minutes", fmt.Sprintf("%d", e.BudgetSessionMinutes.V), e.BudgetSessionMinutes.Source)
	}
	if e.SandboxExternal.V {
		add(sandboxExternalKey, "true", e.SandboxExternal.Source)
	}
	if e.SandboxNetwork.Source != builtinSource {
		add("sandbox.network", fmt.Sprintf("%v", e.SandboxNetwork.V), e.SandboxNetwork.Source)
	}
	if e.SandboxWritable.Source != "" {
		add("sandbox.writable", strings.Join(e.SandboxWritable.V, ", "), e.SandboxWritable.Source)
	}
	if e.ProjectReadOnly.Source != "" {
		add("read_only", strings.Join(e.ProjectReadOnly.V, ", "), e.ProjectReadOnly.Source)
	}
	if e.ProjectPolicy.Source != "" {
		add("policy", fmt.Sprintf("%d rules", len(e.ProjectPolicy.V)), e.ProjectPolicy.Source)
	}
	// Always listed: it is on by default, and a row left out reads as off.
	add("bridge", fmt.Sprintf("%v", e.Bridge.V), e.Bridge.Source)
	if e.Nudge.Source != builtinSource {
		add("nudge", fmt.Sprintf("%v", e.Nudge.V), e.Nudge.Source)
	}
	for _, v := range []struct {
		path  string
		value Value[string]
	}{
		{"schedule.time_zone", e.ScheduleTimeZone},
		{"schedule.on_missed", e.ScheduleOnMissed},
		{"schedule.expires_in", e.ScheduleExpiresIn},
	} {
		if v.value.Source != "" {
			add(v.path, fmt.Sprintf("%q", v.value.V), v.value.Source)
		}
	}
	if e.ScheduleMaxTokensPerFiring.Source != "" {
		add("schedule.max_tokens_per_firing", fmt.Sprint(e.ScheduleMaxTokensPerFiring.V), e.ScheduleMaxTokensPerFiring.Source)
	}
	if e.ScheduleMaxTokensTotal.Source != "" {
		add("schedule.max_tokens_total", fmt.Sprint(e.ScheduleMaxTokensTotal.V), e.ScheduleMaxTokensTotal.Source)
	}
	if e.SandboxInherit.Source != builtinSource {
		add("sandbox.env.inherit", strings.Join(e.SandboxInherit.V, ", "), e.SandboxInherit.Source)
	}
	if e.SandboxExclude.Source != builtinSource {
		add("sandbox.env.exclude", strings.Join(e.SandboxExclude.V, ", "), e.SandboxExclude.Source)
	}
	for _, name := range slices.Sorted(maps.Keys(e.SandboxSet)) {
		add("sandbox.env.set."+name, fmt.Sprintf("%q", e.SandboxSet[name].V), e.SandboxSet[name].Source)
	}
	for i, r := range e.Routes.V {
		add(fmt.Sprintf("route[%d]", i), formatRule(r), r.Source)
	}
	if len(e.Env.V) > 0 {
		add("env", formatKVMap(e.Env.V), e.Env.Source)
	}
	return rows
}

// Show renders Rows as an aligned, provenance-annotated table, matching the
// shape of the `omni config show` example.
func (e *Effective) Show() string {
	rows := e.Rows()
	wPath, wVal := 0, 0
	for _, r := range rows {
		if len(r.Path) > wPath {
			wPath = len(r.Path)
		}
		if len(r.Value) > wVal {
			wVal = len(r.Value)
		}
	}
	var b strings.Builder
	for _, r := range rows {
		line := fmt.Sprintf("%-*s  %-*s  %s", wPath, r.Path, wVal, r.Value, r.Source)
		if r.Experimental {
			line += "  (experimental)"
		}
		b.WriteString(line + "\n")
	}
	if len(e.Tightened) > 0 {
		b.WriteString("\nproject settings kept tighter (these only ever tighten):\n")
		for _, t := range e.Tightened {
			fmt.Fprintf(&b, "  %s\n", t)
		}
	}
	return b.String()
}

// formatRule renders a rule as written, before backend resolution — Rows
// reports configuration, and Resolve reports what it turns into.
func formatRule(r Rule) string {
	switch {
	case r.Backend != "" && r.Model != "":
		return fmt.Sprintf("%s → %s @ %s", r.Match, r.Model, r.Backend)
	case r.Backend != "":
		return fmt.Sprintf("%s → @%s", r.Match, r.Backend)
	default:
		return fmt.Sprintf("%s → %s", r.Match, r.Model)
	}
}

// formatHelper names the program and only counts its arguments, which are the one
// place a token could sit that isn't shaped like a key.
func formatHelper(command []string) string {
	if n := len(command) - 1; n > 0 {
		return fmt.Sprintf("%q (and %d arguments)", command[0], n)
	}
	return fmt.Sprintf("%q", command[0])
}

func formatKVMap(m map[string]string) string {
	keys := sortedKeys(m)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%s", k, m[k])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
