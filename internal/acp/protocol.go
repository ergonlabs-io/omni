package acp

import (
	"encoding/json"
	"fmt"

	"github.com/ergonlabs-io/omni/internal/event"
)

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }
func invalid(s string) error      { return &rpcError{-32602, s} }

type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
type ToolContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content,omitempty"`
	Path    string        `json:"path,omitempty"`
	OldText *string       `json:"oldText,omitempty"`
	NewText *string       `json:"newText,omitempty"`
}
type Location struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}
type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}
type Update struct {
	SessionUpdate string          `json:"sessionUpdate,omitempty"`
	Content       any             `json:"content,omitempty"`
	ToolCallID    string          `json:"toolCallId,omitempty"`
	Title         string          `json:"title,omitempty"`
	Kind          string          `json:"kind,omitempty"`
	Status        string          `json:"status,omitempty"`
	Locations     []Location      `json:"locations,omitempty"`
	RawInput      json.RawMessage `json:"rawInput,omitempty"`
	RawOutput     json.RawMessage `json:"rawOutput,omitempty"`
	Entries       []PlanEntry     `json:"entries,omitempty"`
}
type updateParams struct {
	SessionID event.SessionID `json:"sessionId"`
	Update    Update          `json:"update"`
	Meta      *cursorMeta     `json:"_meta,omitempty"`
}
type cursorMeta struct {
	Cursor uint64 `json:"omniCursor"`
}
type sessionParams struct {
	SessionID  event.SessionID   `json:"sessionId"`
	CWD        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
	Prompt     []ContentBlock    `json:"prompt"`
	Meta       cursorMeta        `json:"_meta"`
}
type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type permissionParams struct {
	SessionID event.SessionID    `json:"sessionId"`
	ToolCall  Update             `json:"toolCall"`
	Options   []permissionOption `json:"options"`
}

func params[T any](raw json.RawMessage) (T, error) {
	var p T
	if len(raw) == 0 || raw[0] != '{' {
		return p, invalid("params must be an object")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, invalid(fmt.Sprintf("invalid params: %v", err))
	}
	return p, nil
}

// negotiate explicitly checks the requested version before consulting supported
// versions. There are no v2 capabilities implemented, so v1 is the only common
// version even if a client asks for v2. No optional v2 fields are sent.
func negotiate(requested int, capabilities json.RawMessage) (int, error) {
	if requested < 1 {
		return 0, invalid("protocolVersion must be a positive integer")
	}
	if len(capabilities) > 0 {
		var caps map[string]json.RawMessage
		if len(capabilities) > 0 && json.Unmarshal(capabilities, &caps) != nil {
			return 0, invalid("invalid clientCapabilities")
		}
		// A higher wire version alone is not evidence of any supported v2 feature.
		// Keep this check explicit when adding future capabilities.
	}
	return 1, nil
}
