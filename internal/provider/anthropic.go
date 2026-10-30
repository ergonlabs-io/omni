package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
)

const (
	anthropicBase    = "https://api.anthropic.com"
	anthropicPath    = "/v1/messages"
	anthropicVersion = "2026-10-21"
	anthropicOAuth   = "oauth-2025-04-20"
)

// Anthropic is the Messages API.
type Anthropic struct{ c *client }

// NewAnthropic builds the adapter. Cache breakpoints are cache_control
// markers in the request body, placed by whoever built it.
func NewAnthropic(o Options) (*Anthropic, error) {
	h := http.Header{}
	h.Set("anthropic-version", anthropicVersion)
	switch {
	case o.BearerToken != "":
		h.Set("Authorization", "Bearer "+o.BearerToken)
	case o.APIKey != "":
		h.Set("x-api-key", o.APIKey)
	}
	c, err := newClient(FamilyAnthropic, anthropicBase, anthropicPath, o, h)
	if err != nil {
		return nil, err
	}
	if o.BearerToken != "" {
		// Added last, because a backend's own headers may set this one too.
		c.headers.Add("anthropic-beta", anthropicOAuth)
	}
	c.classify = anthropicKind
	c.newDecoder = func() decoder {
		return &anthropicDecoder{turn: turn{family: FamilyAnthropic}, blocks: map[int]*anthropicBlock{}}
	}
	return &Anthropic{c: c}, nil
}

// Family implements Provider.
func (a *Anthropic) Family() string { return FamilyAnthropic }

// Stream implements Provider.
func (a *Anthropic) Stream(ctx context.Context, req Request) (Stream, error) {
	return a.c.stream(ctx, req)
}

// anthropicUsage holds the fields of a usage object that omni reads. Both
// message_start and message_delta carry one.
type anthropicUsage struct {
	InputTokens   *int64 `json:"input_tokens"`
	OutputTokens  *int64 `json:"output_tokens"`
	CacheWrite    *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheCreation *struct {
		Ephemeral5m *int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	ServiceTier  wireString `json:"service_tier"`
	Speed        wireString `json:"speed"`
	InferenceGeo wireString `json:"inference_geo"`
}

type anthropicDecoder struct {
	turn
	blocks map[int]*anthropicBlock
	order  []*anthropicBlock
	stop   string
}

func (d *anthropicDecoder) usage() *Usage { return d.reportedUsage() }

func (d *anthropicDecoder) decode(f frame) ([]StreamEvent, bool, error) {
	typ, err := frameType(d.family, f)
	if err != nil {
		return nil, false, err
	}
	switch typ {
	case "message_start":
		var m struct {
			Message struct {
				ID    string         `json:"id"`
				Model string         `json:"model"`
				Usage anthropicUsage `json:"usage"`
			} `json:"message"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		d.turn.usage.Provider = d.family
		d.turn.usage.Model = m.Message.Model
		d.mergeUsage(m.Message.Usage)
		return []StreamEvent{newEvent(EventStart, Start{ID: m.Message.ID, Model: m.Message.Model})}, false, nil

	case "content_block_start":
		var m struct {
			Index int                        `json:"index"`
			Block map[string]json.RawMessage `json:"content_block"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		if m.Block == nil {
			return nil, false, &Error{Family: d.family, Kind: KindProtocol, Message: "content block with no body"}
		}
		b := newAnthropicBlock(m.Block)
		d.blocks[m.Index] = b
		d.order = append(d.order, b)
		if b.typ == "tool_use" {
			return []StreamEvent{newEvent(EventToolCallStart, ToolCallStart{Index: m.Index, ID: b.id, Name: b.name})}, false, nil
		}
		return nil, false, nil

	case "content_block_delta":
		var m struct {
			Index int                        `json:"index"`
			Delta map[string]json.RawMessage `json:"delta"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		b := d.blocks[m.Index]
		if b == nil {
			return nil, false, &Error{Family: d.family, Kind: KindProtocol, Message: "delta for a content block that never started"}
		}
		return d.delta(m.Index, b, m.Delta), false, nil

	case "content_block_stop":
		var m struct {
			Index int `json:"index"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		if b := d.blocks[m.Index]; b != nil {
			b.stopped = true
		}
		return nil, false, nil

	case "message_delta":
		var m struct {
			Delta struct {
				StopReason string `json:"stop_reason"`
			} `json:"delta"`
			Usage anthropicUsage `json:"usage"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		if m.Delta.StopReason != "" {
			d.stop = m.Delta.StopReason
		}
		d.mergeUsage(m.Usage)
		return nil, false, nil

	case "message_stop":
		if d.stop == "" {
			return nil, true, &Error{Family: d.family, Kind: KindStreamTruncated, Message: "message ended with no stop reason"}
		}
		return d.turn.done(anthropicStop(d.stop), d.stop, d.output())

	case "error":
		var m struct {
			Error     wireError `json:"error"`
			RequestID string    `json:"request_id"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		kind := anthropicKind(m.Error.code(), m.Error.Message)
		if kind == "" {
			kind = KindUnknown
		}
		return nil, true, &Error{
			Family:    d.family,
			Kind:      kind,
			Code:      m.Error.code(),
			Message:   m.Error.Message,
			RequestID: m.RequestID,
		}
	}
	return nil, false, nil
}

func (d *anthropicDecoder) delta(index int, b *anthropicBlock, delta map[string]json.RawMessage) []StreamEvent {
	b.apply(delta)

	var typ, field string
	_ = json.Unmarshal(delta["type"], &typ)
	switch typ {
	case "text_delta":
		d.text = true
		_ = json.Unmarshal(delta["text"], &field)
		return []StreamEvent{newEvent(EventTextDelta, TextDelta{Index: index, Text: field})}
	case "thinking_delta":
		_ = json.Unmarshal(delta["thinking"], &field)
		return []StreamEvent{newEvent(EventReasoningDelta, TextDelta{Index: index, Text: field})}
	case "input_json_delta":
		if b.typ != "tool_use" {
			return nil
		}
		_ = json.Unmarshal(delta["partial_json"], &field)
		return []StreamEvent{newEvent(EventToolCallDelta, ToolCallDelta{Index: index, Fragment: field})}
	}
	return nil
}

// mergeUsage keeps the largest of each count, the ledger's rule for the same
// bytes: later reports may repeat, extend or null out earlier ones.
func (d *anthropicDecoder) mergeUsage(u anthropicUsage) {
	t := &d.turn.usage
	t.InputTokens = larger(t.InputTokens, u.InputTokens)
	t.OutputTokens = larger(t.OutputTokens, u.OutputTokens)
	t.CacheReadTokens = larger(t.CacheReadTokens, u.CacheRead)
	t.CacheWriteTokens = larger(t.CacheWriteTokens, u.CacheWrite)
	if c := u.CacheCreation; c != nil {
		t.CacheWrite5mTokens = larger(t.CacheWrite5mTokens, c.Ephemeral5m)
		t.CacheWrite1hTokens = larger(t.CacheWrite1hTokens, c.Ephemeral1h)
		if u.CacheWrite == nil && c.Ephemeral5m != nil && c.Ephemeral1h != nil {
			total := *c.Ephemeral5m + *c.Ephemeral1h
			t.CacheWriteTokens = larger(t.CacheWriteTokens, &total)
		}
	}
	t.ServiceTier = cmp.Or(string(u.ServiceTier), t.ServiceTier)
	t.Speed = cmp.Or(string(u.Speed), t.Speed)
	t.InferenceGeo = cmp.Or(string(u.InferenceGeo), t.InferenceGeo)
	if t.InputTokens != nil {
		total := *t.InputTokens
		if t.CacheWriteTokens != nil {
			total += *t.CacheWriteTokens
		}
		if t.CacheReadTokens != nil {
			total += *t.CacheReadTokens
		}
		t.ContextTokens = &total
	}
}

// output renders each block for the next request and collects the tool
// calls. A tool_use block that never closed is treated as cut off, even if
// what arrived happens to parse.
func (d *anthropicDecoder) output() []json.RawMessage {
	out := make([]json.RawMessage, 0, len(d.order))
	for _, b := range d.order {
		raw, input := b.render()
		if b.typ == "tool_use" {
			if !b.stopped {
				d.fail(KindTruncatedToolCall, "tool call "+b.id+" never finished")
			} else {
				d.addCall(b.id, b.name, input, false)
			}
		}
		if raw == nil {
			d.fail(KindTruncatedToolCall, "content block has incomplete input")
			continue
		}
		out = append(out, raw)
	}
	return out
}

func anthropicStop(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return StopEnd
	case "tool_use":
		return StopToolUse
	case "max_tokens", "model_context_window_exceeded":
		return StopMaxTokens
	case "refusal":
		return StopRefusal
	case "pause_turn":
		return StopPause
	}
	return StopOther
}

// anthropicBlock assembles one content block from its stream.
//
// It works on the block's raw fields instead of a struct, so a field or block
// type omni has never heard of still reaches the next request. Thinking
// signatures are the reason this matters: a block that is echoed back changed
// is refused or dropped.
type anthropicBlock struct {
	typ, id, name string
	fields        map[string]json.RawMessage
	strs          map[string]*strings.Builder
	citations     []json.RawMessage
	input         strings.Builder
	stopped       bool
}

func newAnthropicBlock(fields map[string]json.RawMessage) *anthropicBlock {
	b := &anthropicBlock{fields: fields, strs: map[string]*strings.Builder{}}
	_ = json.Unmarshal(fields["type"], &b.typ)
	_ = json.Unmarshal(fields["id"], &b.id)
	_ = json.Unmarshal(fields["name"], &b.name)
	return b
}

// apply folds a delta into the block. The named deltas have special shapes,
// and any other string field is appended to the block field of the same name,
// which is how text, thinking, signature and newer block types all work.
func (b *anthropicBlock) apply(delta map[string]json.RawMessage) {
	for k, v := range delta {
		switch {
		case k == "type":
		case k == "citation":
			b.citations = append(b.citations, v)
		case k == "partial_json":
			var s string
			_ = json.Unmarshal(v, &s)
			b.input.WriteString(s)
		case len(v) > 0 && v[0] == '"':
			var s string
			_ = json.Unmarshal(v, &s)
			sb := b.strs[k]
			if sb == nil {
				sb = &strings.Builder{}
				var start string
				_ = json.Unmarshal(b.fields[k], &start)
				sb.WriteString(start)
				b.strs[k] = sb
			}
			sb.WriteString(s)
		}
	}
}

// render returns the finished block and its tool input. The block is nil if
// its input isn't valid JSON: that can't be sent back, and it fails the turn.
func (b *anthropicBlock) render() (json.RawMessage, json.RawMessage) {
	for k, sb := range b.strs {
		b.fields[k], _ = encode(sb.String())
	}
	if len(b.citations) > 0 {
		var all []json.RawMessage
		_ = json.Unmarshal(b.fields["citations"], &all)
		b.fields["citations"], _ = encode(append(all, b.citations...))
	}
	input := json.RawMessage(b.input.String())
	switch {
	case len(input) == 0:
		input = b.fields["input"]
	case !json.Valid(input):
		return nil, input
	default:
		b.fields["input"] = input
	}
	raw, err := encode(b.fields)
	if err != nil {
		return nil, input
	}
	return raw, input
}

// frameType reads a frame's own type, falling back to its SSE event name.
func frameType(family string, f frame) (string, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := decodeFrame(family, f, &head); err != nil {
		return "", err
	}
	if head.Type == "" {
		return f.event, nil
	}
	return head.Type, nil
}

func decodeFrame(family string, f frame, v any) error {
	if err := json.Unmarshal(f.data, v); err != nil {
		return &Error{Family: family, Kind: KindProtocol, Message: "malformed " + f.event + " frame: " + err.Error(), Err: err}
	}
	return nil
}
