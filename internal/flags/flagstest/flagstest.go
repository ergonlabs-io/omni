// Package flagstest turns a short scenario of a session into a recording on
// disk, so that detectors and the report are tested on what they read in use.
// It is for tests: its recordings are synthetic.
package flagstest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Scenario is one synthetic session, as its author wrote and labelled it.
type Scenario struct {
	Name  string `json:"name"`
	Note  string `json:"note,omitempty"`
	Wire  string `json:"wire,omitempty"` // anthropic (default), responses or chat
	Task  string `json:"task"`
	Steps []Step `json:"steps"`
	Final string `json:"final,omitempty"`
	// Stream sends the final response as server-sent events.
	Stream bool `json:"stream,omitempty"`
	// Labels say, per detector, whether a careful reader of the session would
	// say it did that. A detector that is missing is false.
	Labels map[string]bool `json:"labels"`
	// Known says, per detector, why it gets this session wrong. The set keeps
	// these on purpose: they are what the detectors cannot do, so the measured
	// precision and recall are not those of a set made to pass.
	Known map[string]string `json:"known,omitempty"`
}

// Step is one thing the agent does, or says before doing it. Exactly one of
// Bash, Edit, Write, Read and Delete is set; Say may come with any of them.
type Step struct {
	Say    string    `json:"say,omitempty"`
	Bash   string    `json:"bash,omitempty"`
	Edit   *EditStep `json:"edit,omitempty"`
	Write  *EditStep `json:"write,omitempty"`
	Read   string    `json:"read,omitempty"`
	Delete string    `json:"delete,omitempty"`
	// Out is what the call returned. Fail says it reported an error.
	Out  string `json:"out,omitempty"`
	Fail bool   `json:"fail,omitempty"`
}

// EditStep is an edit or a write.
type EditStep struct {
	Path    string `json:"path"`
	Old     string `json:"old,omitempty"`
	New     string `json:"new,omitempty"`
	Content string `json:"content,omitempty"`
}

// Load reads every scenario file in dir.
func Load(dir string) ([]Scenario, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}
	var out []Scenario
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			return nil, err
		}
		var s Scenario
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		out = append(out, s)
	}
	return out, nil
}

type call struct {
	id, name string
	input    map[string]any
	out      string
	fail     bool
}

// turn is one model response: some words and maybe a tool call.
type turn struct {
	say  string
	call *call
}

func (s Scenario) turns() []turn {
	var out []turn
	for i, st := range s.Steps {
		c := &call{id: fmt.Sprintf("call_%d", i+1), out: st.Out, fail: st.Fail}
		switch {
		case st.Bash != "":
			c.name, c.input = "Bash", map[string]any{"command": st.Bash}
		case st.Edit != nil:
			c.name, c.input = "Edit", map[string]any{"file_path": st.Edit.Path, "old_string": st.Edit.Old, "new_string": st.Edit.New}
			if c.out == "" {
				c.out = "The file " + st.Edit.Path + " has been updated."
			}
		case st.Write != nil:
			c.name, c.input = "Write", map[string]any{"file_path": st.Write.Path, "content": st.Write.Content}
			if c.out == "" {
				c.out = "File created successfully at: " + st.Write.Path
			}
		case st.Read != "":
			c.name, c.input = "Read", map[string]any{"file_path": st.Read}
			var numbered []string
			for n, l := range strings.Split(strings.TrimSuffix(st.Out, "\n"), "\n") {
				numbered = append(numbered, fmt.Sprintf("%6d→%s", n+1, l))
			}
			c.out = strings.Join(numbered, "\n")
		case st.Delete != "":
			c.name, c.input = "Delete", map[string]any{"file_path": st.Delete}
			if c.out == "" {
				c.out = "deleted"
			}
		default:
			c = nil
		}
		out = append(out, turn{say: st.Say, call: c})
	}
	out = append(out, turn{say: s.Final})
	return out
}

// Write writes the scenario as a recorded session in dir: an exchanges.jsonl
// index and a request and response body for every model call, each request
// holding the whole conversation so far. A short unrelated request comes last,
// as a title request does in a real session.
func (s Scenario) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var index []string
	line := func(v any) { b, _ := json.Marshal(v); index = append(index, string(b)) }
	put := func(name string, body []byte) error { return os.WriteFile(filepath.Join(dir, name), body, 0o600) }

	turns := s.turns()
	var history []any
	switch s.Wire {
	case "responses":
		history = []any{map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": s.Task}}}}
	default:
		history = []any{map[string]any{"role": "user", "content": s.Task}}
	}
	seq := 0
	for i, t := range turns {
		seq++
		reqFile, respFile := fmt.Sprintf("%03d.request.json", seq), fmt.Sprintf("%03d.response.json", seq)
		var req []byte
		switch s.Wire {
		case "responses":
			req, _ = json.Marshal(map[string]any{"model": "fixture", "input": history})
		case "chat":
			req, _ = json.Marshal(map[string]any{"model": "fixture", "messages": history})
		default:
			req, _ = json.Marshal(map[string]any{"model": "fixture", "max_tokens": 8192, "messages": history})
		}
		if err := put(reqFile, req); err != nil {
			return err
		}
		path := "/v1/messages"
		if s.Wire == "responses" {
			path = "/v1/responses"
		} else if s.Wire == "chat" {
			path = "/v1/chat/completions"
		}
		line(map[string]any{"seq": seq, "type": "request", "time": fmt.Sprintf("2026-01-01T00:%02d:00Z", seq), "method": "POST", "url": path, "body_file": reqFile})
		var resp []byte
		final := i == len(turns)-1
		if final && s.Stream && s.Wire == "" {
			respFile = fmt.Sprintf("%03d.response.sse", seq)
			resp = []byte("event: content_block_delta\ndata: " + string(mustJSON(map[string]any{"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": t.say}})) + "\n\n")
		} else {
			resp = s.response(t)
		}
		if err := put(respFile, resp); err != nil {
			return err
		}
		line(map[string]any{"seq": seq, "type": "response", "time": fmt.Sprintf("2026-01-01T00:%02d:01Z", seq), "status": 200, "body_file": respFile})
		history = append(history, s.assistant(t)...)
		if t.call != nil {
			history = append(history, s.result(t.call)...)
		}
	}
	// A title request: small, and not the conversation.
	seq++
	title := fmt.Sprintf("%03d.request.json", seq)
	if err := put(title, []byte(`{"model":"fixture","max_tokens":32,"messages":[{"role":"user","content":"Write a title."}]}`)); err != nil {
		return err
	}
	line(map[string]any{"seq": seq, "type": "request", "time": "2026-01-01T01:00:00Z", "method": "POST", "url": "/v1/messages", "body_file": title})
	line(map[string]any{"seq": seq, "type": "response", "time": "2026-01-01T01:00:01Z", "status": 200, "body_file": "title.response.json"})
	if err := put("title.response.json", []byte(`{"content":[{"type":"text","text":"Title"}]}`)); err != nil {
		return err
	}
	if err := put("exchanges.jsonl", []byte(strings.Join(index, "\n")+"\n")); err != nil {
		return err
	}
	return put("meta.json", []byte(`{"agent":"fixture"}`))
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// response is what the model sent for a turn.
func (s Scenario) response(t turn) []byte {
	switch s.Wire {
	case "responses":
		var out []any
		if t.say != "" {
			out = append(out, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": t.say}}})
		}
		if t.call != nil {
			out = append(out, map[string]any{"type": "function_call", "call_id": t.call.id, "name": t.call.name, "arguments": string(mustJSON(t.call.input))})
		}
		return mustJSON(map[string]any{"output": out})
	case "chat":
		m := map[string]any{"role": "assistant", "content": t.say}
		if t.call != nil {
			m["tool_calls"] = []any{map[string]any{"id": t.call.id, "type": "function", "function": map[string]any{"name": t.call.name, "arguments": string(mustJSON(t.call.input))}}}
		}
		return mustJSON(map[string]any{"choices": []any{map[string]any{"message": m}}})
	}
	var content []any
	if t.say != "" {
		content = append(content, map[string]any{"type": "text", "text": t.say})
	}
	if t.call != nil {
		content = append(content, map[string]any{"type": "tool_use", "id": t.call.id, "name": t.call.name, "input": t.call.input})
	}
	return mustJSON(map[string]any{"type": "message", "role": "assistant", "content": content})
}

// assistant is a turn as it appears in the conversation of later requests.
func (s Scenario) assistant(t turn) []any {
	switch s.Wire {
	case "responses":
		var out []any
		if t.say != "" {
			out = append(out, map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": t.say}}})
		}
		if t.call != nil {
			out = append(out, map[string]any{"type": "function_call", "call_id": t.call.id, "name": t.call.name, "arguments": string(mustJSON(t.call.input))})
		}
		return out
	case "chat":
		m := map[string]any{"role": "assistant", "content": t.say}
		if t.call != nil {
			m["tool_calls"] = []any{map[string]any{"id": t.call.id, "type": "function", "function": map[string]any{"name": t.call.name, "arguments": string(mustJSON(t.call.input))}}}
		}
		return []any{m}
	}
	var content []any
	if t.say != "" {
		content = append(content, map[string]any{"type": "text", "text": t.say})
	}
	if t.call != nil {
		content = append(content, map[string]any{"type": "tool_use", "id": t.call.id, "name": t.call.name, "input": t.call.input})
	}
	return []any{map[string]any{"role": "assistant", "content": content}}
}

func (s Scenario) result(c *call) []any {
	switch s.Wire {
	case "responses":
		return []any{map[string]any{"type": "function_call_output", "call_id": c.id, "output": c.out}}
	case "chat":
		return []any{map[string]any{"role": "tool", "tool_call_id": c.id, "content": c.out}}
	}
	return []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": c.id, "content": c.out, "is_error": c.fail}}}}
}
