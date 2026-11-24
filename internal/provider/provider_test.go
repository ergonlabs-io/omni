package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "sk-test-do-not-leak-0123456789"

const (
	anthropicBody = `{"model":"claude-opus-5-5","stream":true,"max_tokens":64000,"messages":[]}`
	openaiBody    = `{"model":"gpt-6.1-sol","stream":true,"input":[]}`
)

// family is one adapter under test, so a behaviour both must share is one
// table entry rather than two copies of a test.
type family struct {
	name    string
	make    func(Options) (Provider, error)
	body    string
	fixture string
}

var families = []family{
	{
		name:    FamilyAnthropic,
		make:    func(o Options) (Provider, error) { return NewAnthropic(o) },
		body:    anthropicBody,
		fixture: "testdata/anthropic_tool_call.sse",
	},
	{
		name:    FamilyOpenAI,
		make:    func(o Options) (Provider, error) { return NewOpenAI(o) },
		body:    openaiBody,
		fixture: "testdata/openai_tool_call.sse",
	},
}

// upstream is a fake model API. It records what it was sent and how often.
type upstream struct {
	*httptest.Server
	mu       sync.Mutex
	bodies   [][]byte
	headers  []http.Header
	attempts atomic.Int32
}

func newUpstream(t *testing.T, handler http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.attempts.Add(1)
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.bodies = append(u.bodies, body)
		u.headers = append(u.headers, r.Header.Clone())
		u.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

// serveSSE sends text one frame at a time, flushing each.
func serveSSE(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", "req_header")
		for _, fr := range strings.SplitAfter(text, "\n\n") {
			io.WriteString(w, fr)
			w.(http.Flusher).Flush()
		}
	}
}

func fixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newProvider(t *testing.T, f family, url string, mod ...func(*Options)) Provider {
	t.Helper()
	o := Options{BaseURL: url, APIKey: testKey}
	for _, m := range mod {
		m(&o)
	}
	p, err := f.make(o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// drain reads a stream to its end.
func drain(t *testing.T, s Stream) ([]StreamEvent, error) {
	t.Helper()
	var out []StreamEvent
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, ev)
	}
}

func run(t *testing.T, p Provider, body string) ([]StreamEvent, error) {
	t.Helper()
	s, err := p.Stream(context.Background(), Request{Body: []byte(body)})
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return drain(t, s)
}

func payload[T any](t *testing.T, ev StreamEvent) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(ev.Data, &v); err != nil {
		t.Fatalf("decode %s: %v", ev.Type, err)
	}
	return v
}

func lastDone(t *testing.T, events []StreamEvent) Done {
	t.Helper()
	if len(events) == 0 || events[len(events)-1].Type != EventDone {
		t.Fatalf("stream did not end in %s: %v", EventDone, types(events))
	}
	return payload[Done](t, events[len(events)-1])
}

func types(events []StreamEvent) []string {
	out := make([]string, len(events))
	for i, ev := range events {
		out[i] = ev.Type
	}
	return out
}

func join[T any](t *testing.T, events []StreamEvent, typ string, get func(T) string) string {
	t.Helper()
	var b strings.Builder
	for _, ev := range events {
		if ev.Type == typ {
			b.WriteString(get(payload[T](t, ev)))
		}
	}
	return b.String()
}

func deltaText(d TextDelta) string         { return d.Text }
func deltaFragment(d ToolCallDelta) string { return d.Fragment }
func wantInt(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Errorf("%s is unknown, want %d", name, want)
	} else if *got != want {
		t.Errorf("%s = %d, want %d", name, *got, want)
	}
}

func asError(t *testing.T, err error) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error is %T (%v), want *Error", err, err)
	}
	return e
}

func TestStreamsToolCalls(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, f.fixture)))
			events, err := run(t, newProvider(t, f, u.URL), f.body)
			if err != nil {
				t.Fatal(err)
			}
			if events[0].Type != EventStart {
				t.Errorf("first event is %s", events[0].Type)
			}
			if got := join(t, events, EventTextDelta, deltaText); got != "Reading <main.go>" {
				t.Errorf("text = %q", got)
			}
			if got := join(t, events, EventReasoningDelta, deltaText); !strings.Contains(got, "file.") {
				t.Errorf("reasoning = %q", got)
			}
			if got := join(t, events, EventToolCallDelta, deltaFragment); !strings.HasPrefix(got, `{"path":"main.go"}`) {
				t.Errorf("tool call fragments = %q", got)
			}
			starts := 0
			for _, ev := range events {
				if ev.Type == EventToolCallStart {
					starts++
				}
			}
			if starts != 2 {
				t.Errorf("%d tool call starts, want 2", starts)
			}

			done := lastDone(t, events)
			if done.StopReason != StopToolUse {
				t.Errorf("stop = %q", done.StopReason)
			}
			if len(done.ToolCalls) != 2 {
				t.Fatalf("tool calls = %+v", done.ToolCalls)
			}
			c := done.ToolCalls[0]
			if c.Name != "read" || string(c.Arguments) != `{"path":"main.go"}` {
				t.Errorf("first call = %+v", c)
			}
			if done.Usage.Provider != f.name || done.Usage.Model == "" {
				t.Errorf("usage names %q %q", done.Usage.Provider, done.Usage.Model)
			}
		})
	}
}

func TestToolCallsArriveOnlyInDone(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, f.fixture)))
			events, err := run(t, newProvider(t, f, u.URL), f.body)
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range events[:len(events)-1] {
				if ev.Type == EventDone || bytes.Contains(ev.Data, []byte(`"arguments"`)) {
					t.Errorf("a finished call surfaced before the end: %s %s", ev.Type, ev.Data)
				}
			}
		})
	}
}

// A frame reaches the caller while the provider is still generating. Buffering
// here would freeze every client until the whole response had been written.
func TestFramesArriveWithoutBuffering(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			frames := strings.SplitAfter(fixture(t, f.fixture), "\n\n")
			release := make(chan struct{})
			u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, frames[0])
				w.(http.Flusher).Flush()
				<-release
			})
			defer close(release)

			s, err := newProvider(t, f, u.URL).Stream(context.Background(), Request{Body: []byte(f.body)})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			got := make(chan StreamEvent, 1)
			go func() {
				ev, _ := s.Next()
				got <- ev
			}()
			select {
			case ev := <-got:
				if ev.Type != EventStart {
					t.Errorf("got %s", ev.Type)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the first frame was held back")
			}
		})
	}
}

// The body is the output of the projection, and its hash is what cache
// analysis trusts, so odd spacing, key order and escapes all have to survive.
func TestBodyIsSentByteForByte(t *testing.T) {
	bodies := map[string]string{
		FamilyAnthropic: "{ \"zeta\" : 1.50,\n\t\"model\":\"claude-opus-5-5\" ,\"stream\":true,\"a\":\"\\u00e9<&>\", " +
			"\"system\":[{\"type\":\"text\",\"text\":\"frozen\",\"cache_control\":{\"type\":\"ephemeral\",\"ttl\":\"1h\"}}]," +
			"\"big\":12345678901234567890 }\n",
		FamilyOpenAI: "{ \"zeta\" : 1.50,\n\t\"model\":\"gpt-6.1-sol\" ,\"stream\":true,\"a\":\"\\u00e9<&>\", " +
			"\"prompt_cache_key\":\"thread-1\",\"prompt_cache_options\":{\"mode\":\"explicit\",\"ttl\":\"12h\"}," +
			"\"input\":[{\"role\":\"developer\",\"content\":[{\"type\":\"input_text\",\"text\":\"frozen\"," +
			"\"prompt_cache_breakpoint\":{\"mode\":\"explicit\"}}]}],\"big\":12345678901234567890 }\n",
	}
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, f.fixture)))
			if _, err := run(t, newProvider(t, f, u.URL), bodies[f.name]); err != nil {
				t.Fatal(err)
			}
			if got := string(u.bodies[0]); got != bodies[f.name] {
				t.Errorf("body changed in transit\n got %q\nwant %q", got, bodies[f.name])
			}
		})
	}
}

// Cache-key tests: a conversation that grows at the tail must reach the
// provider with its prefix and every cache marker in the same bytes, turn
// after turn, and the cache counters must come back out as usage.
func TestCacheKeysSurvivePerBackend(t *testing.T) {
	cases := []struct {
		family  family
		prefix  string
		markers []string
		turns   []string
		reads   int64
		writes  int64
		input   int64
		context int64
	}{
		{
			family: families[0],
			prefix: `{"model":"claude-opus-5-5","stream":true,"tools":[{"name":"read","cache_control":{"type":"ephemeral"}}],` +
				`"system":[{"type":"text","text":"frozen","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[`,
			markers: []string{`"cache_control":{"type":"ephemeral"}`, `"cache_control":{"type":"ephemeral","ttl":"1h"}`},
			turns: []string{
				`{"role":"user","content":[{"type":"text","text":"one","cache_control":{"type":"ephemeral"}}]}]}`,
				`{"role":"user","content":[{"type":"text","text":"one"}]},{"role":"assistant","content":"two"},` +
					`{"role":"user","content":[{"type":"text","text":"three","cache_control":{"type":"ephemeral"}}]}]}`,
			},
			reads: 4000, writes: 300, input: 12, context: 4312,
		},
		{
			family: families[1],
			prefix: `{"model":"gpt-6.1-sol","stream":true,"prompt_cache_key":"thread-1","prompt_cache_options":{"mode":"explicit","ttl":"30m"},` +
				`"input":[{"role":"developer","content":[{"type":"input_text","text":"frozen","prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}}]},`,
			markers: []string{
				`"prompt_cache_key":"thread-1"`,
				`"prompt_cache_options":{"mode":"explicit","ttl":"30m"}`,
				`"prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}`,
			},
			turns: []string{
				`{"role":"user","content":[{"type":"input_text","text":"one","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`,
				`{"role":"user","content":[{"type":"input_text","text":"one"}]},{"role":"assistant","content":"two"},` +
					`{"role":"user","content":[{"type":"input_text","text":"three","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`,
			},
			reads: 4000, writes: 7000, input: 1000, context: 12000,
		},
	}
	for _, c := range cases {
		t.Run(c.family.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, c.family.fixture)))
			p := newProvider(t, c.family, u.URL)
			for _, tail := range c.turns {
				events, err := run(t, p, c.prefix+tail)
				if err != nil {
					t.Fatal(err)
				}
				usage := lastDone(t, events).Usage
				wantInt(t, "cache read", usage.CacheReadTokens, c.reads)
				wantInt(t, "cache write", usage.CacheWriteTokens, c.writes)
				wantInt(t, "input", usage.InputTokens, c.input)
				wantInt(t, "context", usage.ContextTokens, c.context)
			}
			for i, tail := range c.turns {
				sent := string(u.bodies[i])
				if sent != c.prefix+tail {
					t.Errorf("turn %d changed in transit", i)
				}
				if !strings.HasPrefix(sent, c.prefix) {
					t.Errorf("turn %d lost the stable prefix", i)
				}
				for _, m := range c.markers {
					if !strings.Contains(sent, m) {
						t.Errorf("turn %d lost %s", i, m)
					}
				}
			}
		})
	}
}

func TestRefusesBodiesThatWouldMisbehave(t *testing.T) {
	cases := []struct {
		name, model, body string
	}{
		{"not json", "", `{"model":`},
		{"stream off", "", `{"model":"m","stream":false}`},
		{"stream missing", "", `{"model":"m"}`},
		{"model disagrees", "other", `{"model":"m","stream":true}`},
	}
	for _, f := range families {
		for _, c := range cases {
			t.Run(f.name+"/"+c.name, func(t *testing.T) {
				u := newUpstream(t, serveSSE(""))
				_, err := newProvider(t, f, u.URL).Stream(context.Background(), Request{Model: c.model, Body: []byte(c.body)})
				if asError(t, err).Kind != KindInvalidRequest {
					t.Errorf("error = %v", err)
				}
				if n := u.attempts.Load(); n != 0 {
					t.Errorf("%d requests reached the provider", n)
				}
			})
		}
	}
}

func TestHTTPErrorsAreTypedAndNeverRetried(t *testing.T) {
	cases := []struct {
		family    string
		status    int
		body      string
		kind      Kind
		retryable bool
	}{
		{FamilyAnthropic, 400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`, KindInvalidRequest, false},
		{FamilyAnthropic, 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 9 tokens"}}`, KindContextOverflow, false},
		{FamilyAnthropic, 401, `{"type":"error","error":{"type":"authentication_error","message":"no"}}`, KindAuth, false},
		{FamilyAnthropic, 402, `{"type":"error","error":{"type":"billing_error","message":"no"}}`, KindQuota, false},
		{FamilyAnthropic, 429, `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, KindRateLimited, true},
		{FamilyAnthropic, 500, `{"type":"error","error":{"type":"api_error","message":"oops"}}`, KindServer, true},
		{FamilyAnthropic, 529, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`, KindOverloaded, true},
		{FamilyAnthropic, 503, `<html>gateway</html>`, KindOverloaded, true},
		{FamilyOpenAI, 400, `{"error":{"message":"too long","type":"invalid_request_error","code":"context_length_exceeded"}}`, KindContextOverflow, false},
		{FamilyOpenAI, 400, `{"error":{"message":"bad","type":"invalid_request_error","code":null}}`, KindInvalidRequest, false},
		{FamilyOpenAI, 401, `{"error":{"message":"no","type":"invalid_request_error","code":"invalid_api_key"}}`, KindAuth, false},
		{FamilyOpenAI, 429, `{"error":{"message":"out","type":"insufficient_quota","code":"insufficient_quota"}}`, KindQuota, false},
		{FamilyOpenAI, 429, `{"error":{"message":"slow","type":"requests","code":"rate_limit_exceeded"}}`, KindRateLimited, true},
		{FamilyOpenAI, 500, `{"error":{"message":"oops","type":"server_error","code":"server_error"}}`, KindServer, true},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%s/%d/%s", c.family, c.status, c.kind), func(t *testing.T) {
			f := families[0]
			if c.family == FamilyOpenAI {
				f = families[1]
			}
			u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "7")
				w.Header().Set("x-request-id", "req_7")
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			})
			before := time.Now()
			_, err := newProvider(t, f, u.URL).Stream(context.Background(), Request{Body: []byte(f.body)})
			e := asError(t, err)
			if e.Kind != c.kind || e.Retryable() != c.retryable || e.Status != c.status {
				t.Errorf("error = %+v, want kind %s", e, c.kind)
			}
			if e.RequestID != "req_7" {
				t.Errorf("request id = %q", e.RequestID)
			}
			if d := e.RetryAt.Sub(before); d < 6*time.Second || d > 30*time.Second {
				t.Errorf("retry at %s from now", d)
			}
			if n := u.attempts.Load(); n != 1 {
				t.Errorf("%d attempts, want 1", n)
			}
		})
	}
}

// Each stream dies a different way. Every one must fail typed, in one attempt,
// with no tool call in a Done event.
func TestStreamFailures(t *testing.T) {
	const aStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n"
	const aToolOpen = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"bash\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"cmd\\\":\\\"rm\"}}\n\n"
	const aToolStop = "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	aEnd := func(reason string) string {
		return "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + reason + "\"},\"usage\":{\"output_tokens\":9}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	const aText = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"

	const oStart = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"gpt-6.1-sol\"}}\n\n"
	const oToolAdded = "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"bash\"}}\n\n"
	const oToolPartial = "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"bash\",\"status\":\"incomplete\",\"arguments\":\"{\\\"cmd\\\":\\\"rm\"}}\n\n"
	const oToolWhole = "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"bash\",\"arguments\":\"{}\"}}\n\n"
	const oUsage = `"usage":{"input_tokens":50,"output_tokens":9}`

	cases := []struct {
		name   string
		family family
		sse    string
		kind   Kind
		code   string
		usage  bool
	}{
		{"cut after start", families[0], aStart, KindStreamTruncated, "", true},
		{"cut mid tool call", families[0], aStart + aToolOpen, KindStreamTruncated, "", true},
		{"cut before message_stop", families[0], aStart + aText + "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n", KindStreamTruncated, "", true},
		{"message_stop with no reason", families[0], aStart + aText + "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", KindStreamTruncated, "", true},
		{"block never stopped", families[0], aStart + aToolOpen + aEnd("tool_use"), KindTruncatedToolCall, "", true},
		{"block never stopped, arguments parse", families[0], aStart + "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"bash\",\"input\":{}}}\n\n" + aEnd("tool_use"), KindTruncatedToolCall, "", true},
		{"invalid arguments", families[0], aStart + aToolOpen + aToolStop + aEnd("tool_use"), KindTruncatedToolCall, "", true},
		{"overloaded mid stream", families[0], aStart + aText + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n", KindOverloaded, "overloaded_error", true},
		{"unknown stream error", families[0], aStart + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"brand_new\",\"message\":\"?\"}}\n\n", KindUnknown, "brand_new", true},
		{"empty response", families[0], aStart + aEnd("end_turn"), KindEmptyResponse, "end_turn", true},
		{"tool_use with no call", families[0], aStart + aText + aEnd("tool_use"), KindProtocol, "tool_use", true},
		{"malformed frame", families[0], aStart + "event: message_delta\ndata: {nope\n\n", KindProtocol, "", true},
		{"delta with no block", families[0], aStart + "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":3,\"delta\":{\"type\":\"text_delta\",\"text\":\"x\"}}\n\n", KindProtocol, "", true},

		{"cut after created", families[1], oStart, KindStreamTruncated, "", false},
		{"cut mid call", families[1], oStart + oToolAdded, KindStreamTruncated, "", false},
		{"failed", families[1], oStart + "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"boom\"}," + oUsage + "}}\n\n", KindServer, "server_error", true},
		{"failed for size", families[1], oStart + "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"big\"}}}\n\n", KindContextOverflow, "context_length_exceeded", false},
		{"flat error frame", families[1], oStart + "event: error\ndata: {\"type\":\"error\",\"code\":\"rate_limit_exceeded\",\"message\":\"slow\",\"param\":null}\n\n", KindRateLimited, "rate_limit_exceeded", false},
		{"nested error frame", families[1], oStart + "event: error\ndata: {\"type\":\"error\",\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"busy\"}}\n\n", KindOverloaded, "server_is_overloaded", false},
		{"invalid arguments, completed", families[1], oStart + oToolAdded + oToolPartial + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{" + oUsage + "}}\n\n", KindTruncatedToolCall, "", true},
		{"call never finished", families[1], oStart + oToolAdded + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{" + oUsage + "}}\n\n", KindTruncatedToolCall, "", true},
		{"empty response", families[1], oStart + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{" + oUsage + "}}\n\n", KindEmptyResponse, "completed", true},
		{"call with no id", families[1], oStart + "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"name\":\"bash\",\"arguments\":\"{}\"}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n", KindProtocol, "", false},
		{"malformed frame", families[1], oStart + "event: response.completed\ndata: {nope\n\n", KindProtocol, "", false},
	}
	for _, c := range cases {
		t.Run(c.family.name+"/"+c.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(c.sse))
			s, err := newProvider(t, c.family, u.URL).Stream(context.Background(), Request{Body: []byte(c.family.body)})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			events, err := drain(t, s)
			if err == nil {
				t.Fatalf("stream succeeded: %v", types(events))
			}
			e := asError(t, err)
			if e.Kind != c.kind || e.Code != c.code {
				t.Errorf("error = %v, want kind %s code %q", e, c.kind, c.code)
			}
			if (e.Usage != nil) != c.usage {
				t.Errorf("usage on the error = %+v, want present=%v", e.Usage, c.usage)
			}
			if e.RequestID != "req_header" {
				t.Errorf("request id = %q", e.RequestID)
			}
			for _, ev := range events {
				if ev.Type == EventDone {
					t.Errorf("a failed stream produced Done: %s", ev.Data)
				}
			}
			if _, again := s.Next(); !errors.Is(again, err) {
				t.Errorf("second Next = %v, want the same error", again)
			}
			if n := u.attempts.Load(); n != 1 {
				t.Errorf("%d attempts, want 1", n)
			}
		})
	}
}

func TestStopReasons(t *testing.T) {
	aStream := func(block, reason string) string {
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"usage\":{\"input_tokens\":1}}}\n\n" + block +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + reason + "\"},\"usage\":{\"output_tokens\":2}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	const aText = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	const aCut = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"bash\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\"}}\n\n"
	const aWhole = "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"t\",\"name\":\"bash\",\"input\":{}}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	oText := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"x\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"hi\"}\n\n"
	oIncomplete := func(reason string) string {
		return "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"" + reason + "\"}}}\n\n"
	}

	cases := []struct {
		name   string
		family family
		sse    string
		stop   string
	}{
		{"end_turn", families[0], aStream(aText, "end_turn"), StopEnd},
		{"stop_sequence", families[0], aStream(aText, "stop_sequence"), StopEnd},
		{"max_tokens", families[0], aStream(aText, "max_tokens"), StopMaxTokens},
		{"pause_turn", families[0], aStream(aText, "pause_turn"), StopPause},
		{"refusal", families[0], aStream(aText, "refusal"), StopRefusal},
		{"refusal cuts a call", families[0], aStream(aCut, "refusal"), StopRefusal},
		{"refusal with a whole call", families[0], aStream(aWhole, "refusal"), StopRefusal},
		{"pause with a whole call", families[0], aStream(aWhole, "pause_turn"), StopPause},
		{"unknown", families[0], aStream(aText, "brand_new"), StopOther},
		{"completed", families[1], oText + "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n", StopEnd},
		{"max_output_tokens", families[1], oText + oIncomplete("max_output_tokens"), StopMaxTokens},
		{"content_filter", families[1], oText + oIncomplete("content_filter"), StopRefusal},
		{"refused", families[1], "event: response.refusal.delta\ndata: {\"type\":\"response.refusal.delta\",\"output_index\":0,\"delta\":\"no\"}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n\n", StopRefusal},
	}
	for _, c := range cases {
		t.Run(c.family.name+"/"+c.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(c.sse))
			events, err := run(t, newProvider(t, c.family, u.URL), c.family.body)
			if err != nil {
				t.Fatal(err)
			}
			done := lastDone(t, events)
			if done.StopReason != c.stop {
				t.Errorf("stop = %q, want %q", done.StopReason, c.stop)
			}
			if len(done.ToolCalls) != 0 {
				t.Errorf("tool calls on a %s stop: %+v", c.stop, done.ToolCalls)
			}
		})
	}
}

func TestIdleTimeout(t *testing.T) {
	for _, f := range families {
		idle := func(o *Options) { o.IdleTimeout = 50 * time.Millisecond }
		t.Run(f.name+"/before headers", func(t *testing.T) {
			stop := make(chan struct{})
			defer close(stop)
			u := newUpstream(t, func(http.ResponseWriter, *http.Request) { <-stop })
			_, err := newProvider(t, f, u.URL, idle).Stream(context.Background(), Request{Body: []byte(f.body)})
			if e := asError(t, err); e.Kind != KindIdleTimeout || !e.Retryable() {
				t.Errorf("error = %v", e)
			}
		})
		t.Run(f.name+"/mid stream", func(t *testing.T) {
			stop := make(chan struct{})
			defer close(stop)
			first := strings.SplitAfter(fixture(t, f.fixture), "\n\n")[0]
			u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, first)
				w.(http.Flusher).Flush()
				<-stop
			})
			s, err := newProvider(t, f, u.URL, idle).Stream(context.Background(), Request{Body: []byte(f.body)})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			_, err = drain(t, s)
			if e := asError(t, err); e.Kind != KindIdleTimeout {
				t.Errorf("error = %v", e)
			}
		})
	}
}

// atSomeScale runs a check of the idle timer, whose pauses are in proportion to
// idle, at growing timeouts. A busy machine can stall any one pause past the timer
// and only passes at a larger scale. A timer that really fires on life fires at all
// of them.
func atSomeScale(t *testing.T, check func(idle time.Duration) error) {
	t.Helper()
	var err error
	for idle := 30 * time.Millisecond; idle < 5*time.Second; idle *= 5 {
		err = check(idle)
		var e *Error
		if !errors.As(err, &e) || e.Kind != KindIdleTimeout {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Keep-alives mean the connection is alive, so they must hold the timeout off
// even though they produce no event.
func TestPingsCountAsLife(t *testing.T) {
	f := families[0]
	atSomeScale(t, func(idle time.Duration) error {
		u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for i := 0; i < 10; i++ {
				io.WriteString(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
				w.(http.Flusher).Flush()
				time.Sleep(idle / 5) // sleep: pings spaced inside the idle timeout under test
			}
			io.WriteString(w, fixture(t, f.fixture))
		})
		p := newProvider(t, f, u.URL, func(o *Options) { o.IdleTimeout = idle })
		events, err := run(t, p, f.body)
		if err != nil {
			return err
		}
		lastDone(t, events)
		return nil
	})
}

// A consumer that stops to do slow work between events isn't the provider
// going silent.
func TestSlowConsumerIsNotIdle(t *testing.T) {
	const idle = 200 * time.Millisecond
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, f.fixture)))
			p := newProvider(t, f, u.URL, func(o *Options) { o.IdleTimeout = idle })
			s, err := p.Stream(context.Background(), Request{Body: []byte(f.body)})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			for range 3 {
				time.Sleep(idle * 3 / 2) // sleep: the consumer idles past the timeout under test
				if _, err := s.Next(); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// One frame can take longer than the timeout to arrive. Bytes are life even
// before they add up to an event.
func TestSlowFrameIsNotIdle(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			text := fixture(t, f.fixture)
			first := strings.SplitAfter(text, "\n\n")[0]
			atSomeScale(t, func(idle time.Duration) error {
				u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					step := len(first) / 8
					for i := 0; i < len(first); i += step {
						io.WriteString(w, first[i:min(i+step, len(first))])
						w.(http.Flusher).Flush()
						time.Sleep(idle / 4) // sleep: chunks spaced inside the idle timeout under test
					}
					io.WriteString(w, strings.TrimPrefix(text, first))
				})
				p := newProvider(t, f, u.URL, func(o *Options) { o.IdleTimeout = idle })
				events, err := run(t, p, f.body)
				if err != nil {
					return err
				}
				lastDone(t, events)
				return nil
			})
		})
	}
}

func TestCancelAndClose(t *testing.T) {
	for _, f := range families {
		start := func(t *testing.T, ctx context.Context) (Stream, func()) {
			stop := make(chan struct{})
			first := strings.SplitAfter(fixture(t, f.fixture), "\n\n")[0]
			u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, first)
				w.(http.Flusher).Flush()
				select {
				case <-stop:
				case <-time.After(5 * time.Second):
				}
			})
			s, err := newProvider(t, f, u.URL).Stream(ctx, Request{Body: []byte(f.body)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Next(); err != nil {
				t.Fatal(err)
			}
			return s, func() { close(stop) }
		}
		t.Run(f.name+"/context", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			s, stop := start(t, ctx)
			defer stop()
			defer s.Close()
			time.AfterFunc(10*time.Millisecond, cancel)
			_, err := s.Next()
			if e := asError(t, err); e.Kind != KindCanceled || e.Retryable() {
				t.Errorf("error = %v", e)
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%v does not wrap context.Canceled", err)
			}
		})
		t.Run(f.name+"/close from another goroutine", func(t *testing.T) {
			s, stop := start(t, context.Background())
			defer stop()
			time.AfterFunc(10*time.Millisecond, func() { s.Close() })
			_, err := s.Next()
			if e := asError(t, err); e.Kind != KindCanceled {
				t.Errorf("error = %v", e)
			}
			if err := s.Close(); err != nil {
				t.Errorf("second Close: %v", err)
			}
		})
	}
}

func TestProtocolMismatches(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			for _, ct := range []string{"application/json", "text/html; charset=utf-8"} {
				u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", ct)
					io.WriteString(w, `{"id":"msg"}`)
				})
				_, err := newProvider(t, f, u.URL).Stream(context.Background(), Request{Body: []byte(f.body)})
				if e := asError(t, err); e.Kind != KindProtocol {
					t.Errorf("%s: error = %v", ct, e)
				}
			}
		})
	}
}

// A redirect could point anywhere, and net/http would carry x-api-key there.
func TestRedirectsAreNotFollowed(t *testing.T) {
	for _, f := range families {
		t.Run(f.name, func(t *testing.T) {
			other := newUpstream(t, serveSSE(fixture(t, f.fixture)))
			u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
			})
			for name, mod := range map[string]func(*Options){
				"default client": func(*Options) {},
				"own client":     func(o *Options) { o.HTTPClient = &http.Client{} },
			} {
				_, err := newProvider(t, f, u.URL, mod).Stream(context.Background(), Request{Body: []byte(f.body)})
				if e := asError(t, err); e.Status != http.StatusTemporaryRedirect {
					t.Errorf("%s: error = %v", name, e)
				}
			}
			if n := other.attempts.Load(); n != 0 {
				t.Errorf("the redirect target got %d requests", n)
			}
		})
	}
}

// An error's code comes off the wire like its message does, so a provider that
// puts the rejected key there gets the same treatment.
func TestCredentialIsNeverInAnErrorCode(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		fmt.Fprintf(w, `{"error":{"type":"invalid_key:%s","message":"bad key"}}`, r.Header.Get("x-api-key"))
	})
	f := families[0]
	_, err := newProvider(t, f, u.URL).Stream(context.Background(), Request{Body: []byte(f.body)})
	if err == nil || strings.Contains(fmt.Sprintf("%v %+v", err, err), testKey) {
		t.Errorf("error = %v", err)
	}
}

func TestCredentialIsNeverInAnError(t *testing.T) {
	echo := "Incorrect API key provided: " + testKey
	wire := map[string][2]string{
		FamilyAnthropic: {
			`{"type":"error","error":{"type":"authentication_error","message":"` + echo + `"}}`,
			"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"authentication_error\",\"message\":\"" + echo + "\"}}\n\n",
		},
		FamilyOpenAI: {
			`{"error":{"message":"` + echo + `","code":"invalid_api_key"}}`,
			"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"invalid_api_key\",\"message\":\"" + echo + "\"}}}\n\n",
		},
	}
	for _, f := range families {
		t.Run(f.name+"/status", func(t *testing.T) {
			u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(401)
				io.WriteString(w, wire[f.name][0])
			})
			_, err := newProvider(t, f, u.URL).Stream(context.Background(), Request{Body: []byte(f.body)})
			if strings.Contains(fmt.Sprintf("%v %+v", err, err), testKey) {
				t.Errorf("credential in error: %v", err)
			}
			if !strings.Contains(err.Error(), "[redacted]") {
				t.Errorf("error = %v", err)
			}
		})
		t.Run(f.name+"/stream", func(t *testing.T) {
			u := newUpstream(t, serveSSE(wire[f.name][1]))
			_, err := run(t, newProvider(t, f, u.URL), f.body)
			if err == nil || strings.Contains(fmt.Sprintf("%v %+v", err, err), testKey) {
				t.Errorf("error = %v", err)
			}
		})
	}
}

func TestRequestShape(t *testing.T) {
	t.Run("anthropic api key", func(t *testing.T) {
		u := newUpstream(t, serveSSE(fixture(t, families[0].fixture)))
		if _, err := run(t, newProvider(t, families[0], u.URL), anthropicBody); err != nil {
			t.Fatal(err)
		}
		h := u.headers[0]
		if h.Get("x-api-key") != testKey || h.Get("Authorization") != "" {
			t.Errorf("auth headers = %v", h)
		}
		if h.Get("anthropic-version") == "" || h.Get("Accept") != "text/event-stream" {
			t.Errorf("headers = %v", h)
		}
	})
	t.Run("anthropic oauth", func(t *testing.T) {
		u := newUpstream(t, serveSSE(fixture(t, families[0].fixture)))
		p := newProvider(t, families[0], u.URL, func(o *Options) {
			o.APIKey, o.BearerToken = "", "oauth-token"
			o.Headers = map[string]string{"anthropic-beta": "some-feature"}
		})
		if _, err := run(t, p, anthropicBody); err != nil {
			t.Fatal(err)
		}
		h := u.headers[0]
		if h.Get("Authorization") != "Bearer oauth-token" || h.Get("x-api-key") != "" {
			t.Errorf("auth headers = %v", h)
		}
		if got := strings.Join(h.Values("anthropic-beta"), ","); got != "some-feature,"+anthropicOAuth {
			t.Errorf("anthropic-beta = %q", got)
		}
	})
	t.Run("openai", func(t *testing.T) {
		u := newUpstream(t, serveSSE(fixture(t, families[1].fixture)))
		p := newProvider(t, families[1], u.URL, func(o *Options) {
			o.Headers = map[string]string{"X-Title": "omni", "Authorization": "Bearer other"}
		})
		if _, err := run(t, p, openaiBody); err != nil {
			t.Fatal(err)
		}
		h := u.headers[0]
		if h.Get("Authorization") != "Bearer "+testKey || h.Get("X-Title") != "omni" {
			t.Errorf("headers = %v", h)
		}
	})
	t.Run("paths", func(t *testing.T) {
		var paths sync.Map
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths.Store(r.URL.Path, true)
			w.WriteHeader(404)
		}))
		defer srv.Close()
		for _, f := range families {
			newProvider(t, f, srv.URL+"/prefix/").Stream(context.Background(), Request{Body: []byte(f.body)})
		}
		for _, want := range []string{"/prefix/v1/messages", "/prefix/v1/responses"} {
			if _, ok := paths.Load(want); !ok {
				t.Errorf("no request to %s", want)
			}
		}
	})
}

func TestOptionsRefuseUnsafeDestinations(t *testing.T) {
	for _, f := range families {
		cases := []struct {
			name string
			o    Options
			ok   bool
		}{
			{"key over https", Options{BaseURL: "https://example.com", APIKey: "k"}, true},
			{"default host, key", Options{APIKey: "k"}, true},
			{"loopback, no key", Options{BaseURL: "http://127.0.0.1:11434"}, true},
			{"localhost, no key", Options{BaseURL: "http://localhost:11434"}, true},
			{"default host, no key", Options{}, false},
			{"remote, no key", Options{BaseURL: "https://example.com"}, false},
			{"key over http", Options{BaseURL: "http://example.com", APIKey: "k"}, false},
			{"not a url", Options{BaseURL: "::", APIKey: "k"}, false},
		}
		for _, c := range cases {
			t.Run(f.name+"/"+c.name, func(t *testing.T) {
				_, err := f.make(c.o)
				if (err == nil) != c.ok {
					t.Errorf("error = %v, want ok=%v", err, c.ok)
				}
			})
		}
	}
}

func TestRetryAtParsesDates(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	h := http.Header{}
	h.Set("Retry-After", now.Add(time.Minute).Format(http.TimeFormat))
	if got := retryAt(h, now); !got.Equal(now.Add(time.Minute)) {
		t.Errorf("date form = %v", got)
	}
	h.Set("Retry-After", "soon")
	if got := retryAt(h, now); !got.IsZero() {
		t.Errorf("garbage = %v", got)
	}
}

func TestOversizedFrameFailsTheStream(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		line := "data: " + strings.Repeat("x", 1<<20) + "\n"
		for range maxFrame>>20 + 1 {
			fmt.Fprint(w, line)
		}
		fmt.Fprint(w, "\n")
	})
	_, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindProtocol {
		t.Fatalf("got %v", err)
	}
}

// panicking stands in for a decoder bug a backend's bytes could reach.
type panicking struct{}

func (panicking) decode(frame) ([]StreamEvent, bool, error) { panic("bad frame") }
func (panicking) count(frame)                               {}
func (panicking) usage() *Usage                             { return nil }

func TestPanicDecodingIsAStreamError(t *testing.T) {
	u := newUpstream(t, serveSSE("data: {}\n\n"))
	p := newProvider(t, families[0], u.URL).(*Anthropic)
	p.c.newDecoder = func() decoder { return panicking{} }
	s, err := p.Stream(context.Background(), Request{Body: []byte(anthropicBody)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 2 { // and it stays failed
		_, err = s.Next()
		var e *Error
		if !errors.As(err, &e) || e.Kind != KindProtocol || !strings.Contains(e.Message, "bad frame") {
			t.Fatalf("got %v", err)
		}
	}
}

func TestNullContentBlockIsAStreamError(t *testing.T) {
	sse := "data: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"x\",\"usage\":{\"input_tokens\":1}}}\n\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":null}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
	u := newUpstream(t, serveSSE(sse))
	_, err := run(t, newProvider(t, families[0], u.URL), anthropicBody)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindProtocol {
		t.Fatalf("got %v", err)
	}
}

// A response that runs out of output tokens with a call in it is an answer, not a
// failure: sending it again would run out again. None of its calls runs, each is
// named in CutCalls, and Output holds each one with arguments that can go back.
func TestCutAtOutputLimit(t *testing.T) {
	const aStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"claude-opus-5-5\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n"
	aTool := func(index int, id, partial string) string {
		return fmt.Sprintf("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":%d,\"content_block\":{\"type\":\"tool_use\",\"id\":%q,\"name\":\"bash\",\"input\":{}}}\n\n", index, id) +
			fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":%d,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":%q}}\n\n", index, partial)
	}
	aStop := func(index int) string {
		return fmt.Sprintf("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":%d}\n\n", index)
	}
	aEnd := func(reason string) string {
		return "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + reason + "\"},\"usage\":{\"output_tokens\":9}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	const oStart = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r\",\"model\":\"gpt-6.1-sol\"}}\n\n"
	const oToolAdded = "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"bash\"}}\n\n"
	const oToolPartial = "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"bash\",\"status\":\"incomplete\",\"arguments\":\"{\\\"cmd\\\":\\\"rm\"}}\n\n"
	const oToolWhole = "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"bash\",\"arguments\":\"{}\"}}\n\n"
	const oIncomplete = "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"input_tokens\":50,\"output_tokens\":9}}}\n\n"

	cases := []struct {
		name   string
		family family
		sse    string
		reason string
		cut    []CutCall
		output []string // each item as it goes back
	}{
		{"anthropic, arguments cut", families[0], aStart + aTool(0, "t", `{"cmd":"rm`) + aStop(0) + aEnd("max_tokens"), "max_tokens",
			[]CutCall{{ID: "t", Name: "bash"}},
			[]string{`{"id":"t","input":{},"name":"bash","type":"tool_use"}`}},
		{"anthropic, block never stopped", families[0], aStart + aTool(0, "t", `{"cmd":"rm`) + aEnd("max_tokens"), "max_tokens",
			[]CutCall{{ID: "t", Name: "bash"}},
			[]string{`{"id":"t","input":{},"name":"bash","type":"tool_use"}`}},
		{"anthropic, whole call then a cut one", families[0], aStart + aTool(0, "a", `{"cmd":"ls"}`) + aStop(0) + aTool(1, "b", `{"cmd":"rm`) + aStop(1) + aEnd("max_tokens"), "max_tokens",
			[]CutCall{{ID: "a", Name: "bash", Whole: true, Arguments: json.RawMessage(`{"cmd":"ls"}`)}, {ID: "b", Name: "bash"}},
			[]string{`{"id":"a","input":{"cmd":"ls"},"name":"bash","type":"tool_use"}`, `{"id":"b","input":{},"name":"bash","type":"tool_use"}`}},
		{"anthropic, the call parses", families[0], aStart + aTool(0, "t", `{}`) + aStop(0) + aEnd("max_tokens"), "max_tokens",
			[]CutCall{{ID: "t", Name: "bash", Whole: true, Arguments: json.RawMessage(`{}`)}},
			[]string{`{"id":"t","input":{},"name":"bash","type":"tool_use"}`}},
		{"openai, arguments cut", families[1], oStart + oToolAdded + oToolPartial + oIncomplete, "max_output_tokens",
			[]CutCall{{ID: "c", Name: "bash"}},
			[]string{`{"arguments":"{}","call_id":"c","id":"fc_1","name":"bash","status":"incomplete","type":"function_call"}`}},
		{"openai, call never finished", families[1], oStart + oToolAdded + oIncomplete, "max_output_tokens",
			[]CutCall{{ID: "c", Name: "bash"}},
			[]string{`{"arguments":"{}","call_id":"c","name":"bash","type":"function_call"}`}},
		{"openai, the call is whole", families[1], oStart + oToolAdded + oToolWhole + oIncomplete, "max_output_tokens",
			[]CutCall{{ID: "c", Name: "bash", Whole: true, Arguments: json.RawMessage(`{}`)}},
			[]string{`{"type":"function_call","call_id":"c","name":"bash","arguments":"{}"}`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(c.sse))
			s, err := newProvider(t, c.family, u.URL).Stream(context.Background(), Request{Body: []byte(c.family.body)})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			events, err := drain(t, s)
			if err != nil {
				t.Fatalf("stream failed: %v", err)
			}
			var done Done
			for _, ev := range events {
				if ev.Type == EventDone {
					if err := json.Unmarshal(ev.Data, &done); err != nil {
						t.Fatal(err)
					}
				}
			}
			if done.StopReason != StopMaxTokens || done.ProviderReason != c.reason {
				t.Errorf("stop = %q (%q), want max_tokens (%q)", done.StopReason, done.ProviderReason, c.reason)
			}
			if len(done.ToolCalls) != 0 {
				t.Errorf("runnable calls in a cut response: %+v", done.ToolCalls)
			}
			if !reflect.DeepEqual(done.CutCalls, c.cut) {
				t.Errorf("cut calls = %+v, want %+v", done.CutCalls, c.cut)
			}
			var output []string
			for _, item := range done.Output {
				output = append(output, string(item))
			}
			if !reflect.DeepEqual(output, c.output) {
				t.Errorf("output =\n%s\nwant\n%s", strings.Join(output, "\n"), strings.Join(c.output, "\n"))
			}
			if done.Usage.OutputTokens == nil {
				t.Error("no usage on the cut response")
			}
			if n := u.attempts.Load(); n != 1 {
				t.Errorf("%d attempts, want 1", n)
			}
		})
	}
}
