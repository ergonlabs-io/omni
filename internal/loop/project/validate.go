package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/provider"
)

// ErrInvalid is what Validate's errors match.
var ErrInvalid = errors.New("project: invalid request")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Validate checks a body the way the provider will, before it is sent: every
// tool call has its output, in the right order, and nothing but the first item
// speaks with the system's authority. It reads the bytes rather than the
// structures they were built from, so it doesn't share a bug with the
// projection. A request it refuses would be refused on every later turn too,
// which is how a session wedges, and the way out is a new projection version.
func Validate(family string, body []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return invalid("body is not a JSON object: %v", err)
	}
	if string(top["stream"]) != "true" {
		return invalid("stream is not set")
	}
	// On Vertex the model is in the address, and the body refuses it.
	_, hasModel := top["model"]
	if family == provider.FamilyAnthropicVertex {
		if hasModel {
			return invalid("a Vertex body has a model")
		}
		if string(top["anthropic_version"]) != `"`+provider.VertexAnthropicVersion+`"` {
			return invalid("no anthropic_version")
		}
	} else if !hasModel {
		return invalid("no model")
	}
	switch family {
	case provider.FamilyAnthropic, provider.FamilyAnthropicVertex:
		return validateAnthropic(top["messages"])
	case provider.FamilyOpenAI:
		return validateOpenAI(top["input"])
	}
	return invalid("unknown provider family %q", family)
}

func validateAnthropic(raw json.RawMessage) error {
	var messages []struct {
		Role    string `json:"role"`
		Content []struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
			Text      string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &messages); err != nil {
		return invalid("messages: %v", err)
	}
	if len(messages) == 0 {
		return invalid("no input")
	}
	if messages[0].Role != "user" {
		return invalid("the first message is from %q", messages[0].Role)
	}
	if last := messages[len(messages)-1]; last.Role != "user" {
		return invalid("the last message is from %q", last.Role)
	}

	seen := map[string]bool{}
	var want []string // results the next message owes
	for i, m := range messages {
		if m.Role != "user" && m.Role != "assistant" {
			return invalid("message %d has role %q", i, m.Role)
		}
		if len(m.Content) == 0 {
			return invalid("message %d is empty", i)
		}
		if len(want) > 0 && m.Role != "user" {
			return invalid("message %d follows tool calls with no results", i)
		}
		if len(m.Content) < len(want) {
			return invalid("message %d is missing tool results", i)
		}
		owed := want
		want = nil
		for j, block := range m.Content {
			switch block.Type {
			case "tool_result":
				if m.Role != "user" {
					return invalid("message %d: a tool result from the assistant", i)
				}
				if j >= len(owed) {
					return invalid("message %d: tool result %q has no call, or isn't first", i, block.ToolUseID)
				}
				if block.ToolUseID != owed[j] {
					return invalid("message %d: tool result %q where %q was due", i, block.ToolUseID, owed[j])
				}
			case "tool_use":
				if m.Role != "assistant" {
					return invalid("message %d: a tool call from the user", i)
				}
				if seen[block.ID] {
					return invalid("message %d: tool call %q appears twice", i, block.ID)
				}
				seen[block.ID] = true
				want = append(want, block.ID)
			default:
				if j < len(owed) {
					return invalid("message %d: %q before the results of the calls above it", i, block.Type)
				}
				if m.Role == "user" && block.Type == "text" && block.Text == "" {
					return invalid("message %d has an empty text block", i)
				}
			}
		}
	}
	return nil
}

func validateOpenAI(raw json.RawMessage) error {
	var items []struct {
		Type   string `json:"type"`
		Role   string `json:"role"`
		CallID string `json:"call_id"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return invalid("input: %v", err)
	}
	if len(items) < 2 {
		return invalid("no input")
	}
	if items[0].Role != "developer" {
		return invalid("the first item is not the developer message")
	}

	type open struct{ id, output string }
	var queue []open
	answering := false // outputs have started, so the response is over
	for i, it := range items[1:] {
		switch it.Type {
		case "function_call", "custom_tool_call":
			if answering {
				return invalid("item %d: a call among the outputs of earlier calls", i+1)
			}
			// Only an unanswered ID has to be unique: some backends number each
			// response's calls from zero.
			if slices.ContainsFunc(queue, func(o open) bool { return o.id == it.CallID }) {
				return invalid("item %d: tool call %q appears twice", i+1, it.CallID)
			}
			queue = append(queue, open{it.CallID, it.Type + "_output"})
		case "function_call_output", "custom_tool_call_output":
			if len(queue) == 0 {
				return invalid("item %d: output %q has no call", i+1, it.CallID)
			}
			if queue[0].id != it.CallID {
				return invalid("item %d: output %q where %q was due", i+1, it.CallID, queue[0].id)
			}
			if queue[0].output != it.Type {
				return invalid("item %d: %s for call %q", i+1, it.Type, it.CallID)
			}
			queue = queue[1:]
			answering = len(queue) > 0
		default:
			if slices.Contains([]string{"developer", "system"}, it.Role) {
				return invalid("item %d has role %q: volatile content belongs in user items", i+1, it.Role)
			}
			if it.Role == "user" && len(queue) > 0 {
				return invalid("item %d: a user message before the outputs of earlier calls", i+1)
			}
			if answering {
				return invalid("item %d: %q among the outputs of earlier calls", i+1, it.Type)
			}
		}
	}
	if len(queue) > 0 {
		return invalid("tool call %q has no output", queue[0].id)
	}
	last := items[len(items)-1]
	if last.Role != "user" && last.Type != "function_call_output" && last.Type != "custom_tool_call_output" {
		return invalid("the last item is not input")
	}
	return nil
}
