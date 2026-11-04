package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	vertexProject = "demo-project-123"
	vertexBody    = `{"anthropic_version":"vertex-2023-10-16","stream":true,"max_tokens":64000,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
)

func newVertex(t *testing.T, url string, mod ...func(*Options)) *AnthropicVertex {
	t.Helper()
	o := Options{BaseURL: url, APIKey: testKey, VertexProject: vertexProject}
	for _, m := range mod {
		m(&o)
	}
	p, err := NewAnthropicVertex(o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// vertexUpstream is an upstream that also keeps the path it was last asked for.
type vertexUpstream struct {
	*upstream
	path atomic.Value
}

func newVertexUpstream(t *testing.T, sse string) *vertexUpstream {
	t.Helper()
	v := &vertexUpstream{}
	serve := serveSSE(sse)
	v.upstream = newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		v.path.Store(r.URL.EscapedPath())
		serve(w, r)
	})
	return v
}

func (v *vertexUpstream) lastPath() string {
	p, _ := v.path.Load().(string)
	return p
}

func vertexStream(p Provider, model, body string) ([]StreamEvent, error) {
	s, err := p.Stream(context.Background(), Request{Model: model, Body: []byte(body)})
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out []StreamEvent
	for {
		ev, err := s.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, nil
			}
			return out, err
		}
		out = append(out, ev)
	}
}

func TestVertexURLHoldsProjectLocationAndModel(t *testing.T) {
	for _, tc := range []struct {
		name, location, model, want string
	}{
		{"global is the default", "", "claude-opus-5-5", "/v1/projects/demo-project-123/locations/global/publishers/anthropic/models/claude-opus-5-5:streamRawPredict"},
		{"a multi-region", "eu", "claude-sonnet-5-5", "/v1/projects/demo-project-123/locations/eu/publishers/anthropic/models/claude-sonnet-5-5:streamRawPredict"},
		{"a region", "us-east5", "claude-haiku-5-5", "/v1/projects/demo-project-123/locations/us-east5/publishers/anthropic/models/claude-haiku-5-5:streamRawPredict"},
		{"an @date", "global", "claude-haiku-4-5@20251001", "/v1/projects/demo-project-123/locations/global/publishers/anthropic/models/claude-haiku-4-5@20251001:streamRawPredict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newVertexUpstream(t, fixture(t, "testdata/anthropic_tool_call.sse"))
			p := newVertex(t, u.URL, func(o *Options) { o.VertexLocation = tc.location })
			if _, err := vertexStream(p, tc.model, vertexBody); err != nil {
				t.Fatal(err)
			}
			if got := u.lastPath(); got != tc.want {
				t.Errorf("path = %s\nwant   %s", got, tc.want)
			}
		})
	}
}

func TestVertexSendsTheBodyAsItIsWithABearerToken(t *testing.T) {
	u := newUpstream(t, serveSSE(fixture(t, "testdata/anthropic_tool_call.sse")))
	keys := &fakeKeys{keys: []string{"ya29.first-token"}}
	p := newVertex(t, u.URL, func(o *Options) { o.APIKey, o.Keys = "", keys })
	events, err := vertexStream(p, "claude-opus-5-5", vertexBody)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(u.bodies[0]); got != vertexBody {
		t.Errorf("body was changed: %s", got)
	}
	h := u.headers[0]
	if got := h.Get("Authorization"); got != "Bearer ya29.first-token" {
		t.Errorf("Authorization = %q", got)
	}
	for _, name := range []string{"x-api-key", "anthropic-version", "anthropic-beta"} {
		if h.Get(name) != "" {
			t.Errorf("sent %s, which Vertex has no use for", name)
		}
	}
	// The Anthropic decoder reads the stream, usage included.
	done := lastDone(t, events)
	wantInt(t, "input", done.Usage.InputTokens, 12)
	wantInt(t, "cache reads", done.Usage.CacheReadTokens, 4000)
	if p.Family() != FamilyAnthropicVertex {
		t.Errorf("family = %s", p.Family())
	}
}

func TestVertexRefusesWhatItDoesNotCarryBeforeSendingAnything(t *testing.T) {
	withMessages := func(content string) string {
		return `{"anthropic_version":"vertex-2023-10-16","stream":true,"max_tokens":1,"messages":[{"role":"user","content":` + content + `}]}`
	}
	for _, tc := range []struct {
		name, body, feature string
		beta                bool
	}{
		{name: "a beta header", body: vertexBody, beta: true, feature: "anthropic-beta"},
		{name: "a beta field", body: strings.Replace(vertexBody, `"stream":true,`, `"stream":true,"anthropic_beta":["x"],`, 1), feature: "anthropic_beta"},
		{name: "a URL image", body: withMessages(`[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]`), feature: "URL image"},
		{name: "a URL image in a tool result", body: withMessages(`[{"type":"tool_result","tool_use_id":"t","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]`), feature: "URL image"},
		{name: "a file source", body: withMessages(`[{"type":"document","source":{"type":"file","file_id":"f"}}]`), feature: "Files API"},
		{name: "the MCP connector", body: strings.Replace(vertexBody, `"stream":true,`, `"stream":true,"mcp_servers":[{"type":"url","url":"https://example.com","name":"m"}],`, 1), feature: "mcp_servers"},
		{name: "a server tool", body: strings.Replace(vertexBody, `"stream":true,`, `"stream":true,"tools":[{"type":"web_search_20250305","name":"web_search"}],`, 1), feature: "web_search_20250305"},
		{name: "a server tool block", body: withMessages(`[{"type":"server_tool_use","id":"s","name":"web_search","input":{}}]`), feature: "server_tool_use"},
		{name: "a server tool result", body: withMessages(`[{"type":"web_search_tool_result","tool_use_id":"s","content":[]}]`), feature: "web_search_tool_result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(fixture(t, "testdata/anthropic_tool_call.sse")))
			keys := &fakeKeys{keys: []string{"ya29.never-asked"}}
			p := newVertex(t, u.URL, func(o *Options) {
				o.APIKey, o.Keys = "", keys
				if tc.beta {
					o.Headers = map[string]string{"Anthropic-Beta": "context-1m-2025-08-07"}
				}
			})
			_, err := vertexStream(p, "claude-opus-5-5", tc.body)
			e := asError(t, err)
			if e.Kind != KindInvalidRequest || e.Retryable() {
				t.Errorf("kind = %s, retryable %v", e.Kind, e.Retryable())
			}
			if !strings.Contains(e.Message, tc.feature) {
				t.Errorf("error %q doesn't name %q", e.Message, tc.feature)
			}
			if n := u.attempts.Load(); n != 0 {
				t.Errorf("%d requests were sent", n)
			}
			keys.mu.Lock()
			defer keys.mu.Unlock()
			if len(keys.refused) != 0 || len(keys.keys) != 1 {
				t.Errorf("a refused request still used the key helper")
			}
		})
	}
}

func TestVertexPlainClientToolsAndBase64ImagesGoThrough(t *testing.T) {
	body := `{"anthropic_version":"vertex-2023-10-16","stream":true,"max_tokens":1,` +
		`"tools":[{"name":"read","description":"d","input_schema":{"type":"object"}},{"type":"custom","name":"c","input_schema":{"type":"object"}}],` +
		`"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}},` +
		`{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"x"}]}]}]}`
	u := newUpstream(t, serveSSE(fixture(t, "testdata/anthropic_tool_call.sse")))
	if _, err := vertexStream(newVertex(t, u.URL), "claude-opus-5-5", body); err != nil {
		t.Fatal(err)
	}
}

func TestVertexChecksTheRequestItself(t *testing.T) {
	for _, tc := range []struct{ name, model, body, want string }{
		{"no model", "", vertexBody, "Vertex model ID"},
		{"a model that is a path", "claude-opus-5-5/../x", vertexBody, "Vertex model ID"},
		{"a model with a query", "claude-opus-5-5?x=1", vertexBody, "Vertex model ID"},
		{"a model in the body", "claude-opus-5-5", strings.Replace(vertexBody, `"stream"`, `"model":"claude-opus-5-5","stream"`, 1), "refuses it in the body"},
		{"no stream", "claude-opus-5-5", strings.Replace(vertexBody, `"stream":true,`, ``, 1), "stream"},
		{"no API version", "claude-opus-5-5", strings.Replace(vertexBody, `"anthropic_version":"vertex-2023-10-16",`, ``, 1), "anthropic_version"},
		{"another API version", "claude-opus-5-5", strings.Replace(vertexBody, "vertex-2023-10-16", "2026-10-21", 1), "anthropic_version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpstream(t, serveSSE(""))
			_, err := vertexStream(newVertex(t, u.URL), tc.model, tc.body)
			e := asError(t, err)
			if e.Kind != KindInvalidRequest || !strings.Contains(e.Message, tc.want) {
				t.Errorf("error = %v", e)
			}
			if u.attempts.Load() != 0 {
				t.Error("a request was sent")
			}
		})
	}
}

func TestVertexRejectsWhatCantMakeAnAddress(t *testing.T) {
	for _, o := range []Options{
		{APIKey: testKey, VertexProject: ""},
		{APIKey: testKey, VertexProject: "has/slash-0000"},
		{APIKey: testKey, VertexProject: vertexProject, VertexLocation: "us/../x"},
		{APIKey: testKey, VertexProject: vertexProject, VertexLocation: "Global"},
	} {
		if _, err := NewAnthropicVertex(o); err == nil {
			t.Errorf("%+v was accepted", o)
		}
	}
}

func TestVertexHasNoModelListAndAsksForNoKeyToSayso(t *testing.T) {
	u := newUpstream(t, serveSSE(""))
	keys := &fakeKeys{keys: []string{"ya29.unused"}}
	p := newVertex(t, u.URL, func(o *Options) { o.APIKey, o.Keys = "", keys })
	got := List(context.Background(), p)
	if got.Outcome != ProbeOK || got.Listed || u.attempts.Load() != 0 {
		t.Errorf("List = %+v after %d requests", got, u.attempts.Load())
	}
	keys.mu.Lock()
	defer keys.mu.Unlock()
	if len(keys.keys) != 1 || len(keys.refused) != 0 {
		t.Error("List used the key")
	}
}

func TestVertexRefusedTokenIsDroppedAndTheErrorHoldsNoToken(t *testing.T) {
	token := "ya29.secret-access-token-value"
	u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":401,"message":"bad token ` + token + `","status":"UNAUTHENTICATED"}}`))
	})
	keys := &fakeKeys{keys: []string{token}}
	p := newVertex(t, u.URL, func(o *Options) { o.APIKey, o.Keys = "", keys })
	_, err := vertexStream(p, "claude-opus-5-5", vertexBody)
	e := asError(t, err)
	if e.Kind != KindAuth || !e.NewKey || !e.Retryable() {
		t.Errorf("error = %+v", e)
	}
	if strings.Contains(e.Error(), token) {
		t.Errorf("the token is in the error: %v", e)
	}
	if len(keys.refused) != 1 || keys.refused[0] != token {
		t.Errorf("refused = %v", keys.refused)
	}
}

// Google's own error body is {"error":{"code":429,"message":...,"status":"RESOURCE_EXHAUSTED"}},
// as its API documents it. Until a real one is captured (see testdata/vertex), this is the
// shape the classifier is held to.
func TestVertexRateLimitIsRetryableWhateverTheBodySays(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":429,"message":"Quota exceeded for aiplatform.googleapis.com/online_prediction_requests_per_base_model.","status":"RESOURCE_EXHAUSTED"}}`,
		`{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`,
		`not json`,
	} {
		u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(body))
		})
		_, err := vertexStream(newVertex(t, u.URL), "claude-opus-5-5", vertexBody)
		e := asError(t, err)
		if e.Kind != KindRateLimited || !e.Retryable() || e.Status != 429 {
			t.Errorf("%s: error = %+v", body, e)
		}
		if e.RetryAt.IsZero() || time.Until(e.RetryAt) > 10*time.Second {
			t.Errorf("RetryAt = %v", e.RetryAt)
		}
	}
}

func TestVertexReadsUsageAsAnthropicAndTheLedgerCountsItSo(t *testing.T) {
	sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_vrtx_01\",\"model\":\"claude-haiku-4-5@20251001\",\"usage\":{\"input_tokens\":9,\"cache_creation_input_tokens\":200,\"cache_read_input_tokens\":300,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_vrtx_01\",\"name\":\"read\",\"input\":{}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"a\\\"}\"}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":30}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	u := newUpstream(t, serveSSE(sse))
	events, err := vertexStream(newVertex(t, u.URL), "claude-haiku-4-5@20251001", vertexBody)
	if err != nil {
		t.Fatal(err)
	}
	done := lastDone(t, events)
	wantInt(t, "input", done.Usage.InputTokens, 9)
	wantInt(t, "cache writes", done.Usage.CacheWriteTokens, 200)
	wantInt(t, "cache reads", done.Usage.CacheReadTokens, 300)
	wantInt(t, "output", done.Usage.OutputTokens, 30)
	if done.Usage.Provider != FamilyAnthropic {
		t.Errorf("usage is priced as %q, want the first party's", done.Usage.Provider)
	}
	if len(done.ToolCalls) != 1 || done.ToolCalls[0].Name != "read" {
		t.Errorf("calls = %+v", done.ToolCalls)
	}
}
