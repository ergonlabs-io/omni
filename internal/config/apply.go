package config

import (
	"fmt"
	"maps"
)

// locator returns the provenance string for a dotted, layer-local path
// (e.g. "mode", "record.enabled") — typically "file:line" via sourceAt, or a
// fixed label for non-file layers (env, CLI overrides).
type locator func(path string) string

// applyDefaults overlays r (an omni.conf [defaults] table, or an
// environment-sourced equivalent) onto e, recording provenance via loc and
// appending any validation problems to *issues.
//
// Only fields the layer actually set are applied — that is what makes this a
// deep merge rather than a whole-file replace, and the pointer fields on the
// raw structs are how "set" is told apart from "set to the zero value".
func applyDefaults(e *Effective, r rawDefaults, loc locator, issues *[]Issue) {
	if r.Mode != nil {
		applyMode(e, *r.Mode, loc("mode"), issues)
	}
	if r.Redact != nil {
		e.Redact = Value[bool]{*r.Redact, loc("redact")}
	}
	if r.Record.Enabled != nil {
		e.RecordEnabled = Value[bool]{*r.Record.Enabled, loc("record.enabled")}
	}
}

// applyAgent overlays r (an [agents.X] table, an environment-sourced
// equivalent, or the filtered result of a project config) onto e.
//
// binary and upstream are absent from rawDefaults and so appear only here:
// they name one agent's executable and endpoint, which is not a thing a
// global default can meaningfully say.
func applyAgent(e *Effective, r rawAgent, loc locator, issues *[]Issue) {
	if r.Mode != nil {
		applyMode(e, *r.Mode, loc("mode"), issues)
	}
	if r.Redact != nil {
		e.Redact = Value[bool]{*r.Redact, loc("redact")}
	}
	if r.Record.Enabled != nil {
		e.RecordEnabled = Value[bool]{*r.Record.Enabled, loc("record.enabled")}
	}
	if r.Binary != nil {
		e.Binary = Value[string]{*r.Binary, loc("binary")}
	}
	if r.Upstream != nil {
		e.Upstream = Value[string]{*r.Upstream, loc("upstream")}
	}
	if r.ListenPort != nil {
		applyListenPort(e, *r.ListenPort, loc("listen_port"), issues)
	}
	if r.ChatGPTRouting != nil {
		e.ChatGPTRouting = Value[bool]{*r.ChatGPTRouting, loc("chatgpt_routing")}
	}
	applyRoutes(e, r.Route, loc, issues)
	applyEnv(e, r.Env, loc)
}

// applyMode validates and stores a mode. A bad value is a LevelError and
// leaves the previously resolved mode in place: a typo in a high layer must
// not silently zero out a good value from a lower one.
// applyNative overlays omni.conf's [native] table onto e.
func applyNative(e *Effective, r rawNative, loc locator, issues *[]Issue) {
	if r.Model != nil {
		e.NativeModel = Value[string]{*r.Model, loc("native.model")}
	}
	if r.Backend != nil {
		e.NativeBackend = Value[string]{*r.Backend, loc("native.backend")}
	}
	if r.AllowRealCredentials != nil {
		e.NativeRealCredentials = Value[bool]{*r.AllowRealCredentials, loc("native.allow_real_credentials")}
	}
	if r.FirstPartyServers != nil {
		e.NativeFirstParty = Value[[]string]{r.FirstPartyServers, loc("native.first_party_servers")}
	}
	if r.BrowserHeaded != nil {
		e.NativeBrowserHeaded = Value[bool]{*r.BrowserHeaded, loc("native.browser_headed")}
	}
	if r.LocalOCR != nil {
		e.NativeLocalOCR = Value[bool]{*r.LocalOCR, loc(localOCRKey)}
	}
	if r.LocalOCRGPU != nil {
		e.NativeLocalOCRGPU = Value[bool]{*r.LocalOCRGPU, loc(localOCRGPUKey)}
	}
	if r.MCPScript != nil {
		e.NativeMCPScript = Value[bool]{*r.MCPScript, loc(mcpScriptKey)}
	}
	if r.RecordedSkills != nil {
		e.NativeRecordedSkills = Value[bool]{*r.RecordedSkills, loc(recordedSkillsKey)}
	}
	if r.MaxInflight != nil {
		if inflightOK(*r.MaxInflight, "native.max_inflight", loc, issues) {
			e.NativeMaxInflight = Value[int]{*r.MaxInflight, loc("native.max_inflight")}
		}
	}
	if len(r.ProviderMaxInflight) > 0 {
		kept := maps.Clone(e.NativeProviderMaxInflight.V)
		for name, n := range r.ProviderMaxInflight {
			if inflightOK(n, "native.provider_max_inflight."+name, loc, issues) {
				kept[name] = n
			}
		}
		e.NativeProviderMaxInflight = Value[map[string]int]{kept, loc("native.provider_max_inflight")}
	}
	if r.MaxDepth != nil {
		if atLeast(*r.MaxDepth, 0, "native.max_depth", loc, issues) {
			e.NativeMaxDepth = Value[int]{*r.MaxDepth, loc("native.max_depth")}
		}
	}
	if r.TreeMaxTokens != nil {
		if atLeast(*r.TreeMaxTokens, 1, "native.tree_max_tokens", loc, issues) {
			e.NativeTreeMaxTokens = Value[int64]{*r.TreeMaxTokens, loc("native.tree_max_tokens")}
		}
	}
	if r.TreeMaxMinutes != nil {
		if atLeast(*r.TreeMaxMinutes, 1, "native.tree_max_minutes", loc, issues) {
			e.NativeTreeMaxMinutes = Value[int]{*r.TreeMaxMinutes, loc("native.tree_max_minutes")}
		}
	}
	if r.TreeMaxTasks != nil {
		if atLeast(*r.TreeMaxTasks, 1, "native.tree_max_tasks", loc, issues) {
			e.NativeTreeMaxTasks = Value[int]{*r.TreeMaxTasks, loc("native.tree_max_tasks")}
		}
	}
	if r.MaxSteps != nil {
		if atLeast(*r.MaxSteps, 1, "native.max_steps", loc, issues) {
			e.NativeMaxSteps = Value[int]{*r.MaxSteps, loc("native.max_steps")}
		}
	}
	if r.ImageLongEdge != nil {
		if between(*r.ImageLongEdge, 200, 8000, "native.image_long_edge", loc, issues) {
			e.NativeImageLongEdge = Value[int]{*r.ImageLongEdge, loc("native.image_long_edge")}
		}
	}
	if r.CompactAtPercent != nil {
		if percentOK(*r.CompactAtPercent, "native.compact_at_percent", loc, issues) {
			e.NativeCompactAtPercent = Value[int]{*r.CompactAtPercent, loc("native.compact_at_percent")}
		}
	}
	if r.MaxSkills != nil {
		if atLeast(*r.MaxSkills, 1, "native.max_skills", loc, issues) {
			e.NativeMaxSkills = Value[int]{*r.MaxSkills, loc("native.max_skills")}
		}
	}
	if r.MaxSkillBytes != nil {
		if atLeast(*r.MaxSkillBytes, 1, "native.max_skill_bytes", loc, issues) {
			e.NativeMaxSkillBytes = Value[int]{*r.MaxSkillBytes, loc("native.max_skill_bytes")}
		}
	}
	if r.SubagentModel != nil {
		e.NativeSubagentModel = Value[string]{*r.SubagentModel, loc("native.subagent_model")}
	}
}

// percentOK refuses a share of something that isn't one.
func percentOK(n int, path string, loc locator, issues *[]Issue) bool {
	if n >= 1 && n <= 100 {
		return true
	}
	*issues = append(*issues, Issue{
		Path:    path,
		Message: fmt.Sprintf("%d is out of range (want 1-100)", n),
		Source:  loc(path),
		Level:   LevelError,
	})
	return false
}

// inflightOK refuses a limit that would stop every request. A bad value leaves the
// default in place.
func inflightOK(n int, path string, loc locator, issues *[]Issue) bool {
	return atLeast(n, 1, path, loc, issues)
}

// atLeast refuses a limit below low. A bad value leaves the default in place.
// applySessions overlays [sessions] onto e. A retention out of range keeps the
// default. 0 is a choice: old sessions are never deleted on their own.
func applySessions(e *Effective, r rawSessions, loc locator, issues *[]Issue) {
	if r.RetentionDays != nil && atLeast(*r.RetentionDays, 0, "sessions.retention_days", loc, issues) {
		e.SessionsRetentionDays = Value[int]{*r.RetentionDays, loc("sessions.retention_days")}
	}
	// A capture retention out of range keeps the default too, which here is the
	// shorter side of anything above it.
	if r.CaptureRetentionDays != nil && atLeast(*r.CaptureRetentionDays, 0, "sessions.capture_retention_days", loc, issues) {
		e.SessionsCaptureRetentionDays = Value[int]{*r.CaptureRetentionDays, loc("sessions.capture_retention_days")}
	}
}

func between(n, low, high int, path string, loc locator, issues *[]Issue) bool {
	if n >= low && n <= high {
		return true
	}
	*issues = append(*issues, Issue{
		Path:    path,
		Message: fmt.Sprintf("%d is out of range (want %d to %d)", n, low, high),
		Source:  loc(path),
		Level:   LevelError,
	})
	return false
}

func atLeast[N int | int64](n, low N, path string, loc locator, issues *[]Issue) bool {
	if n >= low {
		return true
	}
	*issues = append(*issues, Issue{
		Path:    path,
		Message: fmt.Sprintf("%d is out of range (want %d or more)", n, low),
		Source:  loc(path),
		Level:   LevelError,
	})
	return false
}

func applyMode(e *Effective, raw, source string, issues *[]Issue) {
	m, err := convMode(raw)
	if err != nil {
		*issues = append(*issues, Issue{
			Path:    "mode",
			Message: err.Error(),
			Source:  source,
			Level:   LevelError,
		})
		return
	}
	e.Mode = Value[Mode]{m, source}
}

// applyEnv merges r into e's child-process environment. Unlike every other
// key this accumulates across layers rather than replacing: a project config
// adding one variable should not drop the ones the global config set.
func applyEnv(e *Effective, r map[string]string, loc locator) {
	if len(r) == 0 {
		return
	}
	merged := make(map[string]string, len(e.Env.V)+len(r))
	for k, v := range e.Env.V {
		merged[k] = v
	}
	for k, v := range r {
		merged[k] = v
	}
	e.Env = Value[map[string]string]{merged, loc("env")}
}

// applyListenPort validates a pinned proxy port.
//
// Only the port is configurable, never the host: the bind stays on
// 127.0.0.1, so no setting here can expose a proxy that forwards a
// credential to the network. Ports below 1024 are refused because omni does
// not run privileged and binding one would fail at launch with a far less
// obvious message than this.
func applyListenPort(e *Effective, port int, source string, issues *[]Issue) {
	if port < 1024 || port > 65535 {
		*issues = append(*issues, Issue{
			Path:    "listen_port",
			Message: fmt.Sprintf("listen_port %d is out of range (want 1024-65535)", port),
			Source:  source,
			Level:   LevelError,
		})
		return
	}
	e.ListenPort = Value[int]{port, source}
}
