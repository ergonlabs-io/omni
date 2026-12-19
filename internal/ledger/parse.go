package ledger

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"github.com/ergonlabs-io/omni/internal/event"
	"io"
	"slices"
)

const (
	// maxBodyBytes bounds how much of a non-streamed response is held in memory
	// to read its usage.
	maxBodyBytes = 8 << 20
	// maxFrameBytes bounds one SSE line. It is generous because a final event
	// can repeat the whole response.
	maxFrameBytes = 64 << 20
)

// Response is what a response body says about its model call.
type Response struct {
	Model  string
	Stream bool
	Tokens
	// ServiceTier is the provider's word for the tier that served the call, in
	// the last frame that named one. Speed is Anthropic's separate fast mode
	// setting, and InferenceGeo where it ran.
	ServiceTier  string
	Speed        string
	InferenceGeo string
	// Context is how much of the model's context window the prompt filled, and
	// Reasoning how much of the output was thinking, where the response says.
	// Neither is a billing class, so neither reaches a [Row].
	Context   *int64
	Reasoning *int64
	Flags     []string
}

// tier reduces what the response said to a [Row.Tier].
func (r Response) tier(provider string) string {
	if r.Speed == "fast" {
		return TierFast
	}
	switch r.ServiceTier {
	case "", "auto", "default", "standard", "asap":
		// "asap" is what OpenRouter calls its ordinary service: the price listed for a
		// model is the price of that.
		return ""
	case "priority":
		// OpenAI renamed its priority tier to fast, and still reports the old
		// name. Anthropic's Priority Tier is a separate contract with no list price.
		if provider == ProviderOpenAI {
			return TierFast
		}
	}
	return r.ServiceTier
}

func (r *Response) flag(f string) {
	if !slices.Contains(r.Flags, f) {
		r.Flags = append(r.Flags, f)
	}
}

// Parse reads a response body for its usage. The body's bytes decide how it is
// read, because headers can't be trusted to: Claude Code's streams arrive
// gzipped, and Codex's arrive with no Content-Type. A response that isn't 2xx
// has nothing to read, and is left unread.
//
// Parse reports trouble through flags, never as an error. It is safe to run on
// anything an upstream sends.
func Parse(body io.Reader, provider string, status int) (resp Response) {
	defer func() {
		if recover() != nil {
			resp.flag(FlagMalformed)
		}
		if resp.Tokens == (Tokens{}) {
			resp.flag(FlagNoUsage)
		}
	}()
	if status < 200 || status >= 300 {
		return resp
	}

	br := bufio.NewReader(body)
	if head, _ := br.Peek(2); len(head) == 2 && head[0] == 0x1f && head[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			resp.flag(FlagIncomplete)
			return resp
		}
		defer zr.Close()
		br = bufio.NewReader(zr)
	}

	head, _ := br.Peek(6)
	if isSSE(head) {
		resp.Stream = true
		parseStream(br, provider, &resp)
	} else {
		parseBody(br, provider, &resp)
	}
	return resp
}

// Counter adds up one response's usage a frame at a time. It is the only reader
// of a usage object: [Parse] runs it over recorded bytes and the provider
// adapters run it over the frames they stream, so one response can't count two
// ways. Only a [Row] of a cut stream can differ, and it says so with a flag.
type Counter struct {
	provider string
	resp     Response
	finished bool
}

// NewCounter returns a Counter for one response in a provider's wire format.
func NewCounter(provider string) *Counter {
	return &Counter{provider: provider, resp: Response{Stream: true}}
}

// Frame reads the data of one SSE event.
func (c *Counter) Frame(data []byte) {
	c.finished = c.resp.frame(data, c.provider) || c.finished
}

// Response is what the frames so far add up to, flagged as [Parse] would flag a
// body that ended here.
func (c *Counter) Response() Response {
	resp := c.resp
	resp.Flags = slices.Clone(resp.Flags)
	if !c.finished {
		resp.flag(FlagIncomplete)
	}
	if resp.Tokens == (Tokens{}) {
		resp.flag(FlagNoUsage)
	}
	return resp
}

// ModelUsage is the response as a log item carries it. [Call.UsageRow] reads it
// back, so a row made from the item matches one made from the bytes.
func (r Response) ModelUsage(provider string) event.ModelUsage {
	return event.ModelUsage{
		Provider:            provider,
		Model:               r.Model,
		InputTokens:         r.Uncached,
		OutputTokens:        r.Output,
		CacheReadTokens:     r.CacheRead,
		CacheWriteTokens:    r.CacheWrite,
		ReasoningTokens:     r.Reasoning,
		CacheWrite5mTokens:  r.CacheWrite5m,
		CacheWrite1hTokens:  r.CacheWrite1h,
		CacheWrite30mTokens: r.CacheWrite30m,
		CacheWrite12hTokens: r.CacheWrite12h,
		ServiceTier:         r.ServiceTier,
		Speed:               r.Speed,
		InferenceGeo:        r.InferenceGeo,
		Flags:               r.Flags,
	}
}

func isSSE(head []byte) bool {
	for _, prefix := range []string{"event:", "data:", ":", "id:", "retry:"} {
		if bytes.HasPrefix(head, []byte(prefix)) {
			return true
		}
	}
	return false
}

// parseBody reads a non-streamed response, which is one JSON object.
func parseBody(r io.Reader, provider string, resp *Response) {
	b, err := io.ReadAll(io.LimitReader(r, maxBodyBytes+1))
	if err != nil {
		resp.flag(readFailure(err))
	}
	if len(b) == 0 {
		return
	}
	if len(b) > maxBodyBytes {
		resp.flag(FlagMalformed)
		return
	}
	var f frame
	if err := json.Unmarshal(b, &f); err != nil {
		resp.flag(FlagMalformed)
		return
	}
	f.applyTo(provider, resp)
}

// parseStream reads an SSE stream a line at a time. Only data lines matter,
// and each one holds a whole JSON object: neither API splits one across lines.
func parseStream(r io.Reader, provider string, resp *Response) {
	finished := false
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, maxFrameBytes)
	for sc.Scan() {
		data, ok := bytes.CutPrefix(sc.Bytes(), []byte("data:"))
		if !ok {
			continue
		}
		finished = resp.frame(data, provider) || finished
	}
	if err := sc.Err(); err != nil {
		resp.flag(readFailure(err))
	}
	if !finished {
		resp.flag(FlagIncomplete)
	}
}

// frame folds the data of one SSE event into r, and reports whether it ended the
// response.
func (r *Response) frame(data []byte, provider string) bool {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return false
	}
	if string(data) == "[DONE]" {
		return true
	}
	var f frame
	if err := json.Unmarshal(data, &f); err != nil {
		r.flag(FlagMalformed)
		return false
	}
	f.applyTo(provider, r)
	return f.isFinal()
}

// readFailure names what a failed read means: a body that stops short is
// incomplete, and any other failure means it couldn't be decoded.
func readFailure(err error) string {
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return FlagIncomplete
	}
	return FlagMalformed
}

// frame is the part of a response body or SSE event that matters here. A frame
// that fails to decode is ignored whole, because a mistyped count decodes to a
// zero that looks known. Usage sits in one of three places: at the top level (non-streamed responses,
// Anthropic's message_delta, OpenAI chat chunks), under "message" (Anthropic's
// message_start) or under "response" (OpenAI's response.completed).
type frame struct {
	Type        string     `json:"type"`
	Model       string     `json:"model"`
	ServiceTier wireString `json:"service_tier"`
	Usage       *wireUsage `json:"usage"`
	Message     envelope   `json:"message"`
	Response    envelope   `json:"response"`
}

// envelope is a nested model and usage. Some events have a "message" that is a
// string, such as OpenAI's error event, so anything that isn't an object is
// skipped rather than failing the frame.
type envelope struct {
	Model       string     `json:"model"`
	ServiceTier wireString `json:"service_tier"`
	Usage       *wireUsage `json:"usage"`
}

func (e *envelope) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	type plain envelope
	return json.Unmarshal(b, (*plain)(e))
}

// wireString is a string that decodes to "" from anything else, so that a
// backend's odd label can't cost the frame its token counts.
type wireString string

func (s *wireString) UnmarshalJSON(b []byte) error {
	var v string
	if json.Unmarshal(b, &v) == nil {
		*s = wireString(v)
	}
	return nil
}

// isFinal reports whether this is the last event of a response.
func (f *frame) isFinal() bool {
	switch f.Type {
	case "message_stop", "response.completed", "response.failed", "response.incomplete":
		return true
	}
	return false
}

// applyTo folds what the frame says into resp.
func (f *frame) applyTo(provider string, resp *Response) {
	for _, e := range []envelope{{f.Model, f.ServiceTier, f.Usage}, f.Message, f.Response} {
		if resp.Model == "" {
			resp.Model = e.Model
		}
		// Later frames win: OpenAI's first event says "auto", or the tier that
		// was asked for, and only its last says what served the call.
		resp.noteTier(e.ServiceTier)
		if e.Usage != nil {
			resp.Tokens.merge(e.Usage.tokens(provider))
			resp.noteExtras(e.Usage, provider)
			resp.noteTier(e.Usage.ServiceTier)
			if e.Usage.Speed != "" && resp.Speed != "fast" {
				resp.Speed = string(e.Usage.Speed)
			}
			if e.Usage.InferenceGeo != "" {
				resp.InferenceGeo = string(e.Usage.InferenceGeo)
			}
		}
	}
}

func (r *Response) noteTier(tier wireString) {
	if tier != "" {
		r.ServiceTier = string(tier)
	}
}

// noteExtras keeps the counts that aren't billing classes. OpenAI reports the
// whole prompt, and Anthropic's is the sum of the classes.
func (r *Response) noteExtras(u *wireUsage, provider string) {
	for _, d := range []*outputDetails{u.OutputTokensDetails, u.CompletionTokensDetails} {
		if d != nil {
			r.Reasoning = larger(r.Reasoning, d.Reasoning)
		}
	}
	if provider == ProviderOpenAI {
		r.Context = larger(r.Context, firstKnown(u.InputTokens, u.PromptTokens))
		return
	}
	if r.Uncached != nil {
		total := *r.Uncached + deref(r.CacheWrite) + deref(r.CacheRead)
		r.Context = &total
	}
}

// wireUsage covers both providers' usage objects. Every count is a pointer
// because null and absent both occur in real traffic, and both mean unknown.
type wireUsage struct {
	// Anthropic, and OpenAI's Responses API for the two shared names.
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5m *int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`

	// OpenAI's Chat Completions API uses other names for the same counts.
	PromptTokens     *int64 `json:"prompt_tokens"`
	CompletionTokens *int64 `json:"completion_tokens"`

	InputTokensDetails  *openAIInputDetails `json:"input_tokens_details"`
	PromptTokensDetails *openAIInputDetails `json:"prompt_tokens_details"`

	OutputTokensDetails     *outputDetails `json:"output_tokens_details"`
	CompletionTokensDetails *outputDetails `json:"completion_tokens_details"`

	// Anthropic reports these inside usage, and OpenAI beside it.
	ServiceTier  wireString `json:"service_tier"`
	Speed        wireString `json:"speed"`
	InferenceGeo wireString `json:"inference_geo"`
}

type openAIInputDetails struct {
	CachedTokens     *int64 `json:"cached_tokens"`
	CacheWriteTokens *int64 `json:"cache_write_tokens"`
	CacheWriteDetail *struct {
		TTL30m *int64 `json:"ttl_30m_tokens"`
		TTL12h *int64 `json:"ttl_12h_tokens"`
	} `json:"cache_write_tokens_details"`
}

type outputDetails struct {
	Reasoning *int64 `json:"reasoning_tokens"`
}

// tokens sorts a usage object into billing classes.
func (u *wireUsage) tokens(provider string) Tokens {
	if provider == ProviderOpenAI {
		return u.openAITokens()
	}
	t := Tokens{
		Uncached:   u.InputTokens,
		CacheWrite: u.CacheCreationInputTokens,
		CacheRead:  u.CacheReadInputTokens,
		Output:     u.OutputTokens,
	}
	if c := u.CacheCreation; c != nil {
		t.CacheWrite5m, t.CacheWrite1h = c.Ephemeral5m, c.Ephemeral1h
		if t.CacheWrite == nil && c.Ephemeral5m != nil && c.Ephemeral1h != nil {
			total := *c.Ephemeral5m + *c.Ephemeral1h
			t.CacheWrite = &total
		}
	}
	return t
}

// openAITokens takes cached tokens out of the input count. OpenAI's input
// count includes them, so without the cached count the uncached share is
// unknown, not the whole of it.
func (u *wireUsage) openAITokens() Tokens {
	t := Tokens{Output: firstKnown(u.OutputTokens, u.CompletionTokens)}
	details := u.InputTokensDetails
	if details == nil {
		details = u.PromptTokensDetails
	}
	if details == nil {
		return t
	}
	t.CacheRead, t.CacheWrite = details.CachedTokens, details.CacheWriteTokens
	if d := details.CacheWriteDetail; d != nil {
		t.CacheWrite30m, t.CacheWrite12h = d.TTL30m, d.TTL12h
	}

	input := firstKnown(u.InputTokens, u.PromptTokens)
	if input == nil || t.CacheRead == nil {
		return t
	}
	uncached := *input - *t.CacheRead
	if t.CacheWrite != nil {
		uncached -= *t.CacheWrite
	}
	if uncached >= 0 {
		t.Uncached = &uncached
	}
	return t
}

func firstKnown(a, b *int64) *int64 {
	if a != nil {
		return a
	}
	return b
}

// merge folds another report for the same call into t, keeping the largest
// value per class. One stream can report usage more than once, and Anthropic's
// later reports may repeat, extend or null out the earlier ones, so the largest
// is the most complete.
func (t *Tokens) merge(o Tokens) {
	t.Uncached = larger(t.Uncached, o.Uncached)
	t.CacheWrite = larger(t.CacheWrite, o.CacheWrite)
	t.CacheWrite5m = larger(t.CacheWrite5m, o.CacheWrite5m)
	t.CacheWrite1h = larger(t.CacheWrite1h, o.CacheWrite1h)
	t.CacheWrite30m = larger(t.CacheWrite30m, o.CacheWrite30m)
	t.CacheWrite12h = larger(t.CacheWrite12h, o.CacheWrite12h)
	t.CacheRead = larger(t.CacheRead, o.CacheRead)
	t.Output = larger(t.Output, o.Output)
}

func larger(a, b *int64) *int64 {
	if a == nil || (b != nil && *b > *a) {
		return b
	}
	return a
}
