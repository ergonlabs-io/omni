package record

import "testing"

// A ChatGPT-login Codex routed through omni brings these onto the recording
// path. The same predicate decides what is stripped before a request goes to
// another backend, so a gap here would also be a leak there.
func TestIsCredentialHeader(t *testing.T) {
	for _, h := range []string{
		"Authorization", "x-api-key", "anthropic-api-key",
		"Cookie", "Set-Cookie", "ChatGPT-Account-Id",
	} {
		if !IsCredentialHeader(h) {
			t.Errorf("%q is not treated as a credential", h)
		}
	}
	for _, h := range []string{"Content-Type", "anthropic-beta", "session-id", "user-agent"} {
		if IsCredentialHeader(h) {
			t.Errorf("%q is treated as a credential", h)
		}
	}
}
