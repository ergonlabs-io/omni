// Package drift detects changes in the stable prefix and cost settings of
// wrapped agents. It stores fingerprints, never request text or parameter values.
package drift

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// Part is a digest and an estimated size of normalized, canonical JSON. Provider
// usage covers the conversation too, so it cannot measure these parts separately.
type Part struct {
	Hash   string `json:"hash"`
	Tokens int64  `json:"tokens"`
}

// Fingerprint contains no prompt text, schema text, or effort/TTL values. Tool
// names and agent/version identifiers are the only request-derived strings kept.
type Fingerprint struct {
	System Part            `json:"system"`
	Tools  Part            `json:"tools"`
	ByTool map[string]Part `json:"by_tool"`
	Effort Part            `json:"effort"`
	Cache  Part            `json:"cache"`
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/-]{0,127}$`)

func digest(v any) Part {
	b, _ := json.Marshal(v) // all callers use values decoded from JSON or Part
	h := sha256.Sum256(b)
	return Part{hex.EncodeToString(h[:]), ledger.EstimateTokens(int64(len(b)))}
}

// Read reads a full request: its top-level system or instructions, its tools
// other than MCP servers', and its effort and cache settings. Missing system/instructions or tools means this may
// be a probe or a continuation relying on server state: wait for a full request.
// Empty tools is valid, allowing removal of all tools to be detected.
func Read(body []byte) (Fingerprint, bool) {
	var f Fingerprint
	if len(body) > 32<<20 {
		return f, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var r map[string]any
	if dec.Decode(&r) != nil || r == nil || !json.Valid(body) {
		return f, false
	}
	var system []any
	for _, key := range []string{"system", "instructions"} {
		if v := r[key]; v != nil {
			if !promptValue(v) {
				return f, false
			}
			system = append(system, normalize(v))
		}
	}
	// Developer and system messages inside the conversation are left out: Codex
	// puts the project's instructions and the sandbox's description there, which
	// change with the folder and the launch, not with the agent's version.
	tools, ok := r["tools"].([]any)
	if !ok || len(system) == 0 {
		return f, false
	}
	f.System = digest(system)
	f.ByTool = map[string]Part{}
	var names []string
	for _, tool := range tools {
		m, ok := tool.(map[string]any)
		if !ok {
			return Fingerprint{}, false
		}
		name, _ := m["name"].(string)
		if fn, ok := m["function"].(map[string]any); ok {
			name, _ = fn["name"].(string)
		}
		if name == "" {
			if m["type"] == "function" || m["type"] == "custom" || m["type"] == "namespace" {
				return Fingerprint{}, false
			}
			name, _ = m["type"].(string)
		} // provider-hosted tools
		if !safeName.MatchString(name) {
			return Fingerprint{}, false
		}
		// MCP tools come from the person's own servers and the project, not from
		// the agent's version, so a different folder would look like a change.
		if strings.HasPrefix(name, "mcp__") {
			continue
		}
		if _, duplicate := f.ByTool[name]; duplicate {
			return Fingerprint{}, false
		}
		f.ByTool[name] = digest(normalizeValue(m, false))
		names = append(names, name)
	}
	slices.Sort(names)
	var ordered []Part
	var size int64
	for _, name := range names {
		p := f.ByTool[name]
		ordered = append(ordered, p)
		size += p.Tokens
	}
	f.Tools = digest(ordered)
	f.Tools.Tokens = size
	effort := map[string]any{}
	for _, key := range []string{"thinking", "reasoning", "reasoning_effort", "effort"} {
		if v, ok := r[key]; ok {
			effort[key] = v
		}
	}
	if o, ok := r["output_config"].(map[string]any); ok {
		if v, ok := o["effort"]; ok {
			effort["output_config.effort"] = v
		}
	}
	f.Effort = digest(effort)
	f.Cache = cachePart(r)
	return f, true
}

func promptValue(v any) bool {
	if _, ok := v.(string); ok {
		return true
	}
	blocks, ok := v.([]any)
	if !ok {
		return false
	}
	for _, block := range blocks {
		m, ok := block.(map[string]any)
		if !ok {
			return false
		}
		if _, ok := m["text"].(string); !ok {
			return false
		}
	}
	return true
}

// Cache markers are collected from the whole request, including messages. Their
// positions and repetition do not change the requested lifetime. Absence means
// unspecified, not a guessed provider default. Anthropic ephemeral without ttl
// explicitly requests the documented 5m lifetime.
func cachePart(r map[string]any) Part {
	var lifetimes []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, val := range v {
				if k == "cache_control" {
					if c, ok := val.(map[string]any); ok {
						ttl, _ := c["ttl"].(string)
						if ttl == "" && c["type"] == "ephemeral" {
							ttl = "5m"
						}
						// Hash the whole unknown control too: new settings must be noticed.
						if ttl == "" {
							ttl = digest(c).Hash
						}
						lifetimes = append(lifetimes, ttl)
					}
				} else {
					walk(val)
				}
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(r)
	if v, ok := r["prompt_cache_retention"]; ok {
		s, ok := v.(string)
		if !ok {
			s = digest(v).Hash
		}
		lifetimes = append(lifetimes, s)
	}
	if len(lifetimes) == 0 {
		lifetimes = []string{"unspecified"}
	}
	slices.Sort(lifetimes)
	return digest(slices.Compact(lifetimes))
}

// TTL labels are recovered only from hashes of a small known vocabulary. Unknown
// lifetimes still compare, but are reported as "changed" without persisting text.
func cacheLabel(p Part) string {
	known := []string{"5m", "1h", "30m", "12h", "24h", "in_memory", "unspecified"}
	for mask := 1; mask < 1<<len(known); mask++ {
		var values []string
		for i, s := range known {
			if mask&(1<<i) != 0 {
				values = append(values, s)
			}
		}
		slices.Sort(values)
		if digest(values).Hash == p.Hash {
			return strings.Join(values, "+")
		}
	}
	return ""
}
