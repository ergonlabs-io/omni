package drift

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func request(system string) map[string]any {
	return map[string]any{
		"system":   []any{map[string]any{"type": "text", "text": system, "cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}},
		"tools":    []any{map[string]any{"name": "Read", "description": "Read a synthetic document", "input_schema": map[string]any{"type": "object"}}},
		"thinking": map[string]any{"type": "enabled", "budget_tokens": 1000},
		"messages": []any{map[string]any{"role": "user", "content": "synthetic user content"}},
		"stream":   true, "max_tokens": 64000,
	}
}
func fingerprint(t *testing.T, r map[string]any) Fingerprint {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	f, ok := Read(b)
	if !ok {
		t.Fatal("full request rejected")
	}
	return f
}
func TestRuntimeNormalization(t *testing.T) {
	a := request("Follow these synthetic instructions.\nCurrent date: 2026-01-01\nWorking directory: /tmp/one\nSession ID: alpha\nGit status:\n M one.go\n\nFile list:\na.go\nb.go\n\n<environment_context>private runtime one</environment_context>\nReference /tmp/one/document and 2026-01-01T12:01:00Z id 00000000-0000-0000-0000-000000000001")
	b := request("Follow these synthetic instructions.\nCurrent date: 2026-10-30\nWorking directory: /a/much/longer/folder\nSession ID: much-longer-id\nGit status:\n?? different.go\n M other.go\n\nFile list:\nlonger.txt\n\n<environment_context>entirely different runtime</environment_context>\nReference /another/folder/document and 2026-10-30T19:02:00Z id 00000000-0000-0000-0000-000000000099")
	b["metadata"] = map[string]any{"session_id": "fake-new-session", "user_id": "fake-person"}
	b["messages"] = []any{map[string]any{"role": "user", "content": "different user text and file list"}}
	fa, fb := fingerprint(t, a), fingerprint(t, b)
	if !reflect.DeepEqual(fa, fb) {
		t.Fatalf("runtime context changed fingerprint: %+v / %+v", fa, fb)
	}
	if w := Compare("claude", "1.0.0", "2.0.0", fa, fb); w != "" {
		t.Fatal(w)
	}
	// The store also suppresses changes within the same version, across runs.
	s := Store{t.TempDir()}
	for _, f := range []Fingerprint{fa, fb} {
		if w, err := s.Observe("claude", "1.0.0", f); err != nil || w != "" {
			t.Fatalf("%q %v", w, err)
		}
	}
}
func TestEachChange(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(map[string]any)
	}{
		{"system size", "system prompt +1,240 tokens/turn (est.)", func(r map[string]any) {
			r["system"].([]any)[0].(map[string]any)["text"] = "Synthetic instructions." + strings.Repeat("x", 3720)
		}},
		{"system equal size", "system prompt changed", func(r map[string]any) { r["system"].([]any)[0].(map[string]any)["text"] = "Different instructions." }},
		{"added", "tools: +WebFetch", func(r map[string]any) { r["tools"] = append(r["tools"].([]any), map[string]any{"name": "WebFetch"}) }},
		{"removed", "tools: −Read", func(r map[string]any) { r["tools"] = []any{} }},
		{"changed", "tools: ~Read", func(r map[string]any) { r["tools"].([]any)[0].(map[string]any)["description"] = "A changed definition" }},
		{"thinking", "effort/thinking changed", func(r map[string]any) { r["thinking"] = map[string]any{"type": "adaptive"} }},
		{"effort", "effort/thinking changed", func(r map[string]any) { r["output_config"] = map[string]any{"effort": "high"} }},
		{"reasoning", "effort/thinking changed", func(r map[string]any) { r["reasoning"] = map[string]any{"effort": "high", "summary": "auto"} }},
		{"cache", "cache TTL 1h → 5m", func(r map[string]any) {
			r["system"].([]any)[0].(map[string]any)["cache_control"] = map[string]any{"type": "ephemeral"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := request("Synthetic instructions."), request("Synthetic instructions.")
			tc.change(b)
			warning := Compare("claude", "2.3.1", "2.4.0", fingerprint(t, a), fingerprint(t, b))
			if !strings.HasPrefix(warning, "claude 2.3.1 → 2.4.0: ") || !strings.Contains(warning, tc.want) {
				t.Fatalf("got %q, want %q", warning, tc.want)
			}
		})
	}
}
func TestOpenAIShapes(t *testing.T) {
	for _, field := range []string{"instructions"} {
		t.Run(field, func(t *testing.T) {
			r := map[string]any{"tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "read", "parameters": map[string]any{"type": "object"}}}}, "reasoning_effort": "medium", "prompt_cache_retention": "24h"}
			if field == "instructions" {
				r[field] = "Synthetic directions"
			} else {
				r[field] = []any{map[string]any{"role": "developer", "content": "Synthetic directions"}, map[string]any{"role": "user", "content": "ignored"}}
			}
			a := fingerprint(t, r)
			r["reasoning_effort"] = "high"
			r["prompt_cache_retention"] = "in_memory"
			w := Compare("codex", "1.0.0", "1.1.0", a, fingerprint(t, r))
			if !strings.Contains(w, "effort/thinking changed") || !strings.Contains(w, "cache TTL 24h → in_memory") {
				t.Fatal(w)
			}
		})
	}
}

// What the person's MCP servers add, and what Codex puts in developer messages,
// differ by folder, not by version, so they mustn't look like a version change.
func TestProjectContextIsNotDrift(t *testing.T) {
	a, b := request("Synthetic instructions.\n\n# MCP Server Instructions\n\n## one\nUse server one.\n\n# Tone\nBe brief."), request("Synthetic instructions.\n\n# MCP Server Instructions\n\n## two\nA different server, with longer instructions.\n\n# Tone\nBe brief.")
	b["tools"] = append(b["tools"].([]any), map[string]any{"name": "mcp__synthetic__lookup", "input_schema": map[string]any{"type": "object"}})
	b["messages"] = []any{map[string]any{"role": "developer", "content": "Synthetic project instructions"}, map[string]any{"role": "user", "content": "hi"}}
	if w := Compare("claude", "1.0", "2.0", fingerprint(t, a), fingerprint(t, b)); w != "" {
		t.Fatal(w)
	}
	// What follows the MCP section is still the agent's own prompt.
	b["system"].([]any)[0].(map[string]any)["text"] = "Synthetic instructions.\n\n# MCP Server Instructions\n\n## two\nx\n\n# Tone\nBe very brief."
	if w := Compare("claude", "1.0", "2.0", fingerprint(t, a), fingerprint(t, b)); !strings.Contains(w, "system prompt") {
		t.Fatal("a change after the MCP section was hidden:", w)
	}
}
func TestCanonicalToolsAndSchemaProperties(t *testing.T) {
	a, b := request("Instructions"), request("Instructions")
	extra := map[string]any{"name": "Write", "input_schema": map[string]any{"properties": map[string]any{"files": map[string]any{"type": "array"}}}}
	a["tools"] = append(a["tools"].([]any), extra)
	b["tools"] = []any{extra, b["tools"].([]any)[0]}
	if !reflect.DeepEqual(fingerprint(t, a), fingerprint(t, b)) {
		t.Fatal("tool order affects fingerprint")
	}
	before := fingerprint(t, b)
	extra["input_schema"].(map[string]any)["properties"].(map[string]any)["files"] = map[string]any{"type": "string"}
	if w := Compare("codex", "1.0", "2.0", before, fingerprint(t, b)); !strings.Contains(w, "~Write") {
		t.Fatal("schema's files property ignored", w)
	}
}
func TestCacheMarkerPlacementAndUnknownLifetime(t *testing.T) {
	a, b := request("Instructions"), request("Instructions")
	before := fingerprint(t, a)
	delete(b["system"].([]any)[0].(map[string]any), "cache_control")
	b["messages"].([]any)[0].(map[string]any)["cache_control"] = map[string]any{"type": "ephemeral", "ttl": "1h"}
	after := fingerprint(t, b)
	if w := Compare("claude", "1.0", "2.0", before, after); w != "" {
		t.Fatal(w)
	}
	b["messages"].([]any)[0].(map[string]any)["cache_control"] = map[string]any{"ttl": "synthetic-secret-ttl"}
	after = fingerprint(t, b)
	if w := Compare("claude", "1.0", "2.0", before, after); !strings.Contains(w, "cache TTL changed") {
		t.Fatal(w)
	}
	raw, _ := json.Marshal(after)
	if strings.Contains(string(raw), "synthetic-secret") {
		t.Fatal("TTL persisted")
	}
}
func TestIncompleteAndMalformedRequests(t *testing.T) {
	for _, body := range []string{"", "null", "[]", "{}", `{"system":42,"tools":[]}`, `{"system":[null],"tools":[]}`, `{"instructions":"x","tools":[{"type":"function"}]}`, `{"messages":[{"role":"system"}],"tools":[]}`, `{"system":"x"}`, `{"tools":[]}`, `{"system":"x","tools":null}`, `{"system":"x","tools":[{}]}`, `{"system":"x","tools":[{"name":"x"},{"name":"x"}]}`, `{"system":"x","tools":[{"name":"bad\nname"}]}`, `{"system":"x","tools":[]} {}`, `{"system":"x","tools":[]`, `{"previous_response_id":"fake"}`} {
		if _, ok := Read([]byte(body)); ok {
			t.Errorf("accepted %q", body)
		}
	}
}
func FuzzRead(f *testing.F) {
	f.Add([]byte(`{"instructions":"synthetic","tools":[]}`))
	f.Add([]byte(`{"system":[],"tools":[null]}`))
	f.Fuzz(func(t *testing.T, b []byte) { Read(b) })
}

func TestOtherNormalizedRuntimeShapes(t *testing.T) {
	for _, pair := range [][2]string{
		{"Use C:\\synthetic\\one\\document", "Use D:\\different\\longer\\document"},
		{"Instructions\nx-anthropic-billing-header: cc_version=1.0; cch=fake-one\nContinue", "Instructions\nx-anthropic-billing-header: cc_version=2.0; cch=fake-two\nContinue"},
		{"<git_status> M one</git_status><file_list>one.go</file_list>", "<git_status>?? two</git_status><file_list>two.go\nthree.go</file_list>"},
	} {
		if fingerprint(t, request(pair[0])).System != fingerprint(t, request(pair[1])).System {
			t.Errorf("runtime differs: %q / %q", pair[0], pair[1])
		}
	}
	a, b := request("instructions"), request("instructions")
	a["system"] = []any{map[string]any{"text": "instructions", "cwd": "/synthetic/one", "session_id": "fake-one", "files": []string{"one"}}}
	b["system"] = []any{map[string]any{"text": "instructions", "cwd": "/synthetic/two", "session_id": "fake-two", "files": []string{"two", "three"}}}
	if fingerprint(t, a).System != fingerprint(t, b).System {
		t.Fatal("runtime JSON keys differ")
	}
}
