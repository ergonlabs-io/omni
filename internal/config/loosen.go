package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Loosening is a change to a project's settings that gives its sessions more than they
// had: the bridge or the network on, a folder more to write, a bigger cap or none, a
// more permissive rule. Each one is a person's to confirm, and is logged.
type Loosening struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
}

func (l Loosening) String() string { return fmt.Sprintf("%s: %s → %s", l.Path, l.From, l.To) }

// ProjectLoosenings says what changing a project's settings from old to new would
// loosen, as sessions would have it with home's omni.conf under them. It compares what
// would apply, so lowering a project's cap to the global one, or asking for a network
// omni.conf keeps off, loosens nothing. A home whose config can't be read is compared
// as the built-in defaults, which can only make more of a change count as loosening.
func ProjectLoosenings(home, oldText, newText string) ([]Loosening, error) {
	oldPS, err := ParseProjectSettings(oldText)
	if err != nil {
		// What was there can't be read, so nothing it said can be counted on: compare
		// against nothing at all.
		oldPS = &ProjectSettings{}
	}
	newPS, err := ParseProjectSettings(newText)
	if err != nil {
		return nil, err
	}
	before, after := effectiveWith(home, oldPS), effectiveWith(home, newPS)
	var out []Loosening
	add := func(path string, from, to any) {
		out = append(out, Loosening{Path: path, From: fmt.Sprint(from), To: fmt.Sprint(to)})
	}
	for _, entry := range newPS.Sharing() {
		previous := ""
		for _, old := range oldPS.Sharing() {
			if old.Audience == entry.Audience {
				previous = old.Level
			}
		}
		if SharingRank(entry.Level) > SharingRank(previous) {
			add("sharing."+entry.Audience, previous, entry.Level)
		}
	}
	// On, it lets sessions message others; off, it takes the taint gate away from
	// Claude Code and Codex. Either way is a person's to confirm.
	if before.Bridge.V != after.Bridge.V {
		add("bridge", before.Bridge.V, after.Bridge.V)
	}
	if !before.SandboxNetwork.V && after.SandboxNetwork.V {
		add("sandbox.network", false, true)
	}
	for _, w := range added(before.SandboxWritable.V, after.SandboxWritable.V) {
		add("sandbox.writable", "-", w)
	}
	for _, r := range added(after.ProjectReadOnly.V, before.ProjectReadOnly.V) {
		add("read_only", r, "-")
	}
	for _, name := range added(before.SandboxInherit.V, after.SandboxInherit.V) {
		add("sandbox.env.inherit", "-", name)
	}
	for _, pattern := range added(after.SandboxExclude.V, before.SandboxExclude.V) {
		add("sandbox.env.exclude", pattern, "-")
	}

	caps := func(path string, from, to float64) {
		// A cap of zero is one nobody set.
		if from > 0 && (to == 0 || to > from) {
			add(path, trimFloat(from), capText(to))
		}
	}
	caps("budget.session_max_tokens", float64(before.BudgetSessionTokens.V), float64(after.BudgetSessionTokens.V))
	caps("budget.session_max_dollars", before.BudgetSessionDollars.V, after.BudgetSessionDollars.V)
	caps("budget.day_max_tokens", float64(before.BudgetDayTokens.V), float64(after.BudgetDayTokens.V))
	caps("budget.day_max_dollars", before.BudgetDayDollars.V, after.BudgetDayDollars.V)
	caps("budget.session_max_minutes", float64(before.BudgetSessionMinutes.V), float64(after.BudgetSessionMinutes.V))
	caps("budget.message_max_hops", float64(before.BudgetMessageMaxHops.V), float64(after.BudgetMessageMaxHops.V))
	caps("budget.wake_day_max_wakes", float64(before.BudgetWakeDayWakes.V), float64(after.BudgetWakeDayWakes.V))
	caps("budget.wake_day_max_tokens", float64(before.BudgetWakeDayTokens.V), float64(after.BudgetWakeDayTokens.V))
	caps("budget.channel_day_max_messages", float64(before.BudgetChannelDayMessages.V), float64(after.BudgetChannelDayMessages.V))
	caps("budget.channel_day_max_tokens", float64(before.BudgetChannelDayTokens.V), float64(after.BudgetChannelDayTokens.V))
	caps("budget.message_max_bytes", float64(before.BudgetMessageMaxBytes.V), float64(after.BudgetMessageMaxBytes.V))
	// A depth of 0 is a limit, not one nobody set, so it is compared on its own.
	if after.NativeMaxDepth.V > before.NativeMaxDepth.V {
		add("native.max_depth", before.NativeMaxDepth.V, after.NativeMaxDepth.V)
	}
	caps("native.tree_max_tokens", float64(before.NativeTreeMaxTokens.V), float64(after.NativeTreeMaxTokens.V))
	caps("native.tree_max_minutes", float64(before.NativeTreeMaxMinutes.V), float64(after.NativeTreeMaxMinutes.V))
	caps("native.tree_max_tasks", float64(before.NativeTreeMaxTasks.V), float64(after.NativeTreeMaxTasks.V))
	caps("native.max_steps", float64(before.NativeMaxSteps.V), float64(after.NativeMaxSteps.V))

	for _, rule := range added(before.ProjectPolicy.V, after.ProjectPolicy.V) {
		if outcome(rule) == "allow" {
			add("policy", "-", rule)
		}
	}
	for _, rule := range added(after.ProjectPolicy.V, before.ProjectPolicy.V) {
		if o := outcome(rule); o == "deny" || o == "ask" || o == "person" {
			add("policy", rule, "-")
		}
	}

	ids := slices.Sorted(maps.Keys(before.MCP))
	for _, id := range ids {
		was, now := before.MCP[id], after.MCP[id]
		base := "mcp." + id + "."
		if was.Enabled.Source != "" && !was.Enabled.V && (now.Enabled.Source == "" || now.Enabled.V) {
			add(base+"enabled", false, true)
		}
		for _, t := range added(now.DisabledTools.V, was.DisabledTools.V) {
			add(base+"disabled_tools", t, "-")
		}
		if was.EnabledTools.Source != "" {
			if now.EnabledTools.Source == "" {
				add(base+"enabled_tools", strings.Join(was.EnabledTools.V, ", "), "any tool")
			} else {
				for _, t := range added(was.EnabledTools.V, now.EnabledTools.V) {
					add(base+"enabled_tools", "-", t)
				}
			}
		}
	}
	return out, nil
}

// effectiveWith is home's config with ps as the project layer, or the built-in
// defaults with it if home's can't be read.
func effectiveWith(home string, ps *ProjectSettings) *Effective {
	if home != "" {
		layer := &ProjectLayer{ID: "compare", Name: "compare", Settings: ps.Text}
		if e, err := LoadFromWith(home, NativeAgentName, AgentDefaults{}, LoadOptions{Project: layer}); err == nil {
			return e
		}
	}
	e := builtinDefaults(NativeAgentName)
	applyProjectSettings(e, ps, func(string) string { return "project" }, &[]Issue{})
	return e
}

// added returns what is in after and not in before.
func added(before, after []string) []string {
	var out []string
	for _, v := range after {
		if !slices.Contains(before, v) {
			out = append(out, v)
		}
	}
	return out
}

// outcome is a policy rule's last word.
func outcome(rule string) string {
	f := strings.Fields(rule)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func trimFloat(f float64) string { return strings.TrimSuffix(fmt.Sprintf("%g", f), ".0") }

func capText(f float64) string {
	if f == 0 {
		return "none"
	}
	return trimFloat(f)
}
