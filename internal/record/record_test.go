package record

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

func newTestRecorder(t *testing.T, opts ...Option) *Recorder {
	t.Helper()
	dir := t.TempDir()
	r, err := New(filepath.Join(dir, "sessions"), "claude", "omni-test/0.0.0", opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

// writeStringSync drives a Write/Close of an io.WriteCloser and waits for the
// background sink goroutine to finish, so tests can make assertions
// immediately afterward without a race.
func writeAndClose(t *testing.T, w io.WriteCloser, chunks ...string) {
	t.Helper()
	for _, c := range chunks {
		if _, err := w.Write([]byte(c)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// readEvents parses a session's exchanges.jsonl into its lines, in file
// order. A malformed line fails the test: the index is only useful if it is
// machine-readable, so "it wrote something" is not the assertion we want.
func readEvents(t *testing.T, dir string) []exchangeEvent {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, exchangeLogName))
	if err != nil {
		t.Fatalf("reading %s: %v", exchangeLogName, err)
	}
	var out []exchangeEvent
	for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		var ev exchangeEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("%s line %d is not valid JSON (%v): %s", exchangeLogName, i+1, err, line)
		}
		out = append(out, ev)
	}
	return out
}

// eventFor returns the single event of the given type for exchange seq.
func eventFor(t *testing.T, dir, typ string, seq int) exchangeEvent {
	t.Helper()
	for _, ev := range readEvents(t, dir) {
		if ev.Type == typ && ev.Seq == seq {
			return ev
		}
	}
	t.Fatalf("no %q event for exchange %d in %s", typ, seq, exchangeLogName)
	return exchangeEvent{}
}

func TestNewCreatesSessionDir(t *testing.T) {
	r := newTestRecorder(t)
	info, err := os.Stat(r.Dir())
	if err != nil {
		t.Fatalf("session dir missing: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("session path is not a directory")
	}
	if !strings.HasSuffix(filepath.Base(r.Dir()), "-claude") {
		t.Errorf("session dir name %q does not end with agent name", r.Dir())
	}
}

func TestSessionDirCollisionGetsSuffixed(t *testing.T) {
	dir := t.TempDir()
	fixed := time.Date(2026, 8, 30, 8, 17, 2, 0, time.UTC)
	clk := func() time.Time { return fixed }

	r1, err := New(dir, "claude", "v0", withClock(clk))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r2, err := New(dir, "claude", "v0", withClock(clk))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if r1.Dir() == r2.Dir() {
		t.Fatalf("two sessions starting at the same instant collided on directory %q", r1.Dir())
	}
}

func TestExchangeFileNaming(t *testing.T) {
	r := newTestRecorder(t)

	ex1 := r.Begin("POST", "/v1/messages", http.Header{"Content-Type": {"application/json"}}, []byte(`{"a":1}`))
	writeAndClose(t, ex1.ResponseWriter(200, http.Header{"Content-Type": {"application/json"}}), `{"usage":{"input_tokens":1}}`)

	ex2 := r.Begin("POST", "/v1/messages", http.Header{}, []byte(`{"a":2}`))
	writeAndClose(t, ex2.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), "data: {}\n\n")

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// One response file per exchange, plus the session-level files. Requests
	// are in requests/, and header metadata lives in exchanges.jsonl, not in a
	// NNN.*.headers.json pair.
	wantFiles := []string{
		"001.response.json", "002.response.sse",
		exchangeLogName, ledger.RowsFile, ledger.SummaryFile,
		"meta.json", "lease", "log", "requests",
	}
	for _, f := range wantFiles {
		if _, err := os.Stat(filepath.Join(r.Dir(), f)); err != nil {
			t.Errorf("expected file %s: %v", f, err)
		}
	}

	entries, err := os.ReadDir(r.Dir())
	if err != nil {
		t.Fatalf("reading session dir: %v", err)
	}
	if len(entries) != len(wantFiles) {
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		t.Errorf("session dir has %d files, want %d: %v", len(entries), len(wantFiles), got)
	}
}

// TestExchangeIndex pins the shape of exchanges.jsonl: one request line and
// one response line per exchange, in order, each naming the sibling file
// that holds the verbatim body.
func TestExchangeIndex(t *testing.T) {
	r := newTestRecorder(t)

	ex1 := r.Begin("POST", "/v1/messages", http.Header{"Content-Type": {"application/json"}}, []byte(`{"a":1}`))
	writeAndClose(t, ex1.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), "data: {}\n\n")

	ex2 := r.Begin("POST", "/v1/messages?beta=true", http.Header{}, []byte(`{"a":2}`))
	writeAndClose(t, ex2.ResponseWriter(429, http.Header{"Content-Type": {"application/json"}}), `{"error":{}}`)

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	events := readEvents(t, r.Dir())
	if len(events) != 4 {
		t.Fatalf("got %d index lines, want 4 (2 exchanges x request+response)", len(events))
	}

	want := []struct {
		seq      int
		typ      string
		bodyFile string
	}{
		{1, "request", ""},
		{1, "response", "001.response.sse"},
		{2, "request", ""},
		{2, "response", "002.response.json"},
	}
	requests := sessionlog.NewRequestReader(r.Dir())
	for i, w := range want {
		got := events[i]
		if got.Seq != w.seq || got.Type != w.typ {
			t.Errorf("line %d: seq/type = %d/%q, want %d/%q", i+1, got.Seq, got.Type, w.seq, w.typ)
		}
		if got.BodyFile != w.bodyFile {
			t.Errorf("line %d: body_file = %q, want %q", i+1, got.BodyFile, w.bodyFile)
		}
		if w.typ == "request" {
			if _, err := requests.Get(got.BodyRef); err != nil {
				t.Errorf("line %d: body_ref %q does not resolve: %v", i+1, got.BodyRef, err)
			}
		} else if _, err := os.Stat(filepath.Join(r.Dir(), got.BodyFile)); err != nil {
			t.Errorf("line %d: body_file %q does not exist: %v", i+1, got.BodyFile, err)
		}
		if got.Time.IsZero() {
			t.Errorf("line %d: time not recorded", i+1)
		}
	}

	// Request-only and response-only fields must not bleed across types.
	if req := eventFor(t, r.Dir(), "request", 2); req.Method != "POST" || req.URL != "/v1/messages?beta=true" {
		t.Errorf("request event = %s %s, want POST /v1/messages?beta=true", req.Method, req.URL)
	} else if req.Status != 0 {
		t.Errorf("request event carries a status: %d", req.Status)
	}
	if resp := eventFor(t, r.Dir(), "response", 2); resp.Status != 429 {
		t.Errorf("response status = %d, want 429", resp.Status)
	} else if resp.Method != "" || resp.URL != "" {
		t.Errorf("response event carries request fields: %s %s", resp.Method, resp.URL)
	}
}

// TestExchangeIndexRecordsTTFB checks that the response line carries the
// latency the old per-exchange files never recorded anywhere.
func TestExchangeIndexRecordsTTFB(t *testing.T) {
	now := time.Date(2026, 9, 2, 8, 5, 21, 0, time.UTC)
	clk := func() time.Time { return now }

	dir := t.TempDir()
	r, err := New(dir, "claude", "v0", withClock(clk))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ex := r.Begin("POST", "/v1/messages", http.Header{}, nil)
	now = now.Add(1500 * time.Millisecond) // upstream took 1.5s to first byte
	writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"application/json"}}), `{}`)
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if got := eventFor(t, r.Dir(), "response", 1).TTFBMs; got != 1500 {
		t.Errorf("ttfb_ms = %d, want 1500", got)
	}
}

// TestExchangeIndexIsAppendOnlyUnderConcurrency drives parallel in-flight
// exchanges (what a real agent's parallel tool calls produce) and asserts
// every line survived intact — an interleaved write would show up as a line
// that will not parse.
func TestExchangeIndexIsAppendOnlyUnderConcurrency(t *testing.T) {
	r := newTestRecorder(t)

	const n = 32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ex := r.Begin("POST", "/v1/messages", http.Header{"X-Api-Key": {"sk-ant-secret"}}, []byte(`{}`))
			w := ex.ResponseWriter(200, http.Header{"Content-Type": {"application/json"}})
			w.Write([]byte(`{}`))
			w.Close()
		}()
	}
	wg.Wait()
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	events := readEvents(t, r.Dir()) // fails the test on any torn line
	if len(events) != 2*n {
		t.Fatalf("got %d index lines, want %d", len(events), 2*n)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		key := fmt.Sprintf("%d/%s", ev.Seq, ev.Type)
		if seen[key] {
			t.Errorf("duplicate index line for %s", key)
		}
		seen[key] = true
	}
	for i := 1; i <= n; i++ {
		for _, typ := range []string{"request", "response"} {
			if !seen[fmt.Sprintf("%d/%s", i, typ)] {
				t.Errorf("missing %s line for exchange %d", typ, i)
			}
		}
	}
}

func TestRequestBodyWrittenVerbatim(t *testing.T) {
	r := newTestRecorder(t)
	body := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`)
	r.Begin("POST", "/v1/messages", http.Header{}, body)
	r.Close()

	got, err := sessionlog.NewRequestReader(r.Dir()).Get(eventFor(t, r.Dir(), "request", 1).BodyRef)
	if err != nil {
		t.Fatalf("reading request body: %v", err)
	}
	if string(got) != string(body) {
		t.Errorf("request body not verbatim:\n got: %s\nwant: %s", got, body)
	}
}

func TestResponseBodyWrittenVerbatim(t *testing.T) {
	r := newTestRecorder(t)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, nil)
	rw := ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}})
	frames := []string{"event: message_start\ndata: {\"type\":\"message_start\"}\n\n", "event: message_stop\ndata: {}\n\n"}
	writeAndClose(t, rw, frames...)
	r.Close()

	got, err := os.ReadFile(filepath.Join(r.Dir(), "001.response.sse"))
	if err != nil {
		t.Fatalf("reading response file: %v", err)
	}
	want := strings.Join(frames, "")
	if string(got) != want {
		t.Errorf("response body not verbatim:\n got: %q\nwant: %q", got, want)
	}
}

// TestCorpusHasNoCredentials is the most important test in this package: it
// asserts that credential material never survives into a recorded session,
// across every file type the recorder writes.
func TestCorpusHasNoCredentials(t *testing.T) {
	const (
		apiKey      = "sk-ant-api03-THIS_IS_A_FAKE_TEST_KEY_1234567890"
		bearerToken = "sk-ant-oat01-THIS_IS_A_FAKE_OAUTH_TOKEN_abcdefgh"
	)

	r := newTestRecorder(t)

	reqHeader := http.Header{
		"Authorization":      {"Bearer " + bearerToken},
		"X-Api-Key":          {apiKey},
		"Anthropic-Api-Key":  {apiKey}, // *-api-key suffix variant
		"Anthropic-Beta":     {"oauth-2025-04-20"},
		"Content-Type":       {"application/json"},
		"X-Totally-Fine-Key": {"not-a-credential-header"}, // must NOT be redacted (shape check)
	}
	body := []byte(`{"model":"claude-opus-4-6","messages":[{"role":"user","content":"hello, no secrets here"}]}`)

	ex := r.Begin("POST", "/v1/messages", reqHeader, body)

	respHeader := http.Header{"Content-Type": {"text/event-stream"}}
	rw := ex.ResponseWriter(200, respHeader)
	writeAndClose(t, rw,
		"event: message_start\n",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":50}}}`+"\n\n",
		"event: message_stop\ndata: {}\n\n",
	)

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	entries, err := os.ReadDir(r.Dir())
	if err != nil {
		t.Fatalf("reading session dir: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("no files written")
	}

	credentialShapes := []string{apiKey, bearerToken, "Bearer " + bearerToken}

	// Walked, not listed: the session log and request deltas are in subdirectories.
	if len(entries) == 0 {
		t.Fatal("session directory is empty")
	}
	err = filepath.WalkDir(r.Dir(), func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		content := string(data)
		for _, secret := range credentialShapes {
			if strings.Contains(content, secret) {
				t.Errorf("file %s contains unredacted credential material: %q", e.Name(), secret)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking session: %v", err)
	}

	// The header *keys* must still be visible (shape of auth used is
	// legitimate debugging info), only the values are secret.
	req := eventFor(t, r.Dir(), "request", 1)
	for _, key := range []string{"Authorization", "X-Api-Key", "Anthropic-Api-Key"} {
		vals, ok := req.Header[key]
		if !ok {
			t.Errorf("expected header key %q to survive redaction", key)
			continue
		}
		if len(vals) != 1 || vals[0] != redactedValue {
			t.Errorf("header %q = %v, want [%q]", key, vals, redactedValue)
		}
	}
	if got := req.Header["X-Totally-Fine-Key"]; len(got) != 1 || got[0] != "not-a-credential-header" {
		t.Errorf("non-credential header was mangled: %v", got)
	}
	if got := req.Header["Anthropic-Beta"]; len(got) != 1 || got[0] != "oauth-2025-04-20" {
		t.Errorf("non-credential header Anthropic-Beta was mangled: %v", got)
	}
}

func TestRedactionIsPositiveOptOut(t *testing.T) {
	const apiKey = "sk-ant-api03-OPTOUT_TEST_KEY_0000000000000000"

	r := newTestRecorder(t, WithRedaction(false))
	r.Begin("POST", "/v1/messages", http.Header{"X-Api-Key": {apiKey}}, nil)
	r.Close()

	data, err := os.ReadFile(filepath.Join(r.Dir(), exchangeLogName))
	if err != nil {
		t.Fatalf("reading %s: %v", exchangeLogName, err)
	}
	if !strings.Contains(string(data), apiKey) {
		t.Errorf("WithRedaction(false) should have left the credential value intact")
	}
}

func TestDefaultIsRedacted(t *testing.T) {
	const apiKey = "sk-ant-api03-DEFAULT_TEST_KEY_00000000000000"

	// No options at all: redaction must be on by default.
	dir := t.TempDir()
	r, err := New(dir, "claude", "v0")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	r.Begin("POST", "/v1/messages", http.Header{"X-Api-Key": {apiKey}}, nil)
	r.Close()

	data, err := os.ReadFile(filepath.Join(r.Dir(), exchangeLogName))
	if err != nil {
		t.Fatalf("reading %s: %v", exchangeLogName, err)
	}
	if strings.Contains(string(data), apiKey) {
		t.Fatalf("default construction (no options) leaked a credential — redaction must default on")
	}
}

func TestCacheReadTokensSurfacedInSummary(t *testing.T) {
	r := newTestRecorder(t)

	// Exchange 1: streaming, cache_read_input_tokens in message_start.
	ex1 := r.Begin("POST", "/v1/messages", http.Header{}, nil)
	rw1 := ex1.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}})
	writeAndClose(t, rw1,
		`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":1000,"output_tokens":1}}}`+"\n\n",
		`data: {"type":"message_delta","delta":{},"usage":{"output_tokens":42}}`+"\n\n",
	)

	// Exchange 2: non-streaming JSON.
	ex2 := r.Begin("POST", "/v1/messages", http.Header{}, nil)
	rw2 := ex2.ResponseWriter(200, http.Header{"Content-Type": {"application/json"}})
	writeAndClose(t, rw2, `{"id":"msg_1","usage":{"input_tokens":20,"cache_read_input_tokens":2000,"output_tokens":7}}`)

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(r.Dir(), ledger.SummaryFile))
	if err != nil {
		t.Fatalf("reading summary: %v", err)
	}
	var meta sessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatalf("unmarshaling summary: %v", err)
	}

	if meta.Exchanges != 2 {
		t.Errorf("Exchanges = %d, want 2", meta.Exchanges)
	}
	if meta.Format != sessionlog.RecordingFormat || !bytes.HasPrefix(data, []byte("{\n  \"format\": 1,")) {
		t.Errorf("recording.json doesn't name its format first:\n%s", data)
	}
	if want := int64(1000 + 2000); meta.Summary.CacheReadInputTokensTotal != want {
		t.Errorf("CacheReadInputTokensTotal = %d, want %d", meta.Summary.CacheReadInputTokensTotal, want)
	}
	if want := int64(42 + 7); meta.Summary.OutputTokensTotal != want {
		t.Errorf("OutputTokensTotal = %d, want %d", meta.Summary.OutputTokensTotal, want)
	}
	if meta.EndTime == nil {
		t.Errorf("EndTime not set after Close")
	}
	if meta.Agent != "claude" {
		t.Errorf("Agent = %q, want claude", meta.Agent)
	}
	if meta.OmniVersion == "" {
		t.Errorf("OmniVersion not recorded")
	}
}

func TestUnparseableBodyIsSkippedNotFailed(t *testing.T) {
	r := newTestRecorder(t)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, nil)
	rw := ex.ResponseWriter(500, http.Header{"Content-Type": {"application/json"}})
	// Not valid JSON at all — should be skipped silently, not panic/fail.
	writeAndClose(t, rw, "internal server error, not json")
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// If we got here without panicking, best-effort parsing degraded
	// correctly. Also confirm the raw bytes were still recorded verbatim.
	got, err := os.ReadFile(filepath.Join(r.Dir(), "001.response.json"))
	if err != nil {
		t.Fatalf("reading response file: %v", err)
	}
	if string(got) != "internal server error, not json" {
		t.Errorf("unparseable body not recorded verbatim: %q", got)
	}
}

// TestRecorderFailureDoesNotPanicOrBlock exercises the recorder against a
// session directory that gets its write permission pulled out from under it
// mid-session, simulating a disk/permission failure. Every call into the
// recorder must still return promptly and never propagate an error that a
// caller could mistake for a proxying failure.
func TestRecorderFailureDoesNotPanicOrBlock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix permission semantics assumed")
	}
	if os.Geteuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}

	r := newTestRecorder(t)
	if err := os.Chmod(r.Dir(), 0o500); err != nil { // read+execute only, no write
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { os.Chmod(r.Dir(), 0o700) })

	ex := r.Begin("POST", "/v1/messages", http.Header{"X-Api-Key": {"sk-ant-should-not-matter"}}, []byte(`{"a":1}`))
	rw := ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}})
	writeAndClose(t, rw, "data: {}\n\n")

	if err := r.Close(); err != nil {
		t.Fatalf("Close should not surface disk errors to the caller: %v", err)
	}
	// No panic, no hang (t would time out), no error returned. That's the
	// contract: recorder failures are fail-open.
}

func TestSetAgentVersion(t *testing.T) {
	r := newTestRecorder(t)
	r.SetAgentVersion("claude-code/1.2.3")
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(r.Dir(), ledger.SummaryFile))
	if err != nil {
		t.Fatalf("reading summary: %v", err)
	}
	if !strings.Contains(string(data), "claude-code/1.2.3") {
		t.Errorf("agent version not present in summary: %s", data)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	r := newTestRecorder(t)
	if err := r.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestExchangesCount pins the accessor that lets a caller tell an empty
// session from a real one. Both leave a directory, a meta.json and a zero
// exit status, so without this the difference is invisible until someone
// goes looking for a recording that was never captured.
func TestExchangesCount(t *testing.T) {
	r := newTestRecorder(t)

	if got := r.Exchanges(); got != 0 {
		t.Errorf("a fresh recorder reports %d exchanges, want 0", got)
	}
	for i := 1; i <= 3; i++ {
		r.Begin("POST", "/v1/messages", nil, []byte(`{"model":"m"}`))
		if got := r.Exchanges(); got != i {
			t.Errorf("after %d Begin calls, Exchanges() = %d", i, got)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// The count has to survive Close: the caller checks it from the same
	// defer that closed the recorder.
	if got := r.Exchanges(); got != 3 {
		t.Errorf("after Close, Exchanges() = %d, want 3", got)
	}
}

func readRows(t *testing.T, r *Recorder) []ledger.Row {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.Dir(), ledger.RowsFile))
	if err != nil {
		t.Fatalf("reading rows: %v", err)
	}
	var rows []ledger.Row
	for line := range strings.Lines(string(data)) {
		var row ledger.Row
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("decoding row %q: %v", line, err)
		}
		rows = append(rows, row)
	}
	return rows
}

func TestModelCallsGetARow(t *testing.T) {
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := newTestRecorder(t, withClock(func() time.Time {
		clock = clock.Add(time.Second)
		return clock
	}))

	r.Begin("HEAD", "/api/hello", http.Header{}, nil).ResponseWriter(200, http.Header{}).Close()
	ex := r.Begin("POST", "/v1/messages?beta=true", http.Header{}, []byte(`{"model":"asked-for"}`))
	writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"application/json"}}),
		`{"model":"answered","usage":{"input_tokens":10,"output_tokens":5}}`)

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rows := readRows(t, r)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want one for the model call only: %+v", len(rows), rows)
	}
	row := rows[0]
	if row.Seq != 2 || row.Agent != "claude" || row.Session != filepath.Base(r.Dir()) {
		t.Errorf("identity: %+v", row)
	}
	if row.Model != "answered" || row.RequestedModel != "asked-for" || row.Provider != ledger.ProviderAnthropic {
		t.Errorf("model: %+v", row)
	}
	if row.Uncached == nil || *row.Uncached != 10 || row.Output == nil || *row.Output != 5 {
		t.Errorf("tokens: %+v", row.Tokens)
	}
	if row.TTFBMs != 1000 || row.LatencyMs == nil || *row.LatencyMs != 2000 {
		t.Errorf("timing: ttfb %d, latency %v", row.TTFBMs, row.LatencyMs)
	}
}

// TestDroppedFramesAreFlagged stalls the parser so the sink falls behind, the
// way a slow disk would, and expects the row to say that bytes were lost.
func TestDroppedFramesAreFlagged(t *testing.T) {
	r := newTestRecorder(t)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, nil)

	release := make(chan struct{})
	finished := make(chan sinkResult, 1)
	sink := newAsyncSink(nil, func(body io.Reader) ledger.Response {
		<-release
		return ledger.Parse(body, ledger.ProviderAnthropic, 200)
	}, func(res sinkResult) { finished <- res }, time.Now, ex.n)

	frame := []byte("data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":1}}\n\n")
	for range 1000 {
		sink.Write(frame)
	}
	close(release)
	sink.Close()

	res := <-finished
	if !res.dropped {
		t.Fatal("1000 writes into a stalled sink dropped nothing")
	}

	r.finishCall(ledger.Call{Seq: 1, Provider: ledger.ProviderAnthropic, Start: time.Now()}, res)
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	rows := readRows(t, r)
	if len(rows) != 1 || !slices.Contains(rows[0].Flags, ledger.FlagDroppedFrames) {
		t.Errorf("rows = %+v, want one flagged %s", rows, ledger.FlagDroppedFrames)
	}
}

// TestSlowParseDoesNotHoldTheResponse: the client is waiting for the end of the
// body until the sink closes, so closing must not wait for parsing.
func TestSlowParseDoesNotHoldTheResponse(t *testing.T) {
	release := make(chan struct{})
	finished := make(chan struct{})
	sink := newAsyncSink(nil, func(body io.Reader) ledger.Response {
		io.Copy(io.Discard, body)
		<-release
		return ledger.Response{}
	}, func(sinkResult) { close(finished) }, time.Now, 1)

	sink.Write([]byte("data: {}\n\n"))
	closed := make(chan struct{})
	go func() {
		sink.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for the parser")
	}
	close(release)
	<-finished
}

// TestParserThatStopsEarlyDoesNotStallTheSink covers a parser that returns
// before the body ends, such as on a broken gzip header: bytes keep reaching
// the file.
func TestParserThatStopsEarlyDoesNotStallTheSink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	sink := newAsyncSink(f, func(io.Reader) ledger.Response { return ledger.Response{} },
		func(sinkResult) { close(finished) }, time.Now, 1)

	for range 10 {
		sink.Write([]byte("0123456789"))
	}
	sink.Close()
	<-finished

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 100 {
		t.Errorf("recorded %d bytes, want 100", len(got))
	}
}

// TestSummaryCountsGzippedAndOpenAIStreams covers the two stream shapes the
// real agents send, which the session summary used to read as zero.
func TestSummaryCountsGzippedAndOpenAIStreams(t *testing.T) {
	r := newTestRecorder(t)

	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write([]byte(`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":1000,"output_tokens":1}}}` + "\n\n" +
		`data: {"type":"message_delta","usage":{"output_tokens":42}}` + "\n\n"))
	zw.Close()
	ex1 := r.Begin("POST", "/v1/messages", http.Header{}, nil)
	writeAndClose(t, ex1.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}, "Content-Encoding": {"gzip"}}), zipped.String())

	ex2 := r.Begin("POST", "/responses", http.Header{}, nil)
	writeAndClose(t, ex2.ResponseWriter(200, http.Header{}),
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":60},"output_tokens":7}}}`+"\n\n")

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(r.Dir(), ledger.SummaryFile))
	if err != nil {
		t.Fatal(err)
	}
	var meta sessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	want := summary{InputTokensTotal: 50, OutputTokensTotal: 49, CacheReadInputTokensTotal: 1060}
	if meta.Summary != want {
		t.Errorf("summary = %+v, want %+v", meta.Summary, want)
	}
}

// Two subagents whose IDs differ only by case, all the way through the recorder.
func TestSubagentsDifferingByCaseKeepTheirOwnBodies(t *testing.T) {
	r, err := New(t.TempDir(), "claude", "test")
	if err != nil {
		t.Fatal(err)
	}
	h := func(id string) http.Header { return http.Header{"X-Claude-Code-Agent-Id": {id}} }
	bodies := map[int][]byte{
		1: []byte(`{"model":"m","stream":true,"tools":[{}],"max_tokens":9999,"messages":["FIRST agent"]}`),
		2: []byte(`{"model":"m","stream":true,"tools":[{}],"max_tokens":9999,"messages":["SECOND agent"]}`),
		3: []byte(`{"model":"m","stream":true,"tools":[{}],"max_tokens":9999,"messages":["FIRST agent","again"]}`),
	}
	const url = "/v1/messages"
	r.Begin("POST", url, h("a1b2C3"), bodies[1])
	r.Begin("POST", url, h("A1B2c3"), bodies[2])
	r.Begin("POST", url, h("a1b2C3"), bodies[3])
	r.Close()

	reader := sessionlog.NewRequestReader(r.Dir())
	for seq, want := range bodies {
		got, err := reader.Get(eventFor(t, r.Dir(), "request", seq).BodyRef)
		if err != nil {
			t.Fatalf("exchange %d: %v", seq, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("exchange %d rebuilt to %s", seq, got)
		}
	}
}

// A Codex request carries a stable per-install id in its metadata and in the
// X-Codex-Turn-Metadata header. Neither belongs in a recording, and nothing
// that threads, replays or prices the call reads it.
func TestDeviceIdentifiersAreRedacted(t *testing.T) {
	const install = "11111111-fake-install-id"
	body := `{"model":"m","stream":true,"prompt_cache_key":"conv-1",` +
		`"client_metadata":{"installation_id":"` + install + `","x-codex-turn-metadata":"{\"installation_id\":\"` + install + `\",\"turn_id\":\"t1\"}"},` +
		`"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"my \"user_id\": \"quoted-by-the-user\""}]}]}`
	claude := `{"model":"m","stream":true,"metadata":{"user_id":"user_deadbeefdeadbeef_account_22222222-fake_session_s1"},` +
		`"messages":[{"role":"user","content":"hi"}],"max_tokens":8192,"tools":[{"name":"x"}]}`
	header := http.Header{"X-Codex-Turn-Metadata": {`{"installation_id":"` + install + `","session_id":"s1","turn_id":"t1"}`}}

	r := newTestRecorder(t)
	r.Begin("POST", "/v1/responses", header, []byte(body))
	r.Begin("POST", "/v1/messages", http.Header{}, []byte(claude))
	r.Close()

	reader := sessionlog.NewRequestReader(r.Dir())
	read := func(seq int) string {
		got, err := reader.Get(eventFor(t, r.Dir(), "request", seq).BodyRef)
		if err != nil {
			t.Fatalf("reading body %d: %v", seq, err)
		}
		return string(got)
	}
	index, _ := os.ReadFile(filepath.Join(r.Dir(), exchangeLogName))
	for name, got := range map[string]string{"codex body": read(1), "claude body": read(2), "index": string(index)} {
		for _, secret := range []string{install, "deadbeefdeadbeef", "22222222-fake"} {
			if strings.Contains(got, secret) {
				t.Errorf("%s still holds %q", name, secret)
			}
		}
	}

	// What threading and replay read stays, and so does the user's own text.
	for _, want := range []string{`"prompt_cache_key":"conv-1"`, `\"turn_id\":\"t1\"`, `quoted-by-the-user`, `"installation_id":"[REDACTED]"`} {
		if !strings.Contains(read(1), want) {
			t.Errorf("codex body lost %q:\n%s", want, read(1))
		}
	}
	if !strings.Contains(string(index), `session_id\":\"s1\"`) && !strings.Contains(string(index), `"session_id":"s1"`) {
		t.Errorf("index lost the header's session_id:\n%s", index)
	}
	if want := `{"model":"m","stream":true,"metadata":{"user_id":"[REDACTED]"},`; !strings.HasPrefix(read(2), want) {
		t.Errorf("claude body = %s", read(2))
	}
}

func TestIdentifiersAreKeptWhenRedactionIsOff(t *testing.T) {
	r := newTestRecorder(t, WithRedaction(false))
	body := `{"model":"m","client_metadata":{"installation_id":"keep-me"}}`
	r.Begin("POST", "/v1/responses", http.Header{}, []byte(body))
	r.Close()
	got, err := sessionlog.NewRequestReader(r.Dir()).Get(eventFor(t, r.Dir(), "request", 1).BodyRef)
	if err != nil || string(got) != body {
		t.Errorf("body = %s, %v; want it verbatim", got, err)
	}
}

// Begin does nothing that waits on a disk. The store is made to stall by
// putting a job in front of it that does not finish, which is what a request
// body waiting on a dead disk looks like from behind. Everything begun meanwhile
// is recorded when it lets go, in the order it began, and nothing is dropped.
func TestStalledStoreRecordsLater(t *testing.T) {
	r := newTestRecorder(t)
	stalled, release := make(chan struct{}), make(chan struct{})
	if !r.enqueue(0, func() { close(stalled); <-release }) {
		t.Fatal("could not queue the stall")
	}
	<-stalled

	var exchanges []*Exchange
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 5 {
			body := fmt.Appendf(nil, `{"model":"m","messages":["%d"],"tools":[{}],"max_tokens":64000,"stream":true}`, i)
			ex := r.Begin("POST", "/v1/messages", http.Header{}, body)
			writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), "data: {}\n\n")
			exchanges = append(exchanges, ex)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("a stalled store held up Begin or the response")
	}

	close(release)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	events := readEvents(t, r.Dir())
	if len(events) != 10 {
		t.Fatalf("%d index lines, want a request and a response for each of 5", len(events))
	}
	reader := sessionlog.NewRequestReader(r.Dir())
	for i, ex := range exchanges {
		got, err := reader.Get(ex.requestRef())
		if err != nil || !strings.Contains(string(got), fmt.Sprintf(`"messages":["%d"]`, i)) {
			t.Errorf("request %d = %q, %v", i, got, err)
		}
		if !strings.HasPrefix(string(ex.requestRef()), fmt.Sprintf("requests/main.delta#%d:", i+1)) {
			t.Errorf("request %d stored at %s", i, ex.requestRef())
		}
	}
	for i, ev := range events {
		if want := []string{"request", "response"}[i%2]; ev.Type != want || ev.Seq != i/2+1 {
			t.Errorf("line %d = %s %d, want %s %d", i, ev.Type, ev.Seq, want, i/2+1)
		}
	}
	for _, row := range readRows(t, r) {
		if slices.Contains(row.Flags, ledger.FlagRequestDropped) {
			t.Errorf("row %d dropped", row.Seq)
		}
	}
}

// A request the store has too far to catch up on is not queued without end: it
// is dropped, and says so.
func TestRequestsPastTheQueueAreFlaggedDropped(t *testing.T) {
	defer func(was int) { requestQueueBytes = was }(requestQueueBytes)
	requestQueueBytes = 1000

	r := newTestRecorder(t)
	stalled, release := make(chan struct{}), make(chan struct{})
	r.enqueue(0, func() { close(stalled); <-release })
	<-stalled
	defer close(release)

	// A body bigger than the queue's budget can never be taken.
	big := bytes.Repeat([]byte("x"), requestQueueBytes+1)
	ex := r.Begin("POST", "/v1/messages", http.Header{}, append([]byte(`{"model":"m","pad":"`), append(big, '"', '}')...))
	writeAndClose(t, ex.ResponseWriter(200, http.Header{"Content-Type": {"text/event-stream"}}), "data: {}\n\n")
	if !slices.Contains(ex.call.Flags, ledger.FlagRequestDropped) {
		t.Errorf("flags = %v", ex.call.Flags)
	}
	if ref := ex.requestRef(); ref != "" {
		t.Errorf("a dropped request has ref %q", ref)
	}
}

func TestCacheCausesMatchRebuiltRows(t *testing.T) {
	r := newTestRecorder(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	const request = `{"model":"synthetic","tools":[{"name":"a"}],"system":[{"text":"alpha","cache_control":{"type":"ephemeral"}}]}`
	const response = `{"usage":{"cache_read_input_tokens":0,"cache_creation_input_tokens":2048,"output_tokens":1}}`
	for i := range 4 {
		body := request
		if i >= 1 {
			body = strings.ReplaceAll(body, "alpha", "bravo")
		}
		if i >= 2 {
			body = strings.ReplaceAll(body, `"a"`, `"b"`)
		}
		ex := r.Begin("POST", "/v1/messages", http.Header{}, []byte(body))
		if i == 3 {
			now = now.Add(6 * time.Minute)
			ex.CapacityWait(6 * time.Minute)
		}
		writeAndClose(t, ex.ResponseWriter(200, http.Header{}), response)
		// The next send uses a different timestamp without racing the sink's clock.
		r.wg.Wait()
		now = now.Add(time.Second)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	rows := readRows(t, r)
	slices.SortFunc(rows, func(a, b ledger.Row) int { return a.Seq - b.Seq })
	rebuilt, err := ledger.FromRecording(r.Dir())
	if err != nil {
		t.Fatal(err)
	}
	for i, cause := range []string{"first", "prefix_changed", "tools_changed", "queued"} {
		if rows[i].CacheMissCause != cause || rebuilt[i].CacheMissCause != cause {
			t.Fatalf("row %d live=%+v rebuilt=%+v", i, rows[i], rebuilt[i])
		}
		if rows[i].CacheMissOffset != nil && (rebuilt[i].CacheMissOffset == nil || *rows[i].CacheMissOffset != *rebuilt[i].CacheMissOffset) {
			t.Fatal("offsets differ")
		}
	}
	// Existing request times are unchanged; a separate event carries the wait.
	ev := eventFor(t, r.Dir(), "capacity", 4)
	if ev.QueueMs != 360000 || !ev.Time.After(rows[3].Time) {
		t.Fatalf("capacity=%+v row=%+v", ev, rows[3])
	}
}

// The summary is replaced whole, so a reader that opened it before a rewrite still
// reads the old one in full and never a truncated file.
func TestTheSummaryIsReplacedNotRewrittenInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), ledger.SummaryFile)
	if err := writeJSONFile(path, map[string]any{"format": 1, "agent": "first"}); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := writeJSONFile(path, map[string]any{"format": 1, "agent": "second"}); err != nil {
		t.Fatal(err)
	}
	old, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(old), `"first"`) {
		t.Fatalf("a reader that opened the summary first read %q: it was rewritten in place", old)
	}
	now, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(now), `"second"`) {
		t.Fatalf("summary now: %q, %v", now, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}
