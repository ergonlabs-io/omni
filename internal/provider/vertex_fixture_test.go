package provider

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// These tests wait for real captures from Claude on Vertex. What they check can't be
// known from documentation: the names of the stream's events, the cache fields in its
// usage, and the body of a 429. testdata/vertex/README.md says what to save.

func vertexCapture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "vertex", name))
	if errors.Is(err, os.ErrNotExist) {
		t.Skipf("waiting for a real capture: testdata/vertex/%s doesn't exist yet (see testdata/vertex/README.md)", name)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVertexRealStreamDecodes(t *testing.T) {
	sse := vertexCapture(t, "stream.sse")
	u := newVertexUpstream(t, sse)
	events, err := vertexStream(newVertex(t, u.URL), "claude-opus-5-5", vertexBody)
	if err != nil {
		t.Fatalf("a real stream didn't decode: %v", err)
	}
	if len(events) == 0 || events[0].Type != EventStart {
		t.Fatalf("events = %v", types(events))
	}
	done := lastDone(t, events)
	if done.Usage.OutputTokens == nil || done.Usage.InputTokens == nil {
		t.Errorf("a real stream reported no usage: %+v", done.Usage)
	}
	// What a prompt-cache capture shows. A capture of a short prompt has neither.
	if strings.Contains(sse, "cache_creation_input_tokens") && done.Usage.CacheWriteTokens == nil {
		t.Error("the stream reports cache_creation_input_tokens and omni didn't read them")
	}
	if strings.Contains(sse, "cache_read_input_tokens") && done.Usage.CacheReadTokens == nil {
		t.Error("the stream reports cache_read_input_tokens and omni didn't read them")
	}
	for _, name := range eventNames(sse) {
		switch name {
		case "message_start", "content_block_start", "content_block_delta", "content_block_stop",
			"message_delta", "message_stop", "ping", "error":
		default:
			t.Errorf("event %q is one the decoder has never seen: check it is ignored safely", name)
		}
	}
}

func eventNames(sse string) []string {
	var out []string
	for _, line := range strings.Split(sse, "\n") {
		if name, ok := strings.CutPrefix(line, "event:"); ok {
			out = append(out, strings.TrimSpace(name))
		}
	}
	return out
}

func TestVertexRealRateLimitIsClassified(t *testing.T) {
	body := vertexCapture(t, "rate_limited.json")
	status := http.StatusTooManyRequests
	if raw, err := os.ReadFile(filepath.Join("testdata", "vertex", "rate_limited.status")); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
			status = n
		}
	}
	u := newUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
	_, err := vertexStream(newVertex(t, u.URL), "claude-opus-5-5", vertexBody)
	e := asError(t, err)
	if e.Kind != KindRateLimited || !e.Retryable() {
		t.Errorf("a real 429 is %s (retryable %v): %v", e.Kind, e.Retryable(), e)
	}
}
