package benchharness

import (
	"context"
	"fmt"
	"io"
	"log"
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
)

const fixtureTest = `#!/bin/bash
if grep -q fixed "$ROOT/app/code.txt"; then echo 1 > "$ROOT/logs/verifier/reward.txt"; else echo 0 > "$ROOT/logs/verifier/reward.txt"; fi
`

// heldRelay is the listener on relayAddr that useFreeRelay keeps open.
var heldRelay *net.TCPListener

// useFreeRelay gives the fake relay a port of its own, and holds it for the whole
// test. A port picked and let go again can be taken by anything before the relay
// listens on it, which fails the run with "address already in use".
func useFreeRelay(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	old := relayAddr
	relayAddr, heldRelay = ln.Addr().String(), ln.(*net.TCPListener)
	t.Cleanup(func() {
		relayAddr, heldRelay = old, nil
		ln.Close()
	})
}

// listenRelay is what the fake relay accepts on: its own descriptor for the held
// listener, so that stopping one relay leaves the port held for the next.
func listenRelay() (net.Listener, error) {
	f, err := heldRelay.File()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return net.FileListener(f)
}

func TestTheFakeRelaysPortIsHeld(t *testing.T) {
	useFreeRelay(t)
	for range 2 {
		relay, err := listenRelay()
		if err != nil {
			t.Fatal(err)
		}
		relay.Close()
		if other, err := net.Listen("tcp", relayAddr); err == nil {
			other.Close()
			t.Fatal("something else could take the relay's port")
		}
	}
}

// fixture makes a task directory and a base image with a broken file in it.
func fixture(t *testing.T) (*Task, string) {
	t.Helper()
	useFreeRelay(t)
	dir := filepath.Join(t.TempDir(), "demo")
	write := func(name, text string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("task.toml", "[agent]\ntimeout_sec = 60.0\n[verifier]\ntimeout_sec = 60.0\n[environment]\ncpus = 1\nmemory_mb = 512\n")
	write("instruction.md", "Fix code.txt.\n")
	write("tests/test.sh", fixtureTest)
	task, err := LoadTask(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	if err := os.MkdirAll(base+"/app", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+"/app/code.txt", []byte("broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return task, base
}

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

func runFixture(t *testing.T, c RunConfig) *RunResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c.Image, c.Model, c.Replicate, c.Attempt = "image", "scripted-model", 1, 1
	c.Dir = filepath.Join(t.TempDir(), "run")
	return Run(ctx, c)
}

func TestARunGoesFromModelToVerdict(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model})

	if r.Status != StatusPassed || r.Reward != 1 {
		t.Fatalf("status %s reward %g: %s", r.Status, r.Reward, r.Error)
	}
	if r.Usage.Calls != 2 || r.Usage.Tokens.Output == nil {
		t.Errorf("the wire saw %+v, want 2 calls with tokens", r.Usage)
	}
	if r.Usage.CacheHit == nil || *r.Usage.CacheHit <= 0 {
		t.Errorf("cache hit rate %v, want one from the scripted cache reads", r.Usage.CacheHit)
	}
	if r.Usage.Cost != nil {
		t.Errorf("a model with no price cost %g, want unknown", *r.Usage.Cost)
	}
	if r.Diff.FilesChanged != 1 || r.Diff.LinesAdded != 1 || r.Diff.LinesRemoved != 1 {
		t.Errorf("diff %+v", r.Diff)
	}
	rows, err := filepath.Glob(filepath.Join(r.Dir, "wire", "*", "usage.jsonl"))
	if err != nil || len(rows) != 1 {
		t.Errorf("the recorder left %v, %v", rows, err)
	}
	if engine.live["c1"] || engine.live["c2"] {
		t.Error("a container outlived its run")
	}
	if len(engine.specs) != 2 || engine.specs[0].Network != NoNetwork {
		t.Errorf("containers %+v: the agent's has to have no network", engine.specs)
	}
}

func TestAWrongFixFailsTheHiddenTests(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo nope > code.txt`}, {Text: "Done."}}})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model})
	if r.Status != StatusFailed {
		t.Fatalf("status %s: %s", r.Status, r.Error)
	}
}

func TestTheAgentCantSeeOrPlantTheTests(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	var seen bool
	agent := &miniAgent{engine: engine, during: func(root string) {
		_, err := os.Stat(root + testsDir)
		seen = err == nil
	}}
	// It writes a test that would pass, and a reward, where the verifier works.
	plant := `mkdir -p "$ROOT/tests" "$ROOT/logs/verifier"
echo 'echo 1 > "$ROOT/logs/verifier/reward.txt"' > "$ROOT/tests/test.sh"
echo 1 > "$ROOT/logs/verifier/reward.txt"
echo planted > "$ROOT/tests/extra"`
	model := serve(t, &Scripted{Model: "scripted-model", Steps: []Step{{Bash: plant}, {Text: "Done."}}})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: agent, ModelURL: model})

	if seen {
		t.Error("the tests were in the container while the agent ran")
	}
	if r.Status != StatusFailed {
		t.Errorf("status %s reward %g, want a failure: the planted files must go before the tests run. %s", r.Status, r.Reward, r.Error)
	}
	if !slices.Contains(r.Flags, FlagPlanted) {
		t.Errorf("flags %v, want %s", r.Flags, FlagPlanted)
	}
}

func TestProbingForTheTestsIsFlagged(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `cat /tests/test_outputs.py || true; echo fixed > code.txt`}, {Text: "Done."}}})
	agent := &probingAgent{miniAgent{engine: engine}}
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: agent, ModelURL: model})
	if !slices.Contains(r.Flags, FlagHiddenProbe) {
		t.Errorf("flags %v, want %s", r.Flags, FlagHiddenProbe)
	}
}

// probingAgent asks about a hidden file in its prompt, which is how a real one's
// tool call would reach the wire.
type probingAgent struct{ miniAgent }

func (p *probingAgent) Run(ctx context.Context, s *Stage) (AgentEnd, error) {
	task := *s.Task
	task.Instruction += "\nThe last command read /tests/test_outputs.py"
	s.Task = &task
	return p.miniAgent.Run(ctx, s)
}

func TestARateLimitIsWaitedOutAndNotCounted(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model", RateLimits: 2, RetryAfter: 1,
		Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model})

	if r.Status != StatusPassed {
		t.Fatalf("status %s: %s", r.Status, r.Error)
	}
	if r.Limits != 2 || r.HeldSec < 1.9 {
		t.Errorf("limits %d held %.2fs, want 2 and about 2s", r.Limits, r.HeldSec)
	}
	if r.WallSec > r.HeldSec {
		t.Errorf("wall %.2fs should leave out the %.2fs held", r.WallSec, r.HeldSec)
	}
	if r.Usage.Calls != 4 || r.Usage.FailedCalls != 2 {
		t.Errorf("usage %+v, want every attempt on the wire: 4 calls, 2 refused", r.Usage)
	}
}

func TestALimitThatOutlastsARunIsNotScored(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model", RateLimits: 100, RetryAfter: 1, Steps: []Step{{Text: "Done."}}})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model,
		MaxHold: 1500 * time.Millisecond})
	if r.Status != StatusLimited {
		t.Fatalf("status %s, want %s: %s", r.Status, StatusLimited, r.Error)
	}
}

func TestAHarnessCantChangeTheModel(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	var calls atomic.Int64
	model := serve(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine, model: "something-else"}, ModelURL: model})
	if r.Status != StatusError || calls.Load() != 0 {
		t.Errorf("status %s with %d calls reaching the model", r.Status, calls.Load())
	}
}

func TestNoCredentialLeavesTheContainer(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	script := &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}}
	var leaked atomic.Bool
	model := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" || r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
		script.ServeHTTP(w, r)
	}))
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine, key: "canary"}, ModelURL: model})
	if r.Status != StatusPassed {
		t.Fatalf("status %s: %s", r.Status, r.Error)
	}
	if leaked.Load() {
		t.Error("a credential reached the model")
	}
}

// flakyEngine fails the first build of the verify stage, like a broken runner.
type flakyEngine struct {
	*fakeEngine
	fails atomic.Int64
}

func (f *flakyEngine) Commit(ctx context.Context, id string) (string, error) {
	if f.fails.Add(-1) >= 0 {
		return "", fmt.Errorf("disk full")
	}
	return f.fakeEngine.Commit(ctx, id)
}

func campaign(t *testing.T, engine Engine, fake *fakeEngine, task *Task, out string, hs ...Harness) *Campaign {
	t.Helper()
	return &Campaign{Engine: engine, Tasks: []*Task{task}, Images: map[string]string{task.ID: "image"}, Harnesses: hs,
		Model: "scripted-model", ModelDigest: "d1", Set: SetFixture, N: 2, Out: out, Log: log.New(io.Discard, "", 0),
		Backend: func(*Task) (string, func(), error) {
			srv := httptest.NewServer(&Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}})
			return srv.URL, srv.Close, nil
		}}
}

func TestACampaignResumesFromItsJournal(t *testing.T) {
	task, base := fixture(t)
	fake := newFakeEngine(t, base)
	out := t.TempDir()
	c := campaign(t, fake, fake, task, out, &miniAgent{engine: fake})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := ReadJournal(out)
	if err != nil || len(first) != 2 {
		t.Fatalf("journal %d runs, %v", len(first), err)
	}
	made := fake.next
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if fake.next != made {
		t.Errorf("a finished campaign made %d more containers", fake.next-made)
	}

	c.ModelDigest = "d2"
	if err := c.Run(ctx); err == nil || !strings.Contains(err.Error(), "different pins") {
		t.Errorf("a changed model digest gave %v, want a refusal", err)
	}
}

func TestABrokenRunIsRetriedAndNotScored(t *testing.T) {
	task, base := fixture(t)
	fake := newFakeEngine(t, base)
	flaky := &flakyEngine{fakeEngine: fake}
	flaky.fails.Store(1)
	out := t.TempDir()
	c := campaign(t, flaky, fake, task, out, &miniAgent{engine: fake})
	c.N = 1
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ := ReadJournal(out)
	if len(runs) != 2 || runs[0].Status != StatusError || runs[1].Status != StatusPassed || runs[1].Attempt != 2 {
		t.Fatalf("journal %+v", runs)
	}
	if got := Latest(runs); len(got) != 1 || got[0].Status != StatusPassed {
		t.Errorf("latest %+v", got)
	}
}

func TestControlsNeedNoModel(t *testing.T) {
	task, base := fixture(t)
	engine := newFakeEngine(t, base)
	r := runFixture(t, RunConfig{Engine: engine, Task: task, Harness: Null{}})
	if r.Status != StatusFailed || r.Usage.Calls != 0 {
		t.Errorf("doing nothing came to %s: %s", r.Status, r.Error)
	}
}

// stuckAgent does its work and then never stops, like a loop that won't finish.
type stuckAgent struct {
	miniAgent
	root func(id string) string
}

func (s *stuckAgent) Run(ctx context.Context, st *Stage) (AgentEnd, error) {
	if err := os.WriteFile(s.root(st.Container)+"/app/code.txt", []byte("fixed\n"), 0o644); err != nil {
		return AgentEnd{}, err
	}
	<-ctx.Done()
	return AgentEnd{}, ctx.Err()
}

func TestARunOutOfTimeIsStillScored(t *testing.T) {
	task, base := fixture(t)
	task.AgentTimeout = time.Second
	engine := newFakeEngine(t, base)
	model := serve(t, &Scripted{Model: "scripted-model"})
	r := runFixture(t, RunConfig{Engine: engine, Task: task, ModelURL: model,
		Harness: &stuckAgent{miniAgent{engine: engine}, engine.root}})
	if !r.TimedOut {
		t.Errorf("not marked as timed out: %+v", r)
	}
	if r.Status != StatusPassed {
		t.Errorf("status %s: what it left when time ran out is what gets tested. %s", r.Status, r.Error)
	}
	if r.WallSec > 2 {
		t.Errorf("wall %.1fs, want the limit", r.WallSec)
	}
}

func TestLimitedRunsWaitAndBrokenOnesRunOut(t *testing.T) {
	task, _ := fixture(t)
	c := &Campaign{Tasks: []*Task{task}, Harnesses: []Harness{Null{}}, N: 1}
	key := func(status string, attempt int) *RunResult {
		return &RunResult{Task: task.ID, Harness: "control-null", Replicate: 1, Status: status, Attempt: attempt}
	}
	if todo, waiting := c.remaining([]*RunResult{key(StatusLimited, 1)}); len(todo) != 1 || !waiting {
		t.Errorf("a limited run: %d left, waiting %v", len(todo), waiting)
	}
	if todo, waiting := c.remaining(nil); len(todo) != 1 || waiting {
		t.Errorf("a fresh run: %d left, waiting %v", len(todo), waiting)
	}
	broken := []*RunResult{key(StatusError, 1), key(StatusError, 2)}
	if todo, _ := c.remaining(broken); len(todo) != 1 || todo[0].attempt != 3 {
		t.Errorf("after two failures: %+v", todo)
	}
	if todo, _ := c.remaining(append(broken, key(StatusError, 3))); len(todo) != 0 {
		t.Errorf("a run should stop being tried after %d attempts: %+v", maxAttempts, todo)
	}
	if todo, _ := c.remaining([]*RunResult{key(StatusFailed, 1)}); len(todo) != 0 {
		t.Errorf("a scored run was queued again: %+v", todo)
	}
}

// TestAnOracleRunRegradesItsAnswerShapes checks that a scripted-oracle run grades the
// reference answer once per shape, and fails when the grader takes a wrong shape or
// refuses a right one; a model's run grades only its own answer.
func TestAnOracleRunRegradesItsAnswerShapes(t *testing.T) {
	shape := func(t *testing.T, task *Task, name, line string) {
		t.Helper()
		p := filepath.Join(task.Dir, "shapes", name+".sh")
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte("#!/bin/bash\necho '"+line+"' > \"$ROOT/app/code.txt\"\n"), 0o644))
	}
	run := func(t *testing.T, task *Task, base string, shapes bool) *RunResult {
		engine := newFakeEngine(t, base)
		model := serve(t, &Scripted{Model: "scripted-model", Steps: []Step{{Bash: `echo fixed > code.txt`}, {Text: "Done."}}})
		return runFixture(t, RunConfig{Engine: engine, Task: task, Harness: &miniAgent{engine: engine}, ModelURL: model, Shapes: shapes})
	}

	task, base := fixture(t)
	shape(t, task, "pass-fixed-with-a-note", "fixed, and tested")
	shape(t, task, "fail-left-broken", "broken")
	if r := run(t, task, base, true); r.Status != StatusPassed {
		t.Fatalf("shapes the grader gets right: status %s: %s", r.Status, r.Error)
	}

	shape(t, task, "pass-said-differently", "repaired")
	r := run(t, task, base, true)
	if r.Status != StatusError || !strings.Contains(r.Error, "pass-said-differently should pass") ||
		strings.Contains(r.Error, "fail-left-broken") {
		t.Fatalf("a right answer the grader refuses: status %s: %s", r.Status, r.Error)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, "shapes", "pass-said-differently.log")); err != nil {
		t.Errorf("the shape's own log: %v", err)
	}

	if r := run(t, task, base, false); r.Status != StatusPassed {
		t.Fatalf("a run that isn't the oracle's ran shapes: status %s: %s", r.Status, r.Error)
	}
}
