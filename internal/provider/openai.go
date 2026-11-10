package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
)

const (
	openaiBase = "https://api.openai.com"
	openaiPath = "/v1/responses"
)

// OpenAI is the Responses API, used statelessly: every request carries its
// whole history, and encrypted reasoning comes back in Done.Output.
type OpenAI struct{ c *client }

// NewOpenAI builds the adapter. prompt_cache_key, prompt_cache_options and
// prompt_cache_breakpoint all live in the request body, placed by whoever
// built it.
func NewOpenAI(o Options) (*OpenAI, error) {
	if o.APIKey == "" {
		o.APIKey = o.BearerToken
	}
	h := http.Header{}
	if o.APIKey != "" {
		h.Set("Authorization", "Bearer "+o.APIKey)
	}
	c, err := newClient(FamilyOpenAI, openaiBase, openaiPath, o, h)
	if err != nil {
		return nil, err
	}
	c.setKey = func(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) }
	c.classify = openaiKind
	c.newDecoder = func() decoder {
		return &openaiDecoder{turn: newTurn(FamilyOpenAI), open: map[int]openaiItem{}}
	}
	return &OpenAI{c: c}, nil
}

// Family implements Provider.
func (o *OpenAI) Family() string { return FamilyOpenAI }

// Stream implements Provider.
func (o *OpenAI) Stream(ctx context.Context, req Request) (Stream, error) {
	return o.c.stream(ctx, req)
}

// openaiResponse holds the fields of a response object that omni reads.
type openaiResponse struct {
	ID         string `json:"id"`
	Model      string `json:"model"`
	Incomplete struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *wireError `json:"error"`
}

// openaiItem holds the fields of an output item that omni reads. The item
// itself is kept as the bytes the provider sent.
type openaiItem struct {
	Type      string `json:"type"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Input     string `json:"input"`
}

func (i openaiItem) isCall() bool {
	return i.Type == "function_call" || i.Type == "custom_tool_call"
}

// unfinished is a call that was announced and never finished, as it goes back in
// the next request: with nothing for its arguments, as what arrived was cut.
func (i openaiItem) unfinished() (json.RawMessage, bool) {
	item := map[string]string{"type": i.Type, "call_id": i.CallID, "name": i.Name}
	switch i.Type {
	case "function_call":
		item["arguments"] = "{}"
	case "custom_tool_call":
		item["input"] = ""
	default:
		return nil, false
	}
	raw, err := encode(item)
	return raw, err == nil && i.CallID != "" && i.Name != ""
}

// withField sets one string field of an item, keeping the rest as they came.
func withField(raw json.RawMessage, field, value string) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	v, err := encode(value)
	if err != nil {
		return nil, err
	}
	fields[field] = v
	return encode(fields)
}

type indexedItem struct {
	index int
	raw   json.RawMessage
}

type openaiDecoder struct {
	turn
	open    map[int]openaiItem // calls announced and not yet finished
	items   []indexedItem
	refused bool
}

func (d *openaiDecoder) decode(f frame) ([]StreamEvent, bool, error) {
	typ, err := frameType(d.family, f)
	if err != nil {
		return nil, false, err
	}
	switch typ {
	case "response.created":
		var m struct {
			Response openaiResponse `json:"response"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		return []StreamEvent{newEvent(EventStart, Start{ID: m.Response.ID, Model: m.Response.Model})}, false, nil

	case "response.output_item.added":
		var m struct {
			Index int        `json:"output_index"`
			Item  openaiItem `json:"item"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		if !m.Item.isCall() {
			return nil, false, nil
		}
		d.open[m.Index] = m.Item
		return []StreamEvent{newEvent(EventToolCallStart, ToolCallStart{Index: m.Index, ID: m.Item.CallID, Name: m.Item.Name})}, false, nil

	case "response.output_text.delta":
		d.text = true
		return d.textDelta(f, EventTextDelta)

	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		return d.textDelta(f, EventReasoningDelta)

	case "response.refusal.delta":
		d.refused = true
		return nil, false, nil

	case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		var m struct {
			Index int    `json:"output_index"`
			Delta string `json:"delta"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		return []StreamEvent{newEvent(EventToolCallDelta, ToolCallDelta{Index: m.Index, Fragment: m.Delta})}, false, nil

	case "response.output_item.done":
		var m struct {
			Index int             `json:"output_index"`
			Raw   json.RawMessage `json:"item"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		var item openaiItem
		if err := json.Unmarshal(m.Raw, &item); err != nil {
			return nil, false, &Error{Family: d.family, Kind: KindProtocol, Message: "malformed output item: " + err.Error(), Err: err}
		}
		delete(d.open, m.Index)
		if item.Type == "function_call" && item.Arguments != "" && !json.Valid([]byte(item.Arguments)) {
			// Cut off: what arrived can't run, and goes back as no arguments at all.
			d.cutOff(item.CallID, item.Name, fmt.Sprintf("arguments of tool call %s are not valid JSON", item.CallID))
			if m.Raw, err = withField(m.Raw, "arguments", "{}"); err != nil {
				return nil, false, &Error{Family: d.family, Kind: KindProtocol, Message: "malformed output item: " + err.Error(), Err: err}
			}
		} else {
			d.addItemCall(item)
		}
		d.items = append(d.items, indexedItem{m.Index, m.Raw})
		return nil, false, nil

	case "response.completed", "response.incomplete":
		var m struct {
			Response openaiResponse `json:"response"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		for _, index := range slices.Sorted(maps.Keys(d.open)) {
			item := d.open[index]
			d.cutOff(item.CallID, item.Name, "tool call "+item.CallID+" never finished")
			if raw, ok := item.unfinished(); ok {
				d.items = append(d.items, indexedItem{index, raw})
			}
		}
		stop, reason := StopEnd, "completed"
		if typ == "response.incomplete" {
			reason = m.Response.Incomplete.Reason
			stop = openaiIncompleteStop(reason)
		}
		if d.refused {
			stop = StopRefusal
		}
		return d.turn.done(stop, reason, d.output())

	case "response.failed":
		var m struct {
			Response openaiResponse `json:"response"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		var wire wireError
		if m.Response.Error != nil {
			wire = *m.Response.Error
		}
		return nil, true, d.streamError(wire)

	case "error":
		// The documented frame is flat, and gateways often nest it instead.
		var m struct {
			wireError
			Error *wireError `json:"error"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		wire := m.wireError
		wire.Type = "" // in a flat frame, this is the frame's own type
		if m.Error != nil {
			wire = *m.Error
		}
		return nil, true, d.streamError(wire)
	}
	return nil, false, nil
}

func (d *openaiDecoder) textDelta(f frame, typ string) ([]StreamEvent, bool, error) {
	var m struct {
		Index int    `json:"output_index"`
		Delta string `json:"delta"`
	}
	if err := decodeFrame(d.family, f, &m); err != nil {
		return nil, false, err
	}
	return []StreamEvent{newEvent(typ, TextDelta{Index: m.Index, Text: m.Delta})}, false, nil
}

func (d *openaiDecoder) addItemCall(item openaiItem) {
	switch item.Type {
	case "function_call":
		d.addCall(item.CallID, item.Name, json.RawMessage(item.Arguments), false)
	case "custom_tool_call":
		input, _ := encode(item.Input)
		d.addCall(item.CallID, item.Name, input, true)
	}
}

func (d *openaiDecoder) streamError(w wireError) error {
	kind := openaiKind(w.code(), w.Message)
	if kind == "" {
		kind = KindUnknown
	}
	return &Error{Family: d.family, Kind: kind, Code: w.code(), Message: w.Message}
}

func (d *openaiDecoder) output() []json.RawMessage {
	sort.SliceStable(d.items, func(i, j int) bool { return d.items[i].index < d.items[j].index })
	out := make([]json.RawMessage, len(d.items))
	for i, it := range d.items {
		out[i] = it.raw
	}
	return out
}

func openaiIncompleteStop(reason string) string {
	switch reason {
	case "max_output_tokens":
		return StopMaxTokens
	case "content_filter":
		return StopRefusal
	}
	return StopOther
}
