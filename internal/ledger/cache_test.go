package ledger

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func cacheCount(n int64) *int64 { return &n }

func TestCachePrecedenceAndOffsets(t *testing.T) {
	const request = `{"model":"m","tools":[{"name":"a"}],"system":[{"text":"alpha","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"tail"}]}`
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	creation := Response{Model: "m", Tokens: Tokens{CacheRead: cacheCount(0), CacheWrite: cacheCount(2048)}}
	tests := []struct {
		name, body, model string
		gap, queued       time.Duration
		first             bool
		cause, part       string
		offset            *int
	}{
		{name: "first outranks everything", body: strings.ReplaceAll(request, `"m"`, `"n"`), model: "n", gap: time.Hour, queued: time.Hour, first: true, cause: "first"},
		{name: "model outranks queue expiry and prefix", body: strings.ReplaceAll(request, `"a"`, `"b"`), model: "n", gap: time.Hour, queued: time.Hour, cause: "model_changed"},
		{name: "queue outranks expiry and prefix", body: strings.ReplaceAll(request, `"a"`, `"b"`), model: "m", gap: time.Hour, queued: 6 * time.Minute, cause: "queued"},
		{name: "expiry outranks prefix", body: strings.ReplaceAll(request, `"a"`, `"b"`), model: "m", gap: 6 * time.Minute, cause: "ttl_gap"},
		{name: "tools first even if system changes", body: strings.ReplaceAll(strings.ReplaceAll(request, `"a"`, `"b"`), "alpha", "bravo"), model: "m", gap: time.Minute, cause: "tools_changed", part: "tools", offset: func() *int { n := 9; return &n }()},
		{name: "system", body: strings.ReplaceAll(request, "alpha", "bravo"), model: "m", gap: time.Minute, cause: "prefix_changed", part: "system", offset: func() *int { n := 22; return &n }()},
		{name: "equal lifetime", body: request, model: "m", gap: 5 * time.Minute},
		{name: "unchanged unexplained zero", body: request, model: "m", gap: time.Minute},
		{name: "tail is outside breakpoint", body: strings.ReplaceAll(request, "tail", "other"), model: "m", gap: time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var history CacheHistory
			if !tt.first {
				history.Track(Call{Session: "s", Provider: ProviderAnthropic, Start: start, Status: 200, Request: []byte(request)}).Row(creation, nil)
			}
			call := history.Track(Call{Session: "s", Provider: ProviderAnthropic, Start: start.Add(tt.gap), Status: 200, Request: []byte(tt.body), Queued: tt.queued})
			resp := creation
			resp.Model = tt.model
			got := call.Row(resp, nil)
			if got.CacheMissCause != tt.cause || got.CacheMissPart != tt.part || !sameOffset(got.CacheMissOffset, tt.offset) {
				t.Fatalf("cause=%q part=%q offset=%v; want %q %q %v", got.CacheMissCause, got.CacheMissPart, offsetValue(got.CacheMissOffset), tt.cause, tt.part, offsetValue(tt.offset))
			}
		})
	}
}
func offsetValue(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}
func sameOffset(a, b *int) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func TestCacheProviderEvidence(t *testing.T) {
	tests := []struct {
		name, provider, usage string
		want                  bool
	}{
		{"anthropic creation", ProviderAnthropic, `{"cache_read_input_tokens":0,"cache_creation_input_tokens":10}`, true},
		{"anthropic no writes", ProviderAnthropic, `{"input_tokens":2048,"cache_read_input_tokens":0}`, false},
		{"anthropic unknown read", ProviderAnthropic, `{"cache_creation_input_tokens":2048}`, false},
		{"anthropic partial hit", ProviderAnthropic, `{"cache_read_input_tokens":1024,"cache_creation_input_tokens":1024}`, false},
		{"responses automatic", ProviderOpenAI, `{"input_tokens":1024,"input_tokens_details":{"cached_tokens":0}}`, true},
		{"chat automatic", ProviderOpenAI, `{"prompt_tokens":1024,"prompt_tokens_details":{"cached_tokens":0}}`, true},
		{"below minimum", ProviderOpenAI, `{"input_tokens":1023,"input_tokens_details":{"cached_tokens":0}}`, false},
		{"missing details", ProviderOpenAI, `{"input_tokens":2048}`, false},
		{"null details", ProviderOpenAI, `{"input_tokens":2048,"input_tokens_details":{"cached_tokens":null}}`, false},
		{"partial hit", ProviderOpenAI, `{"input_tokens":4096,"input_tokens_details":{"cached_tokens":1024}}`, false},
		{"invalid counts", ProviderOpenAI, `{"input_tokens":10,"input_tokens_details":{"cached_tokens":20}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Call{Provider: tt.provider, Status: 200}.Row(Parse(strings.NewReader(`{"usage":`+tt.usage+`}`), tt.provider, 200), nil)
			if got := cacheMiss(r); got != tt.want {
				t.Fatalf("miss=%v want %v: %+v", got, tt.want, r)
			}
			for _, flag := range []string{FlagMalformed, FlagIncomplete, FlagDroppedFrames, FlagNoUsage, FlagEstimated} {
				r.Flags = []string{flag}
				if cacheMiss(r) {
					t.Fatal("flagged usage is not evidence")
				}
			}
			r.Flags = nil
			r.Status = 500
			if cacheMiss(r) {
				t.Fatal("failed call is not evidence")
			}
		})
	}
}

func TestCacheLifetimes(t *testing.T) {
	tests := []struct {
		name, provider, request string
		tokens                  Tokens
		want                    time.Duration
	}{
		{name: "anthropic default", provider: ProviderAnthropic, tokens: Tokens{CacheWrite: cacheCount(10)}, want: 5 * time.Minute},
		{name: "anthropic explicit short", provider: ProviderAnthropic, tokens: Tokens{CacheWrite5m: cacheCount(10)}, want: 5 * time.Minute},
		{name: "anthropic mixed uses longest", provider: ProviderAnthropic, tokens: Tokens{CacheWrite5m: cacheCount(10), CacheWrite1h: cacheCount(10)}, want: time.Hour},
		{name: "anthropic read refresh", provider: ProviderAnthropic, request: `{"system":[{"cache_control":{"type":"ephemeral","ttl":"1h"}}]}`, tokens: Tokens{CacheRead: cacheCount(10)}, want: time.Hour},
		{name: "openai default upper bound", provider: ProviderOpenAI, want: time.Hour},
		{name: "openai extended", provider: ProviderOpenAI, request: `{"prompt_cache_retention":"24h"}`, want: 24 * time.Hour},
		{name: "reported 30m", provider: ProviderOpenAI, tokens: Tokens{CacheWrite30m: cacheCount(10)}, want: 30 * time.Minute},
		{name: "reported mixed 12h", provider: ProviderOpenAI, tokens: Tokens{CacheWrite30m: cacheCount(10), CacheWrite12h: cacheCount(1)}, want: 12 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cacheLifetime(Row{Provider: tt.provider, Tokens: tt.tokens}, []byte(tt.request)); got != tt.want {
				t.Fatalf("%v want %v", got, tt.want)
			}
		})
	}
}

type cacheFixture struct {
	Provider string             `json:"provider"`
	Calls    []cacheFixtureCall `json:"calls"`
}
type cacheFixtureCall struct {
	Request  json.RawMessage `json:"request"`
	Response json.RawMessage `json:"response"`
	GapMS    int64           `json:"gap_ms"`
	QueueMS  int64           `json:"queue_ms"`
	Cause    string          `json:"cause"`
	Part     string          `json:"part"`
	Offset   *int            `json:"offset"`
}

// The same synthetic sessions go through live row construction and a real
// exchanges index. Deliberately unordered index lines catch map-order comparisons.
func TestCacheSessionFixtures(t *testing.T) {
	files, err := filepath.Glob("testdata/cache/*.json")
	if err != nil || len(files) == 0 {
		t.Fatal(err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var fixture cacheFixture
			if err := json.Unmarshal(data, &fixture); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			var index bytes.Buffer
			var history CacheHistory
			var live []Row
			sent := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			path := "/v1/messages"
			if fixture.Provider == ProviderOpenAI {
				path = "/v1/responses"
			}
			for i, entry := range fixture.Calls {
				seq := i + 1
				sent = sent.Add(time.Duration(entry.GapMS) * time.Millisecond)
				requestFile := string(rune('a'+i)) + ".request.json"
				responseFile := string(rune('a'+i)) + ".response.json"
				if err := os.WriteFile(filepath.Join(dir, requestFile), entry.Request, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, responseFile), entry.Response, 0600); err != nil {
					t.Fatal(err)
				}
				arrival := sent.Add(-time.Duration(entry.QueueMS) * time.Millisecond)
				for _, ev := range []indexEvent{{Seq: seq, Type: "response", Status: 200, BodyFile: responseFile}, {Seq: seq, Type: "capacity", Time: sent, QueueMs: entry.QueueMS}, {Seq: seq, Type: "request", Time: arrival, Method: "POST", URL: path, BodyFile: requestFile}} {
					b, _ := json.Marshal(ev)
					index.Write(b)
					index.WriteByte('\n')
				}
				row := history.Track(Call{Seq: seq, Session: filepath.Base(dir), Provider: fixture.Provider, Status: 200, Start: arrival, Sent: sent, Queued: time.Duration(entry.QueueMS) * time.Millisecond, Request: entry.Request}).Row(Parse(bytes.NewReader(entry.Response), fixture.Provider, 200), nil)
				live = append(live, row)
				if row.CacheMissCause != entry.Cause || row.CacheMissPart != entry.Part || !sameOffset(row.CacheMissOffset, entry.Offset) {
					t.Fatalf("call %d: %q %q %v want %q %q %v", seq, row.CacheMissCause, row.CacheMissPart, offsetValue(row.CacheMissOffset), entry.Cause, entry.Part, offsetValue(entry.Offset))
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "exchanges.jsonl"), index.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			rebuilt, err := FromRecording(dir)
			if err != nil {
				t.Fatal(err)
			}
			a, _ := json.Marshal(live)
			b, _ := json.Marshal(rebuilt)
			if !bytes.Equal(a, b) {
				t.Fatalf("live/rebuilt differ\nlive %s\nrebuilt %s", a, b)
			}
		})
	}
}

func TestNativeCacheRows(t *testing.T) {
	dir := t.TempDir()
	requests := sessionlog.OpenRequests(dir)
	defer requests.Close()
	const body = `{"model":"m","system":[{"text":"alpha","cache_control":{"type":"ephemeral"}}]}`
	var entries []event.Entry
	for i := range 3 {
		request := body
		if i > 0 {
			request = strings.ReplaceAll(body, "alpha", "bravo")
		}
		ref, err := requests.PutRequest("thread", []byte(request))
		if err != nil {
			t.Fatal(err)
		}
		call := event.ModelCall{Model: "m", ProjectionVersion: 1, BodyRef: ref, Status: 200, PrefixHash: "a", PrefixParts: []event.PrefixPart{{Name: "system", Hash: "a"}}}
		if i > 0 {
			call.PrefixHash = "b"
			call.PrefixParts[0].Hash = "b"
		}
		if i == 2 {
			call.QueueMs = 300001
		}
		id := event.ItemID(string(rune('a' + i)))
		at := int64(i)*600000 + 1000
		entries = append(entries, event.Entry{SessionID: "s", EmittedAtMs: at, Item: event.Item{ID: id, Body: call}}, event.Entry{SessionID: "s", EmittedAtMs: at + 100, Item: event.Item{ID: event.UsageItemID(id), Body: event.Usage{Scope: "model_call", Models: []event.ModelUsage{{Provider: ProviderAnthropic, CacheReadTokens: cacheCount(0), CacheWriteTokens: cacheCount(2048)}}}}})
	}
	// Keep the second request inside the TTL; the third waited past it.
	entries[2].EmittedAtMs = 2000
	entries[3].EmittedAtMs = 2100
	if err := requests.Sync(entries[4].Item.Body.(event.ModelCall).BodyRef); err != nil {
		t.Fatal(err)
	}
	for _, withBytes := range []bool{false, true} {
		rows := FromLog(entries)
		if withBytes {
			rows = FromLog(entries, sessionlog.NewRequestReader(dir))
		}
		for i, cause := range []string{"first", "prefix_changed", "queued"} {
			if rows[i].CacheMissCause != cause {
				t.Fatalf("bytes=%v row %d: %+v", withBytes, i, rows[i])
			}
		}
		if withBytes {
			if rows[1].CacheMissOffset == nil || *rows[1].CacheMissOffset != 9 {
				t.Fatalf("offset=%v", offsetValue(rows[1].CacheMissOffset))
			}
		} else if rows[1].CacheMissOffset != nil {
			t.Fatal("hashes cannot supply an offset")
		}
	}
}

func TestCachePrefixBoundaries(t *testing.T) {
	tests := []struct {
		name, provider, before, after, part string
		changed                             bool
		offset                              int
	}{
		{name: "zero offset survives", provider: ProviderAnthropic, before: `{"system":"alpha","cache_control":{"type":"ephemeral"}}`, after: `{"system":[{"text":"alpha","cache_control":{"type":"ephemeral"}}]}`, part: "system", changed: true, offset: 0},
		{name: "utf8 byte offset", provider: ProviderAnthropic, before: `{"system":[{"text":"éa","cache_control":{"type":"ephemeral"}}]}`, after: `{"system":[{"text":"éb","cache_control":{"type":"ephemeral"}}]}`, part: "system", changed: true, offset: 11},
		{name: "nested breakpoint excludes later content", provider: ProviderAnthropic, before: `{"messages":[{"role":"user","content":[{"text":"same","cache_control":{"type":"ephemeral"}},{"text":"old"}]}]}`, after: `{"messages":[{"role":"user","content":[{"text":"same","cache_control":{"type":"ephemeral"}},{"text":"new"}]}]}`},
		{name: "formatting is not a change", provider: ProviderOpenAI, before: `{"tools":[{"name":"a","description":"b"}],"instructions":"same","input":[]}`, after: `{ "input": [], "instructions": "same", "tools": [{ "description": "b", "name": "a" }] }`},
		{name: "append input preserves prefix", provider: ProviderOpenAI, before: `{"instructions":"same","input":[{"role":"user","content":"one"}]}`, after: `{"instructions":"same","input":[{"role":"user","content":"one"},{"role":"assistant","content":"two"}]}`},
		{name: "tool removal", provider: ProviderOpenAI, before: `{"tools":[{"name":"a"}],"instructions":"same"}`, after: `{"instructions":"same"}`, part: "tools", changed: true, offset: 0},
		{name: "system first if tools unchanged", provider: ProviderOpenAI, before: `{"tools":[{"name":"a"}],"instructions":"a","input":["old"]}`, after: `{"tools":[{"name":"a"}],"instructions":"b","input":["new"]}`, part: "system", changed: true, offset: 14},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := cachePrefix([]byte(tt.before), tt.provider), cachePrefix([]byte(tt.after), tt.provider)
			if a == nil || b == nil {
				t.Fatal("expected comparable prefixes")
			}
			offset, part, changed := prefixDifference(a, b)
			if changed != tt.changed || changed && (part != tt.part || offset != tt.offset) {
				t.Fatalf("got %v %s %d want %v %s %d", changed, part, offset, tt.changed, tt.part, tt.offset)
			}
		})
	}
	row := Row{CacheMissCause: "prefix_changed", CacheMissOffset: new(int)}
	data, _ := json.Marshal(row)
	if !bytes.Contains(data, []byte(`"cache_miss_offset":0`)) {
		t.Fatal(string(data))
	}
	data, _ = json.Marshal(Row{})
	if bytes.Contains(data, []byte("cache_miss")) {
		t.Fatal(string(data))
	}
}

func TestCacheHistoryOrdersRequestsAndIsolatesSessions(t *testing.T) {
	var history CacheHistory
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(session, system string, second int) Call {
		return history.Track(Call{Session: session, Provider: ProviderAnthropic, Status: 200, Start: start.Add(time.Duration(second) * time.Second), Request: []byte(`{"system":[{"text":"` + system + `","cache_control":{"type":"ephemeral"}}]}`)})
	}
	a, b := mk("s", "one", 0), mk("s", "two", 1)
	a.ResponseStarted()
	result := make(chan Row, 1)
	go func() {
		result <- b.Row(Response{Tokens: Tokens{CacheRead: cacheCount(0), CacheWrite: cacheCount(2048)}}, nil)
	}()
	first := a.Row(Response{Tokens: Tokens{CacheRead: cacheCount(0), CacheWrite: cacheCount(2048)}}, nil)
	select {
	case row := <-result:
		if row.CacheMissCause != "prefix_changed" {
			t.Fatalf("second=%+v", row)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("out-of-order parser did not finish")
	}
	if first.CacheMissCause != "first" {
		t.Fatalf("first=%+v", first)
	}
	other := mk("other", "two", 2).Row(Response{Tokens: Tokens{CacheRead: cacheCount(0), CacheWrite: cacheCount(2048)}}, nil)
	if other.CacheMissCause != "first" {
		t.Fatalf("other=%+v", other)
	}
	// A missing response cannot leave the row builder waiting forever.
	_ = mk("missing", "one", 0)
	missing := mk("missing", "two", 1).Row(Response{Tokens: Tokens{CacheRead: cacheCount(0), CacheWrite: cacheCount(2048)}}, nil)
	if missing.CacheMissCause != "" {
		t.Fatalf("missing=%+v", missing)
	}
}

func TestOpenAIShortPreviousRequestCannotEstablishCache(t *testing.T) {
	var history CacheHistory
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	history.Track(Call{Session: "s", Provider: ProviderOpenAI, Status: 200, Start: start, Model: "small"}).Row(Response{Tokens: Tokens{Uncached: cacheCount(1000), CacheRead: cacheCount(0)}}, nil)
	row := history.Track(Call{Session: "s", Provider: ProviderOpenAI, Status: 200, Start: start.Add(2 * time.Hour), Queued: 2 * time.Hour, Model: "large"}).Row(Response{Tokens: Tokens{Uncached: cacheCount(2048), CacheRead: cacheCount(0)}}, nil)
	if row.CacheMissCause != "" {
		t.Fatalf("no reusable prefix was established: %+v", row)
	}
}

func TestToolSchemaCacheControlPropertyIsNotStripped(t *testing.T) {
	before := cachePrefix([]byte(`{"tools":[{"name":"a","input_schema":{"properties":{"cache_control":{"type":"string"}}}}]}`), ProviderOpenAI)
	after := cachePrefix([]byte(`{"tools":[{"name":"a","input_schema":{"properties":{"cache_control":{"type":"number"}}}}]}`), ProviderOpenAI)
	_, part, changed := prefixDifference(before, after)
	if !changed || part != "tools" {
		t.Fatalf("schema property change lost: %v %q", changed, part)
	}
}

func TestNativeToolHashChanges(t *testing.T) {
	for _, removed := range []bool{false, true} {
		var history CacheHistory
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		before := []event.PrefixPart{{Name: "tool a", Hash: "a"}, {Name: "system", Hash: "a"}}
		after := []event.PrefixPart{{Name: "tool a", Hash: "b"}, {Name: "system", Hash: "a"}}
		if removed {
			after = after[1:]
		}
		usage := Response{Tokens: Tokens{CacheRead: cacheCount(0), CacheWrite: cacheCount(2048)}}
		history.Track(Call{Session: "s", Provider: ProviderAnthropic, Status: 200, Start: start, PrefixHash: "a", PrefixParts: before}).Row(usage, nil)
		row := history.Track(Call{Session: "s", Provider: ProviderAnthropic, Status: 200, Start: start.Add(time.Second), PrefixHash: "b", PrefixParts: after}).Row(usage, nil)
		if row.CacheMissCause != "tools_changed" || row.CacheMissPart != "tools" || row.CacheMissOffset != nil {
			t.Fatalf("removed=%v: %+v", removed, row)
		}
	}
}
