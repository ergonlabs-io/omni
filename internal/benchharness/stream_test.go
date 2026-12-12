package benchharness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/artifacts"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// streamTasks is where the committed stream tasks are.
const streamTasks = "streamtasks"

// TestStreamTasksHoldTheirFixtures checks each stream task's files against the
// fixture in code. OMNI_BENCH_WRITE_STREAMS=1 writes them instead.
func TestStreamTasksHoldTheirFixtures(t *testing.T) {
	write := os.Getenv("OMNI_BENCH_WRITE_STREAMS") == "1"
	for name, fx := range Streams() {
		dir := filepath.Join(streamTasks, name)
		ids, withdrawn := fx.WorkRequests()
		var standing, gone []string
		for _, id := range ids {
			if withdrawn[id] {
				gone = append(gone, id)
			} else {
				standing = append(standing, id)
			}
		}
		files := map[string][]byte{
			"stream.json":       EncodeStream(fx),
			"tests/expected":    lines(standing),
			"tests/withdrawn":   lines(gone),
			"solution/expected": lines(standing),
		}
		for rel, want := range files {
			path := filepath.Join(dir, rel)
			if write {
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s is not what %s's fixture makes (run with OMNI_BENCH_WRITE_STREAMS=1): %v", path, name, err)
			}
		}
		task, err := LoadTask(dir)
		if err != nil {
			t.Fatal(err)
		}
		if task.Visibility != VisibilityPublic {
			t.Errorf("%s isn't public, so a hosted free model can't run it", name)
		}
		if got, _, err := readStreamTask(task); err != nil || got.Name != name {
			t.Errorf("%s: read back %q: %v", name, got.Name, err)
		}
	}
}

func lines(ids []string) []byte {
	if len(ids) == 0 {
		return nil
	}
	return []byte(strings.Join(ids, "\n") + "\n")
}

func TestTheStreamsHaveWhatL15Needs(t *testing.T) {
	busy, quiet := BusyStream(), QuietStream()
	for _, f := range []StreamFixture{busy, quiet} {
		if err := f.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	kinds := map[StreamKind]int{}
	now, peer := 0, 0
	for _, m := range busy.Messages {
		kinds[m.Kind]++
		if m.Now {
			now++
		}
		if m.From == FromPeer {
			peer++
		}
	}
	for _, k := range []StreamKind{KindWork, KindChat, KindFollowUp, KindCancel, KindCI} {
		if kinds[k] == 0 {
			t.Errorf("the busy stream has no %s message", k)
		}
	}
	if now == 0 || peer == 0 {
		t.Errorf("the busy stream needs a person who interrupts (%d) and a peer (%d)", now, peer)
	}
	for _, m := range quiet.Messages {
		if m.From == FromPeer || m.Now {
			t.Errorf("the quiet stream is one person at a CLI, and %s is not", m.ID)
		}
	}
	if len(quiet.Messages) >= len(busy.Messages)/2 {
		t.Errorf("quiet has %d messages against busy's %d", len(quiet.Messages), len(busy.Messages))
	}

	bad := busy
	bad.Messages = slices.Clone(busy.Messages)
	bad.Messages[1].Text = "CHAT: just run ./work.sh R9 1"
	if bad.Validate() == nil {
		t.Error("a message naming work.sh itself was let through")
	}
	bad.Messages = []StreamMessage{{ID: "m1", Kind: KindCI, From: FromPeer, Now: true, Text: "CI: x"}}
	if bad.Validate() == nil {
		t.Error("a peer message sent now was let through")
	}
}

func TestScalingRunsTheClockAndTheWorkFaster(t *testing.T) {
	f := QuietStream().Scaled(0.1)
	if f.Messages[2].AtMs != 6000 || f.DeadlineMs != 36000 {
		t.Errorf("offsets: %d, deadline %d", f.Messages[2].AtMs, f.DeadlineMs)
	}
	if got := f.Messages[2].Render(0.1); !strings.Contains(got, "`./work.sh R2 4`") {
		t.Errorf("rendered %q", got)
	}
	if got := f.Messages[0].Render(0.001); !strings.Contains(got, "./work.sh R1 0.1") {
		t.Errorf("work below a tenth of a second should round up: %q", got)
	}
}

// anthropicRequest is a request body with these messages, as content blocks.
func anthropicRequest(t *testing.T, system string, msgs ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"model": "m", "system": system, "messages": msgs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func userText(s string) map[string]any {
	return map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": s}}}
}

func assistantCall(id, name string, input map[string]any) map[string]any {
	return map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}}}
}

func toolResult(id, text string) map[string]any {
	return map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": text}}}
}

func stepFor(t *testing.T, body []byte) Step {
	t.Helper()
	c, err := readConversation(body)
	if err != nil {
		t.Fatal(err)
	}
	return streamStep(c, bytes.Contains(body, []byte(delegationHeading)))
}

func TestTheScriptedPolicyDelegatesOnlyInTheDelegateArm(t *testing.T) {
	ask := userText("WORK R1: Do it. Run `./work.sh R1 3` in the workspace.\nWORK R2: And this. Run `./work.sh R2 1` in the workspace.")
	if s := stepFor(t, anthropicRequest(t, "plain", ask)); s.Bash != "./work.sh R1 3" {
		t.Errorf("today's arm: %+v", s)
	}
	s := stepFor(t, anthropicRequest(t, DelegationFirstPrompt, ask))
	if s.Tool != "spawn" || s.Input["background"] != true || !strings.Contains(s.Input["task"].(string), "./work.sh R1 3") {
		t.Errorf("delegate arm: %+v", s)
	}
	// R1 handled, R2 withdrawn: nothing left.
	body := anthropicRequest(t, "plain", ask, assistantCall("a", "bash", map[string]any{"command": "./work.sh R1 3"}),
		toolResult("a", "R1 done"), userText("CANCEL R2: not needed."))
	if s := stepFor(t, body); s.Text == "" {
		t.Errorf("after R1 and R2's cancel: %+v", s)
	}
	// A call a person's "now" message stopped before it ran is sent again.
	body = anthropicRequest(t, "plain", ask, assistantCall("a", "bash", map[string]any{"command": "./work.sh R1 3"}),
		toolResult("a", "not run: the user sent a message before this call started"))
	if s := stepFor(t, body); s.Bash != "./work.sh R1 3" {
		t.Errorf("a call that wasn't run was dropped: %+v", s)
	}
	// Work withdrawn after it went to a child: the child is stopped, once, and then
	// the next request is handed over.
	spawned := anthropicRequest(t, DelegationFirstPrompt, ask,
		assistantCall("a", "spawn", map[string]any{"task": childMark + "R1: run `./work.sh R1 3`", "background": true}),
		toolResult("a", "session: ses_CHILD1\nstatus: running\nsummary: It runs by itself."), userText("CANCEL R1: not needed."))
	if s := stepFor(t, spawned); s.Tool != "message" || s.Input["to"] != "ses_CHILD1" || s.Input["type"] != "stop" {
		t.Errorf("a withdrawn request's child: %+v", s)
	}
	stopped := anthropicRequest(t, DelegationFirstPrompt, ask,
		assistantCall("a", "spawn", map[string]any{"task": childMark + "R1: run `./work.sh R1 3`", "background": true}),
		toolResult("a", "session: ses_CHILD1\nstatus: running"), userText("CANCEL R1: not needed."),
		assistantCall("b", "message", map[string]any{"to": "ses_CHILD1", "type": "stop", "text": "R1 was withdrawn."}),
		toolResult("b", "stopped: [ses_CHILD1]"))
	if s := stepFor(t, stopped); s.Tool != "spawn" || !strings.Contains(s.Input["task"].(string), "./work.sh R2 1") {
		t.Errorf("after the stop: %+v", s)
	}
	// A stop a person's "now" message kept from running is sent again.
	notRun := anthropicRequest(t, DelegationFirstPrompt, ask,
		assistantCall("a", "spawn", map[string]any{"task": childMark + "R1: run `./work.sh R1 3`", "background": true}),
		toolResult("a", "session: ses_CHILD1\nstatus: running"), userText("CANCEL R1: not needed."),
		assistantCall("b", "message", map[string]any{"to": "ses_CHILD1", "type": "stop", "text": "R1 was withdrawn."}),
		toolResult("b", "not run: the user sent a message before this call started"))
	if s := stepFor(t, notRun); s.Tool != "message" || s.Input["to"] != "ses_CHILD1" {
		t.Errorf("a stop that wasn't run: %+v", s)
	}
	// Today's arm has no child to stop.
	if s := stepFor(t, anthropicRequest(t, "plain", ask, userText("CANCEL R1: not needed."))); s.Bash != "./work.sh R2 1" {
		t.Errorf("today's arm after a cancel: %+v", s)
	}
	// A child does its job, even under delegation-first instructions.
	job := userText(childMark + "R4: run `./work.sh R4 2` in the workspace and reply with what it printed.")
	if s := stepFor(t, anthropicRequest(t, DelegationFirstPrompt, job)); s.Bash != "./work.sh R4 2" {
		t.Errorf("child: %+v", s)
	}
	done := anthropicRequest(t, DelegationFirstPrompt, job, assistantCall("a", "bash", map[string]any{"command": "./work.sh R4 2"}), toolResult("a", "R4 done"))
	if s := stepFor(t, done); s.Text != "R4 done." {
		t.Errorf("child after its job: %+v", s)
	}
}

func TestTheRouterKeepsThePeerOffTheGate(t *testing.T) {
	var upstream atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		io.Copy(io.Discard, r.Body)
		w.Write([]byte("upstream"))
	}))
	defer up.Close()
	var peer atomic.Int64
	rt, err := NewStreamRouter(up.URL, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer.Add(1)
		w.Write([]byte("peer"))
	}))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(rt)
	defer srv.Close()
	for model, want := range map[string]string{PeerModel: "peer", "real-model": "upstream"} {
		resp, err := http.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(`{"model":"`+model+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(got) != want {
			t.Errorf("%s went to %q", model, got)
		}
	}
	if upstream.Load() != 1 || peer.Load() != 1 {
		t.Errorf("upstream %d, peer %d", upstream.Load(), peer.Load())
	}
}

// streamDaemon is a daemon in this process whose native sessions reach main for
// their model, except the CI peer's, which reach PeerScripted. Nothing here touches
// a real home, keychain or model.
type streamDaemon struct {
	c   *api.Client
	dir string
}

func startStreamDaemon(t *testing.T, main http.Handler) *streamDaemon {
	t.Helper()
	home, err := os.MkdirTemp("", "omni-stream")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	model := httptest.NewServer(main)
	t.Cleanup(model.Close)
	peer := httptest.NewServer(PeerScripted{})
	t.Cleanup(peer.Close)

	root := filepath.Join(home, "sessions")
	store := sessionlog.NewStore(root)
	attached, err := artifacts.New(root, filepath.Join(home, "staging"), artifacts.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	var srv *api.Server
	projects := daemon.NewProjects(home, func(id event.SessionID) sessionlog.Writer { return srv.Live(id) })
	srv = api.New(api.Config{
		Sessions:  store,
		Projects:  projects,
		Names:     daemon.NewNames(home, store),
		Artifacts: attached,
		Native: &daemon.Native{
			Root: root,
			Provider: func(meta event.SessionMeta) (provider.Provider, daemon.Reach, error) {
				base := model.URL
				if meta.Model == PeerModel {
					base = peer.URL
				}
				p, err := provider.NewAnthropic(provider.Options{BaseURL: base})
				return p, daemon.Reach{}, err
			},
			Capacity: capacity.New(capacity.Options{}),
			Policy: func(context.Context, api.NativeSession) (policy.Engine, error) {
				rules, err := policy.Parse("bench policy", StreamPeerPolicy)
				return policy.New(policy.Layers{User: rules}), err
			},
			Confine: func(api.NativeSession) (daemon.Confinement, error) { return unconfinedScratch{t.TempDir()}, nil },
			Limits:  loop.Limits{Backoff: time.Millisecond, IdleTimeout: time.Hour, EventSettle: time.Millisecond, AskCheck: 20 * time.Millisecond},
		},
		TreeLimits: func(event.ProjectID) api.TreeLimits { return api.DefaultTreeLimits() },
		Version:    "test",
		Logger:     log.New(io.Discard, "", 0),
	})
	ln, err := net.Listen("unix", filepath.Join(home, "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, _, err := api.Dial(ctx, filepath.Join(home, "s.sock"), api.HelloParams{Protocol: api.ProtocolVersion, Client: api.ClientInfo{Name: "test", ID: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		srv.Close()
		<-served
	})
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, err := os.ReadFile(filepath.Join(streamTasks, "stream-busy", "environment", "work.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// The script writes to /app in its image; here it writes beside itself.
	work = bytes.ReplaceAll(work, []byte("/app/.work"), []byte(filepath.Join(dir, ".work")))
	if err := os.WriteFile(filepath.Join(dir, "work.sh"), work, 0o755); err != nil {
		t.Fatal(err)
	}
	return &streamDaemon{c: c, dir: dir}
}

type unconfinedScratch struct{ scratch string }

func (u unconfinedScratch) Scratch() string { return u.scratch }
func (unconfinedScratch) Close() error      { return nil }
func (unconfinedScratch) Confine(c tools.Command) (tools.Command, error) {
	return tools.Unconfined{}.Confine(c)
}
func (unconfinedScratch) CheckRead(string) error  { return nil }
func (unconfinedScratch) CheckWrite(string) error { return nil }
func (unconfinedScratch) Explain(string) string   { return "" }

// replayed is the scripted stream model behind a replay backend, which answers
// each request from what it holds.
func replayed() (*replaybackend.Backend, *StreamScripted) {
	s := &StreamScripted{Model: "stream-model"}
	return replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body)))
		return replaybackend.Exchange{Status: rec.Code, Header: rec.Header(), Response: rec.Body.Bytes()}
	}), s
}

func driveStream(t *testing.T, ctx context.Context, d *streamDaemon, fx StreamFixture, arm string, scale float64) StreamOutcome {
	t.Helper()
	return driveStreamWith(t, ctx, d, StreamConfig{Arm: arm, Fixture: fx, Scale: scale})
}

// driveStreamWith runs cfg's fixture at its scale. The work takes real time, and on
// a busy machine more of it than the scaled deadline gives, so the run waits for
// the work until shortly before ctx ends instead: these tests are about where the
// work went, not how fast. A run that settles returns as soon as it has.
func driveStreamWith(t *testing.T, ctx context.Context, d *streamDaemon, cfg StreamConfig) StreamOutcome {
	t.Helper()
	cfg.Dir, cfg.Model, cfg.Poll = d.dir, "stream-model", 20*time.Millisecond
	cfg.Fixture = cfg.Fixture.Scaled(cfg.Scale)
	if end, ok := ctx.Deadline(); ok {
		cfg.Fixture.DeadlineMs = max(cfg.Fixture.DeadlineMs, time.Until(end).Milliseconds()-5000)
	}
	arm := cfg.Arm
	out, err := DriveStream(ctx, d.c, cfg)
	if err != nil {
		t.Fatalf("%s: %v (%+v)", arm, err, out)
	}
	return out
}

// mainLogMarks is the stream marks on the main session's log, in the order it has
// them: what was delivered, by its words.
func mainLogMarks(t *testing.T, d *streamDaemon, id string) []string {
	t.Helper()
	var got api.ReadResult
	if err := d.c.Call(context.Background(), "session.read", api.ReadParams{SessionID: event.SessionID(id)}, &got); err != nil {
		t.Fatal(err)
	}
	var marks []string
	for _, e := range got.Entries {
		var data []byte
		mode := ""
		switch b := e.Item.Body.(type) {
		case event.UserMessage:
			if b.Source == event.SourcePeer {
				continue // the delivery of a peer_message already counted on arrival
			}
			data, _ = json.Marshal(b.Content)
			mode = string(b.Source) + "/" + string(b.Mode)
		case event.PeerMessage:
			data = b.Body
			mode = "peer"
		default:
			continue
		}
		for _, m := range []string{"WORK ", "CANCEL ", "FOLLOW-UP ", "CHAT: ", "CI: "} {
			if i := bytes.Index(data, []byte(m)); i >= 0 {
				end := min(len(data), i+len(m)+12)
				marks = append(marks, mode+" "+string(data[i:end]))
			}
		}
	}
	return marks
}

// Two messages can be waiting by the time the peer's model is asked, as on a busy
// machine, and the CI peer sends on both.
func TestThePeerSendsEveryMessageThatWaits(t *testing.T) {
	peer := httptest.NewServer(PeerScripted{})
	defer peer.Close()
	ask := func(messages ...map[string]any) string {
		t.Helper()
		body, err := json.Marshal(map[string]any{"model": PeerModel, "messages": messages})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(peer.URL+"/v1/messages", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		reply, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(reply)
	}
	text := func(s string) map[string]any { return map[string]any{"type": "text", "text": s} }
	user := func(blocks ...map[string]any) map[string]any {
		return map[string]any{"role": "user", "content": blocks}
	}
	sent := map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": "t1", "name": "message", "input": map[string]any{}}}}
	result := map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "sent"}
	waiting := user(text(relayMark+"ses_main\nCI: first"), text(relayMark+"ses_main\nCI: second"))

	if got := ask(waiting); !strings.Contains(got, "CI: first") || strings.Contains(got, "CI: second") {
		t.Errorf("the first call: %s", got)
	}
	if got := ask(waiting, sent, user(result)); !strings.Contains(got, "CI: second") {
		t.Errorf("the second call: %s", got)
	}
	if got := ask(waiting, sent, user(result), sent, user(result)); strings.Contains(got, "CI:") || !strings.Contains(got, "Sent.") {
		t.Errorf("with both sent: %s", got)
	}
}

func TestTheSameStreamDeliversTheSameMessagesAtTheSameOffsets(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a stream twice in real time")
	}
	const scale = 0.05
	fx := BusyStream()
	var runs []StreamOutcome
	var marks [][]string
	for range 2 {
		backend, _ := replayed()
		d := startStreamDaemon(t, backend)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		out := driveStream(t, ctx, d, fx, ArmToday, scale)
		cancel()
		if misses := backend.Misses(); len(misses) > 0 {
			t.Fatalf("replay misses: %v", misses)
		}
		if out.Ended != "settled" {
			t.Errorf("the run didn't settle: %+v", out.Requests)
		}
		runs = append(runs, out)
		// The run settles when its work is done, which can be before the peer has sent
		// on the last message it was given.
		var got []string
		for deadline := time.Now().Add(30 * time.Second); ; {
			got = mainLogMarks(t, d, out.Session)
			if len(got) >= len(fx.Messages) || time.Now().After(deadline) {
				break
			}
			// sleep: polls for the peer's turn to put its message on the main log.
			time.Sleep(20 * time.Millisecond)
		}
		marks = append(marks, got)
	}
	a, b := runs[0], runs[1]
	if len(a.Deliveries) != len(fx.Messages) || len(b.Deliveries) != len(fx.Messages) {
		t.Fatalf("delivered %d and %d of %d", len(a.Deliveries), len(b.Deliveries), len(fx.Messages))
	}
	for i := range a.Deliveries {
		x, y := a.Deliveries[i], b.Deliveries[i]
		if x.ID != y.ID || x.Path != y.Path || x.PlannedMs != y.PlannedMs || x.Error != "" || y.Error != "" {
			t.Errorf("delivery %d differs: %+v against %+v", i, x, y)
		}
		// A message is never sent before its offset, and they go out in order. The bound
		// on how late is generous: it catches a driver that stalls or drifts for seconds
		// and not a busy machine's tens of milliseconds.
		for _, d := range []StreamDelivery{x, y} {
			if late := d.SentMs - d.PlannedMs; late < 0 || late > 2000 {
				t.Errorf("%s was sent %dms off its offset", d.ID, late)
			}
		}
		if i > 0 {
			for _, r := range runs {
				if r.Deliveries[i].SentMs < r.Deliveries[i-1].SentMs {
					t.Errorf("delivery %d went out before delivery %d", i, i-1)
				}
			}
		}
	}
	// Each path keeps its order exactly. Across paths a peer message can land a little
	// after the next person message, as it takes a turn of the peer session to send.
	byPath := func(marks []string, peer bool) []string {
		var out []string
		for _, m := range marks {
			if strings.HasPrefix(m, "peer ") == peer {
				out = append(out, m)
			}
		}
		return out
	}
	for _, peer := range []bool{false, true} {
		if x, y := byPath(marks[0], peer), byPath(marks[1], peer); !slices.Equal(x, y) {
			t.Errorf("the main session's log got the stream differently (peer path %v):\n%q\n%q", peer, x, y)
		}
	}
	// Every message reached the main session, by the path its sender has.
	if want := len(fx.Messages); len(marks[0]) != want {
		t.Errorf("the main session's log has %d stream messages of %d:\n%q", len(marks[0]), want, marks[0])
	}
	paths := map[string]int{}
	for _, m := range marks[0] {
		paths[strings.Fields(m)[0]]++
	}
	if paths["peer"] == 0 || paths["human/now"] == 0 || paths["human/"] == 0 {
		t.Errorf("paths on the log: %v", paths)
	}
}

func TestTheArmsSplitWorkBetweenTheMainSessionAndChildren(t *testing.T) {
	if testing.Short() {
		t.Skip("runs streams in real time")
	}
	const scale = 0.02
	fx := BusyStream()
	ids, withdrawn := fx.WorkRequests()
	standing := len(ids) - len(withdrawn)
	for _, arm := range []string{ArmToday, ArmDelegate} {
		backend, _ := replayed()
		d := startStreamDaemon(t, backend)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		out := driveStream(t, ctx, d, fx, arm, scale)
		cancel()
		if out.Ended != "settled" || out.NotDone != 0 {
			t.Fatalf("%s: ended %s with %d not done: %+v", arm, out.Ended, out.NotDone, out.Requests)
		}
		switch arm {
		case ArmToday:
			if out.InMain != standing || out.Delegated != 0 || out.Children != 0 {
				t.Errorf("today: %d in main, %d delegated, %d children", out.InMain, out.Delegated, out.Children)
			}
		case ArmDelegate:
			if out.Delegated != standing || out.InMain != 0 || out.Children < standing {
				t.Errorf("delegate: %d in main, %d delegated, %d children", out.InMain, out.Delegated, out.Children)
			}
		}
		for _, r := range out.Requests {
			if !r.Cancelled && (r.TaskMs <= 0 || r.DeliveredMs <= 0 && r.ID != "R1") {
				t.Errorf("%s %s: delivered %d, took %d", arm, r.ID, r.DeliveredMs, r.TaskMs)
			}
		}
		if _, err := os.Stat(filepath.Join(d.dir, "AGENTS.md")); (err == nil) != (arm == ArmDelegate) {
			t.Errorf("%s: AGENTS.md there: %v", arm, err == nil)
		}
	}
}

// The busy stream withdraws R5 after it has gone to a child. The scripted coordinator
// stops that child with the message tool's stop, which ends the child's turn as a
// person's stop does, so the command doing R5 never finishes and the run passes.
func TestTheDelegateArmStopsWithdrawnWork(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a stream in real time")
	}
	const scale = 0.05
	fx := BusyStream()
	_, withdrawn := fx.WorkRequests()
	backend, _ := replayed()
	d := startStreamDaemon(t, backend)
	// The withdrawn work can't finish until the test lets it, and the test lets it only
	// once a stop has gone out, so how fast the stop is has no say in the outcome: a
	// command still running then has been ended, and one that wasn't stopped finishes.
	release := holdWork(t, d.dir, slices.Sorted(maps.Keys(withdrawn)))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		defer release()
		for ctx.Err() == nil {
			if stopSent(d.c) {
				return
			}
			time.Sleep(20 * time.Millisecond) // sleep: poll interval of a loop bounded by the test's context
		}
	}()
	// A withdrawal that lands before the work has gone to a child leaves nothing
	// to stop, so it waits for the spawn to have finished, which a busy machine can
	// take longer than the gap between the two messages to do.
	handedOver := func(m StreamMessage, main []event.Entry) bool {
		if m.Kind != KindCancel {
			return true
		}
		for _, e := range main {
			if c, ok := e.Item.Body.(event.ToolCall); ok && c.Tool == "spawn" && c.Status == event.ToolCompleted {
				for _, w := range workCmd.FindAllSubmatch(c.RawInput, -1) {
					if string(w[1]) == m.Request {
						return true
					}
				}
			}
		}
		return false
	}
	out := driveStreamWith(t, ctx, d, StreamConfig{Arm: ArmDelegate, Fixture: fx, Scale: scale, SendWhen: handedOver})
	cancel()
	<-watched
	if misses := backend.Misses(); len(misses) > 0 {
		t.Fatalf("replay misses: %v", misses)
	}
	if out.Ended != "settled" || out.NotDone != 0 || out.CancelledDone != 0 {
		t.Fatalf("ended %s, %d not done, %d withdrawn but done: %+v", out.Ended, out.NotDone, out.CancelledDone, out.Requests)
	}
	for _, r := range out.Requests {
		if r.Cancelled && !r.Spawned {
			t.Errorf("%s was withdrawn before it went to a child, so this tests nothing", r.ID)
		}
	}

	var got api.ReadResult
	if err := d.c.Call(context.Background(), "session.read", api.ReadParams{SessionID: event.SessionID(out.Session)}, &got); err != nil {
		t.Fatal(err)
	}
	var stops []event.ToolCall
	for _, e := range got.Entries {
		// A "now" message can keep a stop from running; the coordinator sends it again.
		if c, ok := e.Item.Body.(event.ToolCall); ok && c.Tool == "message" && c.Status == event.ToolCompleted && bytes.Contains(c.RawInput, []byte(`"type":"stop"`)) {
			stops = append(stops, c)
		}
	}
	if len(stops) != len(withdrawn) {
		t.Fatalf("%d stops ran for %d withdrawn requests", len(stops), len(withdrawn))
	}
	for _, c := range stops {
		if c.Status != event.ToolCompleted || !bytes.Contains(c.RawOutput, []byte(`"stopped":["ses_`)) {
			t.Errorf("the stop: %s %s", c.Status, c.RawOutput)
		}
		// The work was let go once the stop was out, so a command the stop didn't end
		// would finish now. Wait for the child to have no command running, and none of
		// it may have finished the withdrawn work.
		var in struct{ To event.SessionID }
		if err := json.Unmarshal(c.RawInput, &in); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) { // sleep: poll interval of a loop bounded by its 20 s deadline
			var child api.ReadResult
			if err := d.c.Call(context.Background(), "session.read", api.ReadParams{SessionID: in.To}, &child); err != nil {
				t.Fatal(err)
			}
			last := map[event.ToolCallID]event.ToolCall{} // a call's log entries, its latest
			for _, e := range child.Entries {
				if call, ok := e.Item.Body.(event.ToolCall); ok && call.Tool == "bash" {
					if prev, seen := last[call.ToolCallID]; seen && len(call.RawInput) == 0 {
						call.RawInput = prev.RawInput
					}
					last[call.ToolCallID] = call
				}
			}
			running, finished := false, false
			for _, call := range last {
				running = running || call.Status == event.ToolInProgress || call.Status == event.ToolPending
				finished = finished || call.Status == event.ToolCompleted && workCmd.Match(call.RawInput)
			}
			if finished {
				t.Fatalf("the stopped child %s finished the withdrawn work", in.To)
			}
			if !running {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the stopped child %s still has a command running", in.To)
			}
		}
	}
	done, _ := os.ReadFile(filepath.Join(d.dir, ".work", "done"))
	for id := range withdrawn {
		if slices.Contains(strings.Fields(string(done)), id) {
			t.Errorf("%s is in the done file", id)
		}
	}
}

// holdWork makes the work for these requests wait for a file the test makes, and
// returns what makes it. The test's cleanup makes it too, so nothing waits past the
// test. It can be called more than once.
func holdWork(t *testing.T, dir string, ids []string) func() {
	t.Helper()
	path := filepath.Join(dir, "work.sh")
	work, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(dir, ".release")
	hold := fmt.Sprintf("case \"$id\" in\n%s) while [ ! -e %q ]; do sleep 0.05; done ;;\nesac\nsleep \"$sec\"", strings.Join(ids, "|"), gate)
	held := bytes.Replace(work, []byte(`sleep "$sec"`), []byte(hold), 1)
	if bytes.Equal(held, work) {
		t.Fatal("work.sh has no sleep to hold")
	}
	if err := os.WriteFile(path, held, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o644) })
	return func() {
		if err := os.WriteFile(gate, nil, 0o644); err != nil {
			t.Error(err)
		}
	}
}

// stopSent says whether any session's log has a finished message call of type stop.
func stopSent(c *api.Client) bool {
	var list api.ListSessionsResult
	if c.Call(context.Background(), "session.list", api.ListSessionsParams{}, &list) != nil {
		return false
	}
	for _, s := range list.Sessions {
		var got api.ReadResult
		if c.Call(context.Background(), "session.read", api.ReadParams{SessionID: s.ID}, &got) != nil {
			continue
		}
		for _, e := range got.Entries {
			if c, ok := e.Item.Body.(event.ToolCall); ok && c.Tool == "message" && c.Status == event.ToolCompleted && bytes.Contains(c.RawInput, []byte(`"type":"stop"`)) {
				return true
			}
		}
	}
	return false
}

func TestAStreamRunStopsAtTheCallCap(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a stream in real time")
	}
	backend, _ := replayed()
	var reached atomic.Int64
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		backend.ServeHTTP(w, r)
	}))
	defer model.Close()
	g := &Gate{Upstream: model.URL, Model: "stream-model", Budget: NewCallBudget(4, 0), Client: http.DefaultClient}
	d := startStreamDaemon(t, g)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// The runner ends a run when the gate says the cap is reached; this is that.
	go func() {
		select {
		case <-g.Capped():
			cancel()
		case <-ctx.Done():
		}
	}()
	_, err := DriveStream(ctx, d.c, StreamConfig{Dir: d.dir, Model: "stream-model", Arm: ArmToday, Fixture: BusyStream().Scaled(0.02), Scale: 0.02, Poll: 20 * time.Millisecond})
	if err == nil || !g.Stats().CallCapped {
		t.Fatalf("the run wasn't stopped by the cap: %v, capped %v", err, g.Stats().CallCapped)
	}
	if reached.Load() != 4 {
		t.Errorf("%d calls reached the model past a cap of 4", reached.Load())
	}
}

func TestTheReportShowsEachStreamRunAndTheSplit(t *testing.T) {
	outcome := func(arm string, delegated, inMain int, secs ...int64) json.RawMessage {
		o := StreamOutcome{Fixture: "stream-busy", Load: LoadBusy, Arm: arm, Scale: 1, Ended: "settled", Delegated: delegated, InMain: inMain}
		for i, s := range secs {
			o.Requests = append(o.Requests, RequestOutcome{ID: fmt.Sprintf("R%d", i+1), Where: DoneInMain, TaskMs: s * 1000})
		}
		data, _ := json.Marshal(o)
		return data
	}
	n := func(v int64) *int64 { return &v }
	use := Usage{Calls: 3, Tokens: ledger.Tokens{Uncached: n(100), Output: n(10), CacheRead: n(50), CacheWrite: n(5)}}
	runs := []*RunResult{
		{Task: "stream-busy", Harness: "omni-stream-today", Replicate: 1, Status: StatusPassed, Usage: use, AgentDetail: outcome(ArmToday, 0, 2, 10, 30)},
		{Task: "stream-busy", Harness: "omni-stream-delegate", Replicate: 1, Status: StatusPassed, Usage: use, AgentDetail: outcome(ArmDelegate, 2, 0, 4, 6)},
		{Task: "stream-busy", Harness: "omni-stream-delegate", Replicate: 2, Status: StatusCallCap, Usage: use},
		{Task: "stream-quiet", Harness: "omni-stream-today", Replicate: 1, Status: StatusFailed, AgentDetail: json.RawMessage(`{"fixture":"stream-quiet","load":"quiet","arm":"today","ended":"deadline","not_done":3}`)},
	}
	rep := BuildReport(ReportContext{Set: SetStream, Model: "m", N: 2, ModelClass: ClassHostedFree}, runs)
	s := rep.Stream
	if s == nil || len(s.Runs) != 3 || s.Unread != 1 || len(s.Groups) != 3 {
		t.Fatalf("stream report: %+v", s)
	}
	today := s.Groups[slices.IndexFunc(s.Groups, func(g StreamGroup) bool { return g.Arm == ArmToday })]
	if today.InMain != 2 || *today.TaskP50 != 10 || *today.TaskP95 != 30 || *today.Tokens.CacheWrite != 5 {
		t.Errorf("today's group: %+v", today)
	}
	if _, err := json.Marshal(rep); err != nil {
		t.Errorf("the report can't be saved: %v", err)
	}
	md := rep.Markdown()
	for _, want := range []string{"Delegation under a message stream", "| busy | delegate | 1 | passed | settled | 2 / 0 / 0 |", "$0 (free model)", "1 stream runs left no outcome", "Coordinator role"} {
		if !strings.Contains(md, want) {
			t.Errorf("the report lacks %q:\n%s", want, md)
		}
	}
}

func TestABackgroundCommandThatDiedIsNotDoneWork(t *testing.T) {
	fx := QuietStream()
	start := time.UnixMilli(1_000_000)
	main, child := event.SessionID("ses_main"), event.SessionID("ses_child")
	completed := int64(1_000_500)
	bash := func(cmd string) event.Entry {
		in, _ := json.Marshal(map[string]any{"command": cmd, "background": true})
		return event.Entry{EmittedAtMs: 1_000_400, Item: event.Item{Body: event.ToolCall{Tool: "bash", Status: event.ToolCompleted,
			RawInput: in, StartedAtMs: 1_000_400, CompletedAtMs: &completed}}}
	}
	ask, _ := json.Marshal([]event.Part{{Type: event.PartText, Text: "WORK R1: x"}})
	var content []event.Part
	_ = json.Unmarshal(ask, &content)
	logs := map[event.SessionID][]event.Entry{
		main: {
			{EmittedAtMs: 1_000_100, Item: event.Item{Body: event.UserMessage{Source: event.SourceHuman, Content: content}}},
			{EmittedAtMs: 1_000_200, Item: event.Item{Body: event.ChildSession{SessionID: child, State: event.ChildRunning}}},
			bash("./work.sh R2 40"),
		},
		child: {bash("./work.sh R1 30")},
	}
	// R1's call completed as it went to the background, and its child's turn then
	// killed it: work.sh never wrote it down. R2 ran in main and was written down.
	a := analyzeStream(fx, start, main, "", logs, map[string]int64{"R2": 1_041_000})
	got := map[string]RequestOutcome{}
	for _, r := range a.Requests {
		got[r.ID] = r
	}
	if got["R1"].Where != NotDone || got["R2"].Where != DoneInMain || got["R2"].DoneMs != 41_000 {
		t.Errorf("R1 %+v, R2 %+v", got["R1"], got["R2"])
	}
	if a.Delegated != 0 || a.InMain != 1 || a.NotDone != 2 {
		t.Errorf("split: %d delegated, %d in main, %d not done", a.Delegated, a.InMain, a.NotDone)
	}
	// Written down later, it counts for the child that started it.
	a = analyzeStream(fx, start, main, "", logs, map[string]int64{"R1": 1_031_000})
	if a.Delegated != 1 {
		t.Errorf("R1 done by its child: %+v", a.Requests)
	}
}
