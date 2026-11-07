package tools

import (
	"strings"
	"testing"
)

// fakeCred builds a fake credential at run time, so no file in the repository holds one
// whole.
func fakeCred(prefix string, n int) string { return prefix + strings.Repeat("Q7", n/2) }

func TestRedactOutboundNamesEachKind(t *testing.T) {
	known := NewSecrets([]string{"FAKE_SERVICE_TOKEN=fake-known-value-0042"})
	cases := []struct{ name, text, kind, gone string }{
		{"anthropic", "use " + fakeCred("sk-ant-", 30) + " for it", "api key", fakeCred("sk-ant-", 30)},
		{"github", "token " + fakeCred("ghp_", 36), "github token", fakeCred("ghp_", 36)},
		{"aws", "AKIAFAKEFAKEFAKE7777 is the id", "aws access key", "AKIAFAKEFAKEFAKE7777"},
		{"jwt", "eyJhbGciOiJIUzI1.eyJzdWIiOiIxMjM0.SflKxwRJSMeKKF2Q", "jwt", "SflKxwRJSMeKKF2Q"},
		{"private key", "here:\n-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAA\nZmFrZWtleQ==\n-----END OPENSSH PRIVATE KEY-----\ndone", "private key", "b3BlbnNzaC1rZXktdjEAAAA"},
		{"auth header", "curl it with\nx-api-key: fakefakefake1234\nand go", "auth header", "fakefakefake1234"},
		{"authorization header", "Authorization: Bearer abcdefghijklmnopqrstu", "auth header", "abcdefghijklmnopqrstu"},
		{"bearer", "send bearer abcdefghijklmnopqrstu please", "bearer token", "abcdefghijklmnopqrstu"},
		{"url password", "clone https://bob:hunter2hunter2@git.example.test/x.git", "password in url", "hunter2hunter2"},
		{"url param", "open https://maps.example.test/api?q=1&key=fakeparamvalue99#top", "credential in url", "fakeparamvalue99"},
		{"assigned", "DB_PASSWORD=correcthorse99 in the file", "secret value", "correcthorse99"},
		{"known value", "it printed fake-known-value-0042 once", "known secret", "fake-known-value-0042"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, found := RedactOutbound(c.text, known)
			if strings.Contains(out, c.gone) {
				t.Fatalf("secret left in %q", out)
			}
			if !strings.Contains(out, "[redacted "+c.kind+"]") {
				t.Fatalf("no %q marker in %q", c.kind, out)
			}
			if len(found) == 0 || !strings.Contains(DescribeSecrets(found), c.kind) {
				t.Fatalf("found %+v, want %s", found, c.kind)
			}
			if strings.Contains(DescribeSecrets(found), c.gone) {
				t.Fatalf("description holds the secret: %+v", found)
			}
		})
	}
}

func TestRedactOutboundCountsAndKeepsTheRest(t *testing.T) {
	a, b := fakeCred("ghp_", 36), fakeCred("gho_", 36)
	out, found := RedactOutbound("first "+a+" then "+b+" and "+a, NewSecrets(nil))
	if want := "first [redacted github token] then [redacted github token] and [redacted github token]"; out != want {
		t.Fatalf("got %q", out)
	}
	if len(found) != 1 || found[0] != (SecretFound{Kind: "github token", Count: 3}) {
		t.Fatalf("found %+v", found)
	}
}

func TestRedactOutboundLeavesOrdinaryTextAlone(t *testing.T) {
	for _, text := range []string{
		"Can you review internal/api/server.go:42? The token budget looks off.",
		"password reset flow: see https://docs.example.test/auth?page=2&lang=en",
		"Authorization: is handled by the middleware now.\nidempotency-key: abcdefgh12345",
		"tabs\tand trailing spaces  \n\nunicode: café ✓  ",
		"api_key = os.Getenv(\"KEY\")",
	} {
		out, found := RedactOutbound(text, NewSecrets(nil))
		if out != text || found != nil {
			t.Fatalf("%q changed to %q (%+v)", text, out, found)
		}
	}
}
