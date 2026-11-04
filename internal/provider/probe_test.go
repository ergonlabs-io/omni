package provider

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
)

const probeKey = "test-gateway-key-not-real"

// mockGateway answers on loopback only, as httptest does. A nil handler for a path
// means 404.
type mockGateway struct {
	models, call http.HandlerFunc
	got          []*http.Request
}

func (m *mockGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.got = append(m.got, r)
	h := http.NotFound
	switch {
	case r.URL.Path == "/v1/models" && m.models != nil:
		h = m.models
	case (r.URL.Path == "/v1/messages" || r.URL.Path == "/v1/responses") && m.call != nil:
		h = m.call
	}
	h(w, r)
}

func modelList(ids ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		var rows []string
		for _, id := range ids {
			rows = append(rows, `{"id":"`+id+`"}`)
		}
		io.WriteString(w, `{"data":[`+strings.Join(rows, ",")+`]}`)
	}
}

func streaming(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"usage\":{}}}\n\n")
}

func status(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

func probeOf(t *testing.T, m *mockGateway, model string) ProbeResult {
	t.Helper()
	srv := httptest.NewServer(m)
	defer srv.Close()
	p, err := NewAnthropic(Options{BaseURL: srv.URL, APIKey: probeKey})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	return Probe(ctx, p, model)
}

func TestProbeSaysWhatItFound(t *testing.T) {
	apiError := func(code int, kind string) http.HandlerFunc {
		return status(code, `{"type":"error","error":{"type":"`+kind+`","message":"nope"}}`)
	}
	for name, c := range map[string]struct {
		m     mockGateway
		model string
		want  ProbeOutcome
	}{
		"lists and answers":    {mockGateway{models: modelList("m1", "m2"), call: streaming}, "", ProbeOK},
		"no list, model named": {mockGateway{call: streaming}, "typed", ProbeOK},
		"no list, no model":    {mockGateway{call: streaming}, "", ProbeNoModels},
		"an empty list":        {mockGateway{models: modelList(), call: streaming}, "", ProbeNoModels},
		"nothing at that URL":  {mockGateway{}, "m1", ProbeNotFound},
		"a bad key, listing":   {mockGateway{models: status(401, `{}`)}, "", ProbeBadKey},
		"a bad key, calling":   {mockGateway{call: apiError(401, "authentication_error")}, "m1", ProbeBadKey},
		"a list not allowed":   {mockGateway{models: status(403, `{}`)}, "", ProbeNoModels},
		"lists, no such path":  {mockGateway{models: modelList("m1")}, "", ProbeWrongStyle},
		"a web page": {mockGateway{models: modelList("m1"), call: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>")
		}}, "", ProbeWrongStyle},
		"no such model":   {mockGateway{models: modelList("m1"), call: status(404, `{"type":"error","error":{"type":"not_found_error","message":"model: other"}}`)}, "other", ProbeNoSuchModel},
		"out of credit":   {mockGateway{models: status(402, `{}`)}, "", ProbeBilling},
		"too fast":        {mockGateway{models: modelList("m1"), call: apiError(429, "rate_limit_error")}, "", ProbeBusy},
		"its own failure": {mockGateway{models: status(500, `{}`)}, "", ProbeServerError},
		"a redirect": {mockGateway{models: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://elsewhere.example.com/")
			w.WriteHeader(302)
		}}, "", ProbeRedirected},
	} {
		t.Run(name, func(t *testing.T) {
			m := c.m
			if got := probeOf(t, &m, c.model); got.Outcome != c.want {
				t.Fatalf("got %+v, want %s", got, c.want)
			}
		})
	}
}

func TestProbeListsAndCallsTheFirst(t *testing.T) {
	m := &mockGateway{models: modelList("m1", "m2"), call: streaming}
	got := probeOf(t, m, "")
	if !got.Listed || got.Model != "m1" || strings.Join(got.Models, ",") != "m1,m2" {
		t.Fatalf("%+v", got)
	}
	if len(m.got) != 2 {
		t.Fatalf("made %d calls", len(m.got))
	}
}

func TestProbeSendsTheKeyTheWayTheGatewayWantsIt(t *testing.T) {
	for scheme, check := range map[string]func(http.Header) bool{
		"": func(h http.Header) bool { return h.Get("x-api-key") == probeKey && h.Get("Authorization") == "" },
		config.AuthSchemeBearer: func(h http.Header) bool {
			return h.Get("Authorization") == "Bearer "+probeKey && h.Get("x-api-key") == ""
		},
	} {
		m := &mockGateway{models: modelList("m1"), call: streaming}
		srv := httptest.NewServer(m)
		p, err := NewAnthropic(Options{BaseURL: srv.URL, APIKey: probeKey, AuthScheme: scheme})
		if err != nil {
			t.Fatal(err)
		}
		if got := Probe(context.Background(), p, ""); got.Outcome != ProbeOK {
			t.Fatalf("%+v", got)
		}
		srv.Close()
		for _, r := range m.got {
			if !check(r.Header) {
				t.Fatalf("scheme %q: %s %v", scheme, r.URL.Path, r.Header)
			}
		}
	}
}

func TestProbeOnNothingListening(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	p, err := NewAnthropic(Options{BaseURL: url})
	if err != nil {
		t.Fatal(err)
	}
	if got := Probe(context.Background(), p, "m"); got.Outcome != ProbeUnreachable {
		t.Fatalf("%+v", got)
	}
}

func TestProbeTellsCertificatesFromTheRest(t *testing.T) {
	t.Run("one this machine doesn't trust", func(t *testing.T) {
		srv := httptest.NewTLSServer(&mockGateway{})
		defer srv.Close()
		p, err := NewAnthropic(Options{BaseURL: srv.URL, APIKey: probeKey})
		if err != nil {
			t.Fatal(err)
		}
		if got := Probe(context.Background(), p, "m"); got.Outcome != ProbeCertificate {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("a client certificate wanted", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(&mockGateway{})
		srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
		srv.StartTLS()
		defer srv.Close()
		p, err := NewAnthropic(Options{BaseURL: srv.URL, APIKey: probeKey, HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		if got := Probe(context.Background(), p, "m"); got.Outcome != ProbeClientCert {
			t.Fatalf("%+v", got)
		}
	})
}

// A server can repeat what it was sent. Nothing but model names comes back from it.
func TestProbeTakesNoWordsFromTheServer(t *testing.T) {
	m := &mockGateway{call: status(400, `{"error":{"message":"bad key `+probeKey+`"}}`), models: status(500, probeKey)}
	got := probeOf(t, m, "m1")
	if got.Detail != "" || got.Models != nil {
		t.Fatalf("%+v", got)
	}
	m = &mockGateway{models: modelList("m1"), call: status(400, `{"error":{"message":"bad key `+probeKey+`"}}`)}
	if got := probeOf(t, m, ""); got.Detail != "" {
		t.Fatalf("%+v", got)
	}
}

type refusedKeys struct{}

func (refusedKeys) Key(context.Context) (string, error) { return "", io.ErrUnexpectedEOF }
func (refusedKeys) Reject(string)                       {}

func TestProbeSaysWhenTheHelperGaveNoKey(t *testing.T) {
	srv := httptest.NewServer(&mockGateway{})
	defer srv.Close()
	p, err := NewAnthropic(Options{BaseURL: srv.URL, Keys: refusedKeys{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := Probe(context.Background(), p, "m"); got.Outcome != ProbeKeyHelper || got.Detail == "" {
		t.Fatalf("%+v", got)
	}
}

func TestProbeDropsAReflectedKey(t *testing.T) {
	const reflected = "x-" + probeKey + "-y"
	m := &mockGateway{
		models: func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":[{"id":%q},{"id":%q},{"id":%q},{"id":"gw-small"}]}`, r.Header.Get("x-api-key"), reflected, probeKey[:len(probeKey)-2])
		},
		call: streaming,
	}
	got := probeOf(t, m, "")
	if got.Outcome != ProbeOK || got.Model != "gw-small" || !slices.Equal(got.Models, []string{"gw-small"}) {
		t.Fatalf("%+v", got)
	}
}

func TestProbeDropsAReflectedHelperKey(t *testing.T) {
	const key = "helper-key-not-real-0123"
	srv := httptest.NewServer(&mockGateway{
		models: func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"data":[{"id":%q}]}`, r.Header.Get("x-api-key"))
		},
	})
	defer srv.Close()
	p, err := NewAnthropic(Options{BaseURL: srv.URL, Keys: fixedKey(key)})
	if err != nil {
		t.Fatal(err)
	}
	if got := Probe(context.Background(), p, ""); got.Model != "" || len(got.Models) != 0 || got.Outcome != ProbeNoModels {
		t.Fatalf("%+v", got)
	}
}

type fixedKey string

func (k fixedKey) Key(context.Context) (string, error) { return string(k), nil }
func (fixedKey) Reject(string)                         {}

// The first listed id is what's called and named, so it can't be one that wasn't kept.
func TestProbeTakesOnlyNamesFromAList(t *testing.T) {
	got := probeOf(t, &mockGateway{
		models: func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"data":[{"id":"\u001b]0;pwned\u0007 any words"},{"id":"gw-small"}]}`)
		},
		call: streaming,
	}, "")
	if got.Model != "gw-small" || len(got.Models) != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestProbeTellsAWrongStyleFromAMissingModel(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want ProbeOutcome
	}{
		"Anthropic's own 404":        {`{"type":"error","error":{"type":"not_found_error","message":"Not Found"}}`, ProbeWrongStyle},
		"OpenAI's own 404":           {`{"error":{"message":"Invalid URL (POST /v1/messages)","type":"invalid_request_error","param":null,"code":null}}`, ProbeWrongStyle},
		"Anthropic, no such model":   {`{"type":"error","error":{"type":"not_found_error","message":"model: nope"}}`, ProbeNoSuchModel},
		"OpenAI-shaped, no such one": {`{"error":{"message":"The model nope does not exist","type":"invalid_request_error","code":"model_not_found"}}`, ProbeNoSuchModel},
	} {
		t.Run(name, func(t *testing.T) {
			if got := probeOf(t, &mockGateway{models: modelList("m1"), call: status(404, c.body)}, "nope"); got.Outcome != c.want {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// The list is optional, so its failing says nothing about a model someone named.
func TestProbeGoesOnPastAListThatFails(t *testing.T) {
	for _, code := range []int{403, 500} {
		got := probeOf(t, &mockGateway{models: status(code, `{"error":{"message":"no"}}`), call: streaming}, "typed")
		if got.Outcome != ProbeOK {
			t.Errorf("%d: %+v", code, got)
		}
	}
	if got := probeOf(t, &mockGateway{models: status(403, `{"error":{"message":"no"}}`), call: streaming}, ""); got.Outcome != ProbeNoModels || got.Listed {
		t.Fatalf("a 403 on the list isn't a refused key: %+v", got)
	}
	if got := probeOf(t, &mockGateway{models: status(401, `{}`), call: streaming}, "typed"); got.Outcome != ProbeBadKey {
		t.Fatalf("%+v", got)
	}
}

func TestProbeReadsALongListQuickly(t *testing.T) {
	// What this guards against is a list that costs more than its length, so it
	// compares two lengths and not the clock: a busy machine slows both. The best of
	// a few runs of each is what the code costs, and a stall only adds to a run.
	best := func(n int) time.Duration {
		var body strings.Builder
		body.WriteString(`{"data":[`)
		for i := range n - 1 {
			fmt.Fprintf(&body, `{"id":"m%d"},`, i)
		}
		body.WriteString(`{"id":"last"}]}`)
		fastest := time.Duration(1<<63 - 1)
		for range 3 {
			began := time.Now()
			got := probeOf(t, &mockGateway{models: func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body.String()) }, call: streaming}, "")
			if len(got.Models) != n {
				t.Fatalf("%d models, want %d", len(got.Models), n)
			}
			fastest = min(fastest, time.Since(began))
		}
		return fastest
	}
	small, large := best(25000), best(100000)
	// Four times the models is about four times the time; a quadratic read is
	// sixteen. Ten sits between, with room for noise either way.
	if large > 10*small {
		t.Fatalf("100000 models took %v, 25000 took %v: more than the length explains", large, small)
	}
}

type slowKey struct{}

func (slowKey) Key(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}
func (slowKey) Reject(string) {}

func TestProbeBlamesASlowHelperAndNotTheURL(t *testing.T) {
	p, err := NewAnthropic(Options{BaseURL: "http://127.0.0.1:1", Keys: slowKey{}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if got := Probe(ctx, p, "m"); got.Outcome != ProbeKeyHelper {
		t.Fatalf("%+v", got)
	}
}

// A piece of the key with other text round it holds the key as surely as the whole.
func TestHoldsKeyFindsAPieceAnywhereInAName(t *testing.T) {
	const key = "gwk-7fK2pQ9xLm4Rt8Vb3Nc6Zd1Hj5Wy0Ae"
	for _, name := range []string{
		"x-" + key[:20],
		key[:20] + "-large",
		"model-" + key[10:22] + "-v2",
		key,
		"x-" + key + "-y",
		key[5:15],
	} {
		if !holdsKey(name, key) {
			t.Errorf("%s was kept", name)
		}
	}
	for _, name := range []string{"gpt-4o", "claude-sonnet-5-5", "claude-opus-5-20261101", "gw-small", "llama4:70b", "qwen3:32b"} {
		if holdsKey(name, key) {
			t.Errorf("%s was dropped", name)
		}
	}
}

func TestProbeDropsANameHoldingAPieceOfTheKey(t *testing.T) {
	got := probeOf(t, &mockGateway{
		models: func(w http.ResponseWriter, r *http.Request) {
			k := r.Header.Get("x-api-key")
			fmt.Fprintf(w, `{"data":[{"id":"x-%s"},{"id":"%s-large"},{"id":"gw-small"}]}`, k[:12], k[5:17])
		},
		call: streaming,
	}, "")
	if got.Model != "gw-small" || !slices.Equal(got.Models, []string{"gw-small"}) {
		t.Fatalf("%+v", got)
	}
}

func listOf(t *testing.T, m *mockGateway) ListResult {
	t.Helper()
	srv := httptest.NewServer(m)
	defer srv.Close()
	p, err := NewAnthropic(Options{BaseURL: srv.URL, APIKey: probeKey})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	return List(ctx, p)
}

// A list is one GET and never a model call, and a gateway with no list isn't a failure.
func TestListMakesNoModelCall(t *testing.T) {
	for name, c := range map[string]struct {
		models  http.HandlerFunc
		outcome ProbeOutcome
		listed  bool
		want    []string
	}{
		"listed":     {modelList("a", "bad name!", "x-"+probeKey, "b"), ProbeOK, true, []string{"a", "b"}},
		"empty":      {modelList(), ProbeOK, true, nil},
		"none":       {nil, ProbeOK, false, nil},
		"forbidden":  {status(403, `{}`), ProbeOK, false, nil},
		"not json":   {status(200, `<html>`), ProbeOK, false, nil},
		"bad key":    {status(401, `{}`), ProbeBadKey, false, nil},
		"busy":       {status(429, `{}`), ProbeBusy, false, nil},
		"failing":    {status(500, `{}`), ProbeServerError, false, nil},
		"redirected": {status(307, ``), ProbeRedirected, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			m := &mockGateway{models: c.models, call: streaming}
			got := listOf(t, m)
			if got.Outcome != c.outcome || got.Listed != c.listed || !slices.Equal(got.Models, c.want) {
				t.Fatalf("%+v", got)
			}
			if len(m.got) != 1 || m.got[0].Method != http.MethodGet || m.got[0].URL.Path != "/v1/models" {
				t.Fatalf("sent %d requests", len(m.got))
			}
		})
	}
}
