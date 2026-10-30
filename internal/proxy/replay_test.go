package proxy

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// TestRecordedSessionReplaysByteForByte closes the loop on recording: traffic
// captured through the proxy, served back by the replay backend through the
// proxy again, must reach the client unchanged. The live upstream is gone by
// then, so nothing here can be answered by anything but the recording.
func TestRecordedSessionReplaysByteForByte(t *testing.T) {
	const (
		messages  = "event: message_start\ndata: {\"type\":\"message_start\"}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
		responses = "event: response.created\ndata: {\"type\":\"response.created\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"
		models    = `{"models":[]}`
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages":
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			io.WriteString(w, messages)
		case "/responses":
			// Codex's backend sends its stream with no Content-Type at all.
			w.Header()["Content-Type"] = nil
			io.WriteString(w, responses)
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, models)
		}
	}))

	rec, err := record.New(filepath.Join(t.TempDir(), "sessions"), "claude", "omni-test/0.0.0")
	if err != nil {
		t.Fatalf("record.New: %v", err)
	}

	calls := []struct {
		method, path, body string
		want               string
		wantType           string
	}{
		{"POST", "/v1/messages?beta=true", `{"model":"m","stream":true}`, messages, "text/event-stream; charset=utf-8"},
		{"POST", "/responses", `{"model":"m","stream":true,"input":[]}`, responses, ""},
		{"GET", "/models?client_version=1", "", models, "application/json"},
	}
	run := func(base string) {
		t.Helper()
		for _, c := range calls {
			req, err := http.NewRequest(c.method, base+c.path, strings.NewReader(c.body))
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", c.method, c.path, err)
			}
			got, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatalf("reading response: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Errorf("%s: status = %d, want 200", c.path, resp.StatusCode)
			}
			if !bytes.Equal(got, []byte(c.want)) {
				t.Errorf("%s: body not byte-identical:\n got: %q\nwant: %q", c.path, got, c.want)
			}
			if ct := resp.Header.Get("Content-Type"); ct != c.wantType {
				t.Errorf("%s: Content-Type = %q, want %q", c.path, ct, c.wantType)
			}
		}
	}

	run(startProxy(t, upstream, rec).URL())
	if err := rec.Close(); err != nil {
		t.Fatalf("rec.Close: %v", err)
	}
	upstream.Close()

	backend, err := replaybackend.Load(rec.Dir())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	replay := httptest.NewServer(backend)
	defer replay.Close()

	run(startProxy(t, replay, nil).URL())
	if m := backend.Misses(); len(m) != 0 {
		t.Errorf("Misses = %v, want none", m)
	}
}

// TestReplayMissIsNotAnUpstreamError: a test that drifts from its recording
// must fail with the replay's diagnosis, carried through the proxy intact.
func TestReplayMissIsNotAnUpstreamError(t *testing.T) {
	backend := replaybackend.New(replaybackend.Exchange{
		Method:  "POST",
		URL:     "/v1/messages",
		Request: []byte(`{"model":"recorded-model"}`),
	})
	replay := httptest.NewServer(backend)
	defer replay.Close()

	s := startProxy(t, replay, nil)
	resp, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{"model":"other-model"}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
	if resp.Header.Get(OmniErrorHeader) != "replay-miss" {
		t.Errorf("%s = %q, want replay-miss", OmniErrorHeader, resp.Header.Get(OmniErrorHeader))
	}
	if !strings.Contains(string(body), "recorded-model") {
		t.Errorf("body lacks the diagnosis: %s", body)
	}
	if len(backend.Misses()) != 1 {
		t.Errorf("Misses = %v, want one", backend.Misses())
	}
}
