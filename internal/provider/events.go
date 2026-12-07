package provider

import (
	"bytes"
	"encoding/json"

	"github.com/ergonlabs-io/omni/internal/event"
)

// Family names, matching a backend's api_style.
const (
	FamilyAnthropic = "anthropic"
	FamilyOpenAI    = "openai"
	// FamilyAnthropicVertex is Claude on Google Vertex AI: the Messages API with the
	// model in the URL and no beta features.
	FamilyAnthropicVertex = "anthropic-vertex"
)

// FilledContext reports whether a finished response stopped because the context window
// was full.
func (d *Done) FilledContext() bool { return d.ProviderReason == contextStop }

// MessagesShaped reports whether a family speaks the Anthropic Messages API's
// request and response shapes: the same cache breakpoints, usage fields, effort
// setting and response limit.
func MessagesShaped(family string) bool {
	return family == FamilyAnthropic || family == FamilyAnthropicVertex
}

// The values of StreamEvent.Type. Each has one payload type, JSON-encoded in
// StreamEvent.Data. Both adapters yield the same events, so a consumer never
// branches on the family. Frames neither adapter understands are skipped:
// providers add event types without notice, and a stream has to survive that.
const (
	EventStart          = "start"           // Start, once, first
	EventTextDelta      = "text_delta"      // TextDelta
	EventReasoningDelta = "reasoning_delta" // TextDelta
	EventToolCallStart  = "tool_call_start" // ToolCallStart
	EventToolCallDelta  = "tool_call_delta" // ToolCallDelta
	EventDone           = "done"            // Done, once, last, then io.EOF
)

// Start opens a response.
type Start struct {
	ID    string `json:"id"`
	Model string `json:"model"`
}

// TextDelta is a fragment of visible text or of reasoning.
type TextDelta struct {
	Index int    `json:"index"`
	Text  string `json:"text"`
}

// ToolCallStart announces a tool call the model has begun to write. It is for
// display: nothing may run until Done lists the call.
type ToolCallStart struct {
	Index int    `json:"index"`
	ID    string `json:"id"`
	Name  string `json:"name"`
}

// ToolCallDelta is a fragment of a tool call's arguments, for display. The
// fragments are not JSON until they are all joined.
type ToolCallDelta struct {
	Index    int    `json:"index"`
	Fragment string `json:"fragment"`
}

// ToolCall is a finished call. Arguments is valid JSON. For a freeform tool,
// which takes raw text instead of a JSON object, it is a JSON string.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Freeform  bool            `json:"freeform,omitempty"`
}

// Why a response stopped, the same for both families.
const (
	StopEnd       = "end"
	StopToolUse   = "tool_use"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
	StopPause     = "pause"
	StopOther     = "other"
)

// CutCall is a tool call in a response that hit its output limit. It never runs.
// Whole says its arguments arrived complete, and the response was cut after it.
// Arguments is set only then, and is valid JSON.
type CutCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Whole     bool            `json:"whole,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Done closes a successful response.
//
// ToolCalls is the only place a tool call can be read as ready to run. It
// arrives after the provider has finished the response, so an attempt that
// fails partway has surfaced no call and can be sent again without running
// anything twice. It is non-empty only when StopReason is StopToolUse.
//
// CutCalls is the calls of a response that stopped at StopMaxTokens with calls
// in it, every one of them, in order. None of them runs, and each still needs an
// answer, as Output holds them. A call whose arguments were cut is in Output with
// empty arguments, as what was cut can't be sent back.
//
// Output holds the response's items in the provider's own shape, in order:
// what a later request has to echo back, including thinking signatures and
// encrypted reasoning, which omni can't reconstruct.
type Done struct {
	StopReason     string            `json:"stopReason"`
	ProviderReason string            `json:"providerReason,omitempty"`
	ToolCalls      []ToolCall        `json:"toolCalls,omitempty"`
	CutCalls       []CutCall         `json:"cutCalls,omitempty"`
	Output         []json.RawMessage `json:"output,omitempty"`
	Usage          Usage             `json:"usage"`
}

// Usage is what one model call consumed. A missing field means unknown.
//
// The families count differently, and this is normalised to one meaning:
// InputTokens is the uncached remainder, billed at the full rate, and the
// cache fields are the rest of the prompt. ContextTokens is the whole prompt,
// which is how full the context window is rather than what was billed.
//
// The counting is [ledger.Counter]'s, over the same frames, so a native call and
// a recorded one read the same. Tier, cache lifetime and region are the
// embedded fields a price needs.
type Usage struct {
	event.ModelUsage
	ContextTokens *int64 `json:"contextTokens,omitempty"`
}

func (u Usage) known() bool {
	return u.InputTokens != nil || u.OutputTokens != nil ||
		u.CacheReadTokens != nil || u.CacheWriteTokens != nil
}

// encode renders v as JSON without HTML escaping, so the text in an event is
// the text the provider sent.
func encode(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// newEvent builds one StreamEvent. Payloads are plain structs of strings and
// valid raw JSON, so encoding them can't fail in a way a caller could act on.
func newEvent(typ string, v any) StreamEvent {
	data, err := encode(v)
	if err != nil {
		panic("provider: encode " + typ + ": " + err.Error())
	}
	return StreamEvent{Type: typ, Data: data}
}
