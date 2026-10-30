package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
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
	c.classify = openaiKind
	c.newDecoder = func() decoder {
		return &openaiDecoder{turn: turn{family: FamilyOpenAI}, open: map[int]string{}}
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
	ID          string     `json:"id"`
	Model       string     `json:"model"`
	ServiceTier wireString `json:"service_tier"`
	Incomplete  struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *wireError `json:"error"`
	Usage *struct {
		InputTokens  *int64 `json:"input_tokens"`
		OutputTokens *int64 `json:"output_tokens"`
		InputDetails struct {
			Cached      *int64 `json:"cached_tokens"`
			CacheWrite  *int64 `json:"cache_write_tokens"`
			WriteDetail *struct {
				TTL30m *int64 `json:"ttl_30m_tokens"`
				TTL12h *int64 `json:"ttl_12h_tokens"`
			} `json:"cache_write_tokens_details"`
		} `json:"input_tokens_details"`
		OutputDetails struct {
			Reasoning *int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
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

type indexedItem struct {
	index int
	raw   json.RawMessage
}

type openaiDecoder struct {
	turn
	open    map[int]string // calls announced and not yet finished
	items   []indexedItem
	refused bool
}

func (d *openaiDecoder) usage() *Usage { return d.reportedUsage() }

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
		d.turn.usage.Provider = d.family
		d.turn.usage.Model = m.Response.Model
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
		d.open[m.Index] = m.Item.CallID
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
		d.items = append(d.items, indexedItem{m.Index, m.Raw})
		delete(d.open, m.Index)
		d.addItemCall(item)
		return nil, false, nil

	case "response.completed", "response.incomplete":
		var m struct {
			Response openaiResponse `json:"response"`
		}
		if err := decodeFrame(d.family, f, &m); err != nil {
			return nil, false, err
		}
		d.mergeUsage(m.Response)
		for _, id := range d.open {
			d.fail(KindTruncatedToolCall, "tool call "+id+" never finished")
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
		d.mergeUsage(m.Response)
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

// mergeUsage normalises OpenAI's counts. Its input_tokens is the whole prompt,
// with cache reads and writes inside it, so without the cached count the uncached
// share is unknown, not all of it.
func (d *openaiDecoder) mergeUsage(r openaiResponse) {
	if r.Usage == nil {
		return
	}
	t := &d.turn.usage
	t.Provider = d.family
	if r.Model != "" {
		t.Model = r.Model
	}
	t.OutputTokens = r.Usage.OutputTokens
	t.ReasoningTokens = r.Usage.OutputDetails.Reasoning
	t.CacheReadTokens = r.Usage.InputDetails.Cached
	t.CacheWriteTokens = r.Usage.InputDetails.CacheWrite
	t.ContextTokens = r.Usage.InputTokens
	t.ServiceTier = cmp.Or(string(r.ServiceTier), t.ServiceTier)
	if d := r.Usage.InputDetails.WriteDetail; d != nil {
		t.CacheWrite30mTokens, t.CacheWrite12hTokens = d.TTL30m, d.TTL12h
	}
	t.InputTokens = nil
	if r.Usage.InputTokens != nil && t.CacheReadTokens != nil {
		rest := *r.Usage.InputTokens - *t.CacheReadTokens
		if t.CacheWriteTokens != nil {
			rest -= *t.CacheWriteTokens
		}
		if rest >= 0 {
			t.InputTokens = &rest
		}
	}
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
