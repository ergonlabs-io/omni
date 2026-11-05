package acp

import (
	"fmt"
	"strings"

	"github.com/ergonlabs-io/omni/internal/event"
)

func textUpdate(kind, text string) Update {
	return Update{SessionUpdate: kind, Content: ContentBlock{Type: "text", Text: text}}
}
func toolUpdate(b event.ToolCall, first bool) Update {
	kind := string(b.ToolKind)
	switch kind {
	case "read", "edit", "delete", "move", "search", "execute", "think", "fetch", "other":
	default:
		kind = "other"
	}
	status := string(b.Status)
	switch status {
	case "pending", "in_progress", "completed", "failed":
	default:
		status = "failed"
	}
	u := Update{SessionUpdate: "tool_call_update", ToolCallID: string(b.ToolCallID), Title: b.Title, Kind: kind, Status: status, RawInput: b.RawInput, RawOutput: b.RawOutput}
	if first {
		u.SessionUpdate = "tool_call"
	}
	for _, l := range b.Locations {
		u.Locations = append(u.Locations, Location{l.Path, l.Line})
	}
	if len(b.RawOutput) > 0 {
		u.Content = []ToolContent{{Type: "content", Content: &ContentBlock{Type: "text", Text: string(b.RawOutput)}}}
	}
	return u
}

// Project uses only this durable entry and whether its tool has appeared in the
// prefix. In particular it never uses ephemeral deltas or workspace file reads.
func Project(e event.Entry, firstTool bool) []Update {
	switch b := e.Item.Body.(type) {
	case event.UserMessage:
		return projectParts("user_message_chunk", b.Content)
	case event.AssistantMessage:
		return projectParts("agent_message_chunk", b.Content)
	case event.Reasoning:
		return []Update{textUpdate("agent_thought_chunk", b.Summary)}
	case event.ToolCall:
		return []Update{toolUpdate(b, firstTool)}
	case event.Diff:
		var content []ToolContent
		var locations []Location
		for _, c := range b.Changes {
			locations = append(locations, Location{Path: c.Path})
			content = append(content, ToolContent{Type: "content", Content: &ContentBlock{Type: "text", Text: fmt.Sprintf("%s (%s)\n%s", c.Path, c.Change, c.Patch)}})
		}
		id := string(b.ToolCallID)
		kind := "tool_call_update"
		if id == "" {
			id = fmt.Sprintf("diff:%d", e.Seq)
			kind = "tool_call"
		}
		return []Update{{SessionUpdate: kind, ToolCallID: id, Title: "File changes", Kind: "edit", Status: "completed", Content: content, Locations: locations}}
	case event.Todo:
		entries := make([]PlanEntry, 0, len(b.Steps))
		for _, s := range b.Steps {
			status := string(s.Status)
			switch status {
			case "pending", "in_progress", "completed":
			default:
				status = "pending"
			}
			entries = append(entries, PlanEntry{s.Text, "medium", status})
		}
		// An empty plan must clear an earlier one, so use a non-nil slice as content
		// via the custom plan encoder in notifyUpdate.
		return []Update{{SessionUpdate: "plan", Entries: entries}}
	}
	return nil
}
func projectParts(kind string, parts []event.Part) []Update {
	var updates []Update
	for _, p := range parts {
		if p.Type == event.PartText && p.Artifact == nil && p.Image == nil {
			updates = append(updates, textUpdate(kind, p.Text))
		}
	}
	return updates
}

// stopReason intentionally avoids guessing provider reasons from prose. Only
// explicit ACP-compatible suffixes are mapped; unknown truncations fail the RPC.
func stopReason(code, early string) (string, error) {
	switch code {
	case "turn_interrupted":
		return "cancelled", nil
	case "turn_completed":
		if early == "" {
			return "end_turn", nil
		}
		reason := strings.TrimPrefix(early, "the response stopped early: ")
		switch reason {
		case "max_tokens", "max_turn_requests", "refusal":
			return reason, nil
		}
		return "", fmt.Errorf("turn stopped without a structured ACP stop reason: %s", early)
	default:
		return "", fmt.Errorf("session could not finish the turn: %s", code)
	}
}
