package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/auth/authtest"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// lockedBuffer is a daemon's log, read while the daemon runs.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// signInDaemon is a real daemon over a real socket, whose sign-ins are kept in a
// fake keychain. It writes everything under home, so a test can read all of it.
type signInDaemon struct {
	home     string
	client   *api.Client
	store    sessionlog.Store
	backend  *replaybackend.Backend
	logged   *lockedBuffer
	manager  *auth.Manager
	keychain *authtest.Keychain
}

// lookupAllowed lets a server's result-taking call through unasked. The answer to it
// would need a client at a terminal, because the listing before it taints the session,
// and a client in a test's own process, which is also the daemon, can't be one.
type lookupAllowed struct{}

func (lookupAllowed) Check(_ context.Context, q policy.Query) (policy.Verdict, error) {
	if q.Subject.Tool == "mcp" || q.Subject.Tool == "mcp:docs/lookup" || strings.HasPrefix(q.Subject.Tool, "mcp:vault/") {
		return policy.Verdict{Decision: policy.Allow, Source: "test"}, nil
	}
	return policy.Verdict{Decision: policy.Ask, Source: "test"}, nil
}

func newSignInDaemon(t *testing.T, script ...replaybackend.Exchange) *signInDaemon {
	t.Helper()
	home, err := os.MkdirTemp("", "omni-signin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	backend := replaybackend.Script(script...)
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)
	logged := &lockedBuffer{}
	logger := log.New(logged, "", 0)
	k := authtest.NewKeychain()
	m := auth.New(auth.Options{Keychain: k, Logf: logger.Printf})
	t.Cleanup(m.Close)

	root := filepath.Join(home, "sessions")
	store := sessionlog.NewStore(root)
	var srv *api.Server
	projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return srv.Live(id) })
	srv = api.New(api.Config{
		Sessions:    store,
		Projects:    projects,
		MCPAuth:     m,
		MCPCommands: StdioCommands{Projects: projects.projects},
		Native: &Native{
			Root: root,
			Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
				p, err := provider.NewAnthropic(provider.Options{BaseURL: upstream.URL})
				return p, Reach{}, err
			},
			Capacity: capacity.New(capacity.Options{}),
			Confine:  func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil },
			Limits:   loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour},
			MCPAuth:  m,
			Policy: func(context.Context, api.NativeSession) (policy.Engine, error) {
				return lookupAllowed{}, nil
			},
		},
		Version:     "test",
		Logger:      logger,
		SummaryFile: filepath.Join(home, "summaries"),
	})
	socket := filepath.Join(home, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		<-served
	})
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	t.Cleanup(cancel)
	client, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return &signInDaemon{home, client, store, backend, logged, m, k}
}

// mcpCall is a model's response calling the mcp tool.
func mcpCall(id, input string) replaybackend.Exchange {
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":"mcp","input":{}}}`, id)))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// TestPlantedTokenGoesNowhere runs a whole sign-in and a whole session against a
// server that quotes the token back in everything it can, and then reads every byte
// the daemon wrote or said.
func TestPlantedTokenGoesNowhere(t *testing.T) {
	const access, refresh, renewed = "planted-access-5f3a9c", "planted-refresh-77d1e0", "planted-renewed-c2b8a4"
	planted := []string{access, refresh, renewed}

	world := authtest.NewWorld(t)
	world.AccessTokens = []string{access, renewed}
	world.RefreshTokens = []string{refresh}
	world.ExpiresIn = 3600
	world.Echo = true
	world.ErrorDescription = "bad token " + refresh

	d := newSignInDaemon(t,
		mcpCall("c1", `{"server":"docs"}`),
		mcpCall("c2", `{"server":"docs","tool":"lookup","arguments":{}}`),
		anthropicReply("done", ""),
	)
	var said strings.Builder
	record := func(v any) { fmt.Fprintf(&said, "%+v\n", v) }

	// A person signs in, over the protocol.
	prompt := nativeCall[auth.SignInPrompt](t, d.client, "mcpAuth.begin", api.MCPBeginParams{URL: world.URL()})
	record(prompt)
	opened := nativeCall[auth.SignInOpened](t, d.client, "mcpAuth.open", api.MCPSignInRef{SignIn: prompt.SignIn})
	record(opened)
	if _, err := authtest.Browser(opened.AuthorizeURL); err != nil {
		t.Fatal(err)
	}
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool {
		p := nativeCall[auth.SignInProgress](t, d.client, "mcpAuth.status", api.MCPSignInRef{SignIn: prompt.SignIn})
		record(p)
		if p.State == auth.SignInFailed {
			t.Fatalf("%+v", p)
		}
		return p.State == auth.SignInDone
	}) {
		t.Fatal("the sign-in never finished")
	}
	record(nativeCall[api.MCPListResult](t, d.client, "mcpAuth.list", api.Empty{}))

	// The server stops accepting the token mid-way, to bring the renewal in as well.
	world.Lock()
	delete(world.Valid, access)
	world.Unlock()

	// A session uses the server.
	workspace := folder(t)
	config := fmt.Sprintf(`{"mcpServers":{"docs":{"type":"http","url":%q}}}`, world.URL())
	if err := os.WriteFile(filepath.Join(workspace, ".mcp.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	s := nativeCall[api.SessionResult](t, d.client, "session.create", api.CreateSessionParams{
		ClientMsgID: "create",
		Path:        workspace,
		Model:       "claude-test",
		Input:       &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	sawTitle := false
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool {
		list := nativeCall[api.ListApprovalsResult](t, d.client, "approval.list", api.ListApprovalsParams{SessionID: s.ID})
		record(list)
		if len(list.Approvals) == 0 {
			return false
		}
		req := list.Approvals[0].Request
		sawTitle = sawTitle || strings.Contains(req.Title, "your sign-in at")
		nativeCall[api.SeqResult](t, d.client, "approval.decide", api.DecideParams{
			SessionID: s.ID, ApprovalID: req.ApprovalID, ClientMsgID: "d0", Decision: event.AllowOnce,
		})
		return true
	}) {
		t.Fatal("no approval was asked")
	}
	waitForState(t, d.client, s.ID, func(s api.Session) bool { return s.State == api.StateIdle })
	record(nativeCall[api.SessionResult](t, d.client, "session.get", api.SessionRef{SessionID: s.ID}))
	if !sawTitle {
		t.Fatal("no approval said a sign-in would be used")
	}
	// The planting has to have worked, or the rest of this proves nothing.
	seen := strings.Join(world.MCPHeaders, "\n")
	if !strings.Contains(seen, renewed) {
		t.Fatalf("the token never reached the server, so nothing was tested: %q", seen)
	}
	if out := nativeCall[api.SessionResult](t, d.client, "session.get", api.SessionRef{SessionID: s.ID}); out.Session.ID == "" {
		t.Fatal("no session")
	}

	// A failed renewal, with a server that quotes the token in its error.
	world.Lock()
	delete(world.Valid, renewed)
	world.RefreshError = "invalid_grant"
	world.Unlock()
	req, _ := http.NewRequest(http.MethodPost, world.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/list"}`))
	if _, err := d.manager.Wrap(world.URL(), http.DefaultTransport).RoundTrip(req); err != nil {
		record(err)
	} else {
		t.Fatal("that should have failed")
	}

	// Everything the model was sent.
	for _, body := range d.backend.Requests() {
		said.Write(body)
	}
	said.WriteString(d.logged.String())

	for _, token := range planted {
		if strings.Contains(said.String(), token) {
			t.Errorf("%s reached a client, the model or the daemon's log:\n%s", token, said.String())
		}
	}

	// And every file under the daemon's home: session logs, recorded requests,
	// responses, summaries and the roster.
	files := 0
	err := filepath.WalkDir(d.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		for _, token := range planted {
			if bytes.Contains(data, []byte(token)) {
				t.Errorf("%s is in %s", token, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no files to read")
	}
	entries, err := d.store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprintf("%+v", entries); strings.Contains(text, access) || strings.Contains(text, renewed) {
		t.Errorf("a token is on the session log: %s", text)
	}

	// The keychain is where they are, and that's the only place.
	found := false
	for _, v := range d.keychain.Items {
		found = found || len(v) > 0
	}
	if !found {
		t.Fatal("nothing in the keychain")
	}
}

func TestSignInMethodsNeedTheGrant(t *testing.T) {
	d := newSignInDaemon(t)
	var refused *api.Error
	ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
	defer cancel()
	if err := d.client.Call(ctx, "mcpAuth.setToken", api.MCPTokenParams{URL: "https://api.anthropic.com/v1", Token: "a-fine-looking-token"}, nil); !errors.As(err, &refused) || refused.Data.Code != api.CodeSignInFailed {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(refused.Message, "provider") {
		t.Fatalf("%v", refused)
	}
}

func TestHeldKeysFindProviderKeysOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "held-openai")
	t.Setenv("DOCS_API_KEY", "mine-to-give")
	keys := strings.Join(heldKeys(home), " ")
	if !strings.Contains(keys, "held-openai") || strings.Contains(keys, "mine-to-give") {
		t.Fatalf("%s", keys)
	}
}

func TestDaemonSignInsDontReachARealKeychainInTests(t *testing.T) {
	m := NewMCPAuth(t.TempDir(), log.New(os.Stderr, "", 0), nil, nil)
	defer m.Close()
	if err := m.SetToken("https://mcp.example.com/mcp", "a-fine-looking-token"); err == nil {
		t.Fatal("a test reached a keychain")
	}
}
