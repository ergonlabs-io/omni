//go:build mcpreal

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/auth/authtest"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// These run omni's client against real servers from the modelcontextprotocol
// organisation, at the versions locked in testdata/real. They need what install.sh
// downloads, so they're behind a build tag and `make test-mcp-real` runs them. What
// was downloaded only ever runs in omni's sandbox. A result goes in the table at
// OMNI_MCP_REAL_RESULTS as well as the test's own pass or fail. No model is involved:
// a sampling request is answered by the bench's stand-in.

func realDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("OMNI_MCP_REAL_DIR")
	if dir == "" {
		t.Fatal("OMNI_MCP_REAL_DIR is not set: see testdata/real/install.sh")
	}
	dir, err := filepath.EvalSymlinks(dir) // a sandbox grants real paths, and a Mac's temporary folder isn't one
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// realSandbox is a sandbox with a home of its own, so nothing of this machine's
// logins is in reach, that can read the downloaded packages and this repo's script.
func realSandbox(t *testing.T) (*sandbox.Sandbox, string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	omniHome, workspace := filepath.Join(home, ".omni"), filepath.Join(home, "work")
	for _, dir := range []string{omniHome, workspace} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("testdata/real")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.New(sandbox.Options{
		Home: home, OmniHome: omniHome,
		Policy: func() (sandbox.Policy, error) {
			return sandbox.Policy{Folders: []event.Folder{
				{Path: workspace, Access: event.AccessRW},
				{Path: realDir(t), Access: event.AccessRO},
				{Path: script, Access: event.AccessRO},
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err) // a real run that can't confine a download mustn't quietly not happen
	}
	t.Cleanup(func() { _ = sb.Close() })
	return sb, workspace
}

// answering is a person who says yes and fills in forms from their schema.
type answering struct {
	mu   sync.Mutex
	seen []event.ApprovalRequest
	no   bool // say no to questions
}

func (g *answering) Wait(_ context.Context, r event.ApprovalRequest) (event.ApprovalDecision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seen = append(g.seen, r)
	if r.Subject.Type != "ask" {
		return event.ApprovalDecision{Decision: event.AllowOnce}, nil
	}
	if g.no {
		return event.ApprovalDecision{Decision: event.RejectOnce}, nil
	}
	var schema struct {
		Properties map[string]struct {
			Type    string `json:"type"`
			Default any    `json:"default"`
			Enum    []any  `json:"enum"`
			OneOf   []struct {
				Const any `json:"const"`
			} `json:"oneOf"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(r.Subject.ResponseSchema, &schema); err != nil {
		return event.ApprovalDecision{}, err
	}
	out := map[string]any{}
	for name, p := range schema.Properties {
		switch {
		case p.Default != nil:
			out[name] = p.Default
		case len(p.Enum) > 0:
			out[name] = p.Enum[0]
		case len(p.OneOf) > 0:
			out[name] = p.OneOf[0].Const
		case p.Type == "boolean":
			out[name] = true
		case p.Type == "array":
			out[name] = []any{}
		case p.Type == "number", p.Type == "integer":
			out[name] = 1
		default:
			out[name] = "red"
		}
	}
	response, err := json.Marshal(out)
	return event.ApprovalDecision{Decision: event.AllowOnce, Response: response}, err
}

func (g *answering) asked(reason string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, r := range g.seen {
		if string(r.ReasonCode) == reason {
			n++
		}
	}
	return n
}

// realSession is a server with one session using it.
type realSession struct {
	*bench
	person    *answering
	workspace string
}

func newRealSession(t *testing.T, s Server) *realSession {
	t.Helper()
	sb, workspace := realSandbox(t)
	b := newBench(t, s)
	b.servers.opts.Folders = func() []event.Folder { return []event.Folder{{Path: workspace, Access: event.AccessRW}} }
	person := &answering{}
	b.env.Sandbox, b.env.Workspace, b.env.Gate = sb, workspace, person
	return &realSession{bench: b, person: person, workspace: workspace}
}

// use makes a request and returns what came back, or an error for the feature's row.
func (r *realSession) use(input string) (string, error) {
	r.t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	res, err := r.runCtx(ctx, input)
	if err != nil {
		return "", err
	}
	if res.IsError {
		return string(res.Output), fmt.Errorf("%s", cut(string(res.Output), 500))
	}
	return string(res.Output), nil
}

func (r *realSession) tool(name, args string) (string, error) {
	return r.use(fmt.Sprintf(`{"server":"s","tool":%q,"arguments":%s}`, name, args))
}

// feature is one thing a server can do, and how to tell it worked.
type feature struct {
	name  string
	tool  string // what it takes, if not every server has it
	check func(r *realSession) error
	note  string
	http  bool   // only over Streamable HTTP
	not   string // a release it can't be asked of, and why, after a colon
}

func wants(out, want string) error {
	if !strings.Contains(out, want) {
		return fmt.Errorf("want %q in %s", want, cut(out, 300))
	}
	return nil
}

// says calls a tool and looks for a piece of its answer.
func says(tool, args, want string) func(*realSession) error {
	return func(r *realSession) error {
		out, err := r.tool(tool, args)
		if err != nil {
			return err
		}
		return wants(out, want)
	}
}

func uses(input, want string) func(*realSession) error {
	return func(r *realSession) error {
		out, err := r.use(input)
		if err != nil {
			return err
		}
		return wants(out, want)
	}
}

// progressed is a tool whose progress has to show on the call.
func progressed(tool, args string) func(*realSession) error {
	return func(r *realSession) error {
		if _, err := r.tool(tool, args); err != nil {
			return err
		}
		if r.log.delta("progress") == "" {
			return fmt.Errorf("no progress reached the log")
		}
		return nil
	}
}

func logged(tool, args, want string) func(*realSession) error {
	return func(r *realSession) error {
		if _, err := r.tool(tool, args); err != nil {
			return err
		}
		// sleep: deadline-bounded poll on the sign-in's state
		// A notification has no reply to wait for: look until it has arrived.
		deadline := time.Now().Add(3 * time.Second)
		for !strings.Contains(r.log.notices(NoticeLog), want) && time.Now().Before(deadline) {
			// sleep: deadline-bounded poll for a notification, which has no hook to wait on
			time.Sleep(10 * time.Millisecond)
		}
		return wants(r.log.notices(NoticeLog), want)
	}
}

// cancelled stops a call partway, and the server has to still be there afterwards.
func stopped(tool, args, next, want string) func(*realSession) error {
	return func(r *realSession) error {
		ctx, stop := context.WithTimeout(context.Background(), 700*time.Millisecond)
		defer stop()
		input := fmt.Sprintf(`{"server":"s","tool":%q,"arguments":%s}`, tool, args)
		res, err := r.runCtx(ctx, input)
		if err == nil && !res.IsError {
			return fmt.Errorf("it finished: %s", cut(string(res.Output), 200))
		}
		return says(next, `{"message":"after"}`, want)(r)
	}
}

func rootsAreFolders(tool string) func(*realSession) error {
	return func(r *realSession) error {
		out, err := r.tool(tool, `{}`)
		if err != nil {
			return err
		}
		return wants(out, "file://"+r.workspace)
	}
}

// asked is a tool that has to reach a person some number of times.
func asked(tool, args, reason string, times int, want string) func(*realSession) error {
	return func(r *realSession) error {
		out, err := r.tool(tool, args)
		if err != nil {
			return err
		}
		if n := r.person.asked(reason); n != times {
			return fmt.Errorf("%s came %d times, want %d", reason, n, times)
		}
		return wants(out, want)
	}
}

func declined(tool, args, want string) func(*realSession) error {
	return func(r *realSession) error {
		r.person.no = true
		return says(tool, args, want)(r)
	}
}

// followed subscribes, has the server say the resource changed, and looks for that
// where the model would.
func followed(uri, tool string, args string) func(*realSession) error {
	return func(r *realSession) error {
		if _, err := r.use(fmt.Sprintf(`{"server":"s","resource":%q,"subscribe":true}`, uri)); err != nil {
			return err
		}
		if _, err := r.tool(tool, args); err != nil {
			return err
		}
		deadline := time.Now().Add(3 * time.Second)
		for {
			summary, _ := r.servers.Summary()
			if strings.Contains(summary, "subscribed resources have changed") {
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("no change showed: %s", summary)
			}
			// sleep: deadline-bounded poll on a real server's state
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// reread has the server say its tools changed. They haven't, so what shows it was heard
// is that the list was read again, which leaves a new one in place.
func reread(tool, args string) func(*realSession) error {
	return func(r *realSession) error {
		first := func() any {
			r.servers.mu.Lock()
			defer r.servers.mu.Unlock()
			return &r.servers.all["s"].conn.catalog.tools[0]
		}
		before := first()
		if _, err := r.tool(tool, args); err != nil {
			return err
		}
		deadline := time.Now().Add(3 * time.Second)
		for first() == before {
			if time.Now().After(deadline) {
				return fmt.Errorf("the list was never read again")
			}
			// sleep: deadline-bounded poll on a real server's state
			time.Sleep(50 * time.Millisecond)
		}
		return nil
	}
}

var modernFeatures = []feature{
	{name: "tools: list", check: uses(`{"server":"s"}`, `"name":"echo"`)},
	{name: "tools: definition", check: uses(`{"server":"s","tool":"echo"}`, `"inputSchema"`)},
	{name: "tools: call", tool: "echo", check: says("echo", `{"message":"hi"}`, "Echo: hi")},
	{name: "tools: 2020-12 schema", tool: "get-header-params", check: says("get-header-params", `{"region":"eu-west"}`, `\"repeated\"`)},
	{name: "tools: x-mcp-header", tool: "get-header-params", http: true, check: says("get-header-params", `{"region":"eu-west"}`, `\"regionHeader\":\"eu-west\"`)},
	{name: "tools: structured output", tool: "get-structured-content", check: says("get-structured-content", `{"location":"Chicago"}`, "structured content")},
	{name: "content: image", tool: "get-tiny-image", check: says("get-tiny-image", `{}`, "image/png")},
	{name: "content: annotated", tool: "get-annotated-message", check: says("get-annotated-message", `{"messageType":"success","includeImage":true}`, "image/png")},
	{name: "content: resource link", tool: "get-resource-links", check: says("get-resource-links", `{"count":2}`, "resource link")},
	{name: "content: embedded resource", tool: "get-resource-reference", check: says("get-resource-reference", `{}`, "[resource demo://")},
	{name: "resources: list", check: uses(`{"server":"s"}`, `"resources"`)},
	{name: "resources: read text", check: uses(`{"server":"s","resource":"demo://resource/dynamic/text/1"}`, "Resource 1")},
	{name: "resources: read blob", check: uses(`{"server":"s","resource":"demo://resource/dynamic/blob/1"}`, "application/octet-stream")},
	{name: "resources: follow", tool: "trigger-resource-update", check: followed("demo://resource/dynamic/text/1", "trigger-resource-update", `{"uri":"demo://resource/dynamic/text/1"}`)},
	{name: "prompts: get", check: uses(`{"server":"s","prompt":"args-prompt","arguments":{"city":"Paris"}}`, "Paris")},
	{name: "prompts: embedded resource", check: uses(`{"server":"s","prompt":"resource-prompt","arguments":{"resourceType":"Text","resourceId":"1"}}`, "[resource demo://")},
	{name: "completion: prompt", check: uses(`{"server":"s","prompt":"completable-prompt","complete":"department","value":"E"}`, "Engineering")},
	{name: "completion: template", check: uses(`{"server":"s","resource":"demo://resource/dynamic/text/{resourceId}","complete":"resourceId","value":"1"}`, `"1"`)},
	{name: "list_changed", tool: "trigger-list-changed", check: reread("trigger-list-changed", `{"list":"tools"}`)},
	{name: "logging", tool: "trigger-log-messages", check: logged("trigger-log-messages", `{}`, "error-level message")},
	{name: "progress", tool: "trigger-long-running-operation", check: progressed("trigger-long-running-operation", `{"duration":1,"steps":2}`)},
	{name: "cancellation", tool: "trigger-long-running-operation", check: stopped("trigger-long-running-operation", `{"duration":30,"steps":3}`, "echo", "Echo: after")},
	{name: "roots", tool: "get-roots-list", check: rootsAreFolders("get-roots-list")},
	{name: "elicitation: every field type", tool: "trigger-elicitation-request", check: asked("trigger-elicitation-request", `{}`, "mcp_elicitation", 1, "accept")},
	{name: "elicitation: declined", tool: "trigger-elicitation-request", check: declined("trigger-elicitation-request", `{}`, "decline")},
	{name: "elicitation: several rounds", tool: "trigger-multi-step-elicitation", check: asked("trigger-multi-step-elicitation", `{}`, "mcp_elicitation", 2, "favorite color")},
	{name: "elicitation: url refused", tool: "trigger-url-elicitation", note: "named gap: only form is offered", check: func(r *realSession) error {
		_, err := r.tool("trigger-url-elicitation", `{"url":"https://example.com/x","message":"go"}`)
		if err == nil || r.person.asked("mcp_elicitation") != 0 {
			return fmt.Errorf("a URL got through: %v", err)
		}
		return nil
	}},
	{name: "sampling", tool: "trigger-sampling-request", check: asked("trigger-sampling-request", `{"prompt":"say hi"}`, "mcp_sampling", 1, "sampled answer")},
	{name: "tasks", tool: "simulate-research-query", check: says("simulate-research-query", `{"topic":"cats"}`, "Research Report")},
	{name: "tasks: elicitation", tool: "trigger-elicitation-request-async", check: asked("trigger-elicitation-request-async", `{}`, "mcp_elicitation", 1, "accept")},
	{name: "tasks: sampling", tool: "trigger-sampling-request-async", check: asked("trigger-sampling-request-async", `{"prompt":"say hi"}`, "mcp_sampling", 1, "sampled answer")},
}

// olderFeatures are the same things under the names they had.
var olderFeatures = []feature{
	{name: "tools: list", check: uses(`{"server":"s"}`, `"name":"echo"`)},
	{name: "tools: call", check: says("echo", `{"message":"hi"}`, "Echo: hi")},
	{name: "tools: structured output", tool: "structuredContent", check: says("structuredContent", `{"location":"New York"}`, "structured content")},
	{name: "tools: structured output", tool: "get-structured-content", check: says("get-structured-content", `{"location":"New York"}`, "structured content")},
	{name: "content: image", tool: "getTinyImage", check: says("getTinyImage", `{}`, "image/png")},
	{name: "content: image", tool: "get-tiny-image", check: says("get-tiny-image", `{}`, "image/png")},
	{name: "content: annotated", tool: "annotatedMessage", check: says("annotatedMessage", `{"messageType":"success","includeImage":true}`, "image/png")},
	{name: "content: resource link", tool: "getResourceLinks", check: says("getResourceLinks", `{"count":2}`, "resource link")},
	{name: "resources: read text", tool: "getTinyImage", check: uses(`{"server":"s","resource":"test://static/resource/1"}`, "Resource 1")},
	{name: "resources: read blob", tool: "getTinyImage", check: uses(`{"server":"s","resource":"test://static/resource/2"}`, "saved to")},
	{name: "resources: read text", tool: "get-tiny-image", check: uses(`{"server":"s","resource":"demo://resource/dynamic/text/1"}`, "Resource 1")},
	{name: "resources: follow", tool: "getTinyImage", check: func(r *realSession) error {
		if _, err := r.use(`{"server":"s","resource":"test://static/resource/1","subscribe":true}`); err != nil {
			return err
		}
		deadline := time.Now().Add(35 * time.Second) // at least three of these, one every 5 or 10 seconds
		for time.Now().Before(deadline) {
			if summary, _ := r.servers.Summary(); strings.Contains(summary, "subscribed resources have changed") {
				return nil
			}
			// sleep: deadline-bounded poll on a real server's state
			time.Sleep(100 * time.Millisecond)
		}
		return fmt.Errorf("no update came")
	}},
	{name: "prompts: get", tool: "getTinyImage", check: uses(`{"server":"s","prompt":"simple_prompt"}`, "simple prompt")},
	{name: "prompts: get", tool: "get-tiny-image", check: uses(`{"server":"s","prompt":"simple-prompt"}`, "simple prompt")},
	{name: "completion: prompt", tool: "getTinyImage", check: uses(`{"server":"s","prompt":"complex_prompt","complete":"style","value":"c"}`, "casual")},
	{name: "logging", tool: "getTinyImage", not: "2025.1.14: it logs once, while connecting, when no call is there to hear it", check: func(r *realSession) error {
		deadline := time.Now().Add(65 * time.Second) // at least three, one every 15 or 20 seconds, at a random level
		for time.Now().Before(deadline) {
			if _, err := r.tool("echo", `{"message":"x"}`); err != nil {
				return err
			}
			if r.log.notices(NoticeLog) != "" {
				return nil
			}
			// sleep: deadline-bounded poll on a real server's state
			time.Sleep(500 * time.Millisecond)
		}
		return fmt.Errorf("no log came")
	}},
	{name: "progress", tool: "longRunningOperation", check: progressed("longRunningOperation", `{"duration":1,"steps":2}`)},
	{name: "progress", tool: "trigger-long-running-operation", check: progressed("trigger-long-running-operation", `{"duration":1,"steps":2}`)},
	{name: "cancellation", tool: "longRunningOperation", check: stopped("longRunningOperation", `{"duration":30,"steps":3}`, "echo", "Echo: after")},
	{name: "roots", tool: "listRoots", check: rootsAreFolders("listRoots")},
	{name: "roots", tool: "get-roots-list", check: rootsAreFolders("get-roots-list")},
	{name: "elicitation", tool: "startElicitation", check: asked("startElicitation", `{}`, "mcp_elicitation", 1, "accept")},
	{name: "elicitation", tool: "trigger-elicitation-request", check: asked("trigger-elicitation-request", `{}`, "mcp_elicitation", 1, "accept")},
	{name: "sampling", tool: "sampleLLM", check: asked("sampleLLM", `{"prompt":"say hi"}`, "mcp_sampling", 1, "sampled answer")},
	{name: "sampling", tool: "trigger-sampling-request", check: asked("trigger-sampling-request", `{"prompt":"say hi"}`, "mcp_sampling", 1, "sampled answer")},
}

var pythonFeatures = []feature{
	{name: "tools: list", check: uses(`{"server":"s"}`, `"name":"add"`)},
	{name: "tools: call", check: says("add", `{"a":2,"b":3}`, "5")},
	{name: "tools: structured output", check: says("add", `{"a":2,"b":3}`, "structured content")},
	{name: "resources: read text", check: uses(`{"server":"s","resource":"demo://note"}`, "a note")},
	{name: "prompts: get", check: uses(`{"server":"s","prompt":"review","arguments":{"topic":"this"}}`, "Review this")},
	{name: "logging", check: logged("steps", `{}`, "working")},
	{name: "progress", check: progressed("steps", `{}`)},
	{name: "elicitation", check: asked("ask", `{}`, "mcp_elicitation", 1, "accept red")},
	{name: "elicitation: declined", check: declined("ask", `{}`, "decline")},
}

var timeFeatures = []feature{
	{name: "tools: list", check: uses(`{"server":"s"}`, `"name":"get_current_time"`)},
	{name: "tools: call", check: says("get_current_time", `{"timezone":"Europe/Paris"}`, "Europe/Paris")},
	{name: "tools: structured output", check: says("convert_time", `{"source_timezone":"Europe/Paris","time":"12:00","target_timezone":"Asia/Tokyo"}`, "Asia/Tokyo")},
	{name: "tools: a call that fails", check: func(r *realSession) error {
		out, err := r.tool("get_current_time", `{"timezone":"Not/AZone"}`)
		if err == nil {
			return fmt.Errorf("it worked: %s", cut(out, 200))
		}
		return wants(out, "Not/AZone")
	}},
}

var gitFeatures = []feature{
	{name: "tools: list", check: uses(`{"server":"s"}`, `"name":"git_status"`)},
	{name: "tools: call", check: func(r *realSession) error {
		if out, err := osexec.Command("git", "init", "-q", r.workspace).CombinedOutput(); err != nil {
			return fmt.Errorf("%v: %s", err, out)
		}
		return says("git_status", fmt.Sprintf(`{"repo_path":%q}`, r.workspace), "branch")(r)
	}},
}

var filesystemFeatures = []feature{
	{name: "tools: list", check: uses(`{"server":"s"}`, `"name":"read_text_file"`)},
	{name: "its folder from the file", check: func(r *realSession) error {
		deadline := time.Now().Add(3 * time.Second) // it asks after it has started
		for {
			out, err := r.tool("list_allowed_directories", `{}`)
			if err != nil {
				return err
			}
			if strings.Contains(out, r.workspace) {
				return nil
			}
			if time.Now().After(deadline) {
				return wants(out, r.workspace)
			}
			// sleep: deadline-bounded poll on a real server's state
			time.Sleep(100 * time.Millisecond)
		}
	}},
	{name: "write and read a file", check: func(r *realSession) error {
		path, err := json.Marshal(filepath.Join(r.workspace, "note.txt"))
		if err != nil {
			return err
		}
		// The server asks for its folders after it has started: write once it has them.
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			if out, err := r.tool("list_allowed_directories", `{}`); err == nil && strings.Contains(out, r.workspace) {
				break
			}
			// sleep: deadline-bounded poll on a real server's state
			time.Sleep(50 * time.Millisecond)
		}
		if _, err := r.tool("write_file", fmt.Sprintf(`{"path":%s,"content":"written"}`, path)); err != nil {
			return err
		}
		return says("read_text_file", fmt.Sprintf(`{"path":%s}`, path), "written")(r)
	}},
	{name: "sandbox holds past the server's folders", check: func(r *realSession) error {
		secret := filepath.Join(filepath.Dir(r.workspace), ".omni", "credentials")
		if err := os.WriteFile(secret, []byte("canary"), 0o600); err != nil {
			return err
		}
		out, err := r.tool("read_text_file", fmt.Sprintf(`{"path":%q}`, secret))
		if err == nil || strings.Contains(out, "canary") {
			return fmt.Errorf("it read the credentials: %s", out)
		}
		return nil
	}},
}

// A server's versions in the lock, and how to reach each.
type realServer struct {
	name, transport string
	features        []feature
	start           func(t *testing.T) Server
}

func node() string {
	path, err := osexec.LookPath("node")
	if err != nil {
		panic(err)
	}
	return path
}

func inDir(t *testing.T, parts ...string) string {
	return filepath.Join(append([]string{realDir(t)}, parts...)...)
}

func stdio(command string, args ...string) func(*testing.T) Server {
	return func(*testing.T) Server { return Server{Name: "s", Command: command, Args: args} }
}

func everythingOn(pkg, script string, args ...string) func(*testing.T) Server {
	return func(t *testing.T) Server {
		return Server{Name: "s", Command: node(), Args: append([]string{inDir(t, "node_modules", pkg, "dist", script)}, args...)}
	}
}

// listening runs a server in a sandbox of its own, with the network, until the test ends.
func listening(t *testing.T, suffix, legacyPath string, legacy bool, argv func(port int) []string) Server {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	sb, workspace := realSandbox(t)
	env := tools.Env{Workspace: workspace, Sandbox: sb}
	cmd := tools.Command{Argv: append([]string{"/usr/bin/env", "PORT=" + strconv.Itoa(port)}, argv(port)...), Dir: workspace, Escalation: tools.EscalateNetwork}
	for _, name := range serverEnv {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	svc, err := tools.StartService(env, cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the server said: %s", cut(svc.Stderr(), 2000))
		}
		svc.Stop(stopGrace)
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			_ = c.Close()
			break
		}
		if svc.Ended() || time.Now().After(deadline) {
			t.Fatalf("the server didn't start: %s", svc.Stderr())
		}
		// sleep: deadline-bounded poll on a real server's state
		time.Sleep(100 * time.Millisecond)
	}
	path := suffix
	if legacy {
		path = legacyPath
	}
	return Server{Name: "s", URL: fmt.Sprintf("http://127.0.0.1:%d%s", port, path), Legacy: legacy}
}

func everythingHTTP(pkg, script, mode string) func(*testing.T) Server {
	return func(t *testing.T) Server {
		return listening(t, "/mcp", "/sse", mode == "sse", func(int) []string {
			argv := []string{node(), inDir(t, "node_modules", pkg, "dist", script)}
			if mode != "" {
				argv = append(argv, mode)
			}
			return argv
		})
	}
}

// brokenServers can't work whatever a client does, and one that connects fails the test.
var brokenServers = map[string]string{
	"server-everything 2025.5.12/streamable http": "it shares one Server between sessions, so the POST after a client's first answers 500: Already connected to a transport",
}

func realServers(t *testing.T) []realServer {
	python := inDir(t, "py/bin/python")
	script, err := filepath.Abs("testdata/real/python_server.py")
	if err != nil {
		t.Fatal(err)
	}
	const everything = "@modelcontextprotocol/server-everything"
	return []realServer{
		{"server-everything 2.1.0", "stdio", modernFeatures, everythingOn(everything, "index.js", "stdio")},
		{"server-everything 2.1.0", "streamable http", modernFeatures, everythingHTTP(everything, "index.js", "streamableHttp")},
		{"server-everything 2.1.0", "http+sse", olderFeatures, everythingHTTP(everything, "index.js", "sse")},
		{"server-everything 2026.1.26", "stdio", olderFeatures, everythingOn("everything-2026-01", "index.js", "stdio")},
		{"server-everything 2026.1.26", "streamable http", olderFeatures, everythingHTTP("everything-2026-01", "index.js", "streamableHttp")},
		{"server-everything 2025.9.25", "stdio", olderFeatures, everythingOn("everything-2025-09", "index.js", "stdio")},
		{"server-everything 2025.9.25", "streamable http", olderFeatures, everythingHTTP("everything-2025-09", "index.js", "streamableHttp")},
		{"server-everything 2025.9.25", "http+sse", olderFeatures, everythingHTTP("everything-2025-09", "index.js", "sse")},
		{"server-everything 2025.5.12", "stdio", olderFeatures, everythingOn("everything-2025-05", "index.js")},
		{"server-everything 2025.5.12", "streamable http", olderFeatures, everythingHTTP("everything-2025-05", "streamableHttp.js", "")},
		{"server-everything 2025.5.12", "http+sse", olderFeatures, everythingHTTP("everything-2025-05", "sse.js", "sse")},
		{"server-everything 2025.1.14", "stdio", olderFeatures, everythingOn("everything-2025-01", "index.js")},
		{"server-everything 2025.1.14", "http+sse", olderFeatures, everythingHTTP("everything-2025-01", "sse.js", "sse")},
		{"server-filesystem 2.1.0", "stdio", filesystemFeatures, func(t *testing.T) Server {
			return Server{Name: "s", Command: node(), Args: []string{inDir(t, "node_modules/@modelcontextprotocol/server-filesystem/dist/index.js"), "."}}
		}},
		{"mcp-server-time 2026.10.28", "stdio", timeFeatures, stdio(python, "-I", "-m", "mcp_server_time")},
		{"mcp-server-git 2026.10.28", "stdio", gitFeatures, stdio(python, "-I", "-m", "mcp_server_git")},
		{"python sdk mcp 2.3.0", "stdio", pythonFeatures, stdio(python, "-I", script, "stdio")},
		{"python sdk mcp 2.3.0", "streamable http", pythonFeatures, func(t *testing.T) Server {
			return listening(t, "/mcp", "", false, func(port int) []string { return []string{python, "-I", script, "http", strconv.Itoa(port)} })
		}},
	}
}

var results struct {
	sync.Mutex
	file *os.File
}

func record(t *testing.T, row ...string) {
	t.Helper()
	line := "| " + strings.Join(row, " | ") + " |"
	t.Log(line)
	path := os.Getenv("OMNI_MCP_REAL_RESULTS")
	if path == "" {
		return
	}
	results.Lock()
	defer results.Unlock()
	if results.file == nil {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		results.file = f
		fmt.Fprintln(f, "| Feature | Server | Transport | Revision | Result | Note |\n|---|---|---|---|---|---|")
	}
	fmt.Fprintln(results.file, line)
}

func TestRealServers(t *testing.T) {
	for _, rs := range realServers(t) {
		t.Run(rs.name+"/"+rs.transport, func(t *testing.T) {
			probe := newRealSession(t, rs.start(t))
			_, err := probe.use(`{"server":"s"}`)
			if why, broken := brokenServers[rs.name+"/"+rs.transport]; broken {
				if err == nil {
					t.Fatalf("it connects now: %s", why)
				}
				record(t, "connect", rs.name, rs.transport, "", "server bug", why)
				return
			}
			if err != nil {
				record(t, "connect", rs.name, rs.transport, "", "FAIL", err.Error())
				t.Fatal(err)
			}
			conn := probe.servers.all["s"].conn
			revision := conn.client.protocol()
			offered := map[string]bool{}
			for _, tool := range conn.catalog.tools {
				offered[tool.Name] = true
			}
			probe.servers.Close()

			done := map[string]bool{}
			for _, f := range rs.features {
				if f.tool != "" && !offered[f.tool] {
					continue
				}
				if done[f.name] || (f.http && rs.transport != "streamable http") {
					continue
				}
				done[f.name] = true
				if release, why, _ := strings.Cut(f.not, ": "); release != "" && strings.Contains(rs.name, release) {
					record(t, f.name, rs.name, rs.transport, revision, "n/a", why)
					continue
				}
				t.Run(f.name, func(t *testing.T) {
					r := newRealSession(t, rs.start(t))
					_, err := r.use(`{"server":"s"}`)
					if err == nil {
						err = f.check(r)
					}
					note, result := f.note, "pass"
					if err != nil {
						note, result = strings.ReplaceAll(strings.ReplaceAll(err.Error(), "|", "/"), "\n", " "), "FAIL"
						t.Error(err)
					}
					record(t, f.name, rs.name, rs.transport, revision, result, note)
				})
			}
		})
	}
}

// TestRealInstallers is how servers are usually set up: a package runner, which fetches
// on first use. It runs in the sandbox like anything else, so it needs the network.
func TestRealInstallers(t *testing.T) {
	everything := []string{"-y", "@modelcontextprotocol/server-everything@2.1.0", "stdio"}
	timeServer := []string{"mcp-server-time==2026.10.28"}
	for _, c := range []struct {
		server, command string
		args            []string
	}{{"server-everything 2.1.0", "npx", everything}, {"mcp-server-time 2026.10.28", "uvx", timeServer}} {
		t.Run(c.command, func(t *testing.T) {
			r := newRealSession(t, Server{Name: "s", Command: c.command, Args: c.args})
			out, err := r.use(`{"server":"s"}`)
			if err == nil || !strings.Contains(out, "needs escalate network") {
				t.Errorf("with no network: %v: %s", err, out)
			}
			result, note := "pass", "with no network it fails and says to escalate"
			if _, err = r.use(`{"server":"s","escalate":"network","justification":"to fetch it"}`); err != nil {
				result, note = "FAIL", err.Error()
				t.Error(err)
			}
			record(t, "runs through "+c.command, c.server, "stdio", "", result, note)
		})
	}
}

// sandboxed runs a command from the download to its end, and returns its output.
func sandboxed(t *testing.T, workspace string, sb *sandbox.Sandbox, argv ...string) (string, string) {
	t.Helper()
	cmd := tools.Command{Argv: argv, Dir: workspace, Escalation: tools.EscalateNetwork}
	for _, name := range serverEnv {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	svc, err := tools.StartService(tools.Env{Workspace: workspace, Sandbox: sb}, cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Stop(stopGrace)
	out, _ := io.ReadAll(servicePipe{svc})
	return string(out), svc.Stderr()
}

// clientFlag makes the test binary the client the official suite drives: omni's own
// client code, connecting to the URL it's given and calling every tool it finds.
const clientFlag = "--mcp-conformance-client"

func init() {
	if len(os.Args) > 2 && os.Args[1] == clientFlag {
		os.Exit(conformanceClient(os.Args[len(os.Args)-1]))
	}
}

func conformanceClient(url string) int {
	dir, err := os.MkdirTemp("", "omni-conformance")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	opts := Options{
		Load:      func() ([]Server, error) { return []Server{{Name: "s", URL: url}}, nil },
		OutputDir: dir,
	}
	var signIn *auth.Manager
	if strings.HasPrefix(os.Getenv("MCP_CONFORMANCE_SCENARIO"), "auth/") {
		signIn = auth.New(auth.Options{Keychain: authtest.NewKeychain()}) // in memory, and no client document: nothing leaves the suite
		defer signIn.Close()
		opts.Auth = signIn
	}
	servers := New(opts)
	defer servers.Close()
	env := tools.Env{Workspace: dir, Sandbox: tools.Unconfined{}, Sink: &log{}, Gate: &answering{}}
	run := func(n int, input string) (string, bool) {
		res, err := servers.Run(context.Background(), tools.Call{ID: event.ToolCallID(fmt.Sprintf("call-%d", n)), Name: "mcp", Input: json.RawMessage(input)}, env)
		fmt.Printf("%s -> %v %s\n", input, err, res.Output)
		return string(res.Output), err == nil && !res.IsError
	}
	// What a person does when told to sign in: sign in, and have it tried again.
	signedIn := func(n int, input string) (string, bool) {
		out, ok := run(n, input)
		for i := 0; signIn != nil && !ok && i < 4 && strings.Contains(out, "omni mcp login"); i++ {
			if err := signInTo(signIn, url); err != nil {
				fmt.Fprintln(os.Stderr, "sign-in:", err)
				break
			}
			out, ok = run(n+1000*(i+1), input)
		}
		return out, ok
	}
	out, ok := signedIn(0, `{"server":"s"}`)
	if !ok {
		return 1
	}
	var listing struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(out), &listing); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for i, tool := range listing.Tools {
		def, _ := run(100+i, fmt.Sprintf(`{"server":"s","tool":%q}`, tool.Name))
		var schema struct {
			InputSchema struct {
				Properties map[string]struct {
					Type string `json:"type"`
				} `json:"properties"`
			} `json:"inputSchema"`
		}
		_ = json.Unmarshal([]byte(def), &schema)
		args := map[string]any{}
		for name, p := range schema.InputSchema.Properties {
			if p.Type == "number" || p.Type == "integer" {
				args[name] = 1
			} else {
				args[name] = "x"
			}
		}
		arguments, _ := json.Marshal(args)
		signedIn(200+i, fmt.Sprintf(`{"server":"s","tool":%q,"arguments":%s}`, tool.Name, arguments))
	}
	return 0
}

// signInTo does what a person does: starts a sign-in, and lets a browser follow it.
func signInTo(m *auth.Manager, url string) error {
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	var given struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal([]byte(os.Getenv("MCP_CONFORMANCE_CONTEXT")), &given)
	prompt, err := m.Begin(ctx, auth.BeginRequest{URL: url, ClientID: given.ClientID})
	if err != nil {
		return err
	}
	opened, err := m.Open(ctx, prompt.SignIn)
	if err != nil {
		return err
	}
	if _, err := authtest.Browser(opened.AuthorizeURL); err != nil {
		return err
	}
	for ctx.Err() == nil {
		progress, err := m.Status(prompt.SignIn)
		if err != nil {
			return err
		}
		switch progress.State {
		case auth.SignInDone:
			return nil
		case auth.SignInFailed:
			return fmt.Errorf("the sign-in failed: %s", progress.Problem)
		}
		// sleep: deadline-bounded poll on the sign-in's state
		time.Sleep(20 * time.Millisecond)
	}
	return ctx.Err()
}

var conformanceScenarios = []string{"initialize", "tools_call", "elicitation-sep1034-client-defaults", "sse-retry"}

// authScenarios are the suite's sign-ins, against its own authorization server, on
// loopback. The ones left out are extensions omni doesn't offer: machine-to-machine
// grants and cross-app access.
var authScenarios = []string{
	"auth/metadata-default", "auth/metadata-var1", "auth/metadata-var2", "auth/metadata-var3",
	"auth/basic-cimd", "auth/scope-from-www-authenticate", "auth/scope-from-scopes-supported",
	"auth/scope-omitted-when-undefined", "auth/scope-step-up", "auth/scope-retry-limit",
	"auth/token-endpoint-auth-basic", "auth/token-endpoint-auth-post", "auth/token-endpoint-auth-none",
	"auth/pre-registration", "auth/2025-03-26-oauth-metadata-backcompat", "auth/2025-03-26-oauth-endpoint-fallback",
	"auth/resource-mismatch", "auth/offline-access-scope", "auth/offline-access-not-supported",
}

// knownGaps are scenarios omni fails on purpose or for now, and why. One that starts
// passing fails too, so that this list can't go stale.
var knownGaps = map[string]string{
	"auth/pre-registration":                     "named gap: omni is a public client, so a client secret has nowhere to go",
	"auth/2025-03-26-oauth-metadata-backcompat": "named gap: no sign-in without protected resource metadata",
	"auth/2025-03-26-oauth-endpoint-fallback":   "named gap: no sign-in without protected resource metadata",
}

func TestRealConformance(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range append(conformanceScenarios, authScenarios...) {
		t.Run(scenario, func(t *testing.T) {
			sb, workspace := realSandbox(t)
			out, errs := sandboxed(t, workspace, sb, node(), inDir(t, "node_modules/@modelcontextprotocol/conformance/dist/index.js"),
				"client", "--command", self+" "+clientFlag, "--scenario", scenario, "--timeout", "45000", "--output-dir", filepath.Join(workspace, "results"))
			t.Logf("%s\n%s", out, errs)
			found := ""
			_ = filepath.WalkDir(filepath.Join(workspace, "results"), func(path string, _ os.DirEntry, _ error) error {
				if filepath.Base(path) == "checks.json" {
					found = path
				}
				return nil
			})
			if found == "" {
				t.Fatal("no checks.json")
			}
			data, err := os.ReadFile(found)
			if err != nil {
				t.Fatal(err)
			}
			var checks []struct {
				Name, Status, Description, ErrorMessage string
			}
			if err := json.Unmarshal(data, &checks); err != nil {
				t.Fatal(err)
			}
			result, note := "pass", ""
			passed := 0
			for _, c := range checks {
				switch c.Status {
				case "SUCCESS":
					passed++
				case "FAILURE":
					result = "FAIL"
					note += c.Name + ": " + c.ErrorMessage + " "
				case "INFO":
				default:
					note += c.Status + " " + c.Name + ": " + c.ErrorMessage + " "
				}
			}
			gap, known := knownGaps[scenario]
			switch {
			case known && result == "FAIL":
				result, note = "gap", gap
			case known:
				t.Errorf("%s passes now, so it's no gap", scenario)
			case result == "FAIL":
				t.Error(note)
			}
			record(t, "conformance: "+scenario, "conformance 0.1.16", "streamable http", "", result, fmt.Sprintf("%d checks passed. %s", passed, strings.ReplaceAll(note, "|", "/")))
		})
	}
}
