//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/eval"
	"github.com/ergonlabs-io/omni/internal/loop"
	"github.com/ergonlabs-io/omni/internal/replaybackend"
)

// The strings internal/eval reads a log by have to be the loop's, and eval sits below it.
func TestEvalNoticeCodesAreTheLoops(t *testing.T) {
	t.Parallel()
	for ours, theirs := range map[string]string{
		eval.NoticeTurnStarted: loop.NoticeTurnStarted, eval.NoticeTurnCompleted: loop.NoticeTurnCompleted,
		eval.NoticeTurnInterrupted: loop.NoticeTurnInterrupted, eval.NoticeTurnFailed: loop.NoticeTurnFailed,
		eval.NoticeTreeLimit: loop.NoticeTreeLimit, eval.NoticeBudget: loop.NoticeBudget,
		eval.NoticeCannotRun: loop.NoticeCannotRun, eval.NoticeSandbox: loop.NoticeSandbox,
		eval.NoticeGatewayGone: loop.NoticeGatewayGone, eval.NoticeCancelled: loop.NoticeCancelled,
	} {
		if ours != theirs {
			t.Errorf("eval says %q, the loop says %q", ours, theirs)
		}
	}
}

var toolResults = regexp.MustCompile(`"type":\s*"tool_result"`)

// evalStream is a model response that says something or calls a bash command, with
// the output tokens it is charged for. The model it names is the one asked for, so
// the ledger can price the call.
func evalStream(model string, out int, text, command string) replaybackend.Exchange {
	var b strings.Builder
	b.WriteString(sse("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"m","model":%q,"usage":{"input_tokens":50,"output_tokens":1}}}`, model)))
	stop := "end_turn"
	if command != "" {
		input, _ := json.Marshal(map[string]string{"command": command})
		b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}}`))
		b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%q}}`, input)))
		stop = "tool_use"
	} else {
		b.WriteString(sse("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
		b.WriteString(sse("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text)))
	}
	b.WriteString(sse("content_block_stop", `{"type":"content_block_stop","index":0}`))
	b.WriteString(sse("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":%d}}`, stop, out)))
	b.WriteString(sse("message_stop", `{"type":"message_stop"}`))
	return replaybackend.Exchange{Header: http.Header{"Content-Type": {"text/event-stream"}}, Response: []byte(b.String())}
}

// evalWorld is a recorded session two turns long and a fake model that behaves
// differently per model: the default model runs the tests and fails them, and
// claude-haiku-5-5 fixes the file first and passes.
type evalWorld struct {
	home, dir, session string
	mu                 sync.Mutex
	models             map[string]int // requests by model
	calls              atomic.Int32
}

const (
	seedPrompt = "SEED write the first version"
	taskPrompt = "TASK make the tests pass"
	testsFile  = "test:\\n\\t@test \"$$(cat state.txt)\" = fixed\\n"
)

func newEvalWorld(t *testing.T, budget string) *evalWorld {
	t.Helper()
	noKeys(t)
	w := &evalWorld{home: serveHome(t), dir: workDir(t), models: map[string]int{}}
	backend := replaybackend.Respond(func(body []byte) replaybackend.Exchange {
		var req struct {
			Model string `json:"model"`
		}
		json.Unmarshal(body, &req)
		w.mu.Lock()
		w.models[req.Model]++
		w.mu.Unlock()
		results := len(toolResults.FindAll(body, -1))
		out := 9 + int(w.calls.Add(1))%4 // the runs differ a little, as real ones do
		if !bytes.Contains(body, []byte(taskPrompt)) {
			if results == 0 {
				return evalStream(req.Model, out, "", "printf 'v1' > state.txt; printf '"+testsFile+"' > Makefile")
			}
			return evalStream(req.Model, out, "seeded", "")
		}
		turn := results - 1 // tool results of the task turn
		switch {
		case req.Model == "claude-haiku-5-5" && turn == 0:
			return evalStream(req.Model, out, "", "printf fixed > state.txt")
		case req.Model == "claude-haiku-5-5" && turn == 1:
			return evalStream(req.Model, out, "", "make test")
		case req.Model == "claude-haiku-5-5":
			return evalStream(req.Model, out, "done: the tests pass", "")
		case turn == 0:
			return evalStream(req.Model, out, "", "make test")
		}
		return evalStream(req.Model, out, "the tests still fail", "")
	})
	srv := httptest.NewServer(backend)
	t.Cleanup(srv.Close)
	conf := fmt.Sprintf("[native]\nmodel = \"claude-sonnet-5-5\"\nbackend = \"fake\"\n\n[backends.fake]\nbase_url = %q\napi_style = \"anthropic\"\n%s", srv.URL, budget)
	writeConf(t, w.home, conf)
	startServe(t, w.home)

	rows, stderr, code := chatThrough(t, w.dir, w.home, seedPrompt+"\n", "--new")
	if code != exitOK {
		t.Fatalf("seed turn: exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	if _, err := fmt.Sscanf(stderr, "session %s", &w.session); err != nil {
		t.Fatalf("stderr %q: %v", stderr, err)
	}
	w.session = strings.TrimSuffix(w.session, ",")
	rows, stderr, code = chatThrough(t, w.dir, w.home, taskPrompt+"\n", w.session, "--tail")
	if code != exitOK {
		t.Fatalf("task turn: exit %d, stderr %s, rows:\n%s", code, stderr, rows)
	}
	return w
}

func (w *evalWorld) requests() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.models {
		n += c
	}
	return n
}

// evalLimit only bounds a hang. An experiment is ten native sessions run one after
// another, each starting a process, a scratch folder and a few turns: about two minutes
// by itself under race, which a machine with a load average of 200 stretches past the
// four minutes this once had. Nothing in it waits on the clock, so the time is not a
// property; the daemon, which has its own limits, is what ends a run that is stuck.
const evalLimit = 15 * time.Minute

// eval runs omni eval with a time long enough for real turns, and a temp directory
// of its own to find scratch folders left behind in.
func (w *evalWorld) eval(t *testing.T, tmp string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), evalLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"eval"}, args...)...)
	cmd.Env = append(os.Environ(), leashEnv(t), config.HomeEnvVar+"="+w.home, "TMPDIR="+tmp)
	cmd.WaitDelay = 2 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return out.String(), errb.String(), exitCode(t, err)
}

const budgetConf = "\n[budget]\nsession_max_tokens = 5000000\n"

// The whole thing, against a fake model: the checkpoint after turn 1 is restored into
// a scratch folder per run, each arm's runs are paired with the baseline's, the
// original folder is never touched, and the report says what five runs can show.
func TestEvalForkEndToEnd(t *testing.T) {
	w := newEvalWorld(t, budgetConf)
	before := w.requests()
	tmp := workDir(t)

	stdout, stderr, code := w.eval(t, tmp, "fork", w.session, "--at", "1", "--variant", "model=claude-haiku-5-5", "--baseline", "--runs", "5", "--yes", "--json")
	if code != exitOK {
		t.Fatalf("exit %d\nstderr: %s\nstdout: %s", code, stderr, stdout)
	}
	if !strings.Contains(stderr, "up to") || !strings.Contains(stderr, "model calls") || !strings.Contains(stderr, "10 native sessions") {
		t.Errorf("it didn't say what it would start: %s", stderr)
	}
	var rep eval.Report
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatalf("%v:\n%s", err, stdout)
	}
	if rep.SchemaVersion != 1 || rep.RunsPerArm != 5 || len(rep.Arms) != 2 || len(rep.Comparisons) != 1 {
		t.Fatalf("%+v", rep)
	}
	if rep.Source.Turn != 1 || rep.Source.Prompt != taskPrompt {
		t.Errorf("source %+v", rep.Source)
	}
	base, haiku := rep.Arms[0], rep.Arms[1]
	if base.Name != "baseline" || base.Observed != 5 || haiku.Observed != 5 {
		t.Fatalf("arms %+v\n%+v", base, haiku)
	}
	// The baseline runs the tests and they fail; the variant fixes the file and they pass.
	if base.Success.K != 0 || haiku.Success.K != 5 || base.Endings[eval.Finished] != 5 {
		t.Errorf("success: baseline %+v, variant %+v", base.Success, haiku.Success)
	}
	for i, c := range base.Checks {
		if c.Check == "tests" && c.Fail != 5 {
			t.Errorf("baseline check %d: %+v", i, c)
		}
	}
	// Both models are priced, so cost is known; calls are the runs' own: 2 against 3.
	if base.CostUSD == nil || haiku.CostUSD == nil || base.ModelCalls != 2 || haiku.ModelCalls != 3 {
		t.Errorf("cost %v %v, calls %v %v", base.CostUSD, haiku.CostUSD, base.ModelCalls, haiku.ModelCalls)
	}
	cmp := rep.Comparisons[0]
	if cmp.Pairs != 5 || cmp.Success.BetterOnly != 5 || cmp.Success.WorseOnly != 0 || cmp.ModelCalls.Mean != 1 {
		t.Errorf("comparison %+v", cmp)
	}
	if lo, hi := eval.Wilson(5, 5); haiku.Success.Lo != lo || haiku.Success.Hi != hi {
		t.Errorf("interval %+v", haiku.Success)
	}
	if len(rep.Limits) < 4 || !strings.Contains(strings.Join(rep.Limits, " "), "5 runs") {
		t.Errorf("limits %v", rep.Limits)
	}

	// The original folder is as the session left it, and no scratch folder is left.
	if b, _ := os.ReadFile(filepath.Join(w.dir, "state.txt")); string(b) != "v1" {
		t.Errorf("the original project's state.txt is %q", b)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("scratch folders left behind: %v", left)
	}
	// 10 runs of 2 or 3 calls each, and the variant's calls went to its model.
	w.mu.Lock()
	haikuCalls := w.models["claude-haiku-5-5"]
	w.mu.Unlock()
	if got := w.requests() - before; got != 25 || haikuCalls != 15 {
		t.Errorf("%d requests, %d to the variant's model", got, haikuCalls)
	}
	// Every run is recorded as a session of its own.
	listed, _, err := omni(t, []string{config.HomeEnvVar + "=" + w.home}, "session", "--json")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range append(append([]string{}, base.Sessions...), haiku.Sessions...) {
		if !strings.Contains(listed, id) {
			t.Errorf("run %s isn't a session", id)
		}
	}
}

func TestEvalForkRefusals(t *testing.T) {
	// No per-session cap: nothing starts, and the daemon isn't even asked.
	bare := newEvalWorld(t, "")
	before := bare.requests()
	tmp := workDir(t)
	_, stderr, code := bare.eval(t, tmp, "fork", bare.session, "--at", "1", "--baseline", "--yes")
	if code != exitConfig || !strings.Contains(stderr, "no per-session budget") || !strings.Contains(stderr, "session_max_tokens") {
		t.Errorf("no budget: exit %d, %s", code, stderr)
	}
	if bare.requests() != before {
		t.Error("a model was called")
	}

	w := newEvalWorld(t, budgetConf)
	before = w.requests()
	// With a budget but no --yes and no terminal, it says what it would do and stops.
	_, stderr, code = w.eval(t, tmp, "fork", w.session, "--at", "1", "--baseline")
	if code != exitUsage || !strings.Contains(stderr, "--yes") || !strings.Contains(stderr, "model calls") {
		t.Errorf("no --yes: exit %d, %s", code, stderr)
	}
	if w.requests() != before {
		t.Error("a model was called")
	}
	for name, c := range map[string]struct{ args, want string }{
		"few runs":    {"fork SES --at 1 --baseline --runs 4 --yes", "--runs 4"},
		"no at":       {"fork SES --baseline --yes", "--at"},
		"no variant":  {"fork SES --at 1 --yes", "nothing to run"},
		"bad variant": {"fork SES --at 1 --variant temperature=1 --yes", "only model and prompt"},
		"bad check":   {"fork SES --at 1 --baseline --check nope --yes", "no check nope"},
		"past end":    {"fork SES --at 9 --baseline --yes", "this session has 2 turns"},
		"last turn":   {"fork SES --at 2 --baseline --yes", "no input after turn 2"},
		"two":         {"fork SES x --at 1 --baseline", "takes one session"},
		"unknown":     {"fork SES --at 1 --baseline --nope", "unknown eval fork argument"},
		"bad verb":    {"merge SES", "unknown eval command"},
	} {
		_, stderr, code := w.eval(t, tmp, strings.Fields(strings.ReplaceAll(c.args, "SES", w.session))...)
		if code == exitOK || !strings.Contains(stderr, c.want) {
			t.Errorf("%s: exit %d, stderr %s", name, code, stderr)
		}
	}
	if w.requests() != before {
		t.Error("a refused experiment called a model")
	}
}

func TestEvalForkOfAPromptReplacesTheRecordedOne(t *testing.T) {
	w := newEvalWorld(t, budgetConf)
	// After the last turn there's no next input, so --prompt is the way: and a prompt
	// variant changes only its own arm.
	tmp := workDir(t)
	stdout, stderr, code := w.eval(t, tmp, "fork", w.session, "--at", "2", "--prompt", taskPrompt+" again", "--variant", "prompt="+taskPrompt+" quickly", "--baseline", "--runs", "5", "--yes", "--json")
	if code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, stderr, stdout)
	}
	var rep eval.Report
	if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Source.Turn != 2 || rep.Arms[0].Observed != 5 || rep.Arms[1].Observed != 5 {
		t.Errorf("%+v", rep.Arms)
	}
}
