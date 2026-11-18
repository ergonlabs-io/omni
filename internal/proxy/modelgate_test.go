package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// H3: a wrapped agent's request reaches its upstream only for a model the org allows,
// as the request will be sent: after a route has rewritten it.
func TestModelGateHoldsTheOrgsModels(t *testing.T) {
	var reached []string
	terminal := func(w http.ResponseWriter, r *http.Request) {
		reached = append(reached, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}
	allowed := func(m string) bool { return strings.HasPrefix(m, "claude-") }
	router := NewRouter([]Rule{{Match: "claude-sneaky", Model: "gpt-9"}})
	h := Chain(terminal, RoutingMiddleware(router), ModelGateMiddleware(allowed))
	for name, c := range map[string]struct {
		method, body string
		header       string
		want         int
	}{
		"allowed":                   {"POST", `{"model":"claude-opus","messages":[]}`, "", http.StatusOK},
		"not allowed":               {"POST", `{"model":"gpt-9","messages":[]}`, "", http.StatusForbidden},
		"routed to one that isn't":  {"POST", `{"model":"claude-sneaky"}`, "", http.StatusForbidden},
		"unreadable":                {"POST", `{"model":`, "", http.StatusForbidden},
		"no model":                  {"POST", `{"messages":[]}`, "", http.StatusForbidden},
		"two models":                {"POST", `{"model":"claude-opus","model":"gpt-9"}`, "", http.StatusForbidden},
		"two models, one an object": {"POST", `{"model":"claude-opus","model":{"id":"gpt-9"}}`, "", http.StatusForbidden},
		"an object, then a model":   {"POST", `{"model":{"id":"gpt-9"},"model":"claude-opus"}`, "", http.StatusForbidden},
		"another case":              {"POST", `{"model":"claude-opus","Model":"gpt-9"}`, "", http.StatusForbidden},
		"another case first":        {"POST", `{"Model":"gpt-9","model":"claude-opus"}`, "", http.StatusForbidden},
		"escaped":                   {"POST", `{"model":"claude-opus","mod\u0065l":"gpt-9"}`, "", http.StatusForbidden},
		"an empty body":             {"POST", ``, "", http.StatusOK},
		"a GET":                     {"GET", ``, "", http.StatusOK},
		"a WebSocket":               {"GET", ``, "websocket", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, "http://127.0.0.1/v1/messages", strings.NewReader(c.body))
			if c.header != "" {
				r.Header.Set("Upgrade", c.header)
			}
			w := httptest.NewRecorder()
			h(w, r)
			if w.Code != c.want {
				t.Fatalf("status %d, want %d: %s", w.Code, c.want, w.Body.String())
			}
			if c.want == http.StatusForbidden && w.Header().Get(OmniErrorHeader) != "org-model" {
				t.Fatalf("header %q", w.Header().Get(OmniErrorHeader))
			}
		})
	}
}
