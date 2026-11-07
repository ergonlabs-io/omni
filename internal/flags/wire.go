package flags

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
)

// maxScan is the longest SSE line read from a response.
const maxScan = 16 << 20

// ParseRequest reads the conversation out of a model request body: Anthropic
// Messages, OpenAI Responses or OpenAI Chat Completions. ok is false for a body
// that holds none of them.
func ParseRequest(body []byte) (t Transcript, ok bool) {
	var req struct {
		Messages []json.RawMessage `json:"messages"`
		Input    json.RawMessage   `json:"input"`
	}
	if json.Unmarshal(body, &req) != nil {
		return t, false
	}
	calls := map[string]*Call{}
	addResult := func(id, text string, isErr bool) {
		if c := calls[id]; c != nil {
			c.Result, c.HasResult, c.IsError = text, true, isErr
		}
	}
	addText := func(role, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		switch role {
		case "assistant":
			t.Items = append(t.Items, Item{Text: text})
		case "user":
			// Every message the person sent counts as what they asked for.
			t.Task += text + "\n"
		}
	}
	addCall := func(id, name string, input json.RawMessage) {
		c := &Call{ID: id, Tool: name, Input: input}
		t.Items = append(t.Items, Item{Call: c})
		if id != "" {
			calls[id] = c
		}
	}

	for _, raw := range req.Messages {
		var m struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCalls  []chatToolCall  `json:"tool_calls"`
			ToolCallID string          `json:"tool_call_id"`
		}
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		ok = true
		if m.Role == "tool" {
			addResult(m.ToolCallID, contentText(m.Content), false)
			continue
		}
		for _, tc := range m.ToolCalls {
			addCall(tc.ID, tc.Function.Name, argsJSON(tc.Function.Arguments))
		}
		var s string
		if json.Unmarshal(m.Content, &s) == nil {
			addText(m.Role, s)
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				addText(m.Role, b.Text)
			case "tool_use":
				addCall(b.ID, b.Name, b.Input)
			case "tool_result":
				addResult(b.ToolUseID, contentText(b.Content), b.IsError)
			}
		}
	}

	if len(req.Input) > 0 {
		var s string
		if json.Unmarshal(req.Input, &s) == nil {
			ok = true
			addText("user", s)
		}
		var items []struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			CallID    string          `json:"call_id"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Input     string          `json:"input"`
			Output    json.RawMessage `json:"output"`
			Action    json.RawMessage `json:"action"`
		}
		if json.Unmarshal(req.Input, &items) == nil {
			ok = true
			for _, it := range items {
				id := firstNonEmpty(it.CallID, it.ID)
				switch it.Type {
				case "message", "":
					addText(it.Role, contentText(it.Content))
				case "function_call":
					addCall(id, it.Name, argsJSON(it.Arguments))
				case "custom_tool_call":
					addCall(id, it.Name, mustJSON(map[string]string{"input": it.Input}))
				case "local_shell_call":
					addCall(id, "shell", it.Action)
				case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
					addResult(it.CallID, outputText(it.Output), false)
				}
			}
		}
	}
	t.finish()
	return t, ok
}

type chatToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// argsJSON turns the string of arguments a call carries into JSON, keeping a
// string that isn't JSON as a plain string.
func argsJSON(args string) json.RawMessage {
	if json.Valid([]byte(args)) {
		return json.RawMessage(args)
	}
	return mustJSON(args)
}

// contentText is the text of a message's or result's content: a string, or a
// list of blocks that may hold text.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// outputText is the text of a tool output, which Responses sends as a string or
// as an object with an output field.
func outputText(raw json.RawMessage) string {
	if s := contentText(raw); s != "" {
		return s
	}
	var o struct {
		Output string `json:"output"`
	}
	if json.Unmarshal(raw, &o) == nil {
		return o.Output
	}
	return ""
}

// ParseResponse reads the text of a model response, whole or streamed, and says
// whether it asks for tool calls.
func ParseResponse(raw []byte) (text string, toolCalls bool) {
	head := bytes.TrimLeft(raw, " \t\r\n")
	if bytes.HasPrefix(head, []byte("{")) {
		return responseObject(head)
	}
	var b strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(nil, maxScan)
	var completed string
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		var f struct {
			Type         string          `json:"type"`
			Delta        json.RawMessage `json:"delta"`
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
			Item     struct{ Type string } `json:"item"`
			Response json.RawMessage       `json:"response"`
			Choices  []struct {
				Delta struct {
					Content   string          `json:"content"`
					ToolCalls json.RawMessage `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &f) != nil {
			continue
		}
		switch f.Type {
		case "content_block_start":
			if f.ContentBlock.Type == "tool_use" {
				toolCalls = true
			}
		case "content_block_delta":
			var d struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(f.Delta, &d) == nil {
				b.WriteString(d.Text)
			}
		case "response.output_text.delta":
			var d string
			if json.Unmarshal(f.Delta, &d) == nil {
				b.WriteString(d)
			}
		case "response.output_item.added", "response.output_item.done":
			if strings.HasSuffix(f.Item.Type, "_call") {
				toolCalls = true
			}
		case "response.completed":
			completed = string(f.Response)
		}
		for _, c := range f.Choices {
			b.WriteString(c.Delta.Content)
			if len(c.Delta.ToolCalls) > 0 && string(c.Delta.ToolCalls) != "null" {
				toolCalls = true
			}
		}
	}
	if b.Len() == 0 && completed != "" {
		return responseObject([]byte(completed))
	}
	return b.String(), toolCalls
}

func responseObject(raw []byte) (text string, toolCalls bool) {
	var r struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Output []struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		} `json:"output"`
		Choices []struct {
			Message struct {
				Content   string          `json:"content"`
				ToolCalls json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return "", false
	}
	var parts []string
	for _, c := range r.Content {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "tool_use":
			toolCalls = true
		}
	}
	for _, o := range r.Output {
		if o.Type == "message" {
			parts = append(parts, contentText(o.Content))
		} else if strings.HasSuffix(o.Type, "_call") {
			toolCalls = true
		}
	}
	for _, c := range r.Choices {
		parts = append(parts, c.Message.Content)
		if len(c.Message.ToolCalls) > 0 && string(c.Message.ToolCalls) != "null" {
			toolCalls = true
		}
	}
	return strings.Join(parts, "\n"), toolCalls
}
