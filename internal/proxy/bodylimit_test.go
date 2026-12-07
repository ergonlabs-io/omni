package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestARequestOverTheLimitGets413(t *testing.T) {
	var reached atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		got, _ := io.ReadAll(r.Body)
		w.Write(got)
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Upstream: u, MaxRequestBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Shutdown(context.Background()) })

	for _, tc := range []struct {
		name, body string
		chunked    bool
		status     int
	}{
		{"within", "0123456789abcdef", false, http.StatusOK},
		{"over", "0123456789abcdefg", false, http.StatusRequestEntityTooLarge},
		{"within, no length", "0123456789abcdef", true, http.StatusOK},
		{"over, no length", "0123456789abcdefg", true, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader = strings.NewReader(tc.body)
			if tc.chunked {
				body = struct{ io.Reader }{body} // hides the length
			}
			before := reached.Load()
			resp, err := http.Post("http://"+s.Addr()+"/v1/messages", "application/json", body)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tc.status {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.status, got)
			}
			if tc.status == http.StatusOK {
				if string(got) != tc.body {
					t.Errorf("upstream got %q", got)
				}
				return
			}
			if reached.Load() != before {
				t.Error("it reached upstream")
			}
			if resp.Header.Get(OmniErrorHeader) != "request-too-large" || !strings.Contains(string(got), "request_too_large") {
				t.Errorf("not a clear refusal: %s", got)
			}
		})
	}
}
