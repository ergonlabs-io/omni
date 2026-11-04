package replaybackend

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/record"
)

func startBackend(t *testing.T, b *Backend) string {
	t.Helper()
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	return srv.URL
}

func post(t *testing.T, url string, body []byte) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading response: %v", err)
	}
	return resp, got
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestServesRecordedStreams(t *testing.T) {
	tests := []struct {
		dir, path, ext string
		contentType    string
		marker         string // proves the fixture is the API it claims to be
	}{
		{"anthropic-messages", "/v1/messages?beta=true", "sse", "text/event-stream; charset=utf-8", "event: message_stop\n"},
		{"openai-responses", "/responses", "json", "", "event: response.completed\n"},
	}
	for _, tt := range tests {
		t.Run(tt.dir, func(t *testing.T) {
			dir := filepath.Join("testdata", tt.dir)
			b, err := Load(dir)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			url := startBackend(t, b)

			for _, n := range []string{"001", "002"} {
				want := readFile(t, filepath.Join(dir, n+".response."+tt.ext))
				resp, got := post(t, url+tt.path, readFile(t, filepath.Join(dir, n+".request.json")))

				if resp.StatusCode != http.StatusOK {
					t.Errorf("%s: status = %d, want 200", n, resp.StatusCode)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s: body not byte-identical:\n got: %q\nwant: %q", n, got, want)
				}
				if !bytes.Contains(got, []byte(tt.marker)) {
					t.Errorf("%s: body lacks %q", n, tt.marker)
				}
				if ct := resp.Header.Get("Content-Type"); ct != tt.contentType {
					t.Errorf("%s: Content-Type = %q, want %q", n, ct, tt.contentType)
				}
			}
			if m := b.Misses(); len(m) != 0 {
				t.Errorf("Misses = %v, want none", m)
			}
		})
	}
}

// flushRecorder notes what had been written at each flush.
type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed []int
}

func (f *flushRecorder) Flush() { f.flushed = append(f.flushed, f.Body.Len()) }

func TestStreamsAreFlushedFrameByFrame(t *testing.T) {
	frames := []string{"data: {\"i\":0}\n\n", "data: {\"i\":1}\r\n\r\n", "data: [DONE]\n\n"}
	body := strings.Join(frames, "")
	b := New(Exchange{Method: "POST", URL: "/v1/messages", Request: []byte(`{}`), Response: []byte(body)})

	w := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	b.ServeHTTP(w, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{}`)))

	if w.Body.String() != body {
		t.Errorf("body = %q, want %q", w.Body, body)
	}
	want := []int{len(frames[0]), len(frames[0]) + len(frames[1])}
	if len(w.flushed) != 2 || w.flushed[0] != want[0] || w.flushed[1] != want[1] {
		t.Errorf("flushed at %v, want %v", w.flushed, want)
	}
}

func TestFingerprintNormalization(t *testing.T) {
	base := []byte(`{"model":"m","stream":true,"metadata":{"user_id":"a"},"prompt_cache_key":"a","client_metadata":{"id":"a"},"input":[1.0]}`)
	key := fingerprint(target("POST", "/responses?a=1&b=2"), canonical(base))

	same := []struct {
		name, method, url, body string
	}{
		{"key order and whitespace", "POST", "/responses?a=1&b=2", `{ "input": [1.0], "stream": true,
			"model": "m" }`},
		{"session identifiers", "POST", "/responses?a=1&b=2", `{"model":"m","stream":true,"metadata":{"user_id":"b"},"prompt_cache_key":"b","client_metadata":{"id":"b"},"input":[1.0]}`},
		{"query order", "POST", "/responses?b=2&a=1", string(base)},
		{"host", "POST", "http://127.0.0.1:9/responses?a=1&b=2", string(base)},
	}
	for _, tt := range same {
		if got := fingerprint(target(tt.method, tt.url), canonical([]byte(tt.body))); got != key {
			t.Errorf("%s: fingerprint changed", tt.name)
		}
	}

	different := []struct {
		name, method, url, body string
	}{
		{"method", "PUT", "/responses?a=1&b=2", string(base)},
		{"path", "POST", "/v1/responses?a=1&b=2", string(base)},
		{"query", "POST", "/responses?a=1", string(base)},
		{"model", "POST", "/responses?a=1&b=2", `{"model":"n","stream":true,"input":[1.0]}`},
		{"stream", "POST", "/responses?a=1&b=2", `{"model":"m","stream":false,"input":[1.0]}`},
		{"nested metadata stays", "POST", "/responses?a=1&b=2", `{"model":"m","stream":true,"input":[{"metadata":1}]}`},
		{"number spelling", "POST", "/responses?a=1&b=2", `{"model":"m","stream":true,"input":[1]}`},
	}
	for _, tt := range different {
		if got := fingerprint(target(tt.method, tt.url), canonical([]byte(tt.body))); got == key {
			t.Errorf("%s: fingerprint did not change", tt.name)
		}
	}
}

func TestNonJSONBodiesCompareAsBytes(t *testing.T) {
	for _, body := range []string{"\x28\xb5\x2f\xfd binary", `{"a":1}{"a":2}`, `{"a":1`} {
		if got := canonical([]byte(body)); string(got) != body {
			t.Errorf("canonical(%q) = %q", body, got)
		}
	}
	if got := canonical(nil); len(got) != 0 {
		t.Errorf("canonical(nil) = %q", got)
	}
}

func TestMissIsAClearError(t *testing.T) {
	b := New(Exchange{
		Method:   "POST",
		URL:      "/v1/messages",
		Request:  []byte(`{"model":"recorded-model","messages":[]}`),
		Response: []byte("nope"),
	})
	url := startBackend(t, b)

	resp, got := post(t, url+"/v1/messages", []byte(`{"model":"other-model","messages":[]}`))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
	if resp.Header.Get(MissHeader) != "replay-miss" {
		t.Errorf("%s = %q", MissHeader, resp.Header.Get(MissHeader))
	}

	var body struct {
		Type  string
		Error struct{ Type, Message string }
	}
	if err := json.Unmarshal(got, &body); err != nil {
		t.Fatalf("error body is not JSON: %v: %s", err, got)
	}
	if body.Type != "error" || body.Error.Type != "replay_miss" {
		t.Errorf("error shape = %+v", body)
	}
	for _, want := range []string{"POST /v1/messages", "other-model", "recorded-model"} {
		if !strings.Contains(body.Error.Message, want) {
			t.Errorf("message lacks %q: %s", want, body.Error.Message)
		}
	}

	misses := b.Misses()
	if len(misses) != 1 || misses[0].Error() != body.Error.Message {
		t.Errorf("Misses = %v", misses)
	}
}

func TestMissOnAnUnknownEndpointListsWhatWasRecorded(t *testing.T) {
	b := New(Exchange{Method: "POST", URL: "/v1/messages", Request: []byte(`{}`)})
	url := startBackend(t, b)

	post(t, url+"/responses", []byte(`{}`))
	m := b.Misses()
	if len(m) != 1 || !strings.Contains(m[0].Reason, "POST /v1/messages") {
		t.Errorf("Misses = %v", m)
	}
}

func TestSameRequestReplaysInOrderThenRepeats(t *testing.T) {
	req := []byte(`{"model":"m"}`)
	b := New(
		Exchange{Method: "POST", URL: "/v1/messages", Request: req, Status: http.StatusTooManyRequests, Response: []byte("slow down")},
		Exchange{Method: "POST", URL: "/v1/messages", Request: req, Response: []byte("ok")},
	)
	url := startBackend(t, b)

	want := []struct {
		status int
		body   string
	}{
		{http.StatusTooManyRequests, "slow down"},
		{http.StatusOK, "ok"},
		{http.StatusOK, "ok"},
	}
	for i, w := range want {
		resp, got := post(t, url+"/v1/messages", req)
		if resp.StatusCode != w.status || string(got) != w.body {
			t.Errorf("request %d: got %d %q, want %d %q", i, resp.StatusCode, got, w.status, w.body)
		}
	}
}

func TestConcurrentRequests(t *testing.T) {
	req := []byte(`{"model":"m"}`)
	b := New(Exchange{Method: "POST", URL: "/v1/messages", Request: req, Response: []byte("ok")})
	url := startBackend(t, b)

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post(url+"/v1/messages", "application/json", bytes.NewReader(req))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			http.Post(url+"/nowhere", "application/json", nil)
		}()
	}
	wg.Wait()
	if n := len(b.Misses()); n != 8 {
		t.Errorf("%d misses, want 8", n)
	}
}

// TestLoadReadsWhatTheRecorderWrites pins this package's reading of the format
// against the code that writes it, which it deliberately doesn't import outside
// tests. It covers what a live session produces and a fixture might not: a
// session killed before its last response, and a stream with no Content-Type.
func TestLoadReadsWhatTheRecorderWrites(t *testing.T) {
	rec, err := record.New(t.TempDir(), "claude", "test")
	if err != nil {
		t.Fatal(err)
	}

	ex := rec.Begin("POST", "/responses", http.Header{"Authorization": {"Bearer fake"}}, []byte(`{"n":1}`))
	w := ex.ResponseWriter(http.StatusOK, http.Header{"X-Marker": {"yes"}})
	io.WriteString(w, "data: {}\n\n")
	w.Close()

	rec.Begin("POST", "/responses", nil, []byte(`{"n":2}`)) // never answered

	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	b, err := Load(rec.Dir())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	url := startBackend(t, b)

	resp, got := post(t, url+"/responses", []byte(`{"n":1}`))
	if string(got) != "data: {}\n\n" || resp.Header.Get("X-Marker") != "yes" {
		t.Errorf("got %q, header %v", got, resp.Header)
	}
	if _, ok := resp.Header["Content-Type"]; ok {
		t.Errorf("Content-Type = %q, but none was recorded", resp.Header.Get("Content-Type"))
	}

	resp, _ = post(t, url+"/responses", []byte(`{"n":2}`))
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unanswered exchange: status = %d, want a miss", resp.StatusCode)
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("Load of a directory with no index: want an error")
	}
	if _, err := Load(); err == nil {
		t.Error("Load of nothing: want an error")
	}

	unanswered := t.TempDir()
	line := `{"seq":1,"type":"request","method":"POST","url":"/x","body_file":"001.request.json"}` + "\n"
	if err := os.WriteFile(filepath.Join(unanswered, exchangeLogName), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(unanswered); err == nil {
		t.Error("Load of a recording with nothing to serve: want an error")
	}

	missing := t.TempDir()
	line += `{"seq":1,"type":"response","status":200,"body_file":"001.response.sse"}` + "\n"
	if err := os.WriteFile(filepath.Join(missing, exchangeLogName), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(missing); err == nil {
		t.Error("Load with its body files gone: want an error")
	}
}

func TestLoadToleratesATornLastLineOnly(t *testing.T) {
	req := `{"seq":1,"type":"request","method":"POST","url":"/x","body_file":"001.request.json"}` + "\n"
	resp := `{"seq":1,"type":"response","status":200,"body_file":"001.response.sse"}` + "\n"
	write := func(index string) string {
		dir := t.TempDir()
		for name, content := range map[string]string{
			exchangeLogName: index, "001.request.json": `{"n":1}`, "001.response.sse": "data: {}\n\n",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}

	// The session died partway through writing the next request's line.
	for _, torn := range []string{`{"seq":2,"type":"requ`, `{"seq":2,"type":"request","method":"PO`, `{`} {
		b, err := Load(write(req + resp + torn))
		if err != nil {
			t.Fatalf("torn last line %q: %v", torn, err)
		}
		if _, got := post(t, startBackend(t, b)+"/x", []byte(`{"n":1}`)); string(got) != "data: {}\n\n" {
			t.Errorf("torn last line: replayed %q", got)
		}
	}

	// A whole line that does not parse is damage, last or not, and so is a tear
	// with lines after it.
	for name, index := range map[string]string{
		"damage before the end":   req + `{"seq":2,"type":"requ` + "\n" + resp,
		"damaged line, newline":   req + resp + `{"seq":2,"type":"requ` + "\n",
		"damage first":            "garbage\n" + req + resp,
		"damage then a torn tail": req + "garbage\n" + resp + `{"seq":2`,
	} {
		if _, err := Load(write(index)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// TestFixturesHoldNothingReal guards the rule that keeps real traffic out of
// git: bodies are recorded unredacted, and a leaked key can't be taken back.
func TestFixturesHoldNothingReal(t *testing.T) {
	bad := regexp.MustCompile(`sk-ant-|sk-[A-Za-z0-9_-]{20,}|Bearer\s+ey|/Users/|/home/`)
	seen := 0
	err := filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		seen++
		data := readFile(t, path)
		if m := bad.Find(data); m != nil {
			t.Errorf("%s holds %q", path, m)
		}
		if d.Name() != exchangeLogName {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		for dec.More() {
			var ev indexEvent
			if err := dec.Decode(&ev); err != nil {
				return err
			}
			for name, values := range ev.Header {
				if record.IsCredentialHeader(name) && (len(values) != 1 || values[0] != "[REDACTED]") {
					t.Errorf("%s: header %s is not redacted", path, name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no fixtures found")
	}
}

func TestScriptServesInOrderWhateverIsAsked(t *testing.T) {
	b := Script(Exchange{Response: []byte("one")}, Exchange{Status: 500, Response: []byte("two")})
	srv := httptest.NewServer(b)
	defer srv.Close()
	post := func(body string) (int, string) {
		t.Helper()
		resp, err := http.Post(srv.URL+"/x", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(got)
	}
	if code, got := post(`{"a":1}`); code != 200 || got != "one" {
		t.Fatalf("%d %q", code, got)
	}
	if code, got := post(`{"b":2}`); code != 500 || got != "two" {
		t.Fatalf("%d %q", code, got)
	}
	if code, _ := post(`{"c":3}`); code == 200 {
		t.Fatal("served past the end of the script")
	}
	if len(b.Misses()) != 1 {
		t.Fatalf("%v", b.Misses())
	}
	if got := b.Requests(); len(got) != 3 || string(got[1]) != `{"b":2}` {
		t.Fatalf("%q", got)
	}
}
