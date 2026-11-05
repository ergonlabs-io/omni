package ledger

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// CacheHistory compares consecutive requests within each session, in exchange order,
// rather than response completion order. Its zero value is ready for use. Track
// does no JSON parsing; attribution runs when the response builds its Row.
//
// A miss requires successful, unflagged usage with an explicit zero CacheRead.
// Anthropic must also report a positive cache creation count: ordinary uncached
// input is not evidence of a lost cache entry. OpenAI includes cached input in
// input_tokens; after Parse separates it, total input must be at least 1024
// tokens, the automatic caching minimum. Missing cache details, shorter inputs,
// positive reads (including partial hits), and failed/incomplete calls are never
// called misses. OpenAI does not report ordinary cache writes, so none is required.
//
// Precedence is first, model_changed, queued, ttl_gap, then the first prefix
// difference (tools_changed for tools, prefix_changed otherwise). Only observed
// causes are emitted: a zero-read report with an unchanged prefix inside its TTL
// can reflect provider eviction/routing, and is left unattributed. The first
// request is informational, not lost savings. An unsuccessful previous request
// cannot establish a cache entry. A provider change is not compared.
//
// Anthropic defaults to 5m; reported positive 1h writes take precedence over 5m
// writes, conservatively using the longest lifetime for mixed caches. A read
// refreshes the lifetime, inferred from the previous request's cache controls
// when no write split was reported. OpenAI in-memory retention is normally 5–10m
// but may last 1h; use that upper bound to avoid blaming an uncertain expiry.
// prompt_cache_retention=24h uses 24h. Explicit write lifetime splits (30m/12h)
// override that default. Equality at the lifetime boundary is not expiration.
// No missing usage count is interpreted as zero.
//
// Offsets are zero-based bytes in a canonical cache prefix, not in the request's
// JSON envelope: compact JSON with sorted object keys, cache_control removed,
// components ordered tools, system, messages, and array elements separated by a
// newline. Generation options and metadata are excluded. Anthropic stops at the
// last explicit cache breakpoint, including nested message content blocks; OpenAI
// uses instructions/system and input/messages. An appended conversation tail
// preserves the old prefix. CacheMissPart names the component at the difference.
// Native logs without request bytes can identify changes from prefix hashes, but
// cannot provide byte offsets; callers may supply a RequestReader to FromLog.
//
// Provider rules: https://platform.claude.com/docs/en/build-with-claude/prompt-caching
// and https://platform.openai.com/docs/guides/prompt-caching (no network needed).
// These explain observable losses, not proof of a provider's internal cache state.
type CacheHistory struct {
	mu   sync.Mutex
	last map[string]*cacheState
}

type cacheState struct {
	call    Call
	mu      sync.Mutex
	row     *Row
	sent    time.Time
	started bool
	ready   chan struct{}
	once    sync.Once
}

type cacheCall struct{ current, previous *cacheState }

// Track registers a request before it is sent. Use the returned Call to build
// its row. All calls, including failed ones, belong in the history.
func (h *CacheHistory) Track(c Call) Call {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		h.last = make(map[string]*cacheState)
	}
	c.cache = nil
	state := &cacheState{call: c, ready: make(chan struct{})}
	c.cache = &cacheCall{current: state, previous: h.last[c.Session]}
	h.last[c.Session] = state
	return c
}

// ResponseStarted lets background row builders await the preceding response's
// parser if it has started. This only orders observability work; no request or
// response forwarding waits for attribution. Calls with no response never block.
func (c Call) ResponseStarted() {
	if c.cache == nil {
		return
	}
	c.cache.current.mu.Lock()
	c.cache.current.started = true
	c.cache.current.mu.Unlock()
}

func (c Call) explainCache(row *Row) {
	if c.cache == nil {
		return
	}
	// Publish usage even for hits: a read refreshes an existing cache entry.
	state := c.cache.current
	c.ResponseStarted()
	defer func() {
		state.mu.Lock()
		copy := *row
		state.row = &copy
		state.sent = c.Sent
		if state.sent.IsZero() {
			state.sent = c.Start
		}
		state.mu.Unlock()
		state.once.Do(func() { close(state.ready) })
	}()
	if !cacheMiss(*row) {
		return
	}
	prev := c.cache.previous
	if prev == nil {
		row.CacheMissCause = "first"
		return
	}
	if prev.call.Provider != c.Provider {
		return
	}
	prev.mu.Lock()
	started := prev.started
	prev.mu.Unlock()
	if started {
		<-prev.ready
	}
	prev.mu.Lock()
	var old Row
	oldSent := prev.sent
	if prev.row != nil {
		old = *prev.row
	}
	prev.mu.Unlock()
	if old.Status < 200 || old.Status >= 300 || len(old.Flags) > 0 {
		return
	}
	// The preceding prefill must have finished before this request was sent.
	sent := c.Sent
	if sent.IsZero() {
		sent = c.Start
	}
	if oldSent.IsZero() {
		oldSent = prev.call.Start
	}
	if prev.call.Start.Add(time.Duration(old.TTFBMs) * time.Millisecond).After(sent) {
		return
	}
	if !cacheEntry(old) {
		return
	}
	if old.Model != "" && row.Model != "" && old.Model != row.Model ||
		old.RequestedModel != "" && row.RequestedModel != "" && old.RequestedModel != row.RequestedModel {
		row.CacheMissCause = "model_changed"
		return
	}
	lifetime := cacheLifetime(old, prev.call.Request)
	if c.Queued > lifetime {
		row.CacheMissCause = "queued"
		return
	}
	if !oldSent.IsZero() && !sent.IsZero() && sent.Sub(oldSent) > lifetime {
		row.CacheMissCause = "ttl_gap"
		return
	}
	before, after := cachePrefix(prev.call.Request, c.Provider), cachePrefix(c.Request, c.Provider)
	if before != nil && after != nil {
		offset, part, changed := prefixDifference(before, after)
		if changed {
			row.CacheMissCause = "prefix_changed"
			if part == "tools" {
				row.CacheMissCause = "tools_changed"
			}
			row.CacheMissOffset, row.CacheMissPart = &offset, part
		}
		return
	}
	// Native logs always retain the frozen prefix's component hashes, even
	// when a body has been pruned. Hashes cannot recover an exact byte offset.
	if c.PrefixHash != "" && prev.call.PrefixHash != "" && c.PrefixHash != prev.call.PrefixHash {
		row.CacheMissCause = "prefix_changed"
		for i, p := range c.PrefixParts {
			if i >= len(prev.call.PrefixParts) || p != prev.call.PrefixParts[i] {
				if strings.HasPrefix(p.Name, "tool ") || i < len(prev.call.PrefixParts) && strings.HasPrefix(prev.call.PrefixParts[i].Name, "tool ") {
					row.CacheMissPart = "tools"
					row.CacheMissCause = "tools_changed"
				} else if p.Name == "system" {
					row.CacheMissPart = "system"
				}
				break
			}
		}
	}
}

func cacheMiss(r Row) bool {
	if r.Status < 200 || r.Status >= 300 || len(r.Flags) > 0 || r.CacheRead == nil || *r.CacheRead != 0 {
		return false
	}
	switch r.Provider {
	case ProviderAnthropic:
		return deref(r.CacheWrite) > 0 || deref(r.CacheWrite5m) > 0 || deref(r.CacheWrite1h) > 0
	case ProviderOpenAI:
		return r.Uncached != nil && *r.Uncached >= 0 && *r.Uncached+deref(r.CacheWrite) >= 1024
	}
	return false
}

func cacheEntry(r Row) bool {
	switch r.Provider {
	case ProviderAnthropic:
		return deref(r.CacheRead) > 0 || deref(r.CacheWrite) > 0 || deref(r.CacheWrite5m) > 0 || deref(r.CacheWrite1h) > 0
	case ProviderOpenAI:
		return r.Uncached != nil && r.CacheRead != nil && *r.Uncached >= 0 && *r.CacheRead >= 0 && *r.Uncached+*r.CacheRead+deref(r.CacheWrite) >= 1024
	}
	return false
}

func cacheLifetime(r Row, request []byte) time.Duration {
	if r.Provider == ProviderAnthropic {
		if deref(r.CacheWrite1h) > 0 {
			return time.Hour
		}
		if deref(r.CacheWrite5m) > 0 {
			return 5 * time.Minute
		}
		// A total without splits uses the documented default, not a requested TTL.
		if deref(r.CacheWrite) > 0 {
			return 5 * time.Minute
		}
		if bytes.Contains(request, []byte(`"1h"`)) {
			var v any
			if json.Unmarshal(request, &v) == nil && hasHourControl(v) {
				return time.Hour
			}
		}
		return 5 * time.Minute
	}
	if deref(r.CacheWrite12h) > 0 {
		return 12 * time.Hour
	}
	if deref(r.CacheWrite30m) > 0 {
		return 30 * time.Minute
	}
	var v struct {
		Retention string `json:"prompt_cache_retention"`
	}
	if json.Unmarshal(request, &v) == nil && v.Retention == "24h" {
		return 24 * time.Hour
	}
	return time.Hour
}

func hasHourControl(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		if control, ok := v["cache_control"].(map[string]any); ok && control["ttl"] == "1h" {
			return true
		}
		for _, value := range v {
			if hasHourControl(value) {
				return true
			}
		}
	case []any:
		for _, value := range v {
			if hasHourControl(value) {
				return true
			}
		}
	}
	return false
}

type prefixPiece struct {
	part string
	data []byte
}

// cachePrefix returns ordered JSON atoms, permitting a growing message array
// (and new breakpoints) without treating its old closing bracket as a change.
func cachePrefix(body []byte, provider string) []prefixPiece {
	var v map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&v) != nil || v == nil || !json.Valid(body) {
		return nil
	}
	var pieces []prefixPiece
	last := -1
	add := func(part string, value any) {
		marked := stripControls(value)
		data, _ := json.Marshal(value)
		pieces = append(pieces, prefixPiece{part, append(data, '\n')})
		if marked {
			last = len(pieces) - 1
		}
	}
	for _, field := range []string{"tools", "system", "instructions", "messages", "input"} {
		value, ok := v[field]
		if !ok {
			continue
		}
		part := field
		switch field {
		case "instructions":
			part = "system"
		case "input":
			part = "messages"
		}
		if values, ok := value.([]any); ok {
			for _, value := range values {
				// Split content blocks so changes after an Anthropic breakpoint are
				// outside the prefix even when they are in the same message.
				if message, ok := value.(map[string]any); ok && (field == "messages" || field == "input") {
					messagePart := part
					if message["role"] == "system" || message["role"] == "developer" {
						messagePart = "system"
					}
					if content, ok := message["content"].([]any); ok {
						marked := stripControls(message)
						delete(message, "content")
						add(messagePart, message)
						for _, block := range content {
							add(messagePart, block)
						}
						if marked {
							last = len(pieces) - 1
						}
						continue
					}
					add(messagePart, message)
					continue
				}
				add(part, value)
			}
		} else {
			add(part, value)
		}
	}
	if provider == ProviderAnthropic {
		if control, ok := v["cache_control"].(map[string]any); ok && control["type"] == "ephemeral" {
			last = len(pieces) - 1
		}
		if last < 0 {
			return nil
		}
		pieces = pieces[:last+1]
	}
	if len(pieces) == 0 {
		return nil
	}
	return pieces
}

func stripControls(v any) bool {
	if v, ok := v.(map[string]any); ok {
		if control, ok := v["cache_control"].(map[string]any); ok && control["type"] == "ephemeral" {
			delete(v, "cache_control")
			return true
		}
	}
	return false
}

func prefixDifference(before, after []prefixPiece) (int, string, bool) {
	var a, b []byte
	for _, piece := range before {
		a = append(a, piece.data...)
	}
	for _, piece := range after {
		b = append(b, piece.data...)
	}
	offset := 0
	for offset < len(a) && offset < len(b) && a[offset] == b[offset] {
		offset++
	}
	if offset == len(a) {
		return 0, "", false
	}
	at := 0
	// Removing a tool exposes the following component at the differing byte;
	// it is still a difference inside the previous tool definitions.
	for _, piece := range before {
		if offset < at+len(piece.data) {
			if piece.part == "tools" {
				return offset, "tools", true
			}
			break
		}
		at += len(piece.data)
	}
	at = 0
	for _, piece := range after {
		if offset < at+len(piece.data) {
			return offset, piece.part, true
		}
		at += len(piece.data)
	}
	at = 0
	for _, piece := range before {
		if offset < at+len(piece.data) {
			return offset, piece.part, true
		}
		at += len(piece.data)
	}
	return offset, "", true
}
