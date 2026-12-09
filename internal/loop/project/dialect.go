package project

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/provider"
)

// turn is one stretch of the conversation after the prefix.
type turn struct {
	assistant bool
	blocks    []json.RawMessage
}

// call is a tool call found in a response.
type call struct {
	id       event.ToolCallID
	freeform bool
}

// picture is an image going into a request.
type picture struct {
	mediaType string
	data      []byte
}

func (p picture) base64() string { return base64.StdEncoding.EncodeToString(p.data) }

// dialect is how one provider family spells a request.
type dialect interface {
	family() string
	// head renders the body up to the end of the frozen prefix, and hashes the
	// parts of it that a mismatch can name.
	head(p event.ContextPrefix) ([]byte, []event.PrefixPart, error)
	user(text []string) turn
	// userShown is a user turn with images after its text.
	userShown(text []string, images []picture) turn
	assistant(items []json.RawMessage) turn
	results(blocks []json.RawMessage) turn
	// summary is a compaction's summary, in the assistant's voice because that is
	// whose it is: as a user turn it would read as something the user said.
	summary(text string) turn
	result(c call, text string, isError bool) json.RawMessage
	// shown is a result with images after its text. ok is false if this kind of call
	// can't carry them.
	shown(c call, text string, images []picture) (block json.RawMessage, ok bool)
	// calls finds the tool calls in a response. visible is false when it holds
	// nothing a provider accepts on its own, which is to say only reasoning.
	calls(items []json.RawMessage) (calls []call, visible bool, err error)
	// unique makes a response's calls fit to send after the ones before them,
	// changing items where it has to, and returns them as sent.
	unique(items []json.RawMessage, calls []call, names *callNames) ([]call, error)
	// finish closes the body.
	finish(head []byte, turns []turn) []byte
}

func dialectOf(family string) (dialect, error) {
	switch family {
	case provider.FamilyAnthropic:
		return anthropic{}, nil
	case provider.FamilyAnthropicVertex:
		return anthropic{vertex: true}, nil
	case provider.FamilyOpenAI:
		return openai{}, nil
	}
	return nil, fmt.Errorf("project: unknown provider family %q", family)
}

// str renders text as a JSON string, without HTML escaping: the model should
// read the text that was written.
func str(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		panic("project: encode string: " + err.Error()) // a string always encodes
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// wire puts raw JSON in one form whether or not it has been through the log,
// which compacts it and escapes <, >, &, U+2028 and U+2029 inside strings.
// Without this a request built from a fresh item and one built from the same
// item read back would differ, and tool output, which is sent as text, would
// reach the model with those escapes in it.
func wire(raw []byte) []byte {
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return bytes.Clone(raw) // not JSON: a cut-off output kept as it came
	}
	return unescapeHTML(compact.Bytes())
}

var htmlEscapes = map[string]string{
	"\\u003c": "<", "\\u003e": ">", "\\u0026": "&", "\\u2028": "\u2028", "\\u2029": "\u2029",
}

// unescapeHTML undoes encoding/json's HTML escaping. Going byte by byte matters:
// in \\u003c the first backslash escapes the second, and it isn't an escape of <.
func unescapeHTML(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		if in[i] != '\\' || i+1 == len(in) {
			out = append(out, in[i])
			continue
		}
		if i+6 <= len(in) {
			if plain, ok := htmlEscapes[string(in[i:i+6])]; ok {
				out = append(out, plain...)
				i += 5
				continue
			}
		}
		out = append(out, in[i], in[i+1])
		i++
	}
	return out
}

// params splits the prefix's extra fields into body text, as `"a":1,`, and
// their names. An omitted object is no fields.
func params(raw []byte) ([]byte, []string, error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, nil, errors.New("project: prefix params are not a JSON object")
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	var b bytes.Buffer
	for _, name := range names {
		b.Write(str(name))
		b.WriteByte(':')
		b.Write(wire(fields[name]))
		b.WriteByte(',')
	}
	return b.Bytes(), names, nil
}

// refuse rejects a params field the projection owns or must not send.
func refuse(names []string, reserved ...string) error {
	for _, name := range names {
		if slices.Contains(reserved, name) {
			return fmt.Errorf("project: prefix params can't set %q", name)
		}
	}
	return nil
}

func part(name string, rendered []byte) event.PrefixPart {
	return event.PrefixPart{Name: name, Hash: hash(rendered)}
}

func joined(blocks []json.RawMessage) []byte {
	var b bytes.Buffer
	for i, block := range blocks {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(block)
	}
	return b.Bytes()
}

// typeOf reads a provider item's type and the ID a tool call has.
func typeOf(item json.RawMessage) (typ, id, callID string, err error) {
	var fields struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		CallID string `json:"call_id"`
	}
	if err := json.Unmarshal(item, &fields); err != nil {
		return "", "", "", fmt.Errorf("malformed output item: %w", err)
	}
	return fields.Type, fields.ID, fields.CallID, nil
}

// anthropic is the Messages API. Its cache runs tools, then system, then
// messages, so the body is laid out in that order.
//
// On Vertex it is the same API with the model in the address, so the body has no model
// and has the API version instead. The model is still a part of the prefix: a change
// of it is a different cache.
type anthropic struct {
	uncached bool // the turns carry no breakpoints
	vertex   bool
}

const anthropicMarker = `"cache_control":{"type":"ephemeral"}`

func (a anthropic) family() string {
	if a.vertex {
		return provider.FamilyAnthropicVertex
	}
	return provider.FamilyAnthropic
}

func (a anthropic) head(p event.ContextPrefix) ([]byte, []event.PrefixPart, error) {
	if err := checkPrefix(p); err != nil {
		return nil, nil, err
	}
	extra, names, err := params(p.Params)
	if err != nil {
		return nil, nil, err
	}
	// The API version in use rejects temperature, top_p and top_k.
	if err := refuse(names, "model", "stream", "anthropic_version", "tools", "mcp_servers", "system", "messages", "temperature", "top_p", "top_k"); err != nil {
		return nil, nil, err
	}
	if !slices.Contains(names, "max_tokens") {
		return nil, nil, errors.New("project: prefix params need max_tokens")
	}

	var b bytes.Buffer
	model := str(p.Model)
	parts := []event.PrefixPart{part("model", model), part("params", extra)}
	if a.vertex {
		b.WriteString(`{"anthropic_version":"` + provider.VertexAnthropicVersion + `"`)
	} else {
		b.WriteString(`{"model":`)
		b.Write(model)
	}
	b.WriteString(`,"stream":true,`)
	b.Write(extra)
	if len(p.Tools) > 0 {
		b.WriteString(`"tools":[`)
		for i, t := range sortedTools(p.Tools) {
			tool := fmt.Appendf(nil, `{"name":%s,"description":%s,"input_schema":%s}`, str(t.Name), str(t.Description), wire(t.InputSchema))
			parts = append(parts, part("tool "+t.Name, tool))
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(tool)
		}
		b.WriteString(`],`)
	}
	system := str(p.System)
	parts = append(parts, part("system", system))
	b.WriteString(`"system":[{"type":"text","text":`)
	b.Write(system)
	b.WriteString(`,` + anthropicMarker + `}],"messages":[`)
	return b.Bytes(), parts, nil
}

func (anthropic) user(text []string) turn {
	var blocks []json.RawMessage
	for _, t := range text {
		blocks = append(blocks, fmt.Appendf(nil, `{"type":"text","text":%s}`, str(t)))
	}
	return turn{blocks: blocks}
}

func (a anthropic) userShown(text []string, images []picture) turn {
	t := a.user(text)
	for _, p := range images {
		t.blocks = append(t.blocks, anthropicImage(p))
	}
	return t
}

func anthropicImage(p picture) json.RawMessage {
	return fmt.Appendf(nil, `{"type":"image","source":{"type":"base64","media_type":%s,"data":%q}}`, str(p.mediaType), p.base64())
}

func (anthropic) assistant(items []json.RawMessage) turn {
	return turn{assistant: true, blocks: items}
}

func (anthropic) results(blocks []json.RawMessage) turn { return turn{blocks: blocks} }

func (anthropic) summary(text string) turn {
	return turn{assistant: true, blocks: []json.RawMessage{fmt.Appendf(nil, `{"type":"text","text":%s}`, str(text))}}
}

func (anthropic) result(c call, text string, isError bool) json.RawMessage {
	block := fmt.Appendf(nil, `{"type":"tool_result","tool_use_id":%s,"content":%s`, str(string(c.id)), str(text))
	if isError {
		block = append(block, `,"is_error":true`...)
	}
	return append(block, '}')
}

func (anthropic) shown(c call, text string, images []picture) (json.RawMessage, bool) {
	content := []json.RawMessage{fmt.Appendf(nil, `{"type":"text","text":%s}`, str(text))}
	for _, p := range images {
		content = append(content, anthropicImage(p))
	}
	return fmt.Appendf(nil, `{"type":"tool_result","tool_use_id":%s,"content":[%s]}`, str(string(c.id)), joined(content)), true
}

func (anthropic) calls(items []json.RawMessage) ([]call, bool, error) {
	var calls []call
	visible := false
	for _, item := range items {
		typ, id, _, err := typeOf(item)
		if err != nil {
			return nil, false, err
		}
		switch typ {
		case "thinking", "redacted_thinking":
		case "tool_use":
			calls = append(calls, call{id: event.ToolCallID(id)})
			visible = true
		default:
			visible = true
		}
	}
	return calls, visible, nil
}

// unique renames a call whose ID an earlier one has, because the API refuses an ID
// used twice in a conversation. Its real IDs never are, so the IDs a backend numbers
// from zero are the only ones this touches, and no request that ever worked changes.
func (anthropic) unique(items []json.RawMessage, calls []call, names *callNames) ([]call, error) {
	sent := slices.Clone(calls)
	n := 0
	for i, item := range items {
		typ, id, _, err := typeOf(item)
		if err != nil {
			return nil, err
		}
		if typ != "tool_use" {
			continue
		}
		name := names.take(event.ToolCallID(id))
		sent[n].id = name
		n++
		if string(name) == id {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(item, &fields); err != nil {
			return nil, fmt.Errorf("malformed output item: %w", err)
		}
		fields["id"] = str(string(name))
		renamed, err := json.Marshal(fields)
		if err != nil {
			return nil, fmt.Errorf("rename a tool call: %w", err)
		}
		items[i] = wire(renamed)
	}
	return sent, nil
}

// finish places the two moving cache breakpoints, on the last user turn and on
// the one before the last response, which is where the previous request ended.
// That second one matters in a long tool loop, where a cache lookup can't reach
// far enough back from the tip alone. With the system prompt's that makes three
// of the four allowed, leaving one spare.
func (a anthropic) finish(head []byte, turns []turn) []byte {
	last, previous := -1, -1
	crossed := false
	for i, t := range slices.Backward(turns) {
		if a.uncached {
			break
		}
		switch {
		case t.assistant:
			crossed = last >= 0
		case last < 0:
			last = i
		case crossed && previous < 0:
			previous = i
		}
	}

	b := bytes.NewBuffer(head)
	for i, t := range turns {
		if i > 0 {
			b.WriteByte(',')
		}
		role := "user"
		if t.assistant {
			role = "assistant"
		}
		fmt.Fprintf(b, `{"role":%q,"content":[`, role)
		for j, block := range t.blocks {
			if j > 0 {
				b.WriteByte(',')
			}
			if (i == last || i == previous) && j == len(t.blocks)-1 {
				b.Write(block[:len(block)-1])
				b.WriteString(`,` + anthropicMarker + `}`)
				continue
			}
			b.Write(block)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// openai is the Responses API, used statelessly. The prefix has one explicit
// cache breakpoint. In the default mode the provider adds its own on the latest
// user or tool message, and the guide lists no marker a tool output can carry,
// so explicit mode would leave a tool loop uncached.
type openai struct{}

func (openai) family() string { return provider.FamilyOpenAI }

func (openai) head(p event.ContextPrefix) ([]byte, []event.PrefixPart, error) {
	if err := checkPrefix(p); err != nil {
		return nil, nil, err
	}
	extra, names, err := params(p.Params)
	if err != nil {
		return nil, nil, err
	}
	if err := refuse(names, "model", "stream", "store", "include", "tools", "input", "instructions",
		"previous_response_id", "prompt_cache_key", "prompt_cache_options", "web_search_options"); err != nil {
		return nil, nil, err
	}

	var b bytes.Buffer
	model := str(p.Model)
	parts := []event.PrefixPart{part("model", model), part("params", extra)}
	b.WriteString(`{"model":`)
	b.Write(model)
	b.WriteString(`,"stream":true,"store":false,`)
	// Stateless, so reasoning has to come back to be echoed.
	if slices.Contains(names, "reasoning") || (p.ProjectionVersion >= askReasoningFrom && provider.Reasons(p.Model)) {
		b.WriteString(`"include":["reasoning.encrypted_content"],`)
	}
	b.Write(extra)
	if p.CacheKey != "" {
		key := str(p.CacheKey)
		parts = append(parts, part("cache key", key))
		b.WriteString(`"prompt_cache_key":`)
		b.Write(key)
		b.WriteByte(',')
	}
	if len(p.Tools) > 0 {
		b.WriteString(`"tools":[`)
		for i, t := range sortedTools(p.Tools) {
			tool := fmt.Appendf(nil, `{"type":"function","name":%s,"description":%s,"parameters":%s,"strict":false}`, str(t.Name), str(t.Description), wire(t.InputSchema))
			parts = append(parts, part("tool "+t.Name, tool))
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(tool)
		}
		b.WriteString(`],`)
	}
	system := str(p.System)
	parts = append(parts, part("system", system))
	// A developer message, because top-level instructions can't carry a
	// breakpoint.
	b.WriteString(`"input":[{"role":"developer","content":[{"type":"input_text","text":`)
	b.Write(system)
	// Only a model known to take it: older ones refuse the whole request. A session
	// frozen before breakpointFrom keeps the bytes it has cached.
	if p.ProjectionVersion < breakpointFrom || provider.TakesCacheBreakpoint(p.Model) {
		b.WriteString(`,"prompt_cache_breakpoint":{"mode":"explicit"}`)
	}
	b.WriteString(`}]}`)
	return b.Bytes(), parts, nil
}

func (openai) user(text []string) turn {
	var parts []json.RawMessage
	for _, t := range text {
		parts = append(parts, fmt.Appendf(nil, `{"type":"input_text","text":%s}`, str(t)))
	}
	return turn{blocks: []json.RawMessage{fmt.Appendf(nil, `{"role":"user","content":[%s]}`, joined(parts))}}
}

func (openai) userShown(text []string, images []picture) turn {
	var parts []json.RawMessage
	for _, t := range text {
		parts = append(parts, fmt.Appendf(nil, `{"type":"input_text","text":%s}`, str(t)))
	}
	for _, p := range images {
		parts = append(parts, openaiImage(p))
	}
	return turn{blocks: []json.RawMessage{fmt.Appendf(nil, `{"role":"user","content":[%s]}`, joined(parts))}}
}

func openaiImage(p picture) json.RawMessage {
	return fmt.Appendf(nil, `{"type":"input_image","image_url":%s}`, str("data:"+p.mediaType+";base64,"+p.base64()))
}

func (openai) assistant(items []json.RawMessage) turn {
	return turn{assistant: true, blocks: items}
}

func (openai) results(blocks []json.RawMessage) turn { return turn{blocks: blocks} }

func (openai) summary(text string) turn {
	item := fmt.Appendf(nil, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":%s}]}`, str(text))
	return turn{assistant: true, blocks: []json.RawMessage{item}}
}

// shown has no way to reach a freeform tool, whose output is only ever text.
func (openai) shown(c call, text string, images []picture) (json.RawMessage, bool) {
	if c.freeform {
		return nil, false
	}
	content := []json.RawMessage{fmt.Appendf(nil, `{"type":"input_text","text":%s}`, str(text))}
	for _, p := range images {
		content = append(content, openaiImage(p))
	}
	return fmt.Appendf(nil, `{"type":"function_call_output","call_id":%s,"output":[%s]}`, str(string(c.id)), joined(content)), true
}

// result has no error flag to set: the Responses API takes only text.
func (openai) result(c call, text string, _ bool) json.RawMessage {
	typ := "function_call_output"
	if c.freeform {
		typ = "custom_tool_call_output"
	}
	return fmt.Appendf(nil, `{"type":%q,"call_id":%s,"output":%s}`, typ, str(string(c.id)), str(text))
}

func (openai) calls(items []json.RawMessage) ([]call, bool, error) {
	var calls []call
	visible := false
	for _, item := range items {
		typ, _, callID, err := typeOf(item)
		if err != nil {
			return nil, false, err
		}
		switch typ {
		case "reasoning":
		case "function_call", "custom_tool_call":
			calls = append(calls, call{id: event.ToolCallID(callID), freeform: typ == "custom_tool_call"})
			visible = true
		default:
			visible = true
		}
	}
	return calls, visible, nil
}

// unique has nothing to do: only an unanswered ID has to be unique here.
func (openai) unique(_ []json.RawMessage, calls []call, _ *callNames) ([]call, error) {
	return calls, nil
}

func (openai) finish(head []byte, turns []turn) []byte {
	b := bytes.NewBuffer(head)
	for _, t := range turns {
		for _, block := range t.blocks {
			b.WriteByte(',')
			b.Write(block)
		}
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// sortedTools is canonical order, so the order tools were registered in can't
// reach the hash.
func sortedTools(in []event.ToolDefinition) []event.ToolDefinition {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b event.ToolDefinition) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
