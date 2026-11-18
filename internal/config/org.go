package config

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/policy/org"
)

// The organization's policy is the last word on a configuration: it goes on after
// every layer, -c included, so nothing below it can loosen what it sets. Each kind of
// setting has its own way of not being loosened:
//
//   - a switch it sets is that value, whatever a layer said;
//   - a cap is an upper limit, so a layer can only go lower;
//   - an allow-list keeps only what matches it, so a layer can't add to it;
//   - a required entry is in the list, so a layer can't take it out.
//
// A device that is enrolled and has no policy it can trust has an error, which stops
// a launch: see org.Status.

// OrgSourcePrefix starts the source of every value the org's policy set.
const OrgSourcePrefix = "org policy"

// OrgPolicy is the organization's policy as this configuration was loaded under.
func (e *Effective) OrgPolicy() org.Status { return e.org }

// applyOrg narrows e to the org's policy, and records why a launch can't go ahead.
// It runs with the checks, as Override has to be narrowed again too.
func applyOrg(e *Effective) {
	if e.org.Err != nil {
		e.checkIssues = append(e.checkIssues, Issue{
			Path: "org", Message: e.org.Err.Error() + "; nothing runs until it has one it can trust",
			Source: org.SystemDir, Level: LevelError,
		})
		return
	}
	p := e.org.Policy
	if p == nil {
		return
	}
	src := fmt.Sprintf("%s (%s v%d)", OrgSourcePrefix, p.Org, p.Version)

	set := func(key string, v *Value[bool]) {
		if want, ok := p.Set[key]; ok {
			*v = Value[bool]{want, src}
		}
	}
	set("bridge", &e.Bridge)
	set("sandbox.network", &e.SandboxNetwork)
	set("redact", &e.Redact)
	set("native.real_credentials", &e.NativeRealCredentials)
	set("native.mcp_script", &e.NativeMCPScript)
	// sandbox.external runs commands with no sandbox at all, which would undo every
	// sandbox setting above. Under a policy it is off unless the org turns it on.
	if want := p.Set["sandbox.external"]; e.SandboxExternal.V != want {
		e.SandboxExternal = Value[bool]{want, src}
	}

	// Most caps of 0 are none set, so 0 below is the org's cap and an org cap of 0
	// adds nothing. A depth of 0 is a limit of its own.
	capInt64 := func(key string, v *Value[int64]) {
		if c, ok := p.Caps[key]; ok && c > 0 && (v.V == 0 || float64(v.V) > c) {
			*v = Value[int64]{int64(c), src}
		}
	}
	capInt := func(key string, v *Value[int]) {
		if c, ok := p.Caps[key]; ok && c > 0 && (v.V == 0 || float64(v.V) > c) {
			*v = Value[int]{int(c), src}
		}
	}
	capFloat := func(key string, v *Value[float64]) {
		if c, ok := p.Caps[key]; ok && c > 0 && (v.V == 0 || v.V > c) {
			*v = Value[float64]{c, src}
		}
	}
	capInt64("budget.session_max_tokens", &e.BudgetSessionTokens)
	capFloat("budget.session_max_dollars", &e.BudgetSessionDollars)
	capInt64("budget.day_max_tokens", &e.BudgetDayTokens)
	capFloat("budget.day_max_dollars", &e.BudgetDayDollars)
	capInt64("budget.session_max_minutes", &e.BudgetSessionMinutes)
	capInt64("budget.message_max_hops", &e.BudgetMessageMaxHops)
	capInt64("budget.wake_day_max_wakes", &e.BudgetWakeDayWakes)
	capInt64("budget.wake_day_max_tokens", &e.BudgetWakeDayTokens)
	capInt64("budget.channel_day_max_messages", &e.BudgetChannelDayMessages)
	capInt64("budget.channel_day_max_tokens", &e.BudgetChannelDayTokens)
	capInt64("budget.message_max_bytes", &e.BudgetMessageMaxBytes)
	if c, ok := p.Caps["native.max_depth"]; ok && float64(e.NativeMaxDepth.V) > c {
		e.NativeMaxDepth = Value[int]{int(c), src}
	}
	capInt64("native.tree_max_tokens", &e.NativeTreeMaxTokens)
	capInt("native.tree_max_minutes", &e.NativeTreeMaxMinutes)
	capInt("native.tree_max_tasks", &e.NativeTreeMaxTasks)
	capInt("native.max_steps", &e.NativeMaxSteps)
	// Retention is a ceiling: a person can keep things for less time, never more. A
	// retention of 0 is "never on its own", so it gets the org's. A capture retention
	// of 0 removes captures at once, which is as short as it goes.
	capInt("sessions.retention_days", &e.SessionsRetentionDays)
	if c, ok := p.Caps["sessions.capture_retention_days"]; ok && float64(e.SessionsCaptureRetentionDays.V) > c {
		e.SessionsCaptureRetentionDays = Value[int]{int(c), src}
	}

	keep := func(key string, v *Value[[]string]) {
		if _, ok := p.Allow[key]; !ok {
			return
		}
		kept := slices.DeleteFunc(slices.Clone(v.V), func(s string) bool { return !p.Allowed(key, s) })
		if len(kept) != len(v.V) {
			*v = Value[[]string]{kept, src}
		}
	}
	keep("sandbox.env.inherit", &e.SandboxInherit)
	if p.Restricts("sandbox.writable") {
		kept := slices.DeleteFunc(slices.Clone(e.SandboxWritable.V), func(w string) bool { return !p.PathAllowed("sandbox.writable", w) })
		if len(kept) != len(e.SandboxWritable.V) {
			e.SandboxWritable = Value[[]string]{kept, src}
		}
	}

	require := func(key string, v *Value[[]string]) {
		out := slices.Clone(v.V)
		for _, r := range p.Require[key] {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
		if len(out) != len(v.V) {
			*v = Value[[]string]{out, src}
		}
	}
	require("sandbox.env.exclude", &e.SandboxExclude)
	require("read_only", &e.ProjectReadOnly)

	// A backend on a host the org doesn't allow isn't there at all, so nothing can
	// route to it; whatever named it fails its own check.
	if _, ok := p.Allow["hosts"]; ok {
		backends := maps.Clone(e.Backends.V)
		for name, b := range backends {
			if !p.Allowed("hosts", hostOf(b.BaseURL)) {
				delete(backends, name)
				e.checkIssues = append(e.checkIssues, Issue{
					Path: "backends." + name, Message: "the organization's policy doesn't allow " + hostOf(b.BaseURL) + ", so this backend is left out",
					Source: src, Level: LevelWarning,
				})
			}
		}
		if len(backends) != len(e.Backends.V) {
			e.Backends = Value[map[string]Backend]{backends, src}
		}
		upstream := e.Upstream.V
		if upstream == "" {
			upstream = e.agentDefaults.Upstream
		}
		if upstream != "" && !p.Allowed("hosts", hostOf(upstream)) {
			e.checkIssues = append(e.checkIssues, Issue{
				Path: "upstream", Message: "the organization's policy doesn't allow " + hostOf(upstream),
				Source: src, Level: LevelError,
			})
		}
	}
	// allow.providers is checked like hosts, by where a request goes: a backend the
	// org doesn't allow isn't there, and an upstream it doesn't allow stops a launch.
	if p.Restricts("providers") {
		backends := maps.Clone(e.Backends.V)
		for name, b := range backends {
			if why := p.ProviderRefusal(b.Destination(), b.APIStyle); why != "" {
				delete(backends, name)
				e.checkIssues = append(e.checkIssues, Issue{
					Path: "backends." + name, Message: why + ", so this backend is left out",
					Source: src, Level: LevelWarning,
				})
			}
		}
		if len(backends) != len(e.Backends.V) {
			e.Backends = Value[map[string]Backend]{backends, src}
		}
		upstream := e.Upstream.V
		if upstream == "" {
			upstream = e.agentDefaults.Upstream
		}
		if upstream != "" {
			if why := p.ProviderRefusal(upstream, ""); why != "" {
				e.checkIssues = append(e.checkIssues, Issue{Path: "upstream", Message: why, Source: src, Level: LevelError})
			}
		}
	}
	if _, ok := p.Allow["models"]; ok {
		model := func(path, name string) {
			if name != "" && !p.Allowed("models", name) {
				e.checkIssues = append(e.checkIssues, Issue{
					Path: path, Message: fmt.Sprintf("the organization's policy doesn't allow the model %q", name),
					Source: src, Level: LevelError,
				})
			}
		}
		model("native.model", e.NativeModel.V)
		model("native.subagent_model", e.NativeSubagentModel.V)
		for _, name := range sortedBackendNames(e.Backends.V) {
			model("backends."+name+".model", e.Backends.V[name].Model)
		}
		for i, r := range e.Routes.V {
			model(fmt.Sprintf("route[%d].model", i), r.Model)
		}
	}
}

// OrgError is why the organization's policy stops what this configuration would run:
// a policy that can't be trusted, or a model or upstream it doesn't allow. Whatever
// runs a session asks it, as config show's warnings bind nothing on their own.
func (e *Effective) OrgError() error {
	if e.org.Err != nil {
		return e.org.Err
	}
	for _, is := range e.checkIssues {
		if is.Level >= LevelError && (is.Path == "org" || strings.HasPrefix(is.Source, OrgSourcePrefix)) {
			return fmt.Errorf("%s: %s", is.Path, is.Message)
		}
	}
	return nil
}

// OrgDropped is why the organization's policy left out the backend name, or "" if
// it didn't.
func (e *Effective) OrgDropped(name string) string {
	for _, is := range e.checkIssues {
		if is.Path == "backends."+name && strings.HasPrefix(is.Source, OrgSourcePrefix) {
			return is.Message
		}
	}
	return ""
}

// Destination is where a backend's requests go: Vertex's host for its location, or
// its base URL.
func (b Backend) Destination() string {
	if b.APIStyle == APIStyleAnthropicVertex {
		return VertexHost(b.VertexLocationOf())
	}
	return b.BaseURL
}

// HostOf is a URL's host without its port, or the text itself if it has none.
func HostOf(raw string) string { return hostOf(raw) }

// hostOf is a URL's host without its port, or the text itself if it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Hostname()
}
