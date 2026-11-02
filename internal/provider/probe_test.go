package provider

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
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
		"a key not allowed":    {mockGateway{models: status(403, `{}`)}, "", ProbeBadKey},
		"lists, no such path":  {mockGateway{models: modelList("m1")}, "", ProbeWrongStyle},
		"a web page": {mockGateway{models: modelList("m1"), call: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<html>")
		}}, "", ProbeWrongStyle},
		"no such model":   {mockGateway{models: modelList("m1"), call: apiError(404, "not_found_error")}, "other", ProbeNoSuchModel},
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
