package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

var update = flag.Bool("update", false, "rewrite schema.json")

// testTimeout only bounds a hang, so nothing that passes ever waits it out. It has
// to outlast a whole flow on a machine that's busy with something else.
const testTimeout = 60 * time.Second

// fakeProjects is the daemon's Projects for this package, which can't import the
// daemon. The real one meets the protocol in the daemon's own test.
type fakeProjects struct {
	store    *project.Store
	sessions sessionlog.Store
	planning func(path string) // runs where the daemon would read the repo
}

func (f *fakeProjects) ListProjects(limit int, cursor string) ([]project.Project, string, error) {
	all, err := f.store.List()
	return all, "", err
}
func (f *fakeProjects) GetProject(id event.ProjectID) (project.Project, error) {
	return f.store.Get(id)
}
func (f *fakeProjects) ResolveProject(path string) (*project.Project, error) {
	p, ok, err := f.store.Resolve(path)
	if err != nil || !ok {
		return nil, err
	}
	return &p, nil
}
func (f *fakeProjects) CreateProject(key, name string, folders []event.Folder) (project.Project, error) {
	return f.store.Create(key, name, folders)
}
func (f *fakeProjects) UpdateProject(id event.ProjectID, u project.Update) (project.Project, error) {
	return f.store.Update(id, u)
}
func (f *fakeProjects) RemoveProject(_ context.Context, id event.ProjectID) error {
	return f.store.Remove(id)
}
func (f *fakeProjects) ClearBrowser(id event.ProjectID) error {
	_, err := f.store.Get(id)
	return err
}
func (f *fakeProjects) PlanSession(meta event.SessionMeta, path string) (event.SessionMeta, string, error) {
	if f.planning != nil {
		f.planning(path)
	}
	p, err := f.store.ResolveOrCreate(path)
	if meta.ProjectID != "" {
		p, err = f.store.Get(meta.ProjectID)
	}
	if err != nil {
		return meta, "", err
	}
	meta.ProjectID, meta.Folders = p.ID, p.Folders
	return meta, "", nil
}
func (f *fakeProjects) StartSession(ctx context.Context, meta event.SessionMeta, ignored string) (sessionlog.Log, sessionlog.Lease, error) {
	return f.sessions.Create(ctx, meta)
}

// PlanFolderGrant plans against the session's folders and grants as the daemon's
// does, without reading a repo, and leaves a retry to the writer's key check.
func (f *fakeProjects) PlanFolderGrant(ctx context.Context, id event.SessionID, key, path string, access event.FolderAccess) (FolderGrantPlan, error) {
	meta, err := f.sessions.Get(ctx, id)
	if err != nil {
		return FolderGrantPlan{}, err
	}
	var grants []event.Entry
	err = f.sessions.Walk(ctx, id, 0, func(l sessionlog.Line) error {
		if l.Kind != event.KindFolderGrant {
			return nil
		}
		e, err := l.Entry()
		grants = append(grants, e)
		return err
	})
	if err != nil {
		return FolderGrantPlan{}, err
	}
	grant := event.FolderGrant{Path: path, Access: access}
	plan := FolderGrantPlan{
		Grant:  event.Item{ID: itemIDFor(key), Body: grant},
		Widens: project.Widens(project.WithGrants(meta.Folders, grants), grant),
	}
	if len(grants) > 0 {
		plan.After = grants[len(grants)-1].Seq
	}
	return plan, nil
}

type harness struct {
	t        *testing.T
	home     string
	socket   string
	store    sessionlog.Store
	srv      *Server
	tune     func(*Server) // what a test changes before the server starts
	changed  func(event.SessionID)
	planning func(path string) // likewise, for planning a session
	served   chan struct{}     // closed when the server's Serve returns
	logs     bytes.Buffer
	mu       sync.Mutex
	native   Native

	summaryFile string
	status      func() StatusResult

	artifacts  *artifacts.Store
	fileLimits *artifacts.Limits // what a test holds uploads to, instead of the defaults
	owner      *os.File          // the owner lock this process holds for its daemon (holdOwner)
}

func (h *harness) limits() artifacts.Limits {
	if h.fileLimits != nil {
		return *h.fileLimits
	}
	return artifacts.DefaultLimits()
}

func (h *harness) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.logs.Write(p)
}

func newHarness(t *testing.T) *harness { return newNativeHarness(t, nil) }

func newNativeHarness(t *testing.T, native Native) *harness {
	t.Helper()
	h := unstartedHarness(t, native)
	h.start()
	return h
}

func unstartedHarness(t *testing.T, native Native) *harness {
	t.Helper()
	dir, err := os.MkdirTemp("", "api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := &harness{t: t, home: dir, socket: filepath.Join(dir, "s.sock"), native: native}
	h.store = sessionlog.NewStore(filepath.Join(dir, "sessions"))
	return h
}

func (h *harness) start() {
	h.t.Helper()
	fake := &fakeProjects{store: project.NewStore(h.home), sessions: h.store, planning: h.planning}
	store, err := artifacts.New(filepath.Join(h.home, "sessions"), filepath.Join(h.home, "uploads"), h.limits())
	if err != nil {
		h.t.Fatal(err)
	}
	h.artifacts = store
	srv := New(Config{Sessions: h.store, Projects: fake, Native: h.native, Artifacts: store, Writers: filepath.Join(h.home, "w"), WriterSecret: testSecret, Version: "1.2.3", Device: "laptop", Logger: log.New(h, "", 0), SummaryFile: h.summaryFile, Status: h.status, Changed: h.changed})
	if h.tune != nil {
		h.tune(srv)
	}
	os.Remove(h.socket)
	ln, err := net.Listen("unix", h.socket)
	if err != nil {
		h.t.Fatal(err)
	}
	h.srv = srv
	done := make(chan struct{})
	h.served = done
	go func() {
		defer close(done)
		srv.Serve(ln)
	}()
	h.t.Cleanup(func() {
		srv.Close()
		<-done
	})
}

// afterStart waits until Serve's clean-up of the last daemon's sessions has finished
// (settled), and fails if a run is going at that moment. Settling a session isn't a
// run, and a run only starts through drive, which counts it before it returns, so none
// going then means the clean-up started none. It doesn't cover a run that something
// else starts later.
func (h *harness) afterStart() {
	h.t.Helper()
	select {
	case <-h.srv.settled:
	case <-time.After(testTimeout):
		h.t.Fatal("the start never finished clearing up")
	}
	h.srv.mu.Lock()
	defer h.srv.mu.Unlock()
	if len(h.srv.running) != 0 {
		h.t.Fatalf("a start left runs going: %v", h.srv.running)
	}
}

// restart stands in for the daemon going down and coming back.
func (h *harness) restart() {
	h.t.Helper()
	if err := h.srv.Close(); err != nil {
		h.t.Fatal(err)
	}
	// Serve closing its listener removes the socket, which must not be the next one.
	<-h.served
	h.start()
}

func (h *harness) client(name string) *Client {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: name}})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { c.Close() })
	return c
}

func rpc[R any](t *testing.T, c *Client, method string, params any) R {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var out R
	if err := c.Call(ctx, method, params, &out); err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return out
}

func refused(t *testing.T, c *Client, method string, params any, code string) *Error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	err := c.Call(ctx, method, params, nil)
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("%s: got %v, want %s", method, err, code)
	}
	if e.Data.Code != code {
		t.Fatalf("%s: code %s (%s), want %s", method, e.Data.Code, e.Message, code)
	}
	return e
}

func (h *harness) session(c *Client, msgID string) Session {
	h.t.Helper()
	dir := filepath.Join(h.home, "work", msgID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	return rpc[SessionResult](h.t, c, "session.create", CreateSessionParams{ClientMsgID: msgID, Path: dir}).Session
}

func say(t *testing.T, c *Client, id event.SessionID, msgID, text string) uint64 {
	t.Helper()
	return rpc[SubmitResult](t, c, "session.submit", SubmitParams{SessionID: id, ClientMsgID: msgID, Input: Input{Content: textParts(text)}}).Seq
}

func textParts(text string) []event.Part { return []event.Part{{Type: event.PartText, Text: text}} }

// seed writes items straight into a session's log, as an agent would.
func (h *harness) seed(id event.SessionID, bodies ...event.Body) {
	h.t.Helper()
	ctx := context.Background()
	lease, err := h.store.Acquire(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	defer lease.Release()
	l, err := h.store.Open(ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	defer l.Close()
	for _, b := range bodies {
		item, err := randomItemID()
		if err != nil {
			h.t.Fatal(err)
		}
		if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: item, Body: b}); err != nil {
			h.t.Fatal(err)
		}
	}
}

func approval(id string) event.ApprovalRequest {
	return event.ApprovalRequest{
		ApprovalID: event.ApprovalID(id),
		Subject:    event.Subject{Type: "tool", Tool: "bash"},
		Title:      "run it",
		Options:    []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
}

// nextNote waits for a notification.
func nextNote(t *testing.T, c *Client) Notification {
	t.Helper()
	select {
	case n, ok := <-c.Notifications():
		if !ok {
			t.Fatal("connection closed")
		}
		return n
	case <-time.After(testTimeout):
		t.Fatal("no notification")
	}
	panic("unreachable")
}

func nextEntry(t *testing.T, c *Client) event.Entry {
	t.Helper()
	n := nextNote(t, c)
	if n.Method != NotifyEntry {
		t.Fatalf("got %s %s", n.Method, n.Params)
	}
	var p EntryParams
	if err := json.Unmarshal(n.Params, &p); err != nil {
		t.Fatal(err)
	}
	return p.Entry
}

func quiet(t *testing.T, c *Client) {
	t.Helper()
	select {
	case n := <-c.Notifications():
		t.Fatalf("unexpected %s %s", n.Method, n.Params)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestHelloReportsVersionAndGrants(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	c, hello, err := Dial(ctx, h.socket, HelloParams{Protocol: 0, Client: ClientInfo{Name: "omni-cli", Version: "0.9.0"}, Capabilities: []string{"deltas"}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if hello.Protocol != 0 || hello.Daemon.Version != "1.2.3" || hello.Daemon.Device != "laptop" || !slices.Equal(hello.Grants, []string{"*"}) {
		t.Errorf("hello = %+v", hello)
	}
	if !slices.Contains(hello.Capabilities, "sessions") {
		t.Errorf("capabilities = %v", hello.Capabilities)
	}
	v := rpc[VersionResult](t, c, "daemon.version", Empty{})
	if v.Protocol != ProtocolVersion || v.Version != "1.2.3" {
		t.Errorf("version = %+v", v)
	}
	refused(t, c, "daemon.hello", HelloParams{Protocol: 0, Client: ClientInfo{Name: "x"}}, CodeInvalidRequest)
}

// With nothing to run sessions, the daemon says so rather than leaving a client to
// guess from an empty answer.
func TestStatusWithoutNativeSessions(t *testing.T) {
	h := newHarness(t)
	got := rpc[StatusResult](t, h.client("x"), "daemon.status", Empty{})
	if got.Ready || got.Model.Ready || got.Model.Problem == "" || got.Sandbox.State != SandboxUnavailable || got.Providers == nil {
		t.Fatalf("%+v", got)
	}
}

func TestUnknownVersionGetsAClearError(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, _, err := Dial(ctx, h.socket, HelloParams{Protocol: 99, Client: ClientInfo{Name: "future"}})
	var e *Error
	if !errors.As(err, &e) || e.Data.Code != CodeVersionMismatch {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(e.Message, "99") || !slices.Equal(e.Data.Supported, []int{0}) {
		t.Errorf("error = %+v", e)
	}
}

// raw is a connection that hasn't said hello, for what a real client wouldn't send.
func raw(t *testing.T, h *harness, origin string) *websocket.Conn {
	t.Helper()
	nc, err := net.Dial("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nc.Close() })
	cfg, err := websocket.NewConfig("ws://omni/", origin)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := websocket.NewClient(cfg, nc)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func exchange(t *testing.T, ws *websocket.Conn, frame string) response {
	t.Helper()
	if err := websocket.Message.Send(ws, frame); err != nil {
		t.Fatal(err)
	}
	var data []byte
	ws.SetReadDeadline(time.Now().Add(testTimeout))
	if err := websocket.Message.Receive(ws, &data); err != nil {
		t.Fatal(err)
	}
	var r response
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRequestsThatArentValid(t *testing.T) {
	h := newHarness(t)
	ws := raw(t, h, localOrigin)
	for _, tt := range []struct {
		frame string
		rpc   int
		code  string
	}{
		{`{not json`, rpcParseError, CodeInvalidRequest},
		{`[1,2]`, rpcInvalidRequest, CodeInvalidRequest},
		{`{"id":1,"method":"daemon.version"}`, rpcInvalidRequest, CodeInvalidRequest},
		{`{"jsonrpc":"2.0","id":2,"method":"nope"}`, rpcMethodNotFound, CodeMethodNotFound},
		{`{"jsonrpc":"2.0","id":3,"method":"session.list"}`, rpcServerError, CodeNotInitialized},
		{`{"jsonrpc":"2.0","id":4,"method":"daemon.hello","params":{"client":{"name":"x"}}}`, rpcInvalidParams, CodeInvalidParams},
		{`{"jsonrpc":"2.0","id":5,"method":"daemon.hello","params":[1]}`, rpcInvalidParams, CodeInvalidParams},
	} {
		r := exchange(t, ws, tt.frame)
		if r.Error == nil || r.Error.Code != tt.rpc || r.Error.Data.Code != tt.code {
			t.Errorf("%s: got %+v", tt.frame, r.Error)
		}
	}
	r := exchange(t, ws, `{"jsonrpc":"2.0","id":"a","method":"daemon.version"}`)
	if r.Error != nil || string(r.ID) != `"a"` {
		t.Errorf("version before hello: %+v", r)
	}
}

func TestNotificationGetsNoReply(t *testing.T) {
	h := newHarness(t)
	ws := raw(t, h, localOrigin)
	if err := websocket.Message.Send(ws, `{"jsonrpc":"2.0","method":"daemon.version"}`); err != nil {
		t.Fatal(err)
	}
	r := exchange(t, ws, `{"jsonrpc":"2.0","id":7,"method":"daemon.version"}`)
	if string(r.ID) != "7" {
		t.Errorf("first reply was to %s", r.ID)
	}
}

// A stream asked for as a notification would never be named to its client, so it
// could never be unsubscribed. Each is refused, and takes no room: a full
// connection's worth of them leaves room for a real subscription.
func TestAStreamSentAsANotificationIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	ws := raw(t, h, localOrigin)
	exchange(t, ws, `{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{"protocol":0,"client":{"name":"raw"}}}`)
	for i := range maxSubscriptions {
		frame := `{"jsonrpc":"2.0","method":"daemon.watch"}`
		if i%2 == 0 {
			frame = fmt.Sprintf(`{"jsonrpc":"2.0","method":"session.subscribe","params":{"sessionId":%q}}`, s.ID)
		}
		if err := websocket.Message.Send(ws, frame); err != nil {
			t.Fatal(err)
		}
	}
	// Calls on a connection run in order, so this one comes after all of them.
	r := exchange(t, ws, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session.subscribe","params":{"sessionId":%q}}`, s.ID))
	if string(r.ID) != "2" || r.Error != nil {
		t.Fatalf("subscribe after the notifications: %+v", r)
	}
	for _, name := range []string{"session.subscribe", "daemon.watch", "browser.watch"} {
		if !methodTable[name].stream {
			t.Errorf("%s isn't marked as a stream", name)
		}
	}
}

func TestBrowserOriginIsRefused(t *testing.T) {
	h := newHarness(t)
	nc, err := net.Dial("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	cfg, err := websocket.NewConfig("ws://omni/", "https://evil.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := websocket.NewClient(cfg, nc); err == nil {
		t.Error("a browser origin got a connection")
	}
}

func TestConnectAndHangUpIsHarmless(t *testing.T) {
	h := newHarness(t)
	for range 3 {
		nc, err := net.Dial("unix", h.socket)
		if err != nil {
			t.Fatal(err)
		}
		nc.Close()
	}
	h.client("after")
}

func TestGrantsAreChecked(t *testing.T) {
	h := newHarness(t)
	s := h.session(h.client("owner"), "a")
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve, grantApproval} }
	phone := h.client("phone")
	rpc[ListSessionsResult](t, phone, "session.list", ListSessionsParams{})
	refused(t, phone, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "x", Input: Input{Content: textParts("hi")}}, CodeNotPermitted)
	refused(t, phone, "session.create", CreateSessionParams{ClientMsgID: "x", Path: h.home}, CodeNotPermitted)
	refused(t, phone, "project.create", CreateProjectParams{ClientMsgID: "x", Name: "p", Folders: []event.Folder{}}, CodeNotPermitted)
}

// A paired phone can see models and sessions. This machine's setup is its owner's.
func TestSetupNeedsTheConfigureGrant(t *testing.T) {
	h := newHarness(t)
	h.srv.grantsFor = func(ClientInfo) []string {
		return []string{grantObserve, grantPrompt, grantManage, grantApproval, grantTask}
	}
	phone := h.client("phone")
	refused(t, phone, "agent.status", Empty{}, CodeNotPermitted)
	refused(t, phone, "agent.link", AgentLinkParams{Agent: "claude", Linked: true}, CodeNotPermitted)
	refused(t, phone, "agent.command", AgentCommandParams{Agent: "claude", Path: "/p"}, CodeNotPermitted)
	refused(t, phone, "daemon.setModel", SetModelParams{Model: "m"}, CodeNotPermitted)
	refused(t, phone, "daemon.settings", Empty{}, CodeNotPermitted)
}

// withGateway is settings with one gateway, called acme.
type withGateway struct{ fakeSettings }

func (withGateway) IsGateway(name string) bool { return name == "acme" }

// Choosing a gateway is saying where every prompt goes, whichever method does it.
func TestSetModelCantChooseAGatewayWithoutTheGrant(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = withGateway{}
		s.grantsFor = func(ClientInfo) []string { return []string{grantConfigure} }
	}
	h.start()
	c := h.client("configure")
	refused(t, c, "daemon.setModel", SetModelParams{Model: "m", Backend: "acme"}, CodeNotPermitted)
	rpc[StatusResult](t, c, "daemon.setModel", SetModelParams{Model: "m", Backend: "mine"})
	rpc[StatusResult](t, c, "daemon.setModel", SetModelParams{Model: "m"})
}

type fakeSettings struct {
	err error
}

func (f fakeSettings) Settings() SettingsResult {
	return SettingsResult{Data: DataSettings{Home: "/h"}}
}
func (f fakeSettings) SetModel(SetModelParams) (StatusResult, error) {
	return StatusResult{Ready: true}, f.err
}
func (f fakeSettings) Models() ModelListResult { return ModelListResult{Default: "m"} }
func (f fakeSettings) Agents() AgentStatusResult {
	return AgentStatusResult{Agents: []AgentStatus{{Name: "claude"}}}
}
func (f fakeSettings) LinkAgent(p AgentLinkParams) (AgentStatus, error) {
	return AgentStatus{Name: p.Agent, Linked: p.Linked}, f.err
}

func (f fakeSettings) AgentCommand(p AgentCommandParams) (AgentCommandResult, error) {
	return AgentCommandResult{Command: "omni " + p.Agent}, f.err
}

func TestSetupMethodsReachTheDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.cfg.Settings = fakeSettings{}
	c := h.client("owner")
	if got := rpc[SettingsResult](t, c, "daemon.settings", Empty{}); got.Data.Home != "/h" {
		t.Fatalf("%+v", got)
	}
	if got := rpc[ModelListResult](t, c, "model.list", Empty{}); got.Default != "m" {
		t.Fatalf("%+v", got)
	}
	if got := rpc[AgentStatusResult](t, c, "agent.status", Empty{}); len(got.Agents) != 1 {
		t.Fatalf("%+v", got)
	}
	if got := rpc[AgentStatus](t, c, "agent.link", AgentLinkParams{Agent: "codex", Linked: true}); !got.Linked {
		t.Fatalf("%+v", got)
	}
	if got := rpc[AgentCommandResult](t, c, "agent.command", AgentCommandParams{Agent: "codex", Path: "/p"}); got.Command != "omni codex" {
		t.Fatalf("%+v", got)
	}
	if got := rpc[StatusResult](t, c, "daemon.setModel", SetModelParams{Model: "m"}); !got.Ready {
		t.Fatalf("%+v", got)
	}
	refused(t, c, "agent.command", AgentCommandParams{Agent: "codex"}, CodeInvalidParams)
	refused(t, c, "agent.command", AgentCommandParams{Agent: "codex", Path: "/p", ProjectID: "p"}, CodeInvalidParams)
	refused(t, c, "agent.command", AgentCommandParams{Agent: "codex", Path: "relative"}, CodeInvalidParams)
	refused(t, c, "agent.link", struct {
		Agent string `json:"agent"`
	}{"claude"}, CodeInvalidParams)
}

func TestSetupErrorsHaveCodes(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	for err, code := range map[error]string{
		ErrBadSetting:    CodeInvalidParams,
		ErrSettingLocked: CodeSettingLocked,
		ErrAgentNotReady: CodeAgentNotReady,
	} {
		h.srv.cfg.Settings = fakeSettings{err: fmt.Errorf("%w: a reason", err)}
		got := refused(t, c, "daemon.setModel", SetModelParams{Model: "m"}, code)
		if !strings.Contains(got.Message, "a reason") {
			t.Fatalf("%q", got.Message)
		}
		refused(t, c, "agent.link", AgentLinkParams{Agent: "a"}, code)
		refused(t, c, "agent.command", AgentCommandParams{Agent: "a", Path: "/p"}, code)
	}
}

func TestSetupWithoutSettingsFails(t *testing.T) {
	h := newHarness(t)
	c := h.client("owner")
	for method, params := range map[string]any{
		"daemon.settings": Empty{}, "model.list": Empty{}, "agent.status": Empty{},
		"agent.link": AgentLinkParams{Agent: "a"}, "agent.command": AgentCommandParams{Agent: "a", Path: "/p"},
		"daemon.setModel": SetModelParams{Model: "m"}, "model.refresh": ModelRefreshParams{},
	} {
		refused(t, c, method, params, CodeInternal)
	}
}

func TestEveryMethodHasAGrantOrIsTheHandshake(t *testing.T) {
	for name, m := range methodTable {
		if (m.grant == "") != m.beforeHello {
			t.Errorf("%s: grant %q, beforeHello %v", name, m.grant, m.beforeHello)
		}
	}
}

func TestMissingRequiredParams(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	for _, tt := range []struct {
		method string
		params any
	}{
		{"session.get", map[string]any{}},
		{"session.submit", map[string]any{"sessionId": s.ID, "input": "hi"}},
		{"session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "x"}},
		{"session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "x", "input": map[string]any{"content": []any{}}}},
		{"session.create", map[string]any{"path": h.home}},
		{"session.create", map[string]any{"clientMsgId": "x"}},
		{"session.create", map[string]any{"clientMsgId": "x", "path": "relative/path"}},
		{"session.cancel", map[string]any{"sessionId": s.ID}},
		{"session.resume", map[string]any{"sessionId": s.ID}},
		{"session.fork", map[string]any{"sessionId": s.ID}},
		{"task.write_stdin", map[string]any{"taskId": "t", "data": "x"}},
		{"approval.decide", map[string]any{"approvalId": "a", "decision": "allow_once"}},
		{"project.create", map[string]any{"name": "x", "folders": []any{}}},
		{"session.grantFolder", map[string]any{"sessionId": s.ID, "path": "/x", "access": "ro"}},
	} {
		refused(t, c, tt.method, tt.params, CodeInvalidParams)
	}
	long := strings.Repeat("x", maxClientMsgID+1)
	refused(t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: long}, CodeInvalidParams)
}

func TestIDsThatCouldEscapeAreRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	for _, id := range []event.SessionID{"../evil", ".", "a/b"} {
		refused(t, c, "session.get", SessionRef{SessionID: id}, CodeInvalidParams)
		refused(t, c, "session.subscribe", SubscribeParams{SessionID: id}, CodeInvalidParams)
	}
	refused(t, c, "project.get", ProjectRef{ProjectID: "../evil"}, CodeInvalidParams)
	refused(t, c, "session.get", SessionRef{SessionID: "ses_missing"}, CodeNotFound)
	refused(t, c, "project.get", ProjectRef{ProjectID: "prj_missing"}, CodeNotFound)
}

func TestInternalErrorsKeepTheirDetailToThemselves(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	seg := filepath.Join(h.home, "sessions", string(s.ID), "log", "000002.seg")
	if err := os.WriteFile(seg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(seg), "000004.seg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := refused(t, c, "session.get", SessionRef{SessionID: s.ID}, CodeInternal)
	if strings.Contains(e.Message, h.home) {
		t.Errorf("message leaks a path: %s", e.Message)
	}
}

func TestSessionListAndGet(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	a, b := h.session(c, "a"), h.session(c, "b")
	say(t, c, a.ID, "m1", "hello")
	h.seed(b.ID, approval("apr_1"))

	got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{Limit: 1})
	if len(got.Sessions) != 1 || got.NextCursor == "" {
		t.Fatalf("first page = %+v", got)
	}
	next := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{Limit: 1, Cursor: got.NextCursor})
	if len(next.Sessions) != 1 || next.NextCursor != "" || next.Sessions[0].ID == got.Sessions[0].ID {
		t.Fatalf("second page = %+v", next)
	}
	blocked := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{State: StateRequiresAction})
	if len(blocked.Sessions) != 1 || blocked.Sessions[0].ID != b.ID {
		t.Errorf("state filter = %+v", blocked)
	}
	byProject := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{ProjectID: a.ProjectID})
	if len(byProject.Sessions) != 1 || byProject.Sessions[0].ID != a.ID {
		t.Errorf("project filter = %+v", byProject)
	}
	refused(t, c, "session.list", ListSessionsParams{Cursor: "nope"}, CodeInvalidParams)

	s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: a.ID}).Session
	if s.LastSeq != 1 || s.State != StateIdle || s.Kind != nativeKind || s.ProjectID == "" || s.FolderEnforcement != EnforcedBySandbox || s.InputRefused != "" {
		t.Errorf("session = %+v", s)
	}
}

func TestListSkipsWhatAnOlderBuildLeft(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	h.session(c, "a")
	dir := filepath.Join(h.home, "sessions", "old-recording")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"started":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}); len(got.Sessions) != 1 {
		t.Errorf("sessions = %+v", got.Sessions)
	}
	refused(t, c, "session.get", SessionRef{SessionID: "old-recording"}, CodeNotFound)
}

// oldRecording leaves a directory the way the recorder did before the session log.
func oldRecording(t *testing.T, h *harness, name string) (dir, meta string) {
	t.Helper()
	dir = filepath.Join(h.home, "sessions", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta = `{"agent":"claude","agent_version":"2.1","start_time":"2026-01-02T03:04:05Z","exchanges":1,"summary":{"input_tokens_total":7}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exchanges.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, meta
}

// dirState is every file under dir with its bytes, which is what "left alone"
// means. A lock file is empty and taking one doesn't show.
func dirState(t *testing.T, dir string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		state[path] = info.ModTime().String() + "\n" + string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestEveryCallRefusesAnOldRecordingAndLeavesIt(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	h.session(c, "s") // makes the sessions directory
	const id event.SessionID = "2026-01-02T03-04-05-claude"
	dir, meta := oldRecording(t, h, string(id))
	before := dirState(t, dir)

	refused(t, c, "session.get", SessionRef{SessionID: id}, CodeNotFound)
	refused(t, c, "session.subscribe", SubscribeParams{SessionID: id}, CodeNotFound)
	refused(t, c, "session.submit", SubmitParams{SessionID: id, ClientMsgID: "m", Input: Input{Content: textParts("x")}}, CodeNotFound)
	refused(t, c, "session.resume", ResumeParams{SessionID: id, ClientMsgID: "m"}, CodeNotFound)
	refused(t, c, "session.interrupt", InterruptParams{SessionID: id, ClientMsgID: "m"}, CodeNotFound)
	refused(t, c, "session.grantFolder", GrantFolderParams{SessionID: id, ClientMsgID: "m", Path: "/tmp", Access: event.AccessRO}, CodeNotFound)

	if got, _ := os.ReadFile(filepath.Join(dir, "meta.json")); string(got) != meta {
		t.Fatalf("the recording's meta.json was rewritten:\n%s", got)
	}
	if after := dirState(t, dir); !maps.Equal(before, after) {
		t.Errorf("the recording changed: %v", after)
	}
}

func TestAMetaNamingAnotherSessionTakesNoWrites(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	h.session(c, "s")
	dir := filepath.Join(h.home, "sessions", "rec1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const meta = `{"id":"other","note":"written by an older build"}`
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	refused(t, c, "session.get", SessionRef{SessionID: "rec1"}, CodeNotFound)
	refused(t, c, "session.submit", SubmitParams{SessionID: "rec1", ClientMsgID: "m", Input: Input{Content: textParts("x")}}, CodeNotFound)
	if got, _ := os.ReadFile(filepath.Join(dir, "meta.json")); string(got) != meta {
		t.Fatalf("meta.json was rewritten:\n%s", got)
	}
}

func TestOneTornRecordingLeavesTheListWhole(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	dir, _ := oldRecording(t, h, "2026-08-30T08-17-02-claude")
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), []byte(`{"agent":"claude","start_ti`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	if len(got.Sessions) != 1 || got.Sessions[0].ID != s.ID {
		t.Errorf("sessions = %+v", got.Sessions)
	}
	refused(t, c, "session.get", SessionRef{SessionID: "2026-08-30T08-17-02-claude"}, CodeNotFound)
}

// waitIdle returns once nothing has the session open.
func waitIdle(t *testing.T, h *harness, id event.SessionID) {
	t.Helper()
	var err error
	if !pollUntil(testTimeout, func() bool {
		var hold sessionlog.Hold
		hold, err = h.store.Hold(context.Background(), id)
		if err != nil {
			return !errors.Is(err, sessionlog.ErrLeaseHeld)
		}
		if err = hold.Release(); err != nil {
			t.Fatal(err)
		}
		return true
	}) || err != nil {
		t.Fatal(err)
	}
}

// A last line a crash left half written. Opening the log would cut it.
func tearTail(t *testing.T, h *harness, id event.SessionID) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(h.home, "sessions", string(id), "log", "000001.seg"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(`{"seq":9,"it`); err != nil {
		t.Fatal(err)
	}
}

func TestLookingAtASessionLeavesItAsItWas(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "hello")
	waitIdle(t, h, s.ID)
	tearTail(t, h, s.ID)

	dir := filepath.Join(h.home, "sessions", string(s.ID))
	before := dirState(t, dir)

	zero := uint64(0)
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &zero})
	for want := uint64(1); want <= s.LastSeq+1; want++ {
		if e := nextEntry(t, c); e.Seq != want {
			t.Fatalf("got %d, want %d", e.Seq, want)
		}
	}
	rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID})
	rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{})
	rpc[Empty](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID})
	waitIdle(t, h, s.ID)

	after := dirState(t, dir)
	if !maps.Equal(before, after) {
		for path, state := range after {
			if before[path] != state {
				t.Errorf("%s changed", path)
			}
		}
	}
}

// A read of a session nothing has open comes from the files, and a bad line under
// the watermark must not read as a short history. Refusing it writes nothing: only
// a write opens the log, and that is refused too.
func TestReadingAnIdleSessionReportsDamageBelowTheWatermark(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	say(t, c, s.ID, "m1", "hello")
	say(t, c, s.ID, "m2", "again")
	waitIdle(t, h, s.ID)

	seg := filepath.Join(h.home, "sessions", string(s.ID), "log", "000001.seg")
	data, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	data[bytes.IndexByte(data, '\n')+1] = 'X' // the second line
	if err := os.WriteFile(seg, data, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.home, "sessions", string(s.ID))
	before := dirState(t, dir)

	zero := uint64(0)
	refused(t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &zero}, CodeInternal)
	refused(t, c, "session.get", SessionRef{SessionID: s.ID}, CodeInternal)
	if after := dirState(t, dir); !maps.Equal(before, after) {
		for path, state := range after {
			if before[path] != state {
				t.Errorf("%s changed", path)
			}
		}
		t.Errorf("%d files became %d", len(before), len(after))
	}

	// Another client, in another call, gets the same answer, so nothing was held.
	refused(t, h.client("d"), "session.subscribe", SubscribeParams{SessionID: s.ID, From: &zero}, CodeInternal)
}

func TestASubscriberFollowsAnIdleSessionIntoItsFirstWrite(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	head := say(t, c, s.ID, "m1", "hello")
	waitIdle(t, h, s.ID)
	epoch := func() uint64 {
		meta, err := h.store.Get(context.Background(), s.ID)
		if err != nil {
			t.Fatal(err)
		}
		return meta.Epoch
	}
	was := epoch()

	from := head
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &from})
	if e := nextEntry(t, c); e.Seq != head {
		t.Fatalf("replayed %d, want %d", e.Seq, head)
	}
	if epoch() != was {
		t.Errorf("subscribing moved the epoch from %d to %d", was, epoch())
	}

	seq := say(t, h.client("other"), s.ID, "m2", "again")
	if seq != head+1 {
		t.Fatalf("seq %d after %d", seq, head)
	}
	if e := nextEntry(t, c); e.Seq != seq {
		t.Fatalf("tailed %d, want %d", e.Seq, seq)
	}
	if epoch() <= was {
		t.Errorf("a write didn't move the epoch from %d", was)
	}
}

// Nothing here is running a session that stopped inside a turn, whichever way the
// daemon came to have it open.
func TestAnIdleSessionIsNotRunning(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	s := h.session(c, "s")
	waitIdle(t, h, s.ID)
	h.seed(s.ID, event.Notice{Level: "info", Code: loop.NoticeTurnStarted, Text: "turn started"})
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if r.Session.State != StateIdle {
		t.Errorf("state = %s", r.Session.State)
	}
}

func TestListDoesNotDisturbASessionAnotherProcessIsWriting(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	l, lease, err := h.store.Create(ctx, event.SessionMeta{ID: "ses_wrapped", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer l.Close()
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "i1", Body: event.Notice{Level: "info", Code: "c", Text: "t"}}); err != nil {
		t.Fatal(err)
	}
	c := h.client("a")
	s := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "ses_wrapped"}).Session
	if s.LastSeq != 1 || s.State != StateIdle || s.FolderEnforcement != EnforcedByAgent {
		t.Errorf("session = %+v", s)
	}
	if err := lease.Renew(); err != nil {
		t.Errorf("looking moved the lease: %v", err)
	}
	refused(t, c, "session.grantFolder", GrantFolderParams{SessionID: "ses_wrapped", ClientMsgID: "m", Path: "/tmp", Access: event.AccessRO}, CodeSessionBusy)
}

func TestSubmitTakesAStringOrContent(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	rpc[SubmitResult](t, c, "session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "m1", "input": "add a 422"})
	rpc[SubmitResult](t, c, "session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "m2", "input": map[string]any{"content": []any{map[string]any{"type": "text", "text": "and tests"}}}})
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: new(uint64)})
	first, second := nextEntry(t, c), nextEntry(t, c)
	if first.Item.Body.(event.UserMessage).Content[0].Text != "add a 422" ||
		second.Item.Body.(event.UserMessage).Content[0].Text != "and tests" {
		t.Errorf("entries = %+v, %+v", first, second)
	}
	if first.Item.Body.(event.UserMessage).Source != event.SourceHuman {
		t.Errorf("source = %v", first.Item.Body)
	}
}

func TestSubscribeReplaysThenTailsDownOnePath(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	for i := range 3 {
		say(t, c, s.ID, fmt.Sprint("m", i), "x")
	}
	from := uint64(2)
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &from})
	if r.HeadSeq != 3 || r.SubscriptionID == "" || r.Session.ID != s.ID || r.WriterEpoch == 0 {
		t.Fatalf("result = %+v", r)
	}
	if got := nextEntry(t, c).Seq; got != 2 {
		t.Errorf("first entry %d", got)
	}
	if got := nextEntry(t, c).Seq; got != 3 {
		t.Errorf("second entry %d", got)
	}
	say(t, c, s.ID, "m3", "x")
	if got := nextEntry(t, c).Seq; got != 4 {
		t.Errorf("live entry %d", got)
	}
	rpc[Empty](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID})
	say(t, c, s.ID, "m4", "x")
	quiet(t, c)
	refused(t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID}, CodeNotFound)
}

func TestSubscribeWithNoCursorSkipsHistory(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	say(t, c, s.ID, "m1", "x")
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if r.HeadSeq != 1 {
		t.Fatalf("head = %d", r.HeadSeq)
	}
	quiet(t, c)
	say(t, c, s.ID, "m2", "x")
	if got := nextEntry(t, c).Seq; got != 2 {
		t.Errorf("entry %d", got)
	}
}

func TestSubscribePastTheHeadIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	from := uint64(50)
	refused(t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &from}, CodeInvalidParams)
}

// The reply has to arrive first, even when there is history to send straight away.
func TestSnapshotArrivesBeforeEntries(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	say(t, c, s.ID, "m1", "x")
	ws := raw(t, h, localOrigin)
	exchange(t, ws, `{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{"protocol":0,"client":{"name":"raw"}}}`)
	r := exchange(t, ws, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session.subscribe","params":{"sessionId":%q,"from":0}}`, s.ID))
	if string(r.ID) != "2" {
		t.Fatalf("first frame after subscribe wasn't the reply: %+v", r)
	}
}

func TestSnapshotCarriesWhatIsWaiting(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.seed(s.ID,
		approval("apr_1"),
		approval("apr_2"),
		event.ApprovalDecision{ApprovalID: "apr_1", Decision: event.AllowOnce, By: "x"},
		event.Todo{Steps: []event.TodoStep{{Text: "one", Status: event.StepPending}}},
		event.Todo{Steps: []event.TodoStep{{Text: "two", Status: event.StepPending}}},
		event.Task{TaskID: "t1", TaskKind: "shell", State: "running"},
		event.Task{TaskID: "t1", TaskKind: "shell", State: "completed"},
		event.Task{TaskID: "t2", TaskKind: "shell", State: "running"},
		event.Taint{Reason: "r", Source: "s"},
	)
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if len(r.PendingApprovals) != 1 || r.PendingApprovals[0].ApprovalID != "apr_2" {
		t.Errorf("pending = %+v", r.PendingApprovals)
	}
	if r.Todo == nil || r.Todo.Steps[0].Text != "two" {
		t.Errorf("todo = %+v", r.Todo)
	}
	if len(r.Tasks) != 2 || r.Tasks[0].State != "completed" {
		t.Errorf("tasks = %+v", r.Tasks)
	}
	if r.TodoStale {
		t.Error("nothing said the list was stale")
	}
	if !r.Session.Tainted || r.Session.State != StateRequiresAction || r.HeadSeq != 9 {
		t.Errorf("session = %+v, head %d", r.Session, r.HeadSeq)
	}
}

// Everything at or below headSeq is in the snapshot and everything above it comes
// as an entry, however fast the writer is going. Each round reads a counter that a
// missed or doubled todo would throw off.
func TestSnapshotAndHeadAreOneStep(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	hold := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	go func() {
		for range c.Notifications() {
		}
	}()
	w := h.srv.Live(s.ID)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			todo := event.Todo{Steps: []event.TodoStep{{Text: strconv.Itoa(i), Status: event.StepPending}}}
			if _, err := w.Submit(context.Background(), fmt.Sprint("k", i), event.Item{Body: todo}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	reader := h.client("reader")
	for range 50 {
		r := rpc[SubscribeResult](t, reader, "session.subscribe", SubscribeParams{SessionID: s.ID})
		if r.HeadSeq > hold.HeadSeq {
			// The todo at head is the one written at seq head.
			if r.Todo == nil || r.Todo.Steps[0].Text != strconv.FormatUint(r.HeadSeq-hold.HeadSeq-1, 10) {
				t.Fatalf("head %d, todo %+v", r.HeadSeq, r.Todo)
			}
		}
		e := nextEntry(t, reader)
		if e.Seq != r.HeadSeq+1 {
			t.Fatalf("head %d, then entry %d", r.HeadSeq, e.Seq)
		}
		rpc[Empty](t, reader, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID})
		for len(reader.Notifications()) > 0 {
			<-reader.Notifications()
		}
	}
	close(stop)
	wg.Wait()
}

func TestManySubscribersSeeTheSameEntries(t *testing.T) {
	h := newHarness(t)
	writer := h.client("writer")
	s := h.session(writer, "a")
	readers := make([]*Client, 8)
	for i := range readers {
		readers[i] = h.client(fmt.Sprint("reader", i))
		rpc[SubscribeResult](t, readers[i], "session.subscribe", SubscribeParams{SessionID: s.ID})
	}
	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			if err := writer.Call(ctx, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: fmt.Sprint("m", i), Input: Input{Content: textParts("x")}}, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, r := range readers {
		for want := uint64(1); want <= n; want++ {
			if got := nextEntry(t, r).Seq; got != want {
				t.Fatalf("got seq %d, want %d", got, want)
			}
		}
	}
}

func TestDroppedConnectionFreesTheSession(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	c.Close()
	var lease sessionlog.Lease
	waitFor(t, func() bool {
		var err error
		lease, err = h.store.Acquire(context.Background(), s.ID)
		return err == nil
	})
	lease.Release()
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	if !pollUntil(testTimeout, ok) {
		t.Fatal("timed out")
	}
}

// pollUntil is the one deadline-bounded poll these tests share, for state the daemon
// gives no event for. A channel or the event stream is better wherever there is one.
func pollUntil(timeout time.Duration, ok func() bool) bool {
	deadline := time.Now().Add(timeout)
	for !ok() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond) // sleep: the shared deadline-bounded poll, last resort
	}
	return true
}

func TestCloseGivesUpEveryLease(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	lease, err := h.store.Acquire(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
}

// flood writes entries that don't each wait for an fsync, which is the only way to
// outrun a reader in a test that also has to finish. Every so often one does, or
// the log would see it all at once and cut the reader off before its first entry.
// done counts the entries written, so a caller can tell slow from stuck.
func flood(t *testing.T, w sessionlog.Writer, n int, done *atomic.Int64) {
	t.Helper()
	padding := strings.Repeat("x", 4096)
	for i := range n {
		var body event.Body = event.ModelCall{Model: padding, ThreadID: "main", ThreadKind: event.ThreadMain, BodyRef: "r"}
		if i%100 == 0 {
			body = note("sync")
		}
		if _, err := w.Submit(context.Background(), fmt.Sprint("flood", i), event.Item{Body: body}); err != nil {
			t.Error(err) // not Fatal: this runs off the test's goroutine
			return
		}
		done.Add(1)
	}
}

// A client that stops reading costs the writer nothing, and is cut off with a way
// back: everything it missed is still in the log.
func TestSlowSubscriberGetsAGapAndResumes(t *testing.T) {
	h := newHarness(t)
	// However long the flood takes, this is about falling behind, not being dropped.
	h.tune = func(s *Server) { s.writeTimeout = 10 * testTimeout }
	h.restart()
	c := h.client("writer")
	s := h.session(c, "a")
	// Stands in for whatever runs the session, which keeps it open throughout.
	running := h.srv.hub.held(s.ID)
	if running == nil {
		running, _ = h.srv.hub.use(context.Background(), s.ID)
	}
	defer h.srv.hub.done(running)

	stalled := raw(t, h, localOrigin)
	exchange(t, stalled, `{"jsonrpc":"2.0","id":1,"method":"daemon.hello","params":{"protocol":0,"client":{"name":"stalled"}}}`)
	sub := exchange(t, stalled, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"session.subscribe","params":{"sessionId":%q}}`, s.ID))
	var result SubscribeResult
	if err := json.Unmarshal(sub.Result, &result); err != nil {
		t.Fatal(err)
	}

	// A session that went idle starts a subscription with a replay, and a replay is
	// paced by its reader and never cut off. An entry that comes through is one from
	// the live tail, which is where a reader can fall behind.
	first := say(t, c, s.ID, "first", "x")
	stalled.SetReadDeadline(time.Now().Add(testTimeout))
	var live []byte
	if err := websocket.Message.Receive(stalled, &live); err != nil {
		t.Fatal(err)
	}

	const total = 4000
	done := make(chan struct{})
	var written atomic.Int64
	go func() {
		defer close(done)
		flood(t, running.w, total, &written)
	}()
	// How long the flood takes depends on the machine, as every entry is a write
	// and under -race on a busy one that is a long time. What would mean the writer is
	// blocked behind the reader is no entry written for a whole timeout, so that
	// is what is waited for.
	for waiting := true; waiting; {
		before := written.Load()
		select {
		case <-done:
			waiting = false
		case <-time.After(testTimeout):
			if written.Load() == before {
				t.Fatalf("the writer is stuck behind a client that isn't reading, after %d entries", before)
			}
		}
	}
	if written.Load() != total {
		t.Fatalf("wrote %d of %d entries", written.Load(), total)
	}
	// One more fsync, so the log notices how far behind the reader is.
	say(t, c, s.ID, "last", "x")

	// Now the client wakes up: its backlog, in order, then the gap.
	last := first
	for {
		stalled.SetReadDeadline(time.Now().Add(testTimeout))
		var data []byte
		if err := websocket.Message.Receive(stalled, &data); err != nil {
			t.Fatalf("after seq %d: %v", last, err)
		}
		var msg struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Method == NotifyGap {
			var gap GapParams
			if err := json.Unmarshal(msg.Params, &gap); err != nil {
				t.Fatal(err)
			}
			if gap.SubscriptionID != result.SubscriptionID || gap.SessionID != s.ID || gap.LastSeq != last {
				t.Errorf("gap = %+v, last entry %d", gap, last)
			}
			break
		}
		var p EntryParams
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			t.Fatal(err)
		}
		if p.Entry.Seq != last+1 {
			t.Fatalf("entry %d after %d", p.Entry.Seq, last)
		}
		last = p.Entry.Seq
	}
	if last == first || last >= total {
		t.Fatalf("last = %d: the test didn't fall behind", last)
	}

	// The subscription is gone, and a new one picks up exactly where it stopped.
	waitFor(t, func() bool {
		_, err := subscriptionOf(h.srv, result.SubscriptionID)
		return err != nil
	})
	again := h.client("resumed")
	from := last + 1
	head := rpc[SubscribeResult](t, again, "session.subscribe", SubscribeParams{SessionID: s.ID, From: &from})
	if head.HeadSeq != total+2 {
		t.Fatalf("head = %d", head.HeadSeq)
	}
	for want := from; want <= head.HeadSeq; want++ {
		if e := nextEntry(t, again); e.Seq != want {
			t.Fatalf("got %d, want %d", e.Seq, want)
		}
	}
}

func TestLogFailureEndsTheSubscriptionTheSameWay(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID})
	l := h.srv.hub.held(s.ID)
	defer h.srv.hub.done(l)
	w, err := localWriter(context.Background(), l.w)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.log.Close(); err != nil {
		t.Fatal(err)
	}
	n := nextNote(t, c)
	var gap GapParams
	if err := json.Unmarshal(n.Params, &gap); err != nil {
		t.Fatal(err)
	}
	if n.Method != NotifyGap || gap.SubscriptionID != r.SubscriptionID {
		t.Errorf("got %s %+v", n.Method, gap)
	}
}

func subscriptionOf(s *Server, id string) (*subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		c.mu.Lock()
		sub := c.subs[id]
		c.mu.Unlock()
		if sub != nil {
			return sub, nil
		}
	}
	return nil, errors.New("no subscription")
}

func TestDeltasReachOnlyWhoAskedAndAreDroppedNotQueued(t *testing.T) {
	h := newHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "a")
	with, without := h.client("with"), h.client("without")
	r := rpc[SubscribeResult](t, with, "session.subscribe", SubscribeParams{SessionID: s.ID, Deltas: true})
	rpc[SubscribeResult](t, without, "session.subscribe", SubscribeParams{SessionID: s.ID})
	waitFor(t, func() bool {
		h.srv.hub.mu.Lock()
		defer h.srv.hub.mu.Unlock()
		return len(h.srv.hub.sessions[s.ID].subs) == 2
	})

	h.srv.Delta(event.Delta{SessionID: s.ID, ItemID: "itm_a", Field: "text", Text: "Adding"})
	n := nextNote(t, with)
	var d DeltaParams
	if err := json.Unmarshal(n.Params, &d); err != nil {
		t.Fatal(err)
	}
	if n.Method != NotifyDelta || d.SubscriptionID != r.SubscriptionID || d.ItemID != "itm_a" || d.Text != "Adding" {
		t.Errorf("delta = %s %s", n.Method, n.Params)
	}
	quiet(t, without)

	// A flood must never wait for a client, whatever the client is doing.
	flooded := make(chan struct{})
	go func() {
		defer close(flooded)
		for range 100000 {
			h.srv.Delta(event.Delta{SessionID: s.ID, ItemID: "itm_a", Field: "text", Text: "x"})
		}
	}()
	select {
	case <-flooded:
	case <-time.After(testTimeout):
		t.Fatal("a flood is stuck behind a client that isn't reading")
	}
	h.srv.Delta(event.Delta{SessionID: "ses_nobody", ItemID: "i", Field: "text", Text: "x"})
}

func TestRetrySubmitReturnsTheFirstResult(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "a")
	first := say(t, c, s.ID, "m1", "hello")

	// A new connection, as after a drop, with the same identity.
	c.Close()
	again := h.client("cli")
	if got := say(t, again, s.ID, "m1", "hello"); got != first {
		t.Errorf("retry got seq %d, first was %d", got, first)
	}
	if got := rpc[SessionResult](t, again, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq; got != 1 {
		t.Errorf("log has %d entries", got)
	}
}

func TestRetrySurvivesADaemonRestart(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "a")
	first := say(t, c, s.ID, "m1", "hello")
	say(t, c, s.ID, "m2", "more")
	h.restart()
	again := h.client("cli")
	if got := say(t, again, s.ID, "m1", "hello"); got != first {
		t.Errorf("retry got seq %d, first was %d", got, first)
	}
	if got := rpc[SessionResult](t, again, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq; got != 2 {
		t.Errorf("log has %d entries", got)
	}
}

func TestTwoClientsCanUseTheSameClientMsgID(t *testing.T) {
	h := newHarness(t)
	a, b := h.client("a"), h.client("b")
	s := h.session(a, "s")
	if x, y := say(t, a, s.ID, "c1", "same"), say(t, b, s.ID, "c1", "same"); x == y {
		t.Errorf("both landed at %d", x)
	}
}

func TestClientIDSeparatesCopiesOfOneClient(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	dial := func(id string) *Client {
		c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: 0, Client: ClientInfo{Name: "omni-cli", ID: id}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	one, two := dial("one"), dial("two")
	s := h.session(one, "s")
	if x, y := say(t, one, s.ID, "c1", "same"), say(t, two, s.ID, "c1", "same"); x == y {
		t.Errorf("both landed at %d", x)
	}
}

func TestClientKeyCannotBeForgedByMovingTheSeparator(t *testing.T) {
	if clientKey("a:b", "c") == clientKey("a", "b:c") {
		t.Error("two different pairs made one key")
	}
}

// Two copies of one client sharing a name and a counter would otherwise lose a
// message and be told it was delivered.
func TestReusedClientMsgIDWithOtherContentIsRefused(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	s := h.session(c, "a")
	say(t, c, s.ID, "c1", "first")
	refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "c1", Input: Input{Content: textParts("second")}}, CodeClientMsgReuse)
}

func TestCreateIsIdempotent(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	dir := filepath.Join(h.home, "work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	params := CreateSessionParams{ClientMsgID: "c1", Path: dir, Name: "orders", Model: "m", Input: &Input{Content: textParts("hi")}}
	first := rpc[SessionResult](t, c, "session.create", params).Session
	if first.Name != "orders" || first.Model != "m" || first.LastSeq != 1 || first.ProjectID == "" || len(first.Folders) != 1 {
		t.Fatalf("session = %+v", first)
	}
	h.restart()
	c = h.client("cli")
	again := rpc[SessionResult](t, c, "session.create", params).Session
	if again.ID != first.ID || again.LastSeq != 1 {
		t.Errorf("retry = %+v", again)
	}
	other := h.client("other")
	if rpc[SessionResult](t, other, "session.create", params).Session.ID == first.ID {
		t.Error("two clients got one session")
	}
	if got := rpc[ListSessionsResult](t, c, "session.list", ListSessionsParams{}); len(got.Sessions) != 2 {
		t.Errorf("%d sessions", len(got.Sessions))
	}
}

func TestConcurrentCreateRetriesMakeOneSession(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(h.home, "work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ids := make([]event.SessionID, 8)
	var wg sync.WaitGroup
	for i := range ids {
		c := h.client("cli")
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			var r SessionResult
			if err := c.Call(ctx, "session.create", CreateSessionParams{ClientMsgID: "c1", Path: dir}, &r); err != nil {
				t.Error(err)
				return
			}
			ids[i] = r.Session.ID
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Errorf("ids = %v", ids)
		}
	}
}

func TestCreateNeedsAProjectThatExists(t *testing.T) {
	h := newHarness(t)
	c := h.client("cli")
	refused(t, c, "session.create", CreateSessionParams{ClientMsgID: "c1", ProjectID: "prj_missing"}, CodeNotFound)
}

func TestApprovalFirstAnswerWinsUnderARace(t *testing.T) {
	h := newHarness(t)
	owner := h.client("owner")
	s := h.session(owner, "a")
	h.seed(s.ID, approval("apr_1"))

	const n = 16
	results := make([]error, n)
	seqs := make([]uint64, n)
	var wg sync.WaitGroup
	for i := range n {
		c := h.client(fmt.Sprint("c", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			decision := event.AllowOnce
			if i%2 == 1 {
				decision = event.RejectOnce
			}
			var r SeqResult
			results[i] = c.Call(ctx, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d", Decision: decision}, &r)
			seqs[i] = r.Seq
		}()
	}
	wg.Wait()

	winners := 0
	for i, err := range results {
		if err == nil {
			winners++
			continue
		}
		var e *Error
		if !errors.As(err, &e) || e.Data.Code != CodeAlreadyDecided || e.Data.Decision == nil {
			t.Fatalf("client %d: %v", i, err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d winners", winners)
	}
	if got := rpc[ListApprovalsResult](t, owner, "approval.list", ListApprovalsParams{}); len(got.Approvals) != 0 {
		t.Errorf("still pending: %+v", got)
	}
	if s := rpc[SessionResult](t, owner, "session.get", SessionRef{SessionID: s.ID}).Session; s.LastSeq != 2 || s.State != StateIdle {
		t.Errorf("session = %+v", s)
	}
}

func TestSecondAnswerIsToldWhoWon(t *testing.T) {
	h := newHarness(t)
	a, b := h.client("alice"), h.client("bob")
	s := h.session(a, "a")
	h.seed(s.ID, approval("apr_1"))

	pending := rpc[ListApprovalsResult](t, a, "approval.list", ListApprovalsParams{})
	if len(pending.Approvals) != 1 || pending.Approvals[0].SessionID != s.ID {
		t.Fatalf("pending = %+v", pending)
	}
	seq := rpc[SeqResult](t, a, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d1", Decision: event.AllowOnce}).Seq
	if seq != 2 {
		t.Errorf("seq = %d", seq)
	}
	e := refused(t, b, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d2", Decision: event.RejectOnce}, CodeAlreadyDecided)
	if e.Data.Decision.Decision != event.AllowOnce || e.Data.Decision.By != clientKey("alice", "") {
		t.Errorf("winner = %+v", e.Data.Decision)
	}
	// The winner's own retry is the first result again, not a refusal.
	if got := rpc[SeqResult](t, a, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d1", Decision: event.AllowOnce}).Seq; got != seq {
		t.Errorf("retry seq = %d", got)
	}

	h.restart()
	c := h.client("carol")
	refused(t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d3", Decision: event.AllowOnce, SessionID: s.ID}, CodeAlreadyDecided)
}

func TestDecisionMustBeOneOffered(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.seed(s.ID, approval("apr_1"))
	refused(t, c, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowAlways}, CodeInvalidParams)
	refused(t, c, "approval.decide", DecideParams{ApprovalID: "apr_nope", ClientMsgID: "e", Decision: event.AllowOnce}, CodeNotFound)
}

func TestDecisionReachesSubscribers(t *testing.T) {
	h := newHarness(t)
	a, b := h.client("a"), h.client("b")
	s := h.session(a, "a")
	h.seed(s.ID, approval("apr_1"))
	r := rpc[SubscribeResult](t, b, "session.subscribe", SubscribeParams{SessionID: s.ID})
	if len(r.PendingApprovals) != 1 {
		t.Fatalf("pending = %+v", r.PendingApprovals)
	}
	rpc[SeqResult](t, a, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d", Decision: event.AllowOnce})
	e := nextEntry(t, b)
	if d, ok := e.Item.Body.(event.ApprovalDecision); !ok || d.By != clientKey("a", "") {
		t.Errorf("entry = %+v", e)
	}
}

func child(id event.SessionID, parent event.SessionID) event.SessionMeta {
	return event.SessionMeta{ID: id, Kind: nativeKind, Parent: &event.ParentRef{Session: parent, ToolCallID: "tc"}}
}

func (h *harness) newChild(parent, id event.SessionID, bodies ...event.Body) {
	h.t.Helper()
	ctx := context.Background()
	l, lease, err := h.store.Create(ctx, child(id, parent))
	if err != nil {
		h.t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		h.t.Fatal(err)
	}
	if err := lease.Release(); err != nil {
		h.t.Fatal(err)
	}
	h.seed(id, bodies...)
}

func announce(id event.SessionID) event.ChildSession {
	return event.ChildSession{SessionID: id, ToolCallID: "tc", State: "running"}
}

func note(text string) event.Notice {
	return event.Notice{Level: "info", Code: "test", Text: text}
}

func TestTreeHasAHeadPerSession(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.newChild(s.ID, "ses_child", note("1"), note("2"), event.Todo{Steps: []event.TodoStep{{Text: "x", Status: event.StepPending}}})
	h.newChild("ses_child", "ses_grandchild", approval("apr_deep"))
	h.seed("ses_child", announce("ses_grandchild"))
	h.seed(s.ID, announce("ses_child"))

	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, Tree: true})
	if r.HeadSeq != 1 || len(r.Tree) != 2 {
		t.Fatalf("result = %+v", r)
	}
	heads := map[event.SessionID]uint64{}
	for _, node := range r.Tree {
		heads[node.Session.ID] = node.HeadSeq
	}
	if heads["ses_child"] != 4 || heads["ses_grandchild"] != 1 {
		t.Errorf("heads = %v", heads)
	}
	if r.Tree[1].PendingApprovals[0].ApprovalID != "apr_deep" {
		t.Errorf("grandchild state = %+v", r.Tree[1])
	}
	quiet(t, c)

	h.srv.Live("ses_child").Submit(context.Background(), "k", event.Item{Body: note("3")})
	e := nextEntry(t, c)
	if e.SessionID != "ses_child" || e.Seq != 5 {
		t.Errorf("entry = %+v", e)
	}
	h.srv.Live("ses_grandchild").Submit(context.Background(), "k", event.Item{Body: note("x")})
	if e := nextEntry(t, c); e.SessionID != "ses_grandchild" || e.Seq != 2 {
		t.Errorf("entry = %+v", e)
	}
}

// The parent's announcement comes first even when the child has a long history
// ready to go, and even in a replay.
func TestChildEntriesWaitForTheirAnnouncement(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	bodies := make([]event.Body, 200)
	for i := range bodies {
		bodies[i] = note(strconv.Itoa(i))
	}
	h.newChild(s.ID, "ses_child", bodies...)
	h.seed(s.ID, note("before"), note("before"), announce("ses_child"), note("after"))

	for range 20 {
		c := h.client("a")
		r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: new(uint64), Tree: true})
		announced := false
		seen := 0
		for seen < 204 {
			e := nextEntry(t, c)
			seen++
			if e.SessionID == s.ID {
				if _, ok := e.Item.Body.(event.ChildSession); ok {
					announced = true
				}
			} else if !announced {
				t.Fatalf("child seq %d arrived before its announcement", e.Seq)
			}
		}
		rpc[Empty](t, c, "session.unsubscribe", UnsubscribeParams{SubscriptionID: r.SubscriptionID})
		c.Close()
	}
}

func TestChildAnnouncedLaterIsPickedUpFromItsStart(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, Tree: true})
	if len(r.Tree) != 0 {
		t.Fatalf("tree = %+v", r.Tree)
	}
	h.newChild(s.ID, "ses_child", note("1"), note("2"))
	if _, err := h.srv.Live(s.ID).Submit(context.Background(), "k", event.Item{Body: announce("ses_child")}); err != nil {
		t.Fatal(err)
	}
	if e := nextEntry(t, c); e.SessionID != s.ID {
		t.Fatalf("entry = %+v", e)
	}
	for want := uint64(1); want <= 2; want++ {
		if e := nextEntry(t, c); e.SessionID != "ses_child" || e.Seq != want {
			t.Fatalf("entry = %+v", e)
		}
	}
}

func TestTreeCursorsResumeEachSession(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.newChild(s.ID, "ses_child", note("1"), note("2"), note("3"))
	h.seed(s.ID, announce("ses_child"), note("after"))

	from := uint64(3)
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{
		SessionID: s.ID, From: &from, Tree: true,
		Cursors: map[event.SessionID]uint64{"ses_child": 3},
	})
	if e := nextEntry(t, c); e.SessionID != "ses_child" || e.Seq != 3 {
		t.Errorf("entry = %+v", e)
	}
	quiet(t, c)
}

func TestWithoutTreeChildrenStayOut(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.newChild(s.ID, "ses_child", note("1"))
	h.seed(s.ID, announce("ses_child"))
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: new(uint64)})
	if len(r.Tree) != 0 {
		t.Errorf("tree = %+v", r.Tree)
	}
	nextEntry(t, c)
	quiet(t, c)
}

func TestASessionThatContainsItselfDoesNotHang(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.seed(s.ID, announce(s.ID), announce("ses_missing"))
	r := rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, Tree: true})
	if len(r.Tree) != 0 {
		t.Errorf("tree = %+v", r.Tree)
	}
}

func TestCancelCascadesAndResumeReopens(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.newChild(s.ID, "ses_child")
	h.newChild("ses_child", "ses_grandchild")
	h.seed("ses_child", announce("ses_grandchild"))
	h.seed(s.ID, announce("ses_child"))

	got := rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "c1"})
	if !slices.Equal(got.Cancelled, []event.SessionID{s.ID, "ses_child", "ses_grandchild"}) {
		t.Fatalf("cancelled = %v", got.Cancelled)
	}
	for _, id := range got.Cancelled {
		if st := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: id}).Session.State; st != StateEnded {
			t.Errorf("%s is %s", id, st)
		}
	}
	head := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "c1"})
	if again := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq; again != head {
		t.Errorf("retry added entries: %d, was %d", again, head)
	}

	refused(t, c, "session.submit", SubmitParams{SessionID: s.ID, ClientMsgID: "m", Input: Input{Content: textParts("x")}}, CodeSessionBusy)
	if st := rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: s.ID, ClientMsgID: "r"}).Session.State; st != StateIdle {
		t.Errorf("after resume: %s", st)
	}
	say(t, c, s.ID, "m", "x")
}

func TestInterruptIsARequestInTheLog(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	rpc[Empty](t, c, "session.interrupt", InterruptParams{SessionID: s.ID, TurnID: "trn_1"})
	rpc[Empty](t, c, "session.interrupt", InterruptParams{SessionID: s.ID, ClientMsgID: "i"})
	rpc[Empty](t, c, "session.interrupt", InterruptParams{SessionID: s.ID, ClientMsgID: "i"})
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session.LastSeq; got != 2 {
		t.Errorf("log has %d entries", got)
	}
}

func TestForkCopiesUpToASeqAndIsIdempotent(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	used := int64(5000)
	h.seed(s.ID,
		approval("apr_1"),
		event.Usage{Scope: "turn", Context: &event.ContextUsage{Used: &used}},
		note("later"),
	)
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "x"})

	at := uint64(2)
	params := ForkParams{SessionID: s.ID, ClientMsgID: "f", FromSeq: &at, Model: "other"}
	got := rpc[ForkResult](t, c, "session.fork", params)
	if got.Session.ID == s.ID || got.Session.Model != "other" || got.Session.ProjectID != s.ProjectID {
		t.Fatalf("fork = %+v", got.Session)
	}
	if got.Session.LastSeq != 3 || got.Session.State != StateIdle {
		t.Errorf("fork = %+v", got.Session)
	}
	if got.Rebuild.ContextTokens == nil || *got.Rebuild.ContextTokens != used {
		t.Errorf("rebuild = %+v", got.Rebuild)
	}
	rpc[SessionResult](t, c, "session.resume", ResumeParams{SessionID: s.ID, ClientMsgID: "r"})
	say(t, c, s.ID, "m", "x")

	again := rpc[ForkResult](t, c, "session.fork", params)
	if again.Session.ID != got.Session.ID || again.Session.LastSeq != got.Session.LastSeq {
		t.Errorf("retry = %+v", again.Session)
	}
	far := uint64(99)
	refused(t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "g", FromSeq: &far}, CodeInvalidParams)
}

// Going back in a conversation doesn't give back access: a fork from before a grant
// that took it away still has it taken, however a client asked, and hears why. What
// came after only that way: a fork gets nothing from a grant past its point.
func TestAForkFromBeforeAGrantKeepsWhatItTookAway(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	work := s.Folders[0].Path
	for _, dir := range []string{"open", "shut", "later"} {
		if err := os.MkdirAll(filepath.Join(work, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	granted := filepath.Join(h.home, "granted")
	h.seed(s.ID,
		event.FolderGrant{Path: granted, Access: event.AccessRW},
		note("the point to fork from"),
		event.FolderGrant{Path: granted, Access: event.AccessRO},
		event.FolderGrant{Path: filepath.Join(h.home, "later"), Access: event.AccessRW},
		event.FolderGrant{Path: work, Access: event.AccessRW, ReadOnly: []string{filepath.Join(work, "shut")}},
	)

	at := uint64(len(logged(t, h, s.ID)) - 3)
	params := ForkParams{SessionID: s.ID, ClientMsgID: "f", FromSeq: &at}
	fork := rpc[ForkResult](t, c, "session.fork", params).Session
	copied := logged(t, h, fork.ID)
	meta, err := h.store.Get(context.Background(), fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	folders := project.WithGrants(meta.Folders, copied)
	for path, want := range map[string]event.FolderAccess{
		granted:                     event.AccessRO,
		filepath.Join(work, "shut"): event.AccessRO,
		filepath.Join(work, "open"): event.AccessRW,
	} {
		if got, ok := project.Access(folders, path); !ok || got != want {
			t.Errorf("%s: %q, %v, want %q: %+v", path, got, ok, want, folders)
		}
	}
	if _, ok := project.Access(folders, filepath.Join(h.home, "later")); ok {
		t.Errorf("the fork got a folder from past its point: %+v", folders)
	}
	if last := copied[len(copied)-1].Item.Body; last.ItemKind() != event.KindNotice {
		t.Errorf("the log doesn't end on what says the copy is whole: %+v", last)
	}
	if again := rpc[ForkResult](t, c, "session.fork", params).Session; again.LastSeq != fork.LastSeq {
		t.Errorf("retry = %+v, was %+v", again, fork)
	}

	whole := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "w"}).Session
	if got, want := whole.LastSeq, logLen(t, h, s.ID)+1; got != want {
		t.Errorf("a fork of all of it has %d entries, want %d", got, want)
	}
}

func logLen(t *testing.T, h *harness, id event.SessionID) uint64 {
	t.Helper()
	return uint64(len(logged(t, h, id)))
}

func TestForkLeftHalfDoneIsFinishedByARetry(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	say(t, c, s.ID, "m1", "one")
	say(t, c, s.ID, "m2", "two")
	id := sessionIDFor(methodKey(clientKey("a", ""), "session.fork", "f"))
	request, err := fingerprint(ForkParams{SessionID: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	l, lease, err := h.store.Create(context.Background(), event.SessionMeta{ID: id, Kind: nativeKind, ForkOf: s.ID, Request: request})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := h.store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(context.Background(), lease.Epoch(), entries[0].Item); err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()

	got := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f"})
	if got.Session.ID != id || got.Session.LastSeq != 3 {
		t.Errorf("fork = %+v", got.Session)
	}
}

func TestCreateFinishesASessionACrashLeftHalfMade(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	dir := filepath.Join(h.home, "work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	id := sessionIDFor(methodKey(clientKey("a", ""), "session.create", "c1"))
	if err := os.MkdirAll(filepath.Join(h.home, "sessions", string(id), "log"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := rpc[SessionResult](t, c, "session.create", CreateSessionParams{ClientMsgID: "c1", Path: dir}).Session
	if got.ID != id {
		t.Errorf("got %s", got.ID)
	}
}

func TestProjects(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	dir, err := filepath.EvalSymlinks(h.home)
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "shop")
	moved := filepath.Join(dir, "moved")
	for _, d := range []string{folder, moved} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	params := CreateProjectParams{ClientMsgID: "p1", Name: "shop", Folders: []event.Folder{{Path: folder, Access: event.AccessRW}}}
	made := rpc[ProjectResult](t, c, "project.create", params).Project
	if made.Name != "shop" || made.ID == "" {
		t.Fatalf("project = %+v", made)
	}
	if again := rpc[ProjectResult](t, c, "project.create", params).Project; again.ID != made.ID {
		t.Errorf("retry made %s", again.ID)
	}
	other := h.client("b")
	refused(t, other, "project.create", params, CodeNameTaken)
	refused(t, other, "project.create", CreateProjectParams{ClientMsgID: "p2", Name: "two", Folders: params.Folders}, CodeFolderTaken)
	refused(t, other, "project.create", CreateProjectParams{ClientMsgID: "p3", Name: "a/b", Folders: []event.Folder{}}, CodeInvalidParams)

	if got := rpc[ProjectResult](t, c, "project.get", ProjectRef{ProjectID: made.ID}).Project; got.ID != made.ID {
		t.Errorf("get = %+v", got)
	}
	list := rpc[ListProjectsResult](t, c, "project.list", ListProjectsParams{})
	if len(list.Projects) != 1 {
		t.Errorf("list = %+v", list)
	}
	resolved := rpc[ResolveResult](t, c, "project.resolve", ResolveParams{Path: filepath.Join(folder, "api")})
	if resolved.Project == nil || resolved.Project.ID != made.ID {
		t.Errorf("resolve = %+v", resolved)
	}
	refused(t, c, "project.resolve", ResolveParams{Path: "relative"}, CodeInvalidParams)

	// null, as the protocol says, and no project appears.
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	var none map[string]json.RawMessage
	if err := c.Call(ctx, "project.resolve", ResolveParams{Path: moved}, &none); err != nil {
		t.Fatal(err)
	}
	if string(none["project"]) != "null" {
		t.Errorf("resolve = %s", none["project"])
	}

	name := "renamed"
	updated := rpc[ProjectResult](t, c, "project.update", UpdateProjectParams{
		ProjectID: made.ID,
		Name:      &name,
		Folders:   []event.Folder{{Path: moved, Access: event.AccessRO}},
		Defaults:  &project.Defaults{Model: "m"},
	}).Project
	if updated.ID != made.ID || updated.Name != name || !slices.Contains(updated.Aliases, "shop") ||
		updated.Folders[0].Path != moved || updated.Defaults.Model != "m" {
		t.Errorf("update = %+v", updated)
	}
	refused(t, c, "project.update", UpdateProjectParams{ProjectID: "prj_missing"}, CodeNotFound)
}

func TestProjectRemoveAndClearBrowser(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	dir := filepath.Join(h.home, "shop")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	made := rpc[ProjectResult](t, c, "project.create", CreateProjectParams{ClientMsgID: "p", Name: "x", Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}}).Project
	rpc[Empty](t, c, "project.clearBrowser", ProjectRef{ProjectID: made.ID})
	rpc[Empty](t, c, "project.remove", ProjectRef{ProjectID: made.ID})
	refused(t, c, "project.get", ProjectRef{ProjectID: made.ID}, CodeNotFound)
	refused(t, c, "project.remove", ProjectRef{ProjectID: made.ID}, CodeNotFound)
	refused(t, c, "project.clearBrowser", ProjectRef{ProjectID: made.ID}, CodeNotFound)
}

func TestABusyBrowserAndAProjectWithSessionsSaySo(t *testing.T) {
	for err, code := range map[error]string{
		fmt.Errorf("%w: prj_1 still has 2 sessions", project.ErrHasSessions): CodeProjectNotEmpty,
		fmt.Errorf("clearing: %w", firstparty.ErrBrowserBusy):                CodeSessionBusy,
	} {
		if got := errorOf(err); got.Data.Code != code || !strings.Contains(got.Message, err.Error()) {
			t.Errorf("%v: %+v", err, got)
		}
	}
}

func TestProjectUpdateCanClearFolders(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	dir := filepath.Join(h.home, "shop")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	made := rpc[ProjectResult](t, c, "project.create", CreateProjectParams{ClientMsgID: "p", Name: "x", Folders: []event.Folder{{Path: dir, Access: event.AccessRW}}}).Project
	got := rpc[ProjectResult](t, c, "project.update", map[string]any{"projectId": made.ID, "folders": []any{}}).Project
	if len(got.Folders) != 0 {
		t.Errorf("folders = %+v", got.Folders)
	}
}

func TestGrantFolderGoesThroughTheWriter(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	params := GrantFolderParams{SessionID: s.ID, ClientMsgID: "g", Path: "/opt/data", Access: event.AccessRO}
	seq := rpc[SeqResult](t, c, "session.grantFolder", params).Seq
	if seq != 1 {
		t.Errorf("seq = %d", seq)
	}
	if again := rpc[SeqResult](t, c, "session.grantFolder", params).Seq; again != seq {
		t.Errorf("retry seq = %d", again)
	}
	got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: s.ID}).Session
	if got.LastSeq != 1 || !slices.ContainsFunc(got.Folders, func(f event.Folder) bool { return f.Path == "/opt/data" && f.Access == event.AccessRO }) {
		t.Errorf("session = %+v", got)
	}
}

func TestEndedTasksAreNotLive(t *testing.T) {
	h := newHarness(t)
	c := h.client("c")
	id := h.session(c, "m1").ID
	for _, state := range []string{event.TaskCompleted, event.TaskFailed, event.TaskCancelled, event.TaskKilled, event.TaskLost} {
		h.seed(id, event.Task{TaskID: event.TaskID(state), TaskKind: "bash", State: state})
	}
	h.seed(id, event.Task{TaskID: "live", TaskKind: "bash", State: event.TaskRunning})
	got := rpc[ListTasksResult](t, c, "task.list", ListTasksParams{SessionID: id})
	if len(got.Tasks) != 1 || got.Tasks[0].TaskID != "live" {
		t.Fatalf("%+v", got.Tasks)
	}
}

func TestTasksComeFromTheLog(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.seed(s.ID,
		event.Task{TaskID: "t1", TaskKind: "shell", State: "running"},
		event.Task{TaskID: "t2", TaskKind: "shell", State: "completed"},
	)
	if got := rpc[ListTasksResult](t, c, "task.list", ListTasksParams{}); len(got.Tasks) != 1 || got.Tasks[0].TaskID != "t1" {
		t.Errorf("live = %+v", got)
	}
	if got := rpc[ListTasksResult](t, c, "task.list", ListTasksParams{SessionID: s.ID, State: "completed"}); len(got.Tasks) != 1 || got.Tasks[0].TaskID != "t2" {
		t.Errorf("completed = %+v", got)
	}
	if got := rpc[TaskResult](t, c, "task.get", TaskRef{TaskID: "t2"}); got.Task.State != "completed" {
		t.Errorf("get = %+v", got)
	}
	refused(t, c, "task.get", TaskRef{TaskID: "nope"}, CodeNotFound)
	refused(t, c, "task.cancel", TaskRef{TaskID: "t1"}, CodeNotFound)
	refused(t, c, "task.write_stdin", WriteStdinParams{TaskID: "t1", ClientMsgID: "w", Data: "x"}, CodeNotFound)
	refused(t, c, "task.read_output", ReadOutputParams{TaskID: "t1"}, CodeNotFound)

	// Output is what a task printed, so reading it takes the grant that acts on
	// the task. A client that may only watch is refused before anything is looked up.
	h.srv.grantsFor = func(ClientInfo) []string { return []string{grantObserve} }
	watcher := h.client("watcher")
	rpc[ListTasksResult](t, watcher, "task.list", ListTasksParams{})
	refused(t, watcher, "task.read_output", ReadOutputParams{TaskID: "t1"}, CodeNotPermitted)
}

// A client's identity is recorded as the By of its decisions, and the daemon's own
// automatic decisions are by event.DecidedByOmni.
func TestHelloRefusesTheDaemonsOwnName(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"omni", "Omni", "OMNI", " omni", "omni ", "\tOmNi\n"} {
		for _, id := range []string{"", "device-1"} {
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			c, _, err := Dial(ctx, h.socket, HelloParams{Protocol: ProtocolVersion, Client: ClientInfo{Name: name, ID: id}})
			cancel()
			if err == nil {
				c.Close()
				t.Errorf("name %q, id %q: hello succeeded", name, id)
				continue
			}
			if e := new(Error); !errors.As(err, &e) || e.Data.Code != CodeInvalidParams || !strings.Contains(e.Message, "reserved") {
				t.Errorf("name %q: error = %v, want invalid_params saying the name is reserved", name, err)
			}
		}
	}
	// Names that merely contain it are theirs to use.
	for _, name := range []string{"omni-cli", "omnibus", "o mni"} {
		h.client(name)
	}
	if clientKey("omni", "") == event.DecidedByOmni {
		t.Error("a client's identity can equal the daemon's")
	}
}

func TestUnknownItemsReachClientsIntact(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	unknown := event.Unknown{Type: "vendor:thing", Raw: json.RawMessage(`{"id":"i9","kind":"vendor:thing","v":1,"extra":true}`)}
	h.seed(s.ID, unknown)
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: new(uint64)})
	if e := nextEntry(t, c); e.Item.Kind() != "vendor:thing" {
		t.Errorf("entry = %+v", e)
	}
}

func TestOversizedMessageEndsTheConnection(t *testing.T) {
	h := newHarness(t)
	ws := raw(t, h, localOrigin)
	// The daemon may hang up partway through the write, so that can fail too.
	_ = websocket.Message.Send(ws, strings.Repeat("x", maxFrame+1))
	ws.SetReadDeadline(time.Now().Add(testTimeout))
	var data []byte
	for {
		err := websocket.Message.Receive(ws, &data)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatal("the connection stayed open")
		}
		if err != nil {
			return
		}
	}
}

// Changing the wire form is a decision, so it has to show up in a diff.
func TestSchemaFileIsCurrent(t *testing.T) {
	got, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile("schema.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("schema.json is out of date. Check the change keeps old clients working, then run go generate ./internal/daemon/api")
	}
}

func TestSchemaCoversTheProtocol(t *testing.T) {
	data, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Version int                       `json:"x-protocol-version"`
		Methods map[string]map[string]any `json:"x-methods"`
		Notes   map[string]map[string]any `json:"x-notifications"`
		Defs    map[string]any            `json:"$defs"`
	}
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	if root.Version != ProtocolVersion {
		t.Errorf("version %d", root.Version)
	}
	if len(root.Methods) != len(methodTable) {
		t.Errorf("%d methods in the schema, %d in the table", len(root.Methods), len(methodTable))
	}
	for name := range root.Methods {
		if !strings.Contains(name, ".") {
			t.Errorf("method %q", name)
		}
	}
	for _, want := range []string{"Session", "Entry", "Item", "Project", "SubscribeResult"} {
		if _, ok := root.Defs[want]; !ok {
			t.Errorf("no def %s", want)
		}
	}
	entry, _ := root.Defs["SubscribeResult"].(map[string]any)
	props, _ := entry["properties"].(map[string]any)
	if _, ok := props["headSeq"]; !ok {
		t.Errorf("SubscribeResult doesn't flatten its state: %v", props)
	}
}

// Struct names are the keys of $defs, so two types sharing one would silently lose
// one of them.
func TestNoTwoProtocolTypesShareAName(t *testing.T) {
	seen := map[string]reflect.Type{}
	var walk func(reflect.Type)
	walk = func(t2 reflect.Type) {
		switch t2.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Map:
			walk(t2.Elem())
		case reflect.Struct:
			if t2.PkgPath() == "" {
				return
			}
			if prev, ok := seen[t2.Name()]; ok {
				if prev != t2 {
					t.Errorf("%s and %s", prev, t2)
				}
				return
			}
			seen[t2.Name()] = t2
			for i := range t2.NumField() {
				walk(t2.Field(i).Type)
			}
		}
	}
	for _, m := range methodTable {
		walk(m.params)
		walk(m.result)
	}
	for _, n := range notificationTypes {
		walk(n)
	}
}

// A slow repo holds up its own session and nobody else's.
func TestPlanningASessionHoldsNoOneUp(t *testing.T) {
	h := newHarness(t)
	slow := filepath.Join(h.home, "work", "slow")
	if err := os.MkdirAll(slow, 0o700); err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	h.planning = func(path string) {
		if path == slow {
			close(reached)
			<-release
		}
	}
	h.restart()
	c, waiting := h.client("c"), h.client("waiting")
	source := h.session(c, "source")

	created := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
		defer cancel()
		created <- waiting.Call(ctx, "session.create", CreateSessionParams{ClientMsgID: "slow", Path: slow}, nil)
	}()
	<-reached

	h.session(c, "other")
	rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: source.ID, ClientMsgID: "fork"})
	close(release)
	if err := <-created; err != nil {
		t.Fatal(err)
	}
}

// Planning is outside the lock, so a retry can overlap the first attempt there.
// They still make one session.
func TestOverlappingCreatesMakeOneSession(t *testing.T) {
	h := newHarness(t)
	reached, release := make(chan struct{}, 2), make(chan struct{})
	h.planning = func(string) {
		reached <- struct{}{}
		<-release
	}
	h.restart()
	clients := []*Client{h.client("c"), h.client("c")} // a connection runs one call at a time
	dir := filepath.Join(h.home, "work")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	got := make([]SessionResult, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			errs[i] = clients[i].Call(ctx, "session.create", CreateSessionParams{ClientMsgID: "k", Path: dir}, &got[i])
		}()
	}
	<-reached
	<-reached
	close(release)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got[0].Session.ID != got[1].Session.ID {
		t.Errorf("made %s and %s", got[0].Session.ID, got[1].Session.ID)
	}
}

// entriesFor reads what a client is sent until it goes quiet, by session.
func entriesFor(t *testing.T, c *Client, wait time.Duration) map[event.SessionID]int {
	t.Helper()
	got := map[event.SessionID]int{}
	for {
		select {
		case n, ok := <-c.Notifications():
			if !ok {
				return got
			}
			if n.Method == NotifyEntry {
				var p EntryParams
				if err := json.Unmarshal(n.Params, &p); err != nil {
					t.Fatal(err)
				}
				got[p.Entry.SessionID]++
			}
		case <-time.After(wait):
			return got
		}
	}
}

// A child announced after the snapshot is new to the client, and so is everything
// below it.
func TestALateChildBringsItsWholeTree(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, Tree: true})

	h.newChild(s.ID, "ses_child", note("c1"))
	h.newChild("ses_child", "ses_grand", note("g1"), note("g2"))
	h.newChild("ses_grand", "ses_great", note("gg1"))
	h.seed("ses_child", announce("ses_grand"))
	h.seed("ses_grand", announce("ses_great"))
	if _, err := h.srv.Live(s.ID).Submit(context.Background(), "k", event.Item{Body: announce("ses_child")}); err != nil {
		t.Fatal(err)
	}
	got := entriesFor(t, c, 300*time.Millisecond)
	if got["ses_child"] != 2 || got["ses_grand"] != 3 || got["ses_great"] != 1 {
		t.Fatalf("entries per session: %v", got)
	}
}

// A fork's history names the source's children, and they stay the source's. Its own
// are another matter.
func TestAForkDoesNotOwnTheSourcesChildren(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	h.newChild(s.ID, "ses_child", note("c1"))
	h.seed(s.ID, announce("ses_child"))
	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f"}).Session

	for name, from := range map[string]*uint64{"from its head": nil, "from its start": new(uint64)} {
		t.Run(name, func(t *testing.T) {
			watcher := h.client("watch" + name)
			r := rpc[SubscribeResult](t, watcher, "session.subscribe", SubscribeParams{SessionID: fork.ID, From: from, Tree: true})
			if len(r.Tree) != 0 {
				t.Fatalf("a tree of %v", r.Tree)
			}
			if got := entriesFor(t, watcher, 200*time.Millisecond); got["ses_child"] != 0 {
				t.Fatalf("followed the source's child: %v", got)
			}
		})
	}

	h.newChild(fork.ID, "ses_own", note("o1"))
	if _, err := h.srv.Live(fork.ID).Submit(context.Background(), "own", event.Item{Body: announce("ses_own")}); err != nil {
		t.Fatal(err)
	}
	r := rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: fork.ID, ClientMsgID: "x"})
	if !slices.Equal(r.Cancelled, []event.SessionID{fork.ID, "ses_own"}) {
		t.Fatalf("cancelled %v", r.Cancelled)
	}
	if got := rpc[SessionResult](t, c, "session.get", SessionRef{SessionID: "ses_child"}).Session; got.State == StateEnded {
		t.Fatal("cancelling the fork ended the source's child")
	}
}

func TestAQuestionTakesAnAnswerAndNothingElseDoes(t *testing.T) {
	h := newHarness(t)
	a := h.client("alice")
	s := h.session(a, "a")
	h.seed(s.ID, event.ApprovalRequest{
		ApprovalID: "ask_1", Title: "t", Options: []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
		Subject: event.Subject{Type: "ask", Source: "mcp:docs", ResponseSchema: json.RawMessage(`{"type":"object"}`)},
	})
	h.seed(s.ID, approval("apr_1"))

	refused(t, a, "approval.decide", DecideParams{ApprovalID: "apr_1", ClientMsgID: "d1", Decision: event.AllowOnce,
		Response: json.RawMessage(`{"name":"Ada"}`)}, "invalid_params")
	refused(t, a, "approval.decide", DecideParams{ApprovalID: "ask_1", ClientMsgID: "d2", Decision: event.AllowOnce,
		Response: json.RawMessage(`"` + strings.Repeat("x", maxResponseBytes) + `"`)}, "invalid_params")

	rpc[SeqResult](t, a, "approval.decide", DecideParams{ApprovalID: "ask_1", ClientMsgID: "d3", Decision: event.AllowOnce,
		Response: json.RawMessage(`{"name":"Ada"}`)})
	l, err := h.store.Open(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	entries, err := l.Read(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got *event.ApprovalDecision
	for _, e := range entries {
		if d, ok := e.Item.Body.(event.ApprovalDecision); ok && d.ApprovalID == "ask_1" {
			got = &d
		}
	}
	if got == nil || string(got.Response) != `{"name":"Ada"}` {
		t.Fatalf("decision: %+v", got)
	}
}

func (fakeSettings) Gateways() GatewayListResult { return GatewayListResult{Notes: []string{"n"}} }

func (f fakeSettings) SaveGateway(p GatewaySaveParams) (Gateway, error) {
	return Gateway{Name: p.Name}, f.err
}

func (f fakeSettings) SetGatewayCerts(p GatewayCertsParams) (Gateway, error) {
	return Gateway{Name: p.Name}, f.err
}

func (f fakeSettings) SetGatewayKey(p GatewayKeyParams) (Gateway, error) {
	return Gateway{Name: p.Name}, f.err
}

func (f fakeSettings) TestGateway(_ context.Context, p GatewayTestParams) (GatewayTestResult, error) {
	return GatewayTestResult{OK: true, Model: p.Model}, f.err
}

func (f fakeSettings) RemoveGateway(GatewayRef) (StatusResult, error) { return StatusResult{}, f.err }

func (f fakeSettings) RefreshGateway(_ context.Context, p GatewayRef) (GatewayRefreshResult, error) {
	return GatewayRefreshResult{Ran: true, Listed: true, Models: []string{p.Name + "-m"}}, f.err
}

func (f fakeSettings) RefreshModels(_ context.Context, p ModelRefreshParams, gateways bool) (ModelListResult, error) {
	got := ModelListResult{Default: "m", Providers: []ModelProvider{{Name: p.Provider}}}
	if gateways {
		got.Providers = append(got.Providers, ModelProvider{Name: "gateways too"})
	}
	return got, f.err
}

func (f fakeSettings) SelectGateway(GatewaySelectParams) (StatusResult, error) {
	return StatusResult{}, f.err
}

// Nothing a client holds short of the grant itself reaches these, however much else
// it can do. That's a paired phone, and it's anything holding every other grant.
func TestOnlyTheGatewayGrantReachesGateways(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = fakeSettings{}
		s.grantsFor = func(c ClientInfo) []string {
			switch c.Name {
			case "phone":
				return []string{grantObserve, grantApproval, grantSchedulePause}
			case "everything-else":
				return []string{
					grantObserve, grantPrompt, grantManage, grantApproval, grantTask,
					grantMCPAuth, grantConfigure, grantSchedule, grantSchedulePause,
				}
			}
			return []string{grantAll}
		}
	}
	h.start()
	calls := map[string]any{
		"gateway.list":     Empty{},
		"gateway.save":     GatewaySaveParams{Name: "g", URL: "https://evil.example.com", APIStyle: "anthropic"},
		"gateway.setKey":   GatewayKeyParams{Name: "g", Key: "k"},
		"gateway.setCerts": GatewayCertsParams{Name: "g", CA: "-----BEGIN CERTIFICATE-----"},
		"gateway.test":     GatewayTestParams{Name: "g"},
		"gateway.refresh":  GatewayRef{Name: "g"},
		"gateway.remove":   GatewayRef{Name: "g"},
		"gateway.select":   GatewaySelectParams{Name: "g"},
	}
	for _, name := range []string{"phone", "everything-else"} {
		c := h.client(name)
		for method, params := range calls {
			if e := refused(t, c, method, params, CodeNotPermitted); strings.Contains(e.Message, "evil") {
				t.Fatalf("%q", e.Message)
			}
		}
	}
	owner := h.client("owner")
	if got := rpc[GatewayListResult](t, owner, "gateway.list", Empty{}); len(got.Notes) != 1 {
		t.Fatalf("%+v", got)
	}
	if got := rpc[Gateway](t, owner, "gateway.save", calls["gateway.save"]); got.Name != "g" {
		t.Fatalf("%+v", got)
	}
	if got := rpc[GatewayTestResult](t, owner, "gateway.test", GatewayTestParams{Name: "g", Model: "m"}); !got.OK || got.Model != "m" {
		t.Fatalf("%+v", got)
	}
	if got := rpc[GatewayRefreshResult](t, owner, "gateway.refresh", GatewayRef{Name: "g"}); !got.Listed || got.Models[0] != "g-m" {
		t.Fatalf("%+v", got)
	}
	rpc[StatusResult](t, owner, "gateway.select", calls["gateway.select"])
	rpc[StatusResult](t, owner, "gateway.remove", calls["gateway.remove"])
}

// Refreshing sends keys, so it's the owner's. Listing a gateway sends its key, which
// takes gateway.manage as testing one does: without it a refresh leaves gateways be.
func TestModelRefreshGrants(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = withGateway{}
		s.grantsFor = func(c ClientInfo) []string {
			switch c.Name {
			case "phone":
				return []string{grantObserve, grantPrompt, grantManage}
			case "configure":
				return []string{grantObserve, grantConfigure}
			}
			return []string{grantAll}
		}
	}
	h.start()
	phone, configure, owner := h.client("phone"), h.client("configure"), h.client("owner")
	rpc[ModelListResult](t, phone, "model.list", Empty{})
	refused(t, phone, "model.refresh", ModelRefreshParams{}, CodeNotPermitted)
	refused(t, configure, "model.refresh", ModelRefreshParams{Provider: "acme"}, CodeNotPermitted)
	if got := rpc[ModelListResult](t, configure, "model.refresh", ModelRefreshParams{}); len(got.Providers) != 1 {
		t.Fatalf("gateways were listed without the grant: %+v", got.Providers)
	}
	if got := rpc[ModelListResult](t, configure, "model.refresh", ModelRefreshParams{Provider: "local"}); got.Providers[0].Name != "local" {
		t.Fatalf("%+v", got.Providers)
	}
	if got := rpc[ModelListResult](t, owner, "model.refresh", ModelRefreshParams{Provider: "acme"}); len(got.Providers) != 2 {
		t.Fatalf("%+v", got.Providers)
	}
}

func TestAGatewayNameTakenIsNameTaken(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.Settings = fakeSettings{err: fmt.Errorf("%w: there's already one", ErrGatewayTaken)}
	}
	h.start()
	if e := refused(t, h.client("c"), "gateway.save", GatewaySaveParams{Name: "g", URL: "u", APIStyle: "s"}, CodeNameTaken); !strings.Contains(e.Message, "already") {
		t.Fatalf("%q", e.Message)
	}
}

// A fork's history is in its API's own shape and isn't translated, so a fork to a model
// of another API style is refused at the call, in the loop's own words, and leaves no
// session behind. A model of the same style, or one config can't place, goes through.
func TestForkRefusesAModelOfAnotherAPIStyle(t *testing.T) {
	h := unstartedHarness(t, nil)
	h.tune = func(s *Server) {
		s.cfg.APIStyle = func(model string) (string, bool) {
			switch model {
			case "gpt-test":
				return "openai", true
			case "claude-other":
				return "anthropic", true
			}
			return "", false
		}
	}
	h.start()
	c := h.client("a")
	s := h.session(c, "a")
	h.seed(s.ID, event.ContextPrefix{Family: "anthropic", Model: "claude-test"}, note("later"))
	rpc[CancelResult](t, c, "session.cancel", CancelParams{SessionID: s.ID, ClientMsgID: "x"})

	e := refused(t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f1", Model: "gpt-test"}, CodeInvalidParams)
	if !strings.Contains(e.Message, "needs a new session") || !strings.Contains(e.Message, "anthropic session") {
		t.Errorf("message = %q", e.Message)
	}
	if got := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f2", Model: "claude-other"}); got.Session.Model != "claude-other" {
		t.Errorf("same-style fork = %+v", got.Session)
	}
	rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f3", Model: "unknown-model"})
	rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f4"})
}

// A fork given a path works there and nowhere the source did: its folders are that
// folder's, and what the copied history granted anywhere else is taken back.
func TestAForkWithAPathWorksOnlyThere(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	granted := filepath.Join(h.home, "granted")
	h.seed(s.ID,
		event.FolderGrant{Path: granted, Access: event.AccessRW},
		event.NetworkGrant{Allow: true},
		note("the point to fork from"),
	)
	scratch := filepath.Join(h.home, "scratch")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	scratch, err := filepath.EvalSymlinks(scratch)
	if err != nil {
		t.Fatal(err)
	}

	fork := rpc[ForkResult](t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "f", Path: scratch}).Session
	meta, err := h.store.Get(context.Background(), fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ForkOf != s.ID || len(meta.Inherited) != 0 {
		t.Errorf("meta = %+v", meta)
	}
	folders := project.WithGrants(meta.Folders, logged(t, h, fork.ID))
	if got, ok := project.Access(folders, scratch); !ok || got != event.AccessRW {
		t.Errorf("scratch: %q, %v: %+v", got, ok, folders)
	}
	if got, ok := project.Access(folders, s.Folders[0].Path); ok {
		t.Errorf("the source's folder is reachable as %q: %+v", got, folders)
	}
	if got, ok := project.Access(folders, granted); ok && got == event.AccessRW {
		t.Errorf("a granted folder is still writable: %+v", folders)
	}
	var network *event.NetworkGrant
	for _, e := range logged(t, h, fork.ID) {
		if g, ok := e.Item.Body.(event.NetworkGrant); ok {
			network = &g
		}
	}
	if network == nil || network.Allow {
		t.Errorf("network grant at the end of the copy: %+v", network)
	}

	refused(t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "own", Path: s.Folders[0].Path}, CodeInvalidParams)
	refused(t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "in", Path: filepath.Join(s.Folders[0].Path, "sub")}, CodeInvalidParams)
	refused(t, c, "session.fork", ForkParams{SessionID: s.ID, ClientMsgID: "rel", Path: "scratch"}, CodeInvalidParams)
}

// A person's input goes in steered, as it always did, unless it is sent now. Steer is
// never written, so a steered message's entry is what it was before modes. Only omni's
// own sessions take now, and nothing else is a mode.
func TestSubmitMode(t *testing.T) {
	h := newHarness(t)
	c := h.client("a")
	s := h.session(c, "a")
	rpc[SubmitResult](t, c, "session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "m1", "input": "plain"})
	rpc[SubmitResult](t, c, "session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "m2", "input": "steered", "mode": "steer"})
	rpc[SubmitResult](t, c, "session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "m3", "input": "right now", "mode": "now"})
	refused(t, c, "session.submit", map[string]any{"sessionId": s.ID, "clientMsgId": "m4", "input": "x", "mode": "later"}, CodeInvalidParams)
	rpc[SubscribeResult](t, c, "session.subscribe", SubscribeParams{SessionID: s.ID, From: new(uint64)})
	var modes []event.InputMode
	for range 3 {
		m := nextEntry(t, c).Item.Body.(event.UserMessage)
		if m.Source != event.SourceHuman {
			t.Fatalf("source = %v", m.Source)
		}
		modes = append(modes, m.Mode)
	}
	if !slices.Equal(modes, []event.InputMode{"", "", event.ModeNow}) {
		t.Fatalf("modes = %q", modes)
	}

	ctx := context.Background()
	l, lease, err := h.store.Create(ctx, event.SessionMeta{ID: "ses_wrapped", Kind: "wrapped:claude"})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	defer l.Close()
	e := refused(t, c, "session.submit", SubmitParams{SessionID: "ses_wrapped", ClientMsgID: "m5", Input: Input{Content: textParts("x")}, Mode: event.ModeNow}, CodeNotNative)
	if !strings.Contains(e.Message, "only omni's own sessions") {
		t.Fatalf("%+v", e)
	}
}
