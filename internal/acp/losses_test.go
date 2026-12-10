package acp

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Audit every native kind and leaf field against the schema, so a new field
// requires an explicit projection decision and a reviewed golden change. Opaque
// JSON is a leaf: rawInput/rawOutput are preserved verbatim.
func TestProjectionLosses(t *testing.T) {
	raw, err := event.Schema()
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err = json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	defs := schema["$defs"].(map[string]any)
	var leaves func(map[string]any, string) []string
	leaves = func(node map[string]any, path string) []string {
		if ref, ok := node["$ref"].(string); ok {
			return leaves(defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any), path)
		}
		if props, ok := node["properties"].(map[string]any); ok {
			var out []string
			for _, key := range slices.Sorted(maps.Keys(props)) {
				out = append(out, leaves(props[key].(map[string]any), path+"."+key)...)
			}
			return out
		}
		if items, ok := node["items"].(map[string]any); ok {
			return leaves(items, path+"[]")
		}
		if alternatives, ok := node["anyOf"].([]any); ok {
			for _, v := range alternatives {
				n := v.(map[string]any)
				if n["type"] != "null" {
					return leaves(n, path)
				}
			}
		}
		return []string{path}
	}
	// Only native semantic fields represented by ACP are exempted from the loss
	// list. Approval subjects are preserved as rawInput but lose their native UI
	// semantics, which the notes below explicitly record.
	mapped := map[string][]string{
		"user_message":      {"content[].type", "content[].text"},
		"assistant_message": {"content[].type", "content[].text"},
		"reasoning":         {"summary"},
		"tool_call":         {"toolCallId", "toolKind", "title", "locations[].path", "locations[].line", "status", "rawInput", "rawOutput"},
		"diff":              {"toolCallId", "changes[].path", "changes[].change", "changes[].patch"},
		"todo":              {"steps[].text", "steps[].status"},
		"approval_request":  {"toolCallId", "title", "reasonCode", "justification", "options[]", "subject"},
		"notice":            {"code", "text"}, // control-only; limitations are listed below
	}
	var out strings.Builder
	out.WriteString("ACP v1 projection losses (schema-audited native fields)\n\n")
	out.WriteString("entry.epoch\nentry.emittedAtMs\nentry.turnId\nitem.id\nitem.v\n\n")
	kinds := defs["Item"].(map[string]any)["allOf"].([]any)
	for _, v := range kinds {
		branch := v.(map[string]any)
		kind := branch["if"].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)["const"].(string)
		fields := leaves(branch["then"].(map[string]any), "")
		represented := mapped[kind]
		if represented == nil {
			fmt.Fprintf(&out, "%s (entire kind)\n", kind)
		}
		for _, field := range fields {
			field = strings.TrimPrefix(field, ".")
			keep := false
			for _, m := range represented {
				if field == m || strings.HasPrefix(field, m+".") {
					keep = true
					break
				}
			}
			if !keep {
				fmt.Fprintf(&out, "%s.%s\n", kind, field)
			}
		}
	}
	out.WriteString(`
Semantic losses and unsupported inputs:
- Unknown/vendor kinds and new fields are dropped; use omni attach --json for the complete log.
- ACP has no native item identity, replacement, tombstone, lease epoch, timestamp or turn grouping. Non-tool replacement messages cannot retract earlier ACP chunks.
- Only text parts without artifact/image references become message chunks. Artifact notes, image bytes and unknown part types are omitted. Non-text prompt blocks are rejected.
- Message source/phase distinctions have no ACP chunk equivalent. Thinking is only the provider's logged summary, not hidden reasoning.
- Native patches are retained as text with paths and change kind. Complete oldText/newText is absent from the log; ACP diff content cannot be truthfully constructed. Hashes and line counts are omitted.
- Unlinked diffs get a deterministic diff:<seq> tool ID. Move/copy/binary semantics remain patch text, not a native ACP diff operation.
- Unknown tool kinds become other. Cancelled/unknown/future tool statuses become failed; ACP cannot distinguish cancellation from uncertain execution. Unknown todo statuses become pending; priority is medium because omni has no plan priority.
- Todo task links, background tasks, children, peers and the session tree have no ACP projection.
- Approval IDs are used to answer the daemon, not exposed as a native ACP approval identity. Expiry and task association are omitted. Subject fields survive in rawInput and a human-readable title, not native ACP policy UI.
- Approval title/justification may be replaced by omni's consequence text. Reason codes survive as title text. Unknown approval options are omitted.
- Structured elicitation schemas and field order have no ACP answer equivalent. Only reject_once is offered for ask subjects; use omni approve --response for answers.
- Historical/already-decided approvals are not actionable permission requests. Approval decisions, by/automatic/reason/response auditing have no ACP v1 update equivalent. Pending requests at a reconnect cursor are reconstructed from log plus daemon snapshot.
- Wrapped sessions of every kind, including headless agents, are readable/listed only; prompts, interrupts and permission answers are refused.
- Notices are control-only. Turn completion maps to end_turn, interruption to cancelled, and recognized response_stopped suffixes to max_tokens/max_turn_requests/refusal. Other failures/truncations return an RPC error because a structured stop reason is missing from the log. A model switch (its from/to) becomes a config_option_update with the session's model option. Other notice text/levels/codes are omitted.
- Model calls/output, signatures, context prefixes, compactions, ledger, token counts, costs, grants, MCP configuration/sign-in, browser activity/capture metadata, document checks and taint have no ACP projection. No capture or image bytes are fetched.
- Ephemeral deltas have no seq and are ignored; only durable content is streamed.
- Editor MCP servers are rejected; fs/terminal capabilities confer no omni authority and are unused. Omni exposes no ACP commands, so no available_commands_update is emitted.
- ACP v2 has no implemented capabilities; requests for higher versions are checked and negotiate down to v1.
- The omniCursor extension checkpoints whole entries, not individual content blocks. Only the last chunk carries a cursor. A partially received entry may replay its uncheckpointed chunks; the log has no sub-entry acknowledgement.
`)
	golden(t, "testdata/losses.golden", []byte(out.String()))
}
