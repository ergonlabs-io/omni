package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// A wrapped agent's request goes on only to a provider the org allows, judged by
// where it will be sent: upstream, or the backend a route chose.
func TestDestinationGateHoldsTheOrgsProviders(t *testing.T) {
	reached := 0
	terminal := func(w http.ResponseWriter, _ *http.Request) { reached++; w.WriteHeader(http.StatusOK) }
	bedrock, _ := url.Parse("https://bedrock-runtime.us-east-1.amazonaws.com")
	router, _ := url.Parse("https://openrouter.ai/api")
	refuse := func(dest *url.URL) string {
		if strings.HasPrefix(dest.Host, "bedrock") {
			return ""
		}
		return "the organization's policy allows only bedrock as providers"
	}
	rt := NewRouter([]Rule{
		{Match: "claude-routed", Backend: &Backend{Name: "or", URL: router}},
		{Match: "claude-bedrock", Backend: &Backend{Name: "br", URL: bedrock}},
	})
	anthropic, _ := url.Parse("https://api.anthropic.com")
	for name, c := range map[string]struct {
		upstream *url.URL
		method   string
		body     string
		ws       bool
		want     int
	}{
		"upstream not allowed":        {anthropic, "POST", `{"model":"claude-x"}`, false, http.StatusForbidden},
		"a GET to it too":             {anthropic, "GET", ``, false, http.StatusForbidden},
		"a WebSocket to it too":       {anthropic, "GET", ``, true, http.StatusForbidden},
		"routed to a backend allowed": {anthropic, "POST", `{"model":"claude-bedrock"}`, false, http.StatusOK},
		"routed to a backend not":     {bedrock, "POST", `{"model":"claude-routed"}`, false, http.StatusForbidden},
		"upstream allowed":            {bedrock, "POST", `{"model":"claude-x"}`, false, http.StatusOK},
		"no upstream and no route":    {nil, "POST", `{"model":"claude-x"}`, false, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			reached = 0
			h := Chain(terminal, RoutingMiddleware(rt), DestinationGateMiddleware(c.upstream, refuse))
			var body *strings.Reader
			body = strings.NewReader(c.body)
			r := httptest.NewRequest(c.method, "http://127.0.0.1/v1/messages", body)
			if c.ws {
				r.Header.Set("Upgrade", "websocket")
			}
			w := httptest.NewRecorder()
			h(w, r)
			if w.Code != c.want {
				t.Fatalf("status %d, want %d: %s", w.Code, c.want, w.Body)
			}
			if c.want == http.StatusForbidden {
				if reached != 0 || w.Header().Get(OmniErrorHeader) != "org-provider" || !strings.Contains(w.Body.String(), "nothing was sent") {
					t.Fatalf("refusal: reached %d, header %q, body %q", reached, w.Header().Get(OmniErrorHeader), w.Body)
				}
			}
		})
	}
	// Nil is no gate.
	h := Chain(terminal, DestinationGateMiddleware(anthropic, nil))
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("GET", "http://127.0.0.1/", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("no gate: %d", w.Code)
	}
}
