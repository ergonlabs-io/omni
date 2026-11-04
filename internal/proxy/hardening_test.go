package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/record"
)

// hardenedProxy starts a proxy in front of up. A nil rec or rt leaves that
// layer out, as a launch without it would.
func hardenedProxy(t *testing.T, up string, rec *record.Recorder, rt *Router) *Server {
	t.Helper()
	u, err := url.Parse(up)
	if err != nil {
		t.Fatal(err)
	}
	var extra []RawMiddleware
	if rt != nil {
		extra = append(extra, RoutingMiddleware(rt))
	}
	s, err := New(Config{Upstream: u, Recorder: rec, ExtraMiddleware: extra})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})
	return s
}

// everyFile returns the whole of a session directory as one string, so a
// secret can be looked for wherever it landed.
func everyFile(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		b.WriteString(p + ":\n" + string(data) + "\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func newRecorder(t *testing.T, opts ...record.Option) *record.Recorder {
	t.Helper()
	rec, err := record.New(t.TempDir(), "claude", "test", opts...)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func staticJSON(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func do(t *testing.T, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// An informational response is not the exchange's response. With a recorder
// in the way, a 103 used to latch the status, so a 429 reached the client as
// an implicit 200 and an agent never backed off.
func TestInformationalResponseKeepsFinalStatus(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", "</hint>; rel=preload")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"type":"rate_limit_error"}}`)
	}))
	defer up.Close()

	rec := newRecorder(t)
	s := hardenedProxy(t, up.URL, rec, nil)
	req, _ := http.NewRequest("POST", s.URL()+"/v1/messages", strings.NewReader(`{}`))
	resp, body := do(t, req)
	rec.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("client saw %d, upstream said 429", resp.StatusCode)
	}
	if !strings.Contains(body, "rate_limit_error") {
		t.Errorf("body = %q", body)
	}
	idx, err := os.ReadFile(filepath.Join(rec.Dir(), "exchanges.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(idx), `"status":429`) || strings.Contains(string(idx), `"status":103`) {
		t.Errorf("recorded status is not the final one:\n%s", idx)
	}
	if strings.Contains(string(idx), "rel=preload") {
		t.Errorf("the early hint's headers were recorded as the response's:\n%s", idx)
	}
}

// The ledger only reads a 2xx body, so a 200 stream behind an early hint used
// to lose its usage as well.
func TestInformationalResponseKeepsUsage(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"model":"m","usage":{"input_tokens":7,"output_tokens":9}}`)
	}))
	defer up.Close()

	rec := newRecorder(t)
	s := hardenedProxy(t, up.URL, rec, nil)
	req, _ := http.NewRequest("POST", s.URL()+"/v1/messages", strings.NewReader(`{"model":"m"}`))
	resp, _ := do(t, req)
	rec.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("client saw %d", resp.StatusCode)
	}
	usage, err := os.ReadFile(filepath.Join(rec.Dir(), "usage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(usage), `"status":200`) {
		t.Errorf("usage row has the wrong status:\n%s", usage)
	}
}

// One predicate decides what is redacted and what is stripped, so each of
// these is checked on both sides of it.
func TestCredentialFamiliesReachNeitherDiskNorThirdParty(t *testing.T) {
	const fake = "FAKE-SECRET-1234567890"
	var (
		mu    sync.Mutex
		got   http.Header
		query string
	)
	third := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got, query = r.Header.Clone(), r.URL.RawQuery
		mu.Unlock()
		io.WriteString(w, `{}`)
	}))
	defer third.Close()
	home := staticJSON(`{}`)
	defer home.Close()

	rec := newRecorder(t)
	rt := NewRouter([]Rule{{Match: "m", Backend: &Backend{Name: "third", URL: mustParse(t, third.URL), APIKey: "BACKEND-KEY"}}})
	s := hardenedProxy(t, home.URL, rec, rt)

	names := []string{
		"Api-Key", "Proxy-Authorization", "X-Auth-Token", "X-Amz-Security-Token",
		"X-Access-Token", "Authentication", "X_api_key",
	}
	req, _ := http.NewRequest("POST",
		s.URL()+"/v1/messages?beta=true&key="+fake+"-QUERY&api_key="+fake+"-QUERY2&x=1",
		strings.NewReader(`{"model":"m"}`))
	for _, n := range names {
		req.Header[n] = []string{fake + "-" + n}
	}
	do(t, req)
	rec.Close()

	disk := everyFile(t, rec.Dir())
	if strings.Contains(disk, fake) {
		t.Errorf("a credential reached disk:\n%s", disk)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, n := range names {
		if v := got[http.CanonicalHeaderKey(n)]; len(v) != 0 {
			t.Errorf("%s reached the third party: %q", n, v)
		}
	}
	if query != "beta=true&x=1" {
		t.Errorf("third party saw query %q, want the agent's own parameters only", query)
	}
	if !strings.Contains(disk, `beta=true\u0026key=[REDACTED]\u0026api_key=[REDACTED]\u0026x=1`) {
		t.Errorf("recorded URL does not keep the query's shape:\n%s", disk)
	}
}

// Going back to the host the agent chose crosses no boundary, so the query
// survives, on an unclaimed request and a same-host backend alike.
func TestQueryCredentialsStayOnTheAgentsOwnHost(t *testing.T) {
	const query = "beta=true&key=FAKE-KEY"
	var (
		mu   sync.Mutex
		seen []string
	)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RawQuery)
		mu.Unlock()
		io.WriteString(w, `{}`)
	}))
	defer up.Close()
	u := mustParse(t, up.URL)
	rt := NewRouter([]Rule{{Match: "own", Backend: &Backend{Name: "own", URL: u, PreserveAuth: true}}})
	s := hardenedProxy(t, up.URL, nil, rt)

	for _, model := range []string{"unclaimed", "own"} {
		req, _ := http.NewRequest("POST", s.URL()+"/v1/messages?"+query, strings.NewReader(`{"model":"`+model+`"}`))
		do(t, req)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0] != query || seen[1] != query {
		t.Errorf("upstream saw %q, want %q twice", seen, query)
	}
}

func TestOAuthBodiesAreWithheld(t *testing.T) {
	up := staticJSON(`{"access_token":"FAKE-ACCESS","refresh_token":"FAKE-REFRESH-RESP","expires_in":3600}`)
	defer up.Close()

	cases := []struct {
		name, path, contentType, body string
	}{
		{"token path", "/v1/oauth/token", "application/json", `{"grant_type":"refresh_token","refresh_token":"FAKE-REFRESH-REQ"}`},
		{"unknown path, JSON", "/v1/signin", "application/json", `{"refresh_token":"FAKE-REFRESH-REQ"}`},
		{"unknown path, form", "/v1/signin", "application/x-www-form-urlencoded", `grant_type=refresh_token&refresh_token=FAKE-REFRESH-REQ`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newRecorder(t)
			s := hardenedProxy(t, up.URL, rec, nil)
			req, _ := http.NewRequest("POST", s.URL()+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			resp, body := do(t, req)
			rec.Close()

			if resp.StatusCode != 200 || !strings.Contains(body, "FAKE-ACCESS") {
				t.Errorf("the agent's own response changed: %d %q", resp.StatusCode, body)
			}
			disk := everyFile(t, rec.Dir())
			if strings.Contains(disk, "FAKE-") {
				t.Errorf("a token reached disk:\n%s", disk)
			}
			if strings.Count(disk, `"body_withheld":true`) != 2 {
				t.Errorf("the index does not say the bodies were withheld:\n%s", disk)
			}
		})
	}
}

// A model call stays byte-exact, whatever its prompt talks about, and a session
// that opted out of redaction has asked for everything.
func TestWithheldBodiesAreOnlyOAuthInARedactedSession(t *testing.T) {
	up := staticJSON(`{"ok":true}`)
	defer up.Close()

	const prompt = `{"model":"m","refresh_token":"mentioned in a prompt"}`
	rec := newRecorder(t)
	s := hardenedProxy(t, up.URL, rec, nil)
	req, _ := http.NewRequest("POST", s.URL()+"/v1/messages", strings.NewReader(prompt))
	do(t, req)
	rec.Close()
	if disk := everyFile(t, rec.Dir()); !strings.Contains(disk, "mentioned in a prompt") {
		t.Errorf("a model call's body was withheld:\n%s", disk)
	}

	rec = newRecorder(t, record.WithRedaction(false))
	s = hardenedProxy(t, up.URL, rec, nil)
	req, _ = http.NewRequest("POST", s.URL()+"/oauth/token", strings.NewReader(`{"refresh_token":"FAKE-REFRESH"}`))
	do(t, req)
	rec.Close()
	if disk := everyFile(t, rec.Dir()); !strings.Contains(disk, "FAKE-REFRESH") {
		t.Errorf("redact = false still withheld the body:\n%s", disk)
	}
}

// homeAndLocal starts a default upstream that logs every request it gets, and
// a local backend.
func homeAndLocal(t *testing.T) (home *httptest.Server, local *url.URL, hits func() []string) {
	t.Helper()
	var (
		mu   sync.Mutex
		seen []string
	)
	home = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" auth="+r.Header.Get("Authorization"))
		mu.Unlock()
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(home.Close)
	back := staticJSON(`{}`)
	t.Cleanup(back.Close)
	return home, mustParse(t, back.URL), func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func gzipped(t *testing.T, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := io.WriteString(zw, body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func postAsAgent(t *testing.T, base, path string, body []byte, encoding string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer FAKE-AGENT-TOKEN")
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	resp, _ := do(t, req)
	return resp
}

// match = "*" means nothing goes to the default upstream, and the agent's
// token least of all.
func TestCatchAllRouteHoldsWithoutAReadableModel(t *testing.T) {
	const body = `{"model":"gpt-x","input":"private conversation"}`
	home, local, hits := homeAndLocal(t)
	rt := NewRouter([]Rule{{Match: "*", Backend: &Backend{Name: "local-only", URL: local}}})
	s := hardenedProxy(t, home.URL, nil, rt)

	cases := []struct {
		name, path string
		body       []byte
		encoding   string
	}{
		{"responses", "/responses", []byte(body), ""},
		{"compact", "/responses/compact", []byte(body), ""},
		{"compact under v1", "/v1/responses/compact", []byte(body), ""},
		{"compressed", "/responses", gzipped(t, body), "gzip"},
		{"compressed compact", "/responses/compact", gzipped(t, body), "gzip"},
		{"zstd", "/responses", []byte("\x28\xb5\x2f\xfd not json"), "zstd"},
		{"no model", "/responses", []byte(`{"input":"private conversation"}`), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if resp := postAsAgent(t, s.URL(), tc.path, tc.body, tc.encoding); resp.StatusCode != 200 {
				t.Errorf("status = %d, want the backend's 200", resp.StatusCode)
			}
			if got := hits(); len(got) != 0 {
				t.Errorf("reached the default upstream: %v", got)
			}
		})
	}
}

// When the catch-all can't be applied exactly, the request stops at omni.
func TestUnreadableRequestIsRefusedWhenACatchAllCantBeHonored(t *testing.T) {
	const body = `{"model":"gpt-x","input":"private conversation"}`
	home, local, hits := homeAndLocal(t)
	backend := &Backend{Name: "local-only", URL: local}

	cases := []struct {
		name  string
		rules []Rule
	}{
		{"an earlier rule might have applied", []Rule{{Match: "gpt-mini", Backend: backend}, {Match: "*", Backend: backend}}},
		{"its rewrite can't be made", []Rule{{Match: "*", Model: "local-model", Backend: backend}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := hardenedProxy(t, home.URL, nil, NewRouter(tc.rules))
			resp := postAsAgent(t, s.URL(), "/responses", gzipped(t, body), "gzip")
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Errorf("status = %d", resp.StatusCode)
			}
			if resp.Header.Get(OmniErrorHeader) == "" {
				t.Errorf("a refusal of omni's own has no %s header", OmniErrorHeader)
			}
			if got := hits(); len(got) != 0 {
				t.Errorf("reached the default upstream: %v", got)
			}
		})
	}
}

// Without a catch-all naming a backend, nothing has promised to keep a request
// from the default upstream, so a body omni can't read still goes through.
func TestUnreadableRequestStillFailsOpenWithoutACatchAll(t *testing.T) {
	const body = `{"model":"gpt-x"}`
	home, local, hits := homeAndLocal(t)
	cases := []struct {
		name  string
		rules []Rule
	}{
		{"narrow rule", []Rule{{Match: "gpt-mini", Backend: &Backend{Name: "local", URL: local}}}},
		{"rename only", []Rule{{Match: "*", Model: "other"}}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := hardenedProxy(t, home.URL, nil, NewRouter(tc.rules))
			if resp := postAsAgent(t, s.URL(), "/responses", gzipped(t, body), "gzip"); resp.StatusCode != 200 {
				t.Errorf("status = %d", resp.StatusCode)
			}
			if got := hits(); len(got) != i+1 {
				t.Errorf("default upstream hits = %v", got)
			}
		})
	}
}

// A web page reaching the listener, by DNS rebinding or a plain cross-origin
// fetch, must not get the backend's key spent on its behalf.
func TestProxyServesLocalCallersOnly(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
	)
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		io.WriteString(w, `{"answer":"from the paid backend"}`)
	}))
	defer back.Close()
	home := staticJSON(`{}`)
	defer home.Close()
	rt := NewRouter([]Rule{{Match: "*", Backend: &Backend{Name: "paid", URL: mustParse(t, back.URL), APIKey: "sk-FAKE-BACKEND-KEY"}}})
	s := hardenedProxy(t, home.URL, nil, rt)
	port := s.Addr()[strings.LastIndexByte(s.Addr(), ':'):]

	cases := []struct {
		name, host, origin string
		allowed            bool
	}{
		{"as launched", "", "", true},
		{"localhost", "localhost" + port, "", true},
		{"localhost, any case", "LocalHost" + port, "", true},
		{"ipv6", "[::1]" + port, "", true},
		{"no port", "127.0.0.1", "", true},
		{"own origin", "", "http://" + s.Addr(), true},

		{"rebound name", "attacker.example" + port, "", false},
		{"rebound name, no port", "attacker.example", "", false},
		{"localhost as a prefix", "localhost.attacker.example" + port, "", false},
		{"subdomain of localhost", "attacker.localhost" + port, "", false},
		{"cross origin", "", "https://attacker.example", false},
		{"another local origin", "", "http://localhost:3000", false},
		{"opaque origin", "", "null", false},
		{"both", "attacker.example", "https://attacker.example", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			before := calls
			mu.Unlock()

			req, _ := http.NewRequest("POST", s.URL()+"/v1/messages", strings.NewReader(`{"model":"anything"}`))
			req.Header.Set("Content-Type", "text/plain")
			if tc.host != "" {
				req.Host = tc.host
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			resp, body := do(t, req)

			mu.Lock()
			reached := calls > before
			mu.Unlock()
			if reached != tc.allowed {
				t.Errorf("reached backend = %v, want %v (status %d)", reached, tc.allowed, resp.StatusCode)
			}
			if !tc.allowed {
				if resp.StatusCode != http.StatusForbidden || resp.Header.Get(OmniErrorHeader) == "" {
					t.Errorf("refusal: status %d, %s = %q", resp.StatusCode, OmniErrorHeader, resp.Header.Get(OmniErrorHeader))
				}
				if body != "" {
					t.Errorf("refusal has a body: %q", body)
				}
			}
		})
	}
}

// A refused request gets no further than the listener, so it can't fill a
// recording either.
func TestRefusedCallerIsNotRecorded(t *testing.T) {
	up := staticJSON(`{}`)
	defer up.Close()
	rec := newRecorder(t)
	s := hardenedProxy(t, up.URL, rec, nil)
	req, _ := http.NewRequest("POST", s.URL()+"/v1/messages", strings.NewReader(`{"model":"m"}`))
	req.Host = "attacker.example"
	do(t, req)
	if n := rec.Exchanges(); n != 0 {
		t.Errorf("recorded %d exchanges", n)
	}
	rec.Close()
}

func TestRouteFailureNeverQuotesACredential(t *testing.T) {
	const (
		apiKey = "sk-ant-FAKE-AGENT-KEY"
		bearer = "FAKE-BEARER-TOKEN-VALUE"
		param  = "FAKE-QUERY-CREDENTIAL"
	)
	echo := func(tc string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			switch tc {
			case "x-api-key":
				io.WriteString(w, `{"error":"bad key `+r.Header.Get("x-api-key")+`"}`)
			case "bearer":
				io.WriteString(w, `{"error":"bad token `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`"}`)
			case "query":
				io.WriteString(w, `{"error":"bad key `+r.URL.Query().Get("key")+`"}`)
			case "masked":
				io.WriteString(w, `{"error":"Incorrect API key provided: sk-ant-FAKE***-KEY"}`)
			}
		}))
	}

	for _, tc := range []string{"x-api-key", "bearer", "query", "masked"} {
		t.Run(tc, func(t *testing.T) {
			up := echo(tc)
			defer up.Close()
			fr := &failRecorder{}
			s := startFailProxy(t, mustParse(t, up.URL), []Rule{{Match: "*", Model: "other"}}, fr)

			req, _ := http.NewRequest("POST", s.URL()+"/v1/messages?key="+param, strings.NewReader(`{"model":"m"}`))
			req.Header.Set("x-api-key", apiKey)
			req.Header.Set("Authorization", "Bearer "+bearer)
			resp, body := do(t, req)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			if !strings.Contains(body, "error") {
				t.Errorf("the client's body changed: %q", body)
			}
			got := fr.all()
			if len(got) != 1 {
				t.Fatalf("failures = %d", len(got))
			}
			if strings.Contains(got[0].Body, "FAKE") {
				t.Errorf("diagnostic quotes a credential: %q", got[0].Body)
			}
			if !strings.Contains(got[0].Body, "[redacted]") {
				t.Errorf("diagnostic = %q", got[0].Body)
			}
		})
	}
}

// What the header rule already got right stays right: any case, several values,
// both directions, and no file readable by anyone else.
func TestSessionFilesHoldNoCredentialsAndStayPrivate(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Set-Cookie", "a=FAKE-SC-1")
		w.Header().Add("Set-Cookie", "b=FAKE-SC-2")
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {}\n\n")
	}))
	defer up.Close()

	rec, err := record.New(t.TempDir(), "codex", "test")
	if err != nil {
		t.Fatal(err)
	}
	s := hardenedProxy(t, up.URL, rec, nil)
	req, _ := http.NewRequest("POST", s.URL()+"/v1/responses", strings.NewReader(`{"model":"m","stream":true}`))
	req.Header["authorization"] = []string{"Bearer FAKE-A1", "Bearer FAKE-A2"}
	req.Header["X-API-KEY"] = []string{"FAKE-X"}
	req.Header["cookie"] = []string{"c=FAKE-C"}
	req.Header["CHATGPT-ACCOUNT-ID"] = []string{"FAKE-ACCT"}
	req.Header["x-goog-api-key"] = []string{"FAKE-G"}
	do(t, req)
	rec.Close()

	if disk := everyFile(t, rec.Dir()); strings.Contains(disk, "FAKE-") {
		t.Errorf("a credential reached disk:\n%s", disk)
	}
	err = filepath.Walk(rec.Dir(), func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		m := fi.Mode().Perm()
		if (fi.IsDir() && m != 0o700) || (!fi.IsDir() && m != 0o600) {
			t.Errorf("%s is %o", p, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A catch-all that names a backend covers every request, not only the ones omni
// can read a model from: a GET, a WebSocket upgrade, /v1/embeddings.
func TestCatchAllRouteCoversRequestsWithNoModel(t *testing.T) {
	requests := []struct {
		name, method, path string
		header             map[string]string
		body               string
	}{
		{"GET", "GET", "/v1/models", nil, ""},
		{"WebSocket upgrade", "GET", "/responses", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13"}, ""},
		{"embeddings", "POST", "/v1/embeddings", nil, `{"model":"text-embedding","input":"private conversation"}`},
	}
	run := func(t *testing.T, rules []Rule) (statuses []int, home, backend []string) {
		var mu sync.Mutex
		saw := func(into *[]string) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				*into = append(*into, r.Method+" "+r.URL.Path+" auth="+r.Header.Get("Authorization"))
				mu.Unlock()
				io.WriteString(w, `{}`)
			}
		}
		homeSrv := httptest.NewServer(saw(&home))
		defer homeSrv.Close()
		backSrv := httptest.NewServer(saw(&backend))
		defer backSrv.Close()
		for i := range rules {
			if rules[i].Backend != nil {
				rules[i].Backend.URL = mustParse(t, backSrv.URL)
			}
		}
		s := hardenedProxy(t, homeSrv.URL, nil, NewRouter(rules))
		for _, tc := range requests {
			req, _ := http.NewRequest(tc.method, s.URL()+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer FAKE-AGENT-TOKEN")
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			resp.Body.Close()
			statuses = append(statuses, resp.StatusCode)
		}
		mu.Lock()
		defer mu.Unlock()
		return statuses, slices.Clone(home), slices.Clone(backend)
	}

	t.Run("first rule, no model: they go to the backend", func(t *testing.T) {
		statuses, home, backend := run(t, []Rule{{Match: "*", Backend: &Backend{Name: "local-only", APIKey: "FAKE-BACKEND-KEY"}}})
		if len(home) != 0 {
			t.Errorf("reached the default upstream: %v", home)
		}
		if len(backend) != len(requests) {
			t.Fatalf("backend saw %v", backend)
		}
		for i, got := range backend {
			if strings.Contains(got, "FAKE-AGENT-TOKEN") || !strings.Contains(got, "FAKE-BACKEND-KEY") {
				t.Errorf("%s reached the backend as %q", requests[i].name, got)
			}
		}
		_ = statuses
	})

	t.Run("a catch-all that can't be applied refuses them", func(t *testing.T) {
		for name, rules := range map[string][]Rule{
			"an earlier rule":  {{Match: "gpt-mini", Backend: &Backend{Name: "a"}}, {Match: "*", Backend: &Backend{Name: "b"}}},
			"rewrites a model": {{Match: "*", Model: "local-model", Backend: &Backend{Name: "a"}}},
		} {
			statuses, home, backend := run(t, rules)
			if len(home)+len(backend) != 0 {
				t.Errorf("%s: home %v, backend %v", name, home, backend)
			}
			for i, status := range statuses {
				if status != http.StatusUnsupportedMediaType {
					t.Errorf("%s: %s = %d, want a refusal", name, requests[i].name, status)
				}
			}
		}
	})

	t.Run("without a catch-all naming a backend, they go to the default upstream", func(t *testing.T) {
		for name, rules := range map[string][]Rule{
			"narrow rule": {{Match: "gpt-mini", Backend: &Backend{Name: "a"}}},
			"rename only": {{Match: "*", Model: "other"}},
		} {
			_, home, backend := run(t, rules)
			if len(home) != len(requests) || len(backend) != 0 {
				t.Errorf("%s: home %v, backend %v", name, home, backend)
			}
		}
	})
}
