package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/inbox"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// lockedLog is a daemon log a test can read while the daemon writes it.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func withLog(l *lockedLog) func(*Server) {
	return func(s *Server) { s.cfg.Logger = log.New(l, "", 0) }
}

// fakeGitHubToken is made at run time, so that no file holds one whole.
func fakeGitHubToken() string { return "ghp_" + strings.Repeat("F4ke", 9) }

// notices are a session's notices with a code.
func notices(t *testing.T, s NativeSession, code string) []event.Notice {
	t.Helper()
	entries, err := s.Log.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []event.Notice
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			out = append(out, n)
		}
	}
	return out
}

// wholeLog is every byte of a session's log as JSON, to look for a secret in.
func wholeLog(t *testing.T, s NativeSession) string {
	t.Helper()
	entries, err := s.Log.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestOutboundSecretsAreRedactedAndTheSenderIsTold(t *testing.T) {
	var daemonLog lockedLog
	_, h, parent, child := family(t, withLog(&daemonLog))
	token := fakeGitHubToken()
	header := "x-api-key: fakeheadervalue0001"
	text := "here is what I found: " + token + "\n" + header + "\nand a URL https://fake-user:fakepassword99@git.example.test/r.git"
	posted, err := child.Mail.Post(context.Background(), "parent", chat("secret-1", text))
	if err != nil {
		t.Fatal(err)
	}
	kinds := tools.DescribeSecrets(posted.Redacted)
	for _, want := range []string{"1 github token", "1 auth header", "1 password in url"} {
		if !strings.Contains(kinds, want) {
			t.Fatalf("sender told %q, want %q", kinds, want)
		}
	}
	got := peerMessages(t, parent)
	if len(got) != 1 {
		t.Fatalf("%+v", got)
	}
	var env inbox.Envelope
	if err := json.Unmarshal(got[0].Body, &env); err != nil {
		t.Fatal(err)
	}
	delivered := env.Text()
	for _, secret := range []string{token, "fakeheadervalue0001", "fakepassword99"} {
		if strings.Contains(delivered, secret) {
			t.Fatalf("recipient got %q", secret)
		}
		if strings.Contains(daemonLog.String(), secret) {
			t.Fatalf("daemon log holds %q", secret)
		}
		if strings.Contains(wholeLog(t, parent), secret) {
			t.Fatalf("recipient's log holds %q", secret)
		}
		for _, e := range h.srv.mailLogs {
			for _, entry := range e {
				if bytes.Contains(entry.Body, []byte(secret)) || strings.Contains(entry.Text, secret) {
					t.Fatalf("channel log holds %q", secret)
				}
			}
		}
	}
	for _, marker := range []string{"[redacted github token]", "x-api-key: [redacted auth header]", "fake-user:[redacted password in url]@"} {
		if !strings.Contains(delivered, marker) {
			t.Fatalf("no %q in %q", marker, delivered)
		}
	}
	said := notices(t, child, noticeMessageRedacted)
	if len(said) != 1 || !strings.Contains(said[0].Text, "github token") || strings.Contains(said[0].Text, token) {
		t.Fatalf("sender's notices: %+v", said)
	}
	if !strings.Contains(daemonLog.String(), "peer delivery redacted") || !strings.Contains(daemonLog.String(), string(child.Meta.ID)) {
		t.Fatalf("daemon log: %s", daemonLog.String())
	}
}

func TestANormalMessagePassesByteForByte(t *testing.T) {
	_, _, parent, child := family(t)
	text := "Review internal/api/server.go:42 when you can.\n\tThe token budget looks off; café ✓   trailing  "
	env := inbox.New("plain-1", text, inbox.Metadata{Type: inbox.Chat, Topic: "orders"})
	want, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	posted, err := child.Mail.Post(context.Background(), "parent", env)
	if err != nil {
		t.Fatal(err)
	}
	if posted.Redacted != nil {
		t.Fatalf("redacted %+v", posted.Redacted)
	}
	got := peerMessages(t, parent)
	if len(got) != 1 || !bytes.Equal(got[0].Body, want) {
		t.Fatalf("got %s\nwant %s", got[0].Body, want)
	}
	if len(notices(t, child, noticeMessageRedacted)) != 0 {
		t.Fatal("a clean message was reported as redacted")
	}
}

func TestOutOfScopeRefsAreRefused(t *testing.T) {
	var daemonLog lockedLog
	_, h, parent, child := family(t, withLog(&daemonLog))
	root := filepath.Join(h.home, "work", "s")
	outside := filepath.Join(h.home, "elsewhere")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "notes.txt"), []byte("fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link-out")); err != nil {
		t.Fatal(err)
	}
	for i, ref := range []string{
		filepath.Join(outside, "notes.txt"),
		"../elsewhere/notes.txt",
		"link-out/notes.txt",
		"/etc/hosts",
		"~/notes.txt",
		".env",
		"config/.env.local",
		"deploy/server.pem",
		filepath.Join(root, ".ssh", "config"),
		"keys/id_ed25519",
		".aws/credentials",
		"file://" + filepath.Join(outside, "notes.txt"),
	} {
		env := inbox.New("share-"+string(rune('a'+i)), "have a look", inbox.Metadata{Type: inbox.Share, Refs: []string{ref}})
		_, err := child.Mail.Post(context.Background(), "parent", env)
		if err == nil || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("%s: %v", ref, err)
		}
		if !strings.Contains(err.Error(), string(child.Meta.ID)) || !strings.Contains(err.Error(), string(parent.Meta.ID)) {
			t.Fatalf("%s: refusal names neither session: %v", ref, err)
		}
	}
	if got := peerMessages(t, parent); len(got) != 0 {
		t.Fatalf("refused content reached the recipient: %+v", got)
	}
	if len(notices(t, parent, noticeMessageRefused)) != 0 {
		t.Fatal("a refusal was written to the recipient's log")
	}
	if n := notices(t, child, noticeMessageRefused); len(n) != 12 {
		t.Fatalf("sender's log has %d refusals", len(n))
	}
	if !strings.Contains(daemonLog.String(), string(parent.Meta.ID)) {
		t.Fatal("daemon log doesn't name the recipient")
	}

	// Inside the folder both may read, a ref goes as it is.
	ok := inbox.New("share-in", "have a look", inbox.Metadata{Type: inbox.Share, Refs: []string{"notes.md:3", filepath.Join(root, "src", "a.go"), "openapi@3", "https://example.test/spec"}})
	if _, err := child.Mail.Post(context.Background(), "parent", ok); err != nil {
		t.Fatal(err)
	}
}

func TestAnOversizedMessageIsRefused(t *testing.T) {
	_, _, parent, child := family(t, func(s *Server) {
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{MessageMaxBytes: 512}, nil }
	})
	_, err := child.Mail.Post(context.Background(), "parent", chat("big", strings.Repeat("word ", 120)))
	if err == nil || !strings.Contains(err.Error(), "budget.message_max_bytes=512") {
		t.Fatalf("oversized: %v", err)
	}
	if got := peerMessages(t, parent); len(got) != 0 {
		t.Fatalf("oversized message reached the recipient: %+v", got)
	}
	if _, err := child.Mail.Post(context.Background(), "parent", chat("small", "fits")); err != nil {
		t.Fatal(err)
	}
}

func TestTheDefaultMessageLimitIsTheInboxCeiling(t *testing.T) {
	if DefaultMessageBytes != inbox.MaxBytes || config.MessageBytesCeiling != inbox.MaxBytes {
		t.Fatalf("default %d, ceiling %d, inbox %d", DefaultMessageBytes, config.MessageBytesCeiling, inbox.MaxBytes)
	}
}

// An allow policy lets a message go with no person asked. The checks run all the
// same: they are the daemon's, after policy, and nothing in policy reaches them.
func TestAnAllowPolicyStillRunsTheChecks(t *testing.T) {
	_, _, parent, child := family(t, func(s *Server) {
		s.cfg.Budget = func(event.ProjectID) (Budget, error) { return Budget{MessageMaxBytes: 1024}, nil }
	})
	asked := 0
	allow := tools.Env{Policy: func(context.Context, policy.Query) (policy.Verdict, error) {
		return policy.Verdict{Decision: policy.Allow, Source: "test rule"}, nil
	}, Gate: gateFunc(func() { asked++ })}
	send := func(id string, in loop.MessageInput) (loop.Posted, error) {
		call := tools.Call{ID: event.ToolCallID(id), Name: "message", Input: json.RawMessage(`{}`)}
		env, peer, err := loop.PrepareMessage(context.Background(), child.Mail, child.Meta.ID, call, in, allow)
		if err != nil {
			t.Fatalf("policy: %v", err)
		}
		return child.Mail.Post(context.Background(), string(peer.ID), env)
	}

	posted, err := send("c1", loop.MessageInput{To: "parent", Type: inbox.Chat, Text: "key " + fakeGitHubToken()})
	if err != nil || len(posted.Redacted) != 1 || posted.Redacted[0].Kind != "github token" {
		t.Fatalf("redaction under allow: %+v %v", posted, err)
	}
	if _, err := send("c2", loop.MessageInput{To: "parent", Type: inbox.Share, Text: "see", Refs: []string{"/etc/hosts"}}); err == nil {
		t.Fatal("scope check skipped under allow")
	}
	if _, err := send("c3", loop.MessageInput{To: "parent", Type: inbox.Chat, Text: strings.Repeat("x", 2000)}); err == nil {
		t.Fatal("size check skipped under allow")
	}
	if asked != 0 {
		t.Fatalf("an allow policy asked a person %d times", asked)
	}
	got := peerMessages(t, parent)
	if len(got) != 1 || bytes.Contains(got[0].Body, []byte(fakeGitHubToken())) {
		t.Fatalf("delivered: %+v", got)
	}
}

// gateFunc is a gate that counts being asked, and says no.
type gateFunc func()

func (g gateFunc) Wait(context.Context, event.ApprovalRequest) (event.ApprovalDecision, error) {
	g()
	return event.ApprovalDecision{Decision: event.RejectOnce}, nil
}
