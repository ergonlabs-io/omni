// Package ledger turns model traffic into usage rows: one row per model call,
// saying what it used and how far to trust that. A wrapped session's rows come
// from its recorded bytes, and a native session's from its log.
//
// Two rules shape the package:
//
//   - A missing field means unknown, never zero. Token counts are pointers,
//     and a row that can't be trusted carries a flag rather than a guess: a
//     wrong receipt is worse than none.
//   - Parsing is observability, so it fails open. [Parse] never returns an
//     error and never panics. The worst a bad response can do is produce a
//     flagged row.
package ledger

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// RowsFile is the name of the per-session usage file, which sits beside the
// recording it was derived from. It holds one [Row] per line, in the order the
// calls finished.
const RowsFile = "usage.jsonl"

// SummaryFile is the name of the recording's own summary: agent, versions,
// timings and token totals. Recordings older than the session log kept it in
// meta.json, which now belongs to the log. It names the recording's format, which
// usage.jsonl's rows are in (see sessionlog.RecordingFormat).
const SummaryFile = sessionlog.RecordingFile

// maxModelScan is how far into a request body the model is looked for.
const maxModelScan = 64 << 10

// The wire formats a model call can use.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
)

// Flags say why a row's numbers can't be taken at face value.
const (
	// FlagDroppedFrames: the recorder fell behind and lost response bytes, so
	// even a row that looks complete may be missing some of what was sent.
	FlagDroppedFrames = "dropped_frames"
	// FlagIncomplete: the response stopped before its final event, because the
	// stream was cut, the session was killed or no response arrived.
	FlagIncomplete = "incomplete"
	// FlagMalformed: part of the response could not be decoded.
	FlagMalformed = "malformed"
	// FlagNoUsage: the response had no token counts at all. Failed calls
	// always have this one, and Status tells them apart.
	FlagNoUsage = "no_usage"
	// FlagEstimated: the row's token count comes from a size, not from a
	// provider, so it is there for comparing, not for billing.
	FlagEstimated = "estimated"
	// FlagUnreadableRequest: the request body could not be read as JSON, so
	// which thread the call belongs to is a guess (it is filed as a side request).
	FlagUnreadableRequest = "unreadable_request"
	// FlagRequestDropped: so many requests were waiting for the recorder's store
	// that this one was never recorded: no body, no index line.
	FlagRequestDropped = "request_dropped"
	// FlagBodyNotDurable: the request's body could not be fsynced, so a power
	// loss may have taken it even though the call is in the log. It is set on
	// the call's item and never on a row, whose numbers it doesn't touch.
	FlagBodyNotDurable = "body_not_durable"
	// FlagResponseNotDurable: the same for the response's file.
	FlagResponseNotDurable = "response_not_durable"
)

// Tokens are a model call's token counts by billing class. The classes don't
// overlap, across providers: Uncached excludes cached tokens even though
// OpenAI's input_tokens includes them.
type Tokens struct {
	Uncached *int64 `json:"uncached,omitempty"`
	// CacheWrite is every token written to the cache. The others split it by
	// lifetime, for providers that say: 5m and 1h on Anthropic, 30m and 12h on
	// OpenAI.
	CacheWrite    *int64 `json:"cache_write,omitempty"`
	CacheWrite5m  *int64 `json:"cache_write_5m,omitempty"`
	CacheWrite1h  *int64 `json:"cache_write_1h,omitempty"`
	CacheWrite30m *int64 `json:"cache_write_30m,omitempty"`
	CacheWrite12h *int64 `json:"cache_write_12h,omitempty"`
	CacheRead     *int64 `json:"cache_read,omitempty"`
	Output        *int64 `json:"output,omitempty"`
}

// Row is one model call.
type Row struct {
	// Source identifies the kind of model work. Empty means a session turn for
	// older rows; other sources need not have a Session or Turn.
	Source string `json:"source,omitempty"`
	Turn   string `json:"turn,omitempty"`
	// Peer is the authenticated asking device's key fingerprint, never model
	// text or an outbound estimate. Empty means local or unattributed work.
	Peer     string    `json:"peer,omitempty"`
	Seq      int       `json:"seq"` // the exchange's number in the recording
	Session  string    `json:"session"`
	Agent    string    `json:"agent"`
	Time     time.Time `json:"time"` // when the request was sent
	Provider string    `json:"provider"`

	// Model is the model that answered, or the requested one if the response
	// didn't say. RequestedModel is what the agent asked for, which can differ
	// on a routed session.
	Model          string `json:"model,omitempty"`
	RequestedModel string `json:"requested_model,omitempty"`

	Status int  `json:"status"` // 0 means no response arrived
	Stream bool `json:"stream"`

	Tokens

	// Tier is the service tier that answered, empty for the standard one. It
	// is the provider's word except that [TierFast] covers both providers.
	Tier string `json:"tier,omitempty"`
	// InferenceGeo is where the call ran, for providers that say.
	InferenceGeo string `json:"inference_geo,omitempty"`

	TTFBMs int64 `json:"ttfb_ms"`
	// LatencyMs runs to the end of the response body. It is unknown for a row
	// rebuilt by [FromRecording], since the recording has no end time.
	LatencyMs *int64 `json:"latency_ms,omitempty"`

	Flags []string `json:"flags,omitempty"`

	// Step is the todo step that was in progress when the call was sent, and is
	// empty if none was. Only a native session's rows say.
	Step string `json:"step,omitempty"`

	// CacheMissCause explains an observed zero-read call; "first" is informational.
	// CacheHistory documents provider evidence, precedence and offset coordinates.
	CacheMissCause  string `json:"cache_miss_cause,omitempty"`
	CacheMissOffset *int   `json:"cache_miss_offset,omitempty"`
	CacheMissPart   string `json:"cache_miss_part,omitempty"`
}

// Call is what's known about a model call apart from its response body.
type Call struct {
	Seq         int
	Session     string
	Agent       string
	Provider    string
	Start       time.Time
	Request     []byte // the request body, for the requested model
	Model       string // the requested model, where there's no body to read it from
	Status      int
	TTFB        time.Duration
	Flags       []string // what is already known to be wrong with the call, from before its response
	Queued      time.Duration
	Sent        time.Time // actual send time; Start remains the recording's original arrival time
	PrefixHash  string
	PrefixParts []event.PrefixPart
	cache       *cacheCall
}

// Row combines a call with its parsed response. latency is nil if unknown.
func (c Call) Row(resp Response, latency *time.Duration) Row {
	row := Row{
		Seq:            c.Seq,
		Session:        c.Session,
		Agent:          c.Agent,
		Time:           c.Start,
		Provider:       c.Provider,
		Model:          resp.Model,
		RequestedModel: cmp.Or(c.Model, RequestedModel(c.Request)),
		Status:         c.Status,
		Stream:         resp.Stream,
		Tokens:         resp.Tokens,
		Tier:           resp.tier(c.Provider),
		InferenceGeo:   resp.InferenceGeo,
		TTFBMs:         c.TTFB.Milliseconds(),
		Flags:          slices.Concat(resp.Flags, c.Flags),
	}
	if row.Model == "" {
		row.Model = row.RequestedModel
	}
	if latency != nil {
		ms := latency.Milliseconds()
		row.LatencyMs = &ms
	}
	c.explainCache(&row)
	return row
}

// UsageRow is the row for a call whose usage reached the log as an item, as a
// native session's does. It goes through Row, so a tier means what it means for a
// recorded call, and the same call costs the same either way.
func (c Call) UsageRow(u event.ModelUsage, latency *time.Duration) Row {
	resp := Response{
		Model:  u.Model,
		Stream: true,
		Tokens: Tokens{
			Uncached:      u.InputTokens,
			CacheWrite:    u.CacheWriteTokens,
			CacheWrite5m:  u.CacheWrite5mTokens,
			CacheWrite1h:  u.CacheWrite1hTokens,
			CacheWrite30m: u.CacheWrite30mTokens,
			CacheWrite12h: u.CacheWrite12hTokens,
			CacheRead:     u.CacheReadTokens,
			Output:        u.OutputTokens,
		},
		ServiceTier:  u.ServiceTier,
		Speed:        u.Speed,
		InferenceGeo: u.InferenceGeo,
		Flags:        slices.Clone(u.Flags),
	}
	if resp.Tokens == (Tokens{}) {
		resp.flag(FlagNoUsage)
	}
	return c.Row(resp, latency)
}

// RequestedModel reads the top-level model out of a request body, or "" if it
// has no readable one. Agents send the key near the start, and their bodies are
// too large to walk for one field, so only the first maxModelScan bytes are read.
func RequestedModel(body []byte) string {
	dec := json.NewDecoder(bytes.NewReader(body[:min(len(body), maxModelScan)]))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return ""
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return ""
		}
		if key == "model" {
			value, _ := dec.Token()
			model, _ := value.(string)
			return model
		}
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return ""
		}
	}
	return ""
}

// ProviderFor returns the wire format of a request, or "" if it isn't a model
// call. The path decides, not the response, because a routed session keeps the
// agent's format whichever backend answers. An agent's base URL can add a
// prefix to the path, so only the end of it is compared.
func ProviderFor(method, url string) string {
	if method != "POST" {
		return ""
	}
	path, _, _ := strings.Cut(url, "?")
	switch {
	case strings.HasSuffix(path, "/messages"):
		return ProviderAnthropic
	case strings.HasSuffix(path, "/responses"),
		strings.HasSuffix(path, "/responses/compact"),
		strings.HasSuffix(path, "/chat/completions"):
		return ProviderOpenAI
	}
	return ""
}
