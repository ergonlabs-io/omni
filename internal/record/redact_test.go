package record

import "testing"

// A ChatGPT-login Codex routed through omni brings these onto the recording
// path. The same predicate decides what is stripped before a request goes to
// another backend, so a gap here would also be a leak there.
func TestIsCredentialHeader(t *testing.T) {
	for _, h := range []string{
		"Authorization", "x-api-key", "anthropic-api-key",
		"Cookie", "Set-Cookie", "ChatGPT-Account-Id",
		"api-key", "api_key", "apikey", "x-apikey", "x_api_key", "x-goog-api-key",
		"X-Auth-Token", "X-Access-Token", "X-Amz-Security-Token", "x-vault-token", "token",
		"Authentication", "Proxy-Authorization", "x-goog-iam-authorization-token",
		"X-Auth-Key", "x-client-secret", "x-api-password",
	} {
		if !IsCredentialHeader(h) {
			t.Errorf("%q is not treated as a credential", h)
		}
	}
	// The families are wide enough that the near misses need pinning: these are
	// what a backend needs to receive, or what a recording is for.
	for _, h := range []string{
		"Content-Type", "anthropic-beta", "session-id", "user-agent",
		"anthropic-ratelimit-tokens-remaining", "anthropic-ratelimit-input-tokens-limit",
		"x-ratelimit-limit-tokens", "x-ratelimit-reset-tokens",
		"idempotency-key", "Sec-WebSocket-Key", "Sec-WebSocket-Accept",
		"WWW-Authenticate", "x-stainless-retry-count", "anthropic-version",
		"openai-organization", "x-request-id", "request-id",
		"x-client-request-id", "x-author", "tokens",
	} {
		if IsCredentialHeader(h) {
			t.Errorf("%q is treated as a credential", h)
		}
	}
}

func TestIsCredentialParam(t *testing.T) {
	for _, p := range []string{
		"key", "KEY", "api_key", "apiKey", "api-key", "token", "access_token", "refresh_token",
		"auth", "sig", "signature", "code", "client_secret", "X-Amz-Security-Token", "%6Bey",
	} {
		if !IsCredentialParam(p) {
			t.Errorf("%q is not treated as a credential", p)
		}
	}
	for _, p := range []string{"beta", "api-version", "model", "stream", "limit", "tokens", "monkey"} {
		if IsCredentialParam(p) {
			t.Errorf("%q is treated as a credential", p)
		}
	}
}

func TestStripCredentialParams(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"beta=true", "beta=true"},
		{"b=2&a=%20x&&c", "b=2&a=%20x&&c"}, // nothing to strip, so nothing changes
		{"key=s", ""},
		{"key=s&beta=true", "beta=true"},
		{"beta=true&key=s", "beta=true"},
		{"a=1&key=s&b=2", "a=1&b=2"},
		{"a=1;key=s;b=2", "a=1;b=2"},
		{"%6Bey=s&a=1", "a=1"},
	} {
		if got := StripCredentialParams(tc.in); got != tc.want {
			t.Errorf("StripCredentialParams(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"/v1/messages", "/v1/messages"},
		{"/v1/messages?beta=true", "/v1/messages?beta=true"},
		{"/v1/messages?beta=true&key=s", "/v1/messages?beta=true&key=[REDACTED]"},
		{"/x?a=%20b&token=s;sig=t&c", "/x?a=%20b&token=[REDACTED];sig=[REDACTED]&c"},
		{"/x?key", "/x?key"},
	} {
		on := &Recorder{redact: true}
		if got := on.redactURL(tc.in); got != tc.want {
			t.Errorf("redactURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
		off := &Recorder{}
		if got := off.redactURL(tc.in); got != tc.in {
			t.Errorf("redact off: redactURL(%q) = %q", tc.in, got)
		}
	}
}

func TestWithholdBody(t *testing.T) {
	r := &Recorder{redact: true}
	for _, tc := range []struct {
		name, provider, url, body string
		want                      bool
	}{
		{"token path", "", "/v1/oauth/token", "", true},
		{"bare token path", "", "/token?x=1", "", true},
		{"oauth path", "", "/api/oauth/claude_cli/create_api_key", "", true},
		{"token field", "", "/signin", `{"grant_type":"x"}`, true},
		{"form field", "", "/signin", `client_secret=s&a=b`, true},
		{"model call", "anthropic", "/oauth/token", `{"refresh_token":"s"}`, false},
		{"count_tokens", "", "/v1/messages/count_tokens", `{"model":"m"}`, false},
		{"telemetry", "", "/api/event_logging/batch", `{"events":["access_token"]}`, false},
		{"nested mention", "", "/x", `{"a":{"refresh_token":"s"}}`, false},
		{"not structured", "", "/x", `refresh_token`, true}, // a form with one empty field
		{"plain text", "", "/x", `the refresh_token expired`, false},
	} {
		if got := r.withholdBody(tc.provider, tc.url, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: withholdBody = %v, want %v", tc.name, got, tc.want)
		}
	}
	if (&Recorder{}).withholdBody("", "/oauth/token", nil) {
		t.Error("withheld a body with redaction off")
	}
}
