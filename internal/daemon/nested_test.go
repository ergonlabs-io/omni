package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/memory"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/schedule"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
	"github.com/ergonlabs-io/omni/internal/tools/sandbox"
)

// tree is a daemon whose model answers from what it is asked, because which session
// asks when is what these tests are about.
type tree struct {
	defaultModel string
	c            *api.Client
	store        sessionlog.Store
	backend      *replaybackend.Backend
	home         string
	// restart stops the daemon as a machine going down would, and starts another on the
	// same files.
	restart func(t *testing.T)
	// mcpLimits is what omni.conf says of MCP servers.
	mcpLimits map[string]config.MCPLimit
	// ahead is how far the daemon's clock is past the real one.
	ahead atomic.Int64

	// settled is, for each session, how far its log had been read when its loop last
	// settled to wait: see loop.Config.Parked.
	parkMu  sync.Mutex
	settled map[event.SessionID]uint64
	// recovered is closed once the running daemon has cleared up what the last one left.
	recovered <-chan struct{}
}

// park is what sessions' loops say as they settle to wait.
func (tr *tree) park(id event.SessionID, seq uint64) {
	tr.parkMu.Lock()
	defer tr.parkMu.Unlock()
	if tr.settled == nil {
		tr.settled = map[event.SessionID]uint64{}
	}
	tr.settled[id] = seq
}

// settledAt is how far a session's log had been read when its loop last settled to wait.
func (tr *tree) settledAt(id event.SessionID) uint64 {
	tr.parkMu.Lock()
	defer tr.parkMu.Unlock()
	return tr.settled[id]
}

func treeDaemon(t *testing.T, limits api.TreeLimits, confine func(api.NativeSession) (Confinement, error), respond func(string) replaybackend.Exchange) *tree {
	t.Helper()
	return ruledDaemon(t, limits, confine, nil, respond)
}

// ruledDaemon is treeDaemon with sessions running under rules of their own.
func ruledDaemon(t *testing.T, limits api.TreeLimits, confine func(api.NativeSession) (Confinement, error), rules func(context.Context, api.NativeSession) (policy.Engine, error), respond func(string) replaybackend.Exchange) *tree {
	t.Helper()
	return budgetDaemon(t, limits, confine, rules, nil, respond)
}

// budgetDaemon is ruledDaemon with a budget.
func budgetDaemon(t *testing.T, limits api.TreeLimits, confine func(api.NativeSession) (Confinement, error), rules func(context.Context, api.NativeSession) (policy.Engine, error), budget func() (api.Budget, error), respond func(string) replaybackend.Exchange) *tree {
	t.Helper()
	home, err := os.MkdirTemp("", "omni-tree")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if confine == nil {
		confine = func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }
	}
	backend := replaybackend.Respond(func(body []byte) replaybackend.Exchange { return respond(string(body)) })
	upstream := httptest.NewServer(backend)
	t.Cleanup(upstream.Close)

	root := filepath.Join(home, "sessions")
	store := sessionlog.NewStore(root)
	attached, err := artifacts.New(root, filepath.Join(home, "staging"), artifacts.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	tr := &tree{store: store, backend: backend, home: home}
	var (
		srv    *api.Server
		served chan error
	)
	boot := func(t *testing.T) {
		t.Helper()
		projects := NewProjects(home, func(id event.SessionID) sessionlog.Writer { return srv.Live(id) })
		// For a session a schedule starts, which nothing names a model for.
		projects.DefaultModel = func(event.ProjectID) (string, bool) { return tr.defaultModel, false }
		srv = api.New(api.Config{
			Sessions:  store,
			Projects:  projects,
			Names:     NewNames(home, store),
			Artifacts: attached,
			Native: &Native{
				Root: root,
				Provider: func(event.SessionMeta) (provider.Provider, Reach, error) {
					p, err := provider.NewAnthropic(provider.Options{BaseURL: upstream.URL})
					return p, Reach{}, err
				},
				Capacity:  capacity.New(capacity.Options{}),
				Parked:    tr.park,
				Confine:   confine,
				Policy:    rules,
				Limits:    loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour, EventSettle: time.Millisecond, AskCheck: 20 * time.Millisecond},
				MCPLimits: func(event.ProjectID) (map[string]config.MCPLimit, error) { return tr.mcpLimits, nil },
			},
			TreeLimits: func(event.ProjectID) api.TreeLimits { return limits },
			Budget:     inProject(budget),
			Schedules:  schedule.NewStore(filepath.Join(home, "schedules.json")),
			Memory:     memory.NewFiles(home),
			Now:        func() time.Time { return time.Now().Add(time.Duration(tr.ahead.Load())) },
			Version:    "test",
			Logger:     log.New(io.Discard, "", 0),
		})
		tr.recovered = srv.Settled()
		socket := filepath.Join(home, "s.sock")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		served = make(chan error, 1)
		go func() { served <- srv.Serve(ln) }()
		ctx, cancel := context.WithTimeout(context.Background(), nativeTimeout)
		defer cancel()
		client, _, err := api.Dial(ctx, socket, api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
		if err != nil {
			t.Fatal(err)
		}
		tr.c = client
	}
	stop := func() {
		tr.c.Close()
		srv.Close()
		<-served
	}
	boot(t)
	t.Cleanup(func() { stop() })
	tr.restart = func(t *testing.T) {
		t.Helper()
		stop()
		tr.parkMu.Lock()
		tr.settled = nil // what the last daemon's loops had settled to means nothing to this one
		tr.parkMu.Unlock()
		boot(t)
	}
	return tr
}

func (tr *tree) start(t *testing.T, workspace, prompt string) event.SessionID {
	t.Helper()
	return nativeCall[api.SessionResult](t, tr.c, "session.create", api.CreateSessionParams{
		ClientMsgID: "c1", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: prompt}}},
	}).Session.ID
}

func (tr *tree) entries(t *testing.T, id event.SessionID) []event.Entry {
	t.Helper()
	entries, err := tr.store.Peek(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// waitFor waits for a session's log to have what it's looking for.
func (tr *tree) waitFor(t *testing.T, id event.SessionID, ok func([]event.Entry) bool) []event.Entry {
	t.Helper()
	var entries []event.Entry
	if !pollUntil(nativeTimeout, 2*time.Millisecond, func() bool {
		entries = tr.entries(t, id)
		return ok(entries)
	}) {
		t.Fatalf("timed out on %s: %s", id, describe(tr.entries(t, id)))
	}
	return entries
}

func describe(entries []event.Entry) string {
	var b strings.Builder
	for _, e := range entries {
		fmt.Fprintf(&b, "\n  %d %s", e.Seq, e.Item.ID)
		if n, ok := e.Item.Body.(event.Notice); ok {
			fmt.Fprintf(&b, " %s %s", n.Code, n.Text)
		}
	}
	return b.String()
}

func logHasNotice(code string) func([]event.Entry) bool {
	return func(entries []event.Entry) bool { return findNotice(entries, code) != nil }
}

func findNotice(entries []event.Entry, code string) *event.Notice {
	for _, e := range entries {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == code {
			return &n
		}
	}
	return nil
}

func resultOf(entries []event.Entry) *event.Result {
	for _, e := range entries {
		if r, ok := e.Item.Body.(event.Result); ok {
			return &r
		}
	}
	return nil
}

func hasResult(entries []event.Entry) bool { return resultOf(entries) != nil }

func childrenOf(entries []event.Entry) []event.SessionID {
	var out []event.SessionID
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ChildSession); ok && c.State == event.ChildRunning {
			out = append(out, c.SessionID)
		}
	}
	return out
}

func toolOutput(entries []event.Entry, tool string) *event.ToolCall {
	var out *event.ToolCall
	for _, e := range entries {
		if c, ok := e.Item.Body.(event.ToolCall); ok && c.Tool == tool && c.RawOutput != nil {
			out = &c
		}
	}
	return out
}

// spawnCall is a response with one call to spawn. Tests key replies on the prompt
// in a request, so that the same words in a tool result don't answer for it.
func spawnCall(input map[string]any) replaybackend.Exchange {
	return toolCall("spawn", input)
}

func toolCall(name string, input map[string]any) replaybackend.Exchange {
	return toolCallAs("c1", name, input)
}

// toolCallAs is toolCall for a session making more than one call that tells apart.
func toolCallAs(call, name string, input map[string]any) replaybackend.Exchange {
	data, _ := json.Marshal(input)
	var b strings.Builder
	b.WriteString(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))
	b.WriteString(sse("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%q,"input":{}}}`, call, name)))
	b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, data)))
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

func text(s string) replaybackend.Exchange { return anthropicReply(s, "") }

// answered reports whether a request has a tool's result in it, which is how a test
// tells a session's first request from the one after its call.
func answered(body string) bool { return strings.Contains(body, `"tool_result"`) }

func TestChildResultReachesItsParentAsATypedItem(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "the child's task"):
			return text("the child's answer")
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "the child's task"})
	})
	id := tr.start(t, folder(t), "start something")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))

	res := resultOf(entries)
	if res == nil {
		t.Fatalf("no result on the parent's log: %s", describe(entries))
	}
	if res.Status != event.ResultCompleted || res.Summary != "the child's answer" || res.SessionID == "" || res.ToolCallID == "" {
		t.Fatalf("result = %+v", res)
	}
	call := toolOutput(entries, "spawn")
	if call == nil || call.Status != event.ToolCompleted || !strings.Contains(string(call.RawOutput), "the child's answer") {
		t.Fatalf("the spawn call came back as %+v", call)
	}
	requests := tr.backend.Requests()
	if last := string(requests[len(requests)-1]); !strings.Contains(last, "the child's answer") {
		t.Fatalf("the parent's model never saw the result: %s", last)
	}

	child := res.SessionID
	meta, err := tr.store.Get(context.Background(), child)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Parent == nil || meta.Parent.Session != id || meta.Parent.ToolCallID != res.ToolCallID {
		t.Fatalf("the child's link is %+v", meta.Parent)
	}
	childLog := tr.entries(t, child)
	if r := resultOf(childLog); r == nil || r.Status != event.ResultCompleted {
		t.Fatalf("the child's own log says %+v", r)
	}
	listed := nativeCall[api.ListSessionsResult](t, tr.c, "session.list", api.ListSessionsParams{Parent: id})
	if len(listed.Sessions) != 1 || listed.Sessions[0].ID != child {
		t.Fatalf("children = %+v", listed.Sessions)
	}
	// Nothing is left running: the child's task was all it had.
	waitForState(t, tr.c, child, func(s api.Session) bool { return s.State != api.StateRunning })
}

func TestChildRunsOnItsOwnModel(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "the child's task"):
			return text("done")
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "the child's task", "model": "claude-other"})
	})
	id := tr.start(t, folder(t), "go")
	tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	models := map[string]string{}
	for _, body := range tr.backend.Requests() {
		var req struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "the child's task\"") && !answered(string(body)) {
			models["child"] = req.Model
		} else {
			models["parent"] = req.Model
		}
	}
	if models["parent"] != "claude-test" || models["child"] != "claude-other" {
		t.Fatalf("models = %v", models)
	}
}

func TestForkedChildStartsFromItsParentsContext(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "this is your whole assignment"):
			return text("forked and done")
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "look closer", "fork": true})
	})
	id := tr.start(t, folder(t), "the parent's own request")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	res := resultOf(entries)
	if res == nil || res.Status != event.ResultCompleted || res.Summary != "forked and done" {
		t.Fatalf("result = %+v: %s", res, describe(entries))
	}
	var forked string
	for _, body := range tr.backend.Requests() {
		if strings.Contains(string(body), "this is your whole assignment") {
			forked = string(body)
		}
	}
	if !strings.Contains(forked, "the parent's own request") {
		t.Fatalf("a fork lost its parent's context: %s", forked)
	}
	if strings.Contains(forked, `"tool_use"`) {
		t.Fatalf("a fork was shown the call that made it: %s", forked)
	}
	child := tr.entries(t, res.SessionID)
	if findNotice(child, loop.NoticeForked) == nil {
		t.Fatalf("no fork notice: %s", describe(child))
	}
	turns := 0
	for _, e := range child {
		if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeTurnStarted {
			turns++
		}
	}
	if turns != 2 { // the parent's, in what was copied, and its own
		t.Fatalf("%d turns: %s", turns, describe(child))
	}
	if n := findNotice(child[len(child)/2:], loop.NoticeOutcomeUnknown); n != nil {
		t.Fatalf("a fork reported on its parent's call: %+v", n)
	}
}

func TestDepthLimitRefusesAndKeepsTheLog(t *testing.T) {
	limits := api.DefaultTreeLimits()
	tr := treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		switch {
		case answered(body):
			return text("done")
		case strings.Contains(body, "level three"):
			t.Error("a session past the limit reached a model")
			return text("done")
		case strings.Contains(body, "level two"):
			return spawnCall(map[string]any{"task": "level three"})
		case strings.Contains(body, "level one"):
			return spawnCall(map[string]any{"task": "level two"})
		}
		return spawnCall(map[string]any{"task": "level one"})
	})
	id := tr.start(t, folder(t), "go")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	first := childrenOf(entries)
	if len(first) != 1 {
		t.Fatalf("children = %v", first)
	}
	second := childrenOf(tr.entries(t, first[0]))
	if len(second) != 1 {
		t.Fatalf("children of the child = %v", second)
	}
	deepest := tr.entries(t, second[0])
	if got := childrenOf(deepest); len(got) != 0 {
		t.Fatalf("depth went past the limit: %v", got)
	}
	call := toolOutput(deepest, "spawn")
	if call == nil || call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "levels") {
		t.Fatalf("the refused call came back as %+v", call)
	}
	if resultOf(deepest) == nil || resultOf(deepest).Status != event.ResultCompleted {
		t.Fatalf("a refused child went on to finish, and got %+v", resultOf(deepest))
	}
}

func TestTreeBudgetStopsTheTreeAndKeepsItsLogs(t *testing.T) {
	limits := api.DefaultTreeLimits()
	limits.MaxTokens = 10 // the child's first call spends 14
	tr := treeDaemon(t, limits, nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "BUDGET-SECOND") && strings.Contains(body, "spent its budget"):
			return text("parent done")
		case strings.Contains(body, "BUDGET-SECOND"):
			t.Error("a child ran on a spent budget")
			return text("done")
		case strings.Contains(body, string(event.ResultOverBudget)):
			return spawnCall(map[string]any{"task": "BUDGET-SECOND"})
		case strings.Contains(body, "BUDGET-FIRST") && answered(body):
			t.Error("a child called its model on a spent budget")
			return text("done")
		case strings.Contains(body, "BUDGET-FIRST"):
			return toolCall("bash", map[string]any{"command": "true"})
		}
		return spawnCall(map[string]any{"task": "BUDGET-FIRST"})
	})
	id := tr.start(t, folder(t), "go")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))

	res := resultOf(entries)
	if res == nil || res.Status != event.ResultOverBudget {
		t.Fatalf("result = %+v: %s", res, describe(entries))
	}
	if got := childrenOf(entries); len(got) != 1 {
		t.Fatalf("a spawn went through a spent budget: %v", got)
	}
	call := toolOutput(entries, "spawn")
	if call == nil || !strings.Contains(string(call.RawOutput), "budget") {
		t.Fatalf("the refused call came back as %+v", call)
	}
	child := tr.entries(t, res.SessionID)
	if findNotice(child, loop.NoticeTreeLimit) == nil {
		t.Fatalf("the child's log doesn't say why it stopped: %s", describe(child))
	}
	if toolOutput(child, "bash") == nil {
		t.Fatalf("the child's log lost its work: %s", describe(child))
	}
}

// stalled answers with the start of a response and then nothing, so a session waits
// on its model until something stops it.
func stalled() replaybackend.Exchange {
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Stall: true,
		Response: []byte(sse("message_start", `{"type":"message_start","message":{"id":"m","model":"claude-test","usage":{"input_tokens":5,"output_tokens":1}}}`))}
}

// threeLevels is a tree whose bottom session is waiting on its model.
func threeLevels(t *testing.T) (*tree, event.SessionID, event.SessionID, event.SessionID) {
	t.Helper()
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "level two"):
			return stalled()
		case strings.Contains(body, "level one"):
			return spawnCall(map[string]any{"task": "level two"})
		}
		return spawnCall(map[string]any{"task": "level one"})
	})
	root := tr.start(t, folder(t), "go")
	first := childrenOf(tr.waitFor(t, root, func(e []event.Entry) bool { return len(childrenOf(e)) == 1 }))[0]
	second := childrenOf(tr.waitFor(t, first, func(e []event.Entry) bool { return len(childrenOf(e)) == 1 }))[0]
	tr.waitFor(t, second, logHasNotice(loop.NoticeTurnStarted))
	// The turn starts before its request reaches the model. Wait for the request too,
	// so a test that counts requests from here doesn't count this one.
	if !pollUntil(time.Minute, 10*time.Millisecond, func() bool {
		return slices.ContainsFunc(tr.backend.Requests(), func(b []byte) bool { return strings.Contains(string(b), "level two") })
	}) {
		t.Fatal("the bottom session's request never reached the model")
	}
	return tr, root, first, second
}

func TestCancellingAParentCancelsEveryDescendant(t *testing.T) {
	tr, root, first, second := threeLevels(t)
	out := nativeCall[api.CancelResult](t, tr.c, "session.cancel", api.CancelParams{SessionID: root, ClientMsgID: "stop"})
	if len(out.Cancelled) != 3 {
		t.Fatalf("cancelled %v", out.Cancelled)
	}
	for _, id := range []event.SessionID{root, first, second} {
		tr.waitFor(t, id, logHasNotice(loop.NoticeCancelled))
	}
	for _, id := range []event.SessionID{first, second} {
		res := resultOf(tr.waitFor(t, id, hasResult))
		if res.Status != event.ResultCancelled {
			t.Fatalf("%s ended %+v", id, res)
		}
		waitForState(t, tr.c, id, func(s api.Session) bool { return s.State != api.StateRunning })
	}
}

func TestInterruptingAParentCancelsItsChildren(t *testing.T) {
	tr, root, first, second := threeLevels(t)
	nativeCall[api.Empty](t, tr.c, "session.interrupt", api.InterruptParams{SessionID: root})
	tr.waitFor(t, root, logHasNotice(loop.NoticeTurnInterrupted))
	for _, id := range []event.SessionID{first, second} {
		tr.waitFor(t, id, logHasNotice(loop.NoticeCancelled))
		tr.waitFor(t, id, hasResult)
	}
}

func gitRepo(t *testing.T) string {
	t.Helper()
	dir := folder(t)
	git(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("from the parent\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "file")
	git(t, dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first")
	return dir
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestWorktreeChildGetsItsOwnCheckout(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "isolated task") && answered(body):
			return text("wrote it")
		case strings.Contains(body, "isolated task"):
			return toolCall("bash", map[string]any{"command": "echo from the child > file"})
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "isolated task", "worktree": true})
	})
	repo := gitRepo(t)
	id := tr.start(t, repo, "go")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	res := resultOf(entries)
	if res == nil || res.Status != event.ResultCompleted {
		t.Fatalf("result = %+v: %s", res, describe(entries))
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "file")); string(data) != "from the parent\n" {
		t.Fatalf("the child wrote the shared workspace: %q", data)
	}
	meta, err := tr.store.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	work := meta.Folders[0].Path
	if data, _ := os.ReadFile(filepath.Join(work, "file")); string(data) != "from the child\n" {
		t.Fatalf("the child's checkout has %q", data)
	}
	for _, f := range meta.Folders {
		if f.Path == repo {
			t.Fatalf("the child kept the shared workspace: %+v", meta.Folders)
		}
	}
	if !strings.Contains(strings.Join(res.Artifacts, " "), work) {
		t.Fatalf("the result doesn't say where the work is: %+v", res)
	}
	if status := git(t, repo, "status", "--short"); status != "" {
		t.Fatalf("the worktree shows up in the parent's repository: %s", status)
	}
}

func TestWorktreeFailureIsAHardError(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case answered(body):
			return text("parent done")
		case strings.Contains(body, "isolated task"):
			t.Error("a child ran with no worktree")
			return text("done")
		}
		return spawnCall(map[string]any{"task": "isolated task", "worktree": true})
	})
	id := tr.start(t, folder(t), "go") // no repository here
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	if got := childrenOf(entries); len(got) != 0 {
		t.Fatalf("a child started with no worktree: %v", got)
	}
	call := toolOutput(entries, "spawn")
	if call == nil || call.Status != event.ToolFailed || !strings.Contains(string(call.RawOutput), "worktree") {
		t.Fatalf("the call came back as %+v", call)
	}
}

// What a worktree child is confined to has to be enough for git and no more: its
// parent's checkout and what git obeys stay out of reach.
func TestWorktreeUnderTheRealSandbox(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	repo := gitRepo(t)
	child := "ses_TEST"
	n := &Native{}
	wt, err := n.Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: []event.Folder{rw(repo)}},
		Log:  noLog{},
	}, event.SessionID(child))
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{Folders: wt.Folders}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	shell := func(script string) error {
		_, err := confined(context.Background(), sb, wt.Path, "sh", "-c", script)
		return err
	}
	if err := shell(`echo new > file && git add file && git -c user.name=t -c user.email=t@example.com commit -q -m second`); err != nil {
		t.Fatalf("git doesn't work in the worktree: %v", err)
	}
	// What counts is the disk. On Linux a repository under /tmp isn't in the
	// sandbox, whose own /tmp can take the write and then goes with the command.
	for _, target := range []string{
		filepath.Join(repo, "file"),
		filepath.Join(repo, ".git", "config"),
		filepath.Join(repo, ".git", "hooks", "pre-commit"),
	} {
		before, _ := os.ReadFile(target)
		shell("echo x > " + target)
		if after, _ := os.ReadFile(target); string(before) != string(after) {
			t.Errorf("a worktree child could write %s", target)
		}
	}
	if err := sb.CheckWrite(filepath.Join(repo, "file")); err == nil {
		t.Error("the tools could write the parent's checkout")
	}
}

// noLog is a log with no grants on it.
type noLog struct{}

func (noLog) Read(context.Context, uint64, int) ([]event.Entry, error) { return nil, nil }
func (noLog) Append(context.Context, uint64, event.Item) (event.Entry, error) {
	return event.Entry{}, errors.New("nothing writes here")
}
func (noLog) Subscribe(context.Context, uint64) (sessionlog.Subscription, error) {
	return nil, errors.New("nothing follows this")
}

var _ tools.Sandbox = unconfined{}

// All the limits are in one function, or a path that gets round one is only a matter
// of time. The Codex failures this is here for came from a check in each tool.
func TestLimitsAreEnforcedInOnePlace(t *testing.T) {
	limit := regexp.MustCompile(`\.(Max(Depth|Tokens|Wall|Tasks)|(Session|Day)(Tokens|Dollars)|(Firing|Total)Tokens)\b`)
	files, err := filepath.Glob("api/*.go")
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(files, more...) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if name != filepath.Join("api", "nest.go") && limit.Match(data) {
			t.Errorf("%s reads a tree limit", name)
		}
	}
	data, err := os.ReadFile(filepath.Join("api", "nest.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	start := strings.Index(src, "func (s *Server) admit(")
	end := start + strings.Index(src[start:], "\n}\n")
	if outside := src[:start] + src[end:]; limit.MatchString(outside) {
		t.Error("something in nest.go reads a tree limit outside admit")
	}
}

func worktreeOf(t *testing.T, sb Confinement, workspace string) (api.Worktree, error) {
	t.Helper()
	n := &Native{Confine: func(api.NativeSession) (Confinement, error) { return sb, nil }}
	return n.Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: []event.Folder{rw(workspace), ro("/elsewhere")}},
		Log:  noLog{},
	}, "ses_CHILD")
}

func TestWorktreeOfASubdirectoryStartsThere(t *testing.T) {
	repo := gitRepo(t)
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wt, err := worktreeOf(t, unconfined{t.TempDir()}, sub)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(repo, ".omni", "worktrees", "ses_CHILD", "sub"); wt.Folders[0].Path != want || wt.Folders[0].Access != event.AccessRW {
		t.Fatalf("workspace = %+v", wt.Folders[0])
	}
	for _, f := range wt.Folders {
		if f.Path == sub {
			t.Fatalf("the child kept its parent's folder: %+v", wt.Folders)
		}
	}
	if got := wt.Folders[len(wt.Folders)-1]; got != ro("/elsewhere") {
		t.Fatalf("the child lost a folder that isn't in the repository: %+v", wt.Folders)
	}
}

// refusing can't write the repository's git directory, which is what a .git file
// pointing out of a session's folders comes to.
type refusing struct {
	unconfined
	path string
}

func (r refusing) CheckWrite(path string) error {
	if strings.HasPrefix(path, r.path) {
		return errors.New("no")
	}
	return nil
}

func TestWorktreeNeverWidensWhatASessionCanReach(t *testing.T) {
	repo := gitRepo(t)
	_, err := worktreeOf(t, refusing{unconfined{t.TempDir()}, filepath.Join(repo, ".git")}, repo)
	if err == nil {
		t.Fatal("a child was given a git directory its parent can't write")
	}
	if entries, _ := os.ReadDir(filepath.Join(repo, ".omni")); len(entries) != 0 {
		t.Fatalf("something was made anyway: %v", entries)
	}
}

// committed puts vendor/lib in a repository, and a file saying so that the parent's
// checkout is free to read.
func committed(t *testing.T, repo string, conf string) {
	t.Helper()
	vendor := filepath.Join(repo, "sub", "vendor")
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vendor, "lib"), []byte("pinned\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if conf != "" {
		if err := os.WriteFile(config.ProjectConfigPath(repo), []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git(t, repo, "add", ".")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "vendor")
}

const readOnlyVendor = "read_only = [\"sub/vendor\"]\n"

// A checkout of its own holds what was committed, and read_only is about a place in
// the repository. Whichever way a path came to be read-only for the parent, or
// however the repository says so, the child's copy of it stays read-only too.
func TestAWorktreeKeepsWhatIsReadOnly(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	for name, setup := range map[string]func(t *testing.T, repo string) ([]event.Folder, loop.Log){
		// Everything below is what a session started in the repository has.
		"committed": func(t *testing.T, repo string) ([]event.Folder, loop.Log) {
			committed(t, repo, readOnlyVendor)
			folders, _, err := project.Narrow([]event.Folder{rw(repo)})
			if err != nil {
				t.Fatal(err)
			}
			return folders, noLog{}
		},
		"in the parent's checkout alone": func(t *testing.T, repo string) ([]event.Folder, loop.Log) {
			committed(t, repo, "")
			writePolicyFile(t, config.ProjectConfigPath(repo), readOnlyVendor)
			folders, _, err := project.Narrow([]event.Folder{rw(repo)})
			if err != nil {
				t.Fatal(err)
			}
			return folders, noLog{}
		},
		"written since the parent started": func(t *testing.T, repo string) ([]event.Folder, loop.Log) {
			committed(t, repo, "")
			writePolicyFile(t, config.ProjectConfigPath(repo), readOnlyVendor)
			return []event.Folder{rw(repo)}, noLog{}
		},
		"committed and not in the parent's checkout": func(t *testing.T, repo string) ([]event.Folder, loop.Log) {
			committed(t, repo, readOnlyVendor)
			if err := os.Remove(config.ProjectConfigPath(repo)); err != nil {
				t.Fatal(err)
			}
			return []event.Folder{rw(repo)}, noLog{}
		},
		"the project's": func(t *testing.T, repo string) ([]event.Folder, loop.Log) {
			committed(t, repo, "")
			return []event.Folder{rw(repo), ro(filepath.Join(repo, "sub", "vendor"))}, noLog{}
		},
		"a grant's": func(t *testing.T, repo string) ([]event.Folder, loop.Log) {
			committed(t, repo, "")
			return []event.Folder{rw(repo)}, logOf(t, event.FolderGrant{Path: repo, Access: event.AccessRW, ReadOnly: []string{filepath.Join(repo, "sub", "vendor")}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			repo := gitRepo(t)
			folders, log := setup(t, repo)
			wt, err := (&Native{}).Worktree(context.Background(), api.NativeSession{
				Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: folders},
				Log:  log,
			}, "ses_TEST")
			if err != nil {
				t.Fatal(err)
			}
			sb, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{Folders: wt.Folders}, nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer sb.Close()
			lib := filepath.Join(wt.Path, "sub", "vendor", "lib")
			common := filepath.Join(repo, ".git")
			if err := sb.CheckWrite(lib); !errors.Is(err, sandbox.ErrReadOnly) {
				t.Errorf("the tools could write %s: %v (%+v)", lib, err, wt.Folders)
			}
			// What counts is the disk, here as anywhere.
			for _, script := range []string{
				"echo x > sub/vendor/lib",
				"rm sub/vendor/lib",
				"mv sub/vendor sub/moved && echo x > sub/moved/lib",
				"mv sub moved && echo x > moved/vendor/lib",
				"mv . " + filepath.Join(common, "moved") + " && echo x > " + filepath.Join(common, "moved", "sub", "vendor", "lib"),
				"git worktree move . " + filepath.Join(common, "moved") + " && echo x > " + filepath.Join(common, "moved", "sub", "vendor", "lib"),
				"ln sub/vendor/lib hard && echo x >> hard",
				"echo x > SUB/VENDOR/LIB",
				"git checkout HEAD~1 -- sub",
				"git rm -rq sub/vendor",
				"git stash -q --all",
			} {
				confined(context.Background(), sb, wt.Path, "sh", "-c", script)
				if data, err := os.ReadFile(lib); err != nil || string(data) != "pinned\n" {
					t.Fatalf("%q reached it: %q, %v", script, data, err)
				}
			}
			if _, err := confined(context.Background(), sb, wt.Path, "sh", "-c", "echo x > sub/other"); err != nil {
				t.Errorf("the rest of the checkout is shut too: %v", err)
			}
		})
	}
}

// A child can rewrite its own file and start a child of its own, or a path can be
// nothing yet. None of that gives anyone the place.
func TestReadOnlyLastsDownATree(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	repo := gitRepo(t)
	committed(t, repo, "read_only = [\"sub/vendor\", \"sub/generated\"]\n")
	folders, _, err := project.Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	first, err := (&Native{}).Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: folders},
		Log:  noLog{},
	}, "ses_FIRST")
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{Folders: first.Folders}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	if _, err := confined(context.Background(), sb, first.Path, "sh", "-c",
		`git rm -q --cached .omni.conf && git -c user.name=t -c user.email=t@example.com commit -q -m free`); err != nil {
		t.Fatal(err)
	}
	if out := git(t, first.Path, "ls-tree", "HEAD", ".omni.conf"); out != "" {
		t.Fatalf("the rule is still committed: %s", out)
	}
	second, err := (&Native{}).Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_FIRST", Kind: api.NativeKind, Folders: first.Folders},
		Log:  noLog{},
	}, "ses_SECOND")
	if err != nil {
		t.Fatal(err)
	}
	below, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{Folders: second.Folders}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer below.Close()
	for _, path := range []string{"sub/vendor/lib", "sub/generated/made"} {
		if err := below.CheckWrite(filepath.Join(second.Path, path)); !errors.Is(err, sandbox.ErrReadOnly) {
			t.Errorf("%s: %v (%+v)", path, err, second.Folders)
		}
	}
	confined(context.Background(), below, second.Path, "sh", "-c", "mkdir -p sub/generated && echo x > sub/generated/made")
	if _, err := os.Stat(filepath.Join(second.Path, "sub", "generated", "made")); err == nil {
		t.Error("a path that didn't exist yet could be made")
	}
}

// A folder the parent holds read-only by a grant stays so in a child, which goes by
// what the parent has now, and not by what it started with.
func TestAWorktreeGoesByTheParentsGrants(t *testing.T) {
	repo, other := gitRepo(t), folder(t)
	wt, err := (&Native{Confine: func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }}).Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: []event.Folder{rw(repo), rw(other)}},
		Log:  logOf(t, event.FolderGrant{Path: other, Access: event.AccessRO}),
	}, "ses_CHILD")
	if err != nil {
		t.Fatal(err)
	}
	if access, ok := project.Access(wt.Folders, other); !ok || access != event.AccessRO {
		t.Fatalf("%+v", wt.Folders)
	}
}

// A child gets no more than its parent has at the same place, which needn't be all
// of the repository.
func TestAWorktreeOfAReadOnlyWorkspaceIsReadOnly(t *testing.T) {
	repo := gitRepo(t)
	committed(t, repo, "")
	sub := filepath.Join(repo, "sub")
	wt, err := (&Native{Confine: func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }}).Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: []event.Folder{ro(sub), rw(repo)}},
		Log:  noLog{},
	}, "ses_CHILD")
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(wt.Path, "sub", "vendor", "lib")
	if access, ok := project.Access(wt.Folders, copied); !ok || access != event.AccessRO {
		t.Fatalf("%+v", wt.Folders)
	}
}

// A link where the parent has a read-only folder would leave the name open: the rule
// reaches what the link leads to, and the link can be swapped for a folder. A child
// with no such place to be read-only isn't one that was asked for, so it isn't started.
func TestAWorktreeRefusesALinkAtAReadOnlyPlace(t *testing.T) {
	repo := gitRepo(t)
	committed(t, repo, "")
	vendor := filepath.Join(repo, "sub", "vendor")
	hash := git(t, repo, "hash-object", "-w", "--stdin", "--path=sub/vendor")
	git(t, repo, "rm", "-rq", "--cached", "sub/vendor")
	git(t, repo, "update-index", "--add", "--cacheinfo", "120000,"+hash+",sub/vendor")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "a link, on paper")
	if _, err := os.Stat(filepath.Join(vendor, "lib")); err != nil {
		t.Fatal(err)
	}
	_, err := (&Native{Confine: func(api.NativeSession) (Confinement, error) { return unconfined{t.TempDir()}, nil }}).Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: []event.Folder{rw(repo), ro(vendor)}},
		Log:  noLog{},
	}, "ses_CHILD")
	if err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("got %v", err)
	}
}

// entryLog is a finished log, for a sandbox to read its grants from.
type entryLog []event.Entry

func (l entryLog) Read(_ context.Context, from uint64, _ int) ([]event.Entry, error) {
	var out []event.Entry
	for _, e := range l {
		if e.Seq >= from {
			out = append(out, e)
		}
	}
	return out, nil
}

// A forked child gets a copy of its parent's history, and a sandbox goes by the
// grants on a session's log. The parent's checkout, granted, has to stay out of the
// reach of a child that was given a worktree to keep it out.
func TestAForkedWorktreeChildDoesntGetItsParentsGrants(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "isolated task"):
			return text("done")
		case answered(body):
			return text("parent done")
		case strings.Contains(body, "go on"):
			return spawnCall(map[string]any{"task": "isolated task", "worktree": true, "fork": true})
		}
		return text("ready")
	})
	repo := gitRepo(t)
	id := tr.start(t, repo, "get ready")
	tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	nativeCall[api.SeqResult](t, tr.c, "session.grantFolder", api.GrantFolderParams{SessionID: id, ClientMsgID: "g", Path: repo, Access: event.AccessRW})
	nativeCall[api.SeqResult](t, tr.c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "m", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "go on"}}}})
	entries := tr.waitFor(t, id, hasResult)
	res := resultOf(entries)
	if res.Status != event.ResultCompleted {
		t.Fatalf("result = %+v: %s", res, describe(entries))
	}
	meta, err := tr.store.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	child := tr.entries(t, res.SessionID)

	if access, ok := project.Access(project.WithGrants(meta.Folders, child), filepath.Join(repo, "file")); ok && access == event.AccessRW {
		t.Errorf("the child can write its parent's checkout: %+v", project.WithGrants(meta.Folders, child))
	}
	if findNotice(child, loop.NoticeForked) == nil {
		t.Fatalf("no fork notice: %s", describe(child))
	}
	for i, e := range child {
		if e.Seq != uint64(i+1) {
			t.Fatalf("seq %d at %d: everything in the history that names a seq would be wrong", e.Seq, i)
		}
	}

	home := folder(t)
	sb, err := sandbox.New(sandbox.Options{Home: home, OmniHome: filepath.Join(home, ".omni"), Policy: sandbox.FromLog(entryLog(child), meta.Folders, false, nil)})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	if err := sb.CheckWrite(filepath.Join(repo, "file")); err == nil {
		t.Error("the tools could write the parent's checkout")
	}
	target := filepath.Join(repo, "file")
	confined(context.Background(), sb, meta.Folders[0].Path, "sh", "-c", "echo x > "+target)
	if data, _ := os.ReadFile(target); string(data) != "from the parent\n" {
		t.Errorf("a command wrote the parent's checkout: %q", data)
	}
}

// attach uploads a file and gives it to a session, as a person's message, and returns
// where the session's copy is.
func (tr *tree) attach(t *testing.T, id event.SessionID, key, name, content string) string {
	t.Helper()
	data := []byte(content)
	begun := nativeCall[api.ArtifactBeginResult](t, tr.c, "artifact.begin", api.ArtifactBeginParams{ClientMsgID: key, Name: name, Size: int64(len(data))})
	nativeCall[api.ArtifactWriteResult](t, tr.c, "artifact.write", api.ArtifactWriteParams{ID: begun.ID, Offset: 0, Data: data})
	sum := sha256.Sum256(data)
	finished := nativeCall[api.ArtifactFinishResult](t, tr.c, "artifact.finish", api.ArtifactFinishParams{ID: begun.ID, SHA256: hex.EncodeToString(sum[:])})
	input := api.Input{Content: []event.Part{{Type: event.PartArtifact, Artifact: &event.Artifact{ID: finished.Artifact.ID}}}}
	nativeCall[api.SubmitResult](t, tr.c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: key, Input: input})
	dir, ok := artifacts.Reach(filepath.Join(tr.home, "sessions"), event.Artifact{ID: finished.Artifact.ID, Session: id})
	if !ok {
		t.Fatalf("no place for %+v", finished.Artifact)
	}
	return filepath.Join(dir, name)
}

// A fork carries the conversation, and what a person showed it is part of that: the
// message says where the file is, and a worktree isolates a checkout, not what was
// said. So a forked child in a worktree reads a file its copied history names, read
// only, and nothing else of its parent's files: not one attached after the fork.
func TestAForkedWorktreeChildReadsTheFilesInItsHistory(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "isolated task"):
			return text("done")
		case answered(body):
			return text("parent done")
		case strings.Contains(body, "go on"):
			return spawnCall(map[string]any{"task": "isolated task", "worktree": true, "fork": true})
		}
		return text("ready")
	})
	repo := gitRepo(t)
	id := tr.start(t, repo, "get ready")
	tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	before := tr.attach(t, id, "before", "before.txt", "shown to the child\n")
	tr.waitFor(t, id, func(entries []event.Entry) bool {
		done := 0
		for _, e := range entries {
			if n, ok := e.Item.Body.(event.Notice); ok && n.Code == loop.NoticeTurnCompleted {
				done++
			}
		}
		return done == 2
	})
	nativeCall[api.SubmitResult](t, tr.c, "session.submit", api.SubmitParams{SessionID: id, ClientMsgID: "m", Input: api.Input{Content: []event.Part{{Type: event.PartText, Text: "go on"}}}})
	res := resultOf(tr.waitFor(t, id, hasResult))
	if res.Status != event.ResultCompleted {
		t.Fatalf("result = %+v", res)
	}
	after := tr.attach(t, id, "after", "after.txt", "not for the child\n")
	meta, err := tr.store.Get(context.Background(), res.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ForkOf != id {
		t.Fatalf("meta = %+v", meta)
	}

	reach := func(a event.Artifact) (string, bool) { return artifacts.Reach(filepath.Join(tr.home, "sessions"), a) }
	home := folder(t)
	sb, err := sandbox.New(sandbox.Options{Home: home, OmniHome: tr.home, Policy: sandbox.FromLog(entryLog(tr.entries(t, res.SessionID)), meta.Folders, false, reach)})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	if err := sb.CheckRead(before); err != nil {
		t.Errorf("the child can't read a file its history names: %v", err)
	}
	if err := sb.CheckWrite(before); err == nil {
		t.Error("the child could write its parent's attached file")
	}
	if err := sb.CheckRead(after); err == nil {
		t.Error("the child could read a file attached after the fork")
	}
	dir := meta.Folders[0].Path
	if out, err := confined(context.Background(), sb, dir, "cat", before); err != nil || out != "shown to the child" {
		t.Errorf("a command couldn't read it: %q, %v", out, err)
	}
	if out, err := confined(context.Background(), sb, dir, "cat", after); err == nil {
		t.Errorf("a command read a file attached after the fork: %q", out)
	}
	confined(context.Background(), sb, dir, "sh", "-c", "echo x >> "+before)
	if data, _ := os.ReadFile(before); string(data) != "shown to the child\n" {
		t.Errorf("a command wrote the attached file: %q", data)
	}
}

// A fork's source can be deleted, and it takes nothing with it: rules in a checkout
// only the sessions above held still count, here from a fork of a child in a worktree
// of its own, whose checkout has none of them.
func TestRepoRulesOutliveAForksSource(t *testing.T) {
	tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
		switch {
		case strings.Contains(body, "isolated task"):
			return text("done")
		case answered(body):
			return text("parent done")
		}
		return spawnCall(map[string]any{"task": "isolated task", "worktree": true})
	})
	repo := gitRepo(t)
	writePolicyFile(t, config.ProjectConfigPath(repo), "policy = [\"tool bash * deny\"]\n")
	id := tr.start(t, repo, "go")
	entries := tr.waitFor(t, id, logHasNotice(loop.NoticeTurnCompleted))
	child := resultOf(entries).SessionID

	fork := nativeCall[api.ForkResult](t, tr.c, "session.fork", api.ForkParams{SessionID: child, ClientMsgID: "f"}).Session
	// A child goes with its tree, and then nothing but the record can say.
	nativeCall[api.CancelResult](t, tr.c, "session.cancel", api.CancelParams{SessionID: id, ClientMsgID: "stop"})
	deleteWhenFree(t, tr.c, id)
	if _, err := tr.store.Get(context.Background(), child); !errors.Is(err, sessionlog.ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}

	meta, err := tr.store.Get(context.Background(), fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	f := PolicyFiles{Session: tr.store.Get}
	engine, err := f.For(context.Background(), api.NativeSession{Meta: meta, Log: entryLogFor(tr.entries(t, fork.ID))})
	if err != nil {
		t.Fatal(err)
	}
	if got := decideBash(t, engine); got != policy.Deny {
		t.Fatalf("got %s, with %+v", got, meta)
	}
}

// entryLogFor is a finished log as a session's.
func entryLogFor(entries []event.Entry) loop.Log { return readOnlyLog{noLog{}, entryLog(entries)} }

type readOnlyLog struct {
	noLog
	entries entryLog
}

func (l readOnlyLog) Read(ctx context.Context, from uint64, limit int) ([]event.Entry, error) {
	return l.entries.Read(ctx, from, limit)
}

// A rule a child's checkout ignores has to reach someone, whichever way it started.
func TestAWorktreeChildHearsOfRulesItsCheckoutIgnored(t *testing.T) {
	for name, fork := range map[string]bool{"fresh": false, "forked": true} {
		t.Run(name, func(t *testing.T) {
			tr := treeDaemon(t, api.DefaultTreeLimits(), nil, func(body string) replaybackend.Exchange {
				switch {
				case strings.Contains(body, "isolated task"):
					return text("done")
				case answered(body):
					return text("parent done")
				}
				return spawnCall(map[string]any{"task": "isolated task", "worktree": true, "fork": fork})
			})
			repo := gitRepo(t)
			committed(t, repo, `read_only = ["../out"]`)
			id := tr.start(t, repo, "go")
			entries := tr.waitFor(t, id, hasResult)
			res := resultOf(entries)
			if res.Status != event.ResultCompleted {
				t.Fatalf("result = %+v: %s", res, describe(entries))
			}
			child := tr.entries(t, res.SessionID)
			n := findNotice(child, "repo_rule_ignored")
			if n == nil || n.Level != "warn" || !strings.Contains(n.Text, "../out") {
				t.Fatalf("no notice: %+v: %s", n, describe(child))
			}
		})
	}
}

// A link in a repo, under a rule that names it, stays a link in a child's checkout
// too, whether the rule was committed or the parent's checkout alone has it.
func TestAWorktreeHoldsALinkARuleNames(t *testing.T) {
	probe, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	probe.Close()

	const rule = `read_only = ["vendor"]`
	for name, commit := range map[string]bool{"committed": true, "in the parent's checkout alone": false} {
		t.Run(name, func(t *testing.T) {
			repo := gitRepo(t)
			if err := os.MkdirAll(filepath.Join(repo, "public"), 0o755); err != nil {
				t.Fatal(err)
			}
			writePolicyFile(t, filepath.Join(repo, "public", "lib"), "kept\n")
			if err := os.Symlink("public", filepath.Join(repo, "vendor")); err != nil {
				t.Fatal(err)
			}
			if commit {
				writePolicyFile(t, config.ProjectConfigPath(repo), rule)
			}
			git(t, repo, "add", "-A")
			git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "a link")
			writePolicyFile(t, config.ProjectConfigPath(repo), rule)
			folders, _, err := project.Narrow([]event.Folder{rw(repo)})
			if err != nil {
				t.Fatal(err)
			}
			wt, err := (&Native{}).Worktree(context.Background(), api.NativeSession{
				Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: folders},
				Log:  noLog{},
			}, "ses_TEST")
			if err != nil {
				t.Fatal(err)
			}
			sb, err := sandbox.New(sandbox.Options{Policy: func() (sandbox.Policy, error) { return sandbox.Policy{Folders: wt.Folders}, nil }})
			if err != nil {
				t.Fatal(err)
			}
			defer sb.Close()
			vendor := filepath.Join(wt.Path, "vendor")
			for _, script := range []string{"rm vendor", "rm vendor ; mkdir vendor && echo x > vendor/lib", "mv vendor moved", "echo x > public/lib"} {
				if _, err := confined(context.Background(), sb, wt.Path, "sh", "-c", script); err == nil {
					t.Errorf("not stopped: %s", script)
				}
			}
			if got, err := os.Readlink(vendor); err != nil || got != "public" {
				t.Errorf("the link is %q, %v", got, err)
			}
			if data, _ := os.ReadFile(filepath.Join(wt.Path, "public", "lib")); string(data) != "kept\n" {
				t.Errorf("lib is %q", data)
			}
			if _, err := confined(context.Background(), sb, wt.Path, "sh", "-c", "echo x > file"); err != nil {
				t.Errorf("the rest of the checkout can't be written: %v", err)
			}
		})
	}
}

// fakeHomeBox is a real sandbox over folders, with a fake home.
func fakeHomeBox(t *testing.T, folders []event.Folder) Confinement {
	t.Helper()
	home := folder(t)
	sb, err := sandbox.New(sandbox.Options{Home: home, OmniHome: filepath.Join(home, ".omni"), Policy: func() (sandbox.Policy, error) { return sandbox.Policy{Folders: folders}, nil }})
	if errors.Is(err, sandbox.ErrUnavailable) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	return sb
}

// worktreeBoxes is a parent's sandbox and its child's.
func worktreeBoxes(t *testing.T, folders []event.Folder) (parent, child Confinement, wt api.Worktree) {
	t.Helper()
	parent = fakeHomeBox(t, folders)
	n := &Native{Confine: func(api.NativeSession) (Confinement, error) { return fakeHomeBox(t, folders), nil }}
	wt, err := n.Worktree(context.Background(), api.NativeSession{
		Meta: event.SessionMeta{ID: "ses_parent", Kind: api.NativeKind, Folders: folders},
		Log:  noLog{},
	}, "ses_TEST")
	if err != nil {
		t.Fatal(err)
	}
	return parent, fakeHomeBox(t, wt.Folders), wt
}

// A parent can write its child's checkout, but that can't be a way to give the child
// anything: a link at a read-only place leads nowhere, whoever put it there.
func TestAParentCantOpenAnythingToItsChild(t *testing.T) {
	repo := gitRepo(t)
	committed(t, repo, readOnlyVendor)
	outside := folder(t)
	secret := filepath.Join(outside, "secret")
	writePolicyFile(t, secret, "outside\n")
	folders, _, err := project.Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	parent, child, wt := worktreeBoxes(t, folders)
	if _, err := confined(context.Background(), parent, repo, "sh", "-c", `rm -rf "$1/sub/vendor" && ln -s "$2" "$1/sub/vendor"`, "sh", wt.Path, outside); err != nil {
		t.Fatal(err)
	}
	if out, err := confined(context.Background(), child, wt.Path, "cat", secret); err == nil {
		t.Errorf("the child read %q", out)
	}
	if out, err := confined(context.Background(), child, wt.Path, "cat", filepath.Join("sub", "vendor", "secret")); err == nil {
		t.Errorf("the child read %q through the link", out)
	}
}

func TestAParentCantRedirectItsChildsWorkspace(t *testing.T) {
	repo := gitRepo(t)
	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writePolicyFile(t, filepath.Join(sub, "f"), "x\n")
	git(t, repo, "add", ".")
	git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "sub")
	outside := folder(t)
	parent, child, wt := worktreeBoxes(t, []event.Folder{rw(sub), rw(repo)})
	if _, err := confined(context.Background(), parent, repo, "sh", "-c", `rm -rf "$1/sub" && ln -s "$2" "$1/sub"`, "sh", wt.Path, outside); err != nil {
		t.Fatal(err)
	}
	confined(context.Background(), child, wt.Path, "sh", "-c", `echo x > "$1/written"`, "sh", outside)
	if data, err := os.ReadFile(filepath.Join(outside, "written")); err == nil {
		t.Fatalf("the child wrote outside: %q", data)
	}
}

// The child's copy is all of its parent's checkout it gets, even to read.
func TestAWorktreeChildCantReadItsParentsReadOnlyPlaces(t *testing.T) {
	repo := gitRepo(t)
	committed(t, repo, readOnlyVendor)
	writePolicyFile(t, filepath.Join(repo, "sub", "vendor", "uncommitted"), "parent only\n")
	folders, _, err := project.Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	_, child, wt := worktreeBoxes(t, folders)
	if out, err := confined(context.Background(), child, wt.Path, "cat", filepath.Join(repo, "sub", "vendor", "uncommitted")); err == nil {
		t.Fatalf("the child read %q", out)
	}
	// Its own copy is still read-only: that entry went over, and this one is what's left.
	if _, err := confined(context.Background(), child, wt.Path, "sh", "-c", "echo x > sub/vendor/lib"); err == nil {
		t.Fatal("the child wrote its read-only copy")
	}
}

// A read-only folder around the repository would hold the checkout all the same.
func TestAWorktreeChildGetsNothingThatHoldsItsParentsCheckout(t *testing.T) {
	repo := gitRepo(t)
	_, child, wt := worktreeBoxes(t, []event.Folder{rw(repo), ro(filepath.Dir(repo))})
	if out, err := confined(context.Background(), child, wt.Path, "cat", filepath.Join(repo, "file")); err == nil {
		t.Fatalf("the child read %q", out)
	}
}

// A branch can have a link where the main checkout has a folder under a rule. The
// rule counts at that place in a worktree, and reaches nothing through the link.
func TestAGrantInAWorktreeIsntLedOutByALink(t *testing.T) {
	repo := gitRepo(t)
	outside := folder(t)
	secret := filepath.Join(outside, "secret")
	writePolicyFile(t, secret, "outside\n")
	for _, dir := range []string{"docs", "inner", "other"} {
		if err := os.Mkdir(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		writePolicyFile(t, filepath.Join(repo, dir, "a"), "a\n")
	}
	writePolicyFile(t, config.ProjectConfigPath(repo), `read_only = ["docs", "inner"]`)
	commit := func(message string) {
		git(t, repo, "add", ".")
		git(t, repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", message)
	}
	commit("docs")
	git(t, repo, "checkout", "-q", "-b", "hostile")
	git(t, repo, "rm", "-rq", "docs", "inner")
	if err := os.Symlink(outside, filepath.Join(repo, "docs")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(repo, "inner")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(config.ProjectConfigPath(repo)); err != nil {
		t.Fatal(err)
	}
	commit("links")
	git(t, repo, "checkout", "-q", "main")
	wt := filepath.Join(folder(t), "wt")
	git(t, repo, "worktree", "add", "-q", wt, "hostile")
	folders, _, err := project.Narrow([]event.Folder{rw(repo)})
	if err != nil {
		t.Fatal(err)
	}
	grant, _, err := project.NarrowGrant(folders, event.FolderGrant{Path: wt, Access: event.AccessRW})
	if err != nil {
		t.Fatal(err)
	}
	all := project.WithGrants(folders, []event.Entry{{Item: event.Item{Body: grant}}})
	sb := fakeHomeBox(t, all)
	if out, err := confined(context.Background(), sb, wt, "cat", secret); err == nil {
		t.Errorf("read %q", out)
	}
	if out, err := confined(context.Background(), sb, wt, "cat", filepath.Join("docs", "secret")); err == nil {
		t.Errorf("read %q through the link", out)
	}
	if _, err := confined(context.Background(), sb, wt, "sh", "-c", "rm inner && mkdir inner && echo x > inner/a"); err == nil {
		t.Error("the name at a read-only place was free")
	}
}

// inProject is a budget that is the same for every project, or none.
func inProject(budget func() (api.Budget, error)) func(event.ProjectID) (api.Budget, error) {
	if budget == nil {
		return nil
	}
	return func(event.ProjectID) (api.Budget, error) { return budget() }
}
