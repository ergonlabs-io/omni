package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

const (
	loopBody = `{"model":"claude-fable-5","stream":true,"metadata":{"user_id":"u"},"messages":[{"role":"user","content":"try again"}]}`
	loopSSE  = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-fable-5\",\"usage\":{\"input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":100}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	codexBody = `{"model":"gpt-5.1-codex","stream":true,"prompt_cache_key":"k","input":[{"role":"user","content":"again"}]}`
	codexSSE  = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"gpt-5.1-codex\",\"usage\":{\"input_tokens\":1000,\"input_tokens_details\":{\"cached_tokens\":0},\"output_tokens\":100}}}\n\n"
)

// counted serves a replay backend, counting what reaches it.
func counted(t *testing.T, b *replaybackend.Backend) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		b.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func breakerProxy(t *testing.T, upstream *httptest.Server, b *breaker.Breaker, rec *record.Recorder) *Server {
	t.Helper()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Upstream: u, Recorder: rec, ExtraMiddleware: []RawMiddleware{BreakerMiddleware(b)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Shutdown(t.Context()) })
	return s
}

// loopingAgent sends the same request until it is refused, as an agent stuck on one
// step does, and returns how many went through and the refusal.
func loopingAgent(t *testing.T, base, path, body string, most int) (int, *http.Response, []byte) {
	t.Helper()
	for i := range most {
		resp, err := http.Post(base+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return i, resp, data
		}
	}
	return most, nil, nil
}

func TestALoopingAgentIsStoppedBeforeTheModel(t *testing.T) {
	backend := replaybackend.New(replaybackend.Exchange{Method: "POST", URL: "/v1/messages", Request: []byte(loopBody),
		Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(loopSSE)})
	up, reached := counted(t, backend)
	var tripped []breaker.Trip
	b := breaker.New(breaker.Config{Session: "ses-loop", Kind: breaker.KindWrapped, OnTrip: func(tr breaker.Trip) { tripped = append(tripped, tr) }})
	rec, err := record.New(filepath.Join(t.TempDir(), "sessions"), "claude", "omni-test")
	if err != nil {
		t.Fatal(err)
	}
	s := breakerProxy(t, up, b, rec)

	ok, resp, data := loopingAgent(t, s.URL(), "/v1/messages", loopBody, 50)
	if ok != breaker.LoopRepeats-1 || resp == nil {
		t.Fatalf("%d went through before a refusal", ok)
	}
	if got := reached.Load(); got != int64(breaker.LoopRepeats-1) {
		t.Errorf("the model got %d requests", got)
	}
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get(OmniErrorHeader) != "circuit-breaker" || resp.Header.Get("X-Should-Retry") != "false" {
		t.Errorf("status %d, headers %v", resp.StatusCode, resp.Header)
	}
	var shape struct {
		Type  string `json:"type"`
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(data, &shape); err != nil || shape.Type != "error" || shape.Error.Type != "invalid_request_error" ||
		!strings.Contains(shape.Error.Message, "omni breaker clear ses-loop") {
		t.Errorf("not Anthropic's error shape: %s", data)
	}
	if len(tripped) != 1 || tripped[0].Cap != breaker.CapLoop {
		t.Errorf("trips %+v", tripped)
	}
	// What it spent was metered as it passed: four calls of 1000 in and 100 out.
	if got := b.Spent(); got.Tokens != 4*1100 || got.Unpriced != 0 {
		t.Errorf("spent %+v", got)
	}
	// The refusal is in the recording, as the agent saw it.
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	rows, err := ledger.FromRecording(rec.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != breaker.LoopRepeats || rows[len(rows)-1].Status != http.StatusBadRequest {
		t.Errorf("rows %+v", rows)
	}
}

func TestATokenCapRefusesCodexInItsOwnShape(t *testing.T) {
	n := 0
	backend := replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		n++
		// Each request differs, so only the cap can stop it.
		return replaybackend.Exchange{Response: []byte(codexSSE)}
	})
	up, reached := counted(t, backend)
	b := breaker.New(breaker.Config{Session: "ses-codex", Kind: breaker.KindWrapped, Limits: breaker.Limits{SessionTokens: 2500}})
	s := breakerProxy(t, up, b, nil)
	var resp *http.Response
	var data []byte
	for i := range 10 {
		body := strings.Replace(codexBody, "again", "step "+string(rune('a'+i)), 1)
		r, err := http.Post(s.URL()+"/responses", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		data, _ = io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			resp = r
			break
		}
	}
	if resp == nil || reached.Load() != 3 {
		t.Fatalf("model reached %d times", reached.Load())
	}
	var shape struct {
		Error struct{ Message, Type, Code string }
	}
	if err := json.Unmarshal(data, &shape); err != nil || shape.Error.Code != "omni_circuit_breaker" || !strings.Contains(shape.Error.Message, "session_max_tokens") {
		t.Errorf("not OpenAI's error shape: %s", data)
	}
	if trip := b.Tripped(); trip == nil || *trip.Value != 3300 || trip.Limit != 2500 {
		t.Errorf("trip %+v", trip)
	}
}

func TestOtherRequestsPassATrippedBreaker(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"data":[]}`) }))
	defer up.Close()
	now := time.Now()
	b := breaker.New(breaker.Config{Session: "s", Limits: breaker.Limits{SessionMinutes: 1}, Now: func() time.Time { return now }})
	now = now.Add(time.Hour)
	s := breakerProxy(t, up, b, nil)
	if trip, _ := b.Check(); trip == nil {
		t.Fatal("no trip")
	}
	resp, err := http.Get(s.URL() + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}
}
