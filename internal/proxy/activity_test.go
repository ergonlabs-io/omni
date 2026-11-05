package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestActivityMiddlewareBracketsOnlyModelRequests(t *testing.T) {
	var events []string
	inHandler := false
	next := func(w http.ResponseWriter, r *http.Request) {
		inHandler = true
		events = append(events, "handler")
	}
	h := ActivityMiddleware("/v1/messages", func() func() {
		events = append(events, "start")
		return func() { events = append(events, "end") }
	})(next)

	do := func(method, path string, hdr map[string]string) {
		events, inHandler = nil, false
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		h(httptest.NewRecorder(), r)
		if !inHandler {
			t.Fatalf("%s %s never reached the handler", method, path)
		}
	}
	do(http.MethodPost, "/v1/messages", nil)
	if got := strings.Join(events, ","); got != "start,handler,end" {
		t.Fatalf("model request: %s", got)
	}
	for _, c := range []struct {
		method, path string
		hdr          map[string]string
	}{
		{http.MethodPost, "/v1/messages/count_tokens", nil},
		{http.MethodGet, "/v1/messages", nil},
		{http.MethodGet, "/api/hello", nil},
		{http.MethodPost, "/v1/messages", map[string]string{"Upgrade": "websocket"}},
	} {
		do(c.method, c.path, c.hdr)
		if got := strings.Join(events, ","); got != "handler" {
			t.Fatalf("%s %s counted: %s", c.method, c.path, got)
		}
	}
}

func TestActivityMiddlewareWithNothingToTell(t *testing.T) {
	called := false
	h := ActivityMiddleware("/v1/messages", nil)(func(http.ResponseWriter, *http.Request) { called = true })
	h(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	if !called {
		t.Fatal("request not passed on")
	}
}
