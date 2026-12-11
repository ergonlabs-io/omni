package scriptrun

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/procmem"
	"github.com/ergonlabs-io/omni/internal/tools"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeEnv); mode != "" {
		fakeRunner(mode)
		os.Exit(0)
	}
	if len(os.Args) == 3 && os.Args[1] == "--hold-memory" {
		var job map[string]any
		if err := json.NewDecoder(os.Stdin).Decode(&job); err != nil {
			os.Exit(2)
		}
		keep := make([]byte, 64<<20)
		for i := range keep {
			keep[i] = byte(i)
		}
		if err := os.WriteFile(os.Args[2], []byte("ready"), 0600); err != nil {
			os.Exit(3)
		}
		// Keep the allocation alive without answering, so the monitor must stop us.
		// sleep: the helper holds its memory until the monitor kills it
		time.Sleep(time.Hour)
		runtime.KeepAlive(keep)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func memoryHolder(t *testing.T) (*Runner, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	return &Runner{MaxRSS: 32 << 20, Command: func(string) (tools.Command, func(), error) {
		return tools.Command{Argv: []string{exe, "--hold-memory", ready}}, func() {}, nil
	}}, ready
}

func TestRunnerStopsAtPhysicalFootprint(t *testing.T) {
	// The stub alone cannot catch accidentally selecting the RSS-only default.
	if reflect.ValueOf(memoryOf).Pointer() != reflect.ValueOf(procmem.GroupMemory).Pointer() {
		t.Fatal("the runner's default memory reader must include physical footprints")
	}
	saved := memoryOf
	t.Cleanup(func() { memoryOf = saved })
	r, ready := memoryHolder(t)
	const rss, footprint = 8 << 20, 64 << 20
	var pgid, overCapReads int
	memoryOf = func(group int) (int64, error) {
		pgid = group
		if _, err := os.Stat(ready); err != nil {
			return rss, nil
		}
		overCapReads++
		return max(rss, footprint), nil
	}
	out, err := r.Run(context.Background(), Job{Code: "hold memory", Limit: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed() || !strings.Contains(out.Text(""), "needed more than 32 MiB of memory") {
		t.Fatalf("runner was not stopped for memory: %s", out.Text(""))
	}
	if overCapReads != 1 {
		t.Fatalf("read the held footprint %d times, want 1", overCapReads)
	}
	if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("runner still exists after memory stop: %v", err)
	}
}

func TestRunnerStopsAfterConsecutiveMemoryReadFailures(t *testing.T) {
	for _, recoverOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("recover=%t", recoverOnce), func(t *testing.T) {
			r, _ := memoryHolder(t)
			calls, pgid := 0, 0
			readErr := errors.New("ps unavailable")
			r.Memory = func(group int) (int64, error) {
				pgid = group
				calls++
				if recoverOnce && calls == 3 {
					return 0, nil
				}
				return 0, readErr
			}
			_, err := r.Run(context.Background(), Job{Code: "hold memory", Limit: 5 * time.Second})
			if !errors.Is(err, readErr) || !strings.Contains(err.Error(), "memory could not be measured after 3 consecutive attempts") {
				t.Fatalf("expected a memory measurement error, got %v", err)
			}
			want := procmem.MaxReadFailures
			if recoverOnce {
				want += 3
			}
			if calls != want {
				t.Fatalf("read %d times, want %d", calls, want)
			}
			if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("runner still exists after failed reads: %v", err)
			}
		})
	}
}

// The runner's side of the protocol, played by this test binary, so the limits Run
// keeps are tested here without Node. SCRIPTRUN_FAKE_RUNNER says what it does.
const fakeEnv = "SCRIPTRUN_FAKE_RUNNER"

func fakeRunner(mode string) {
	in := bufio.NewReader(os.Stdin)
	if _, err := in.ReadString('\n'); err != nil { // the job
		os.Exit(3)
	}
	out := bufio.NewWriter(os.Stdout)
	send := func(v any) {
		b, _ := json.Marshal(v)
		out.Write(append(b, '\n'))
		out.Flush()
	}
	switch mode {
	case "steps":
		// Asks for more steps than a script may take, one at a time, and counts the
		// answers that were errors.
		refused := 0
		for i := 1; i <= MaxSteps+5; i++ {
			send(map[string]any{"t": "call", "id": i, "obj": "o", "op": "go", "args": "{}"})
			line, err := in.ReadString('\n')
			if err != nil {
				os.Exit(3)
			}
			var reply map[string]any
			_ = json.Unmarshal([]byte(line), &reply)
			if reply["error"] != nil {
				refused++
			}
		}
		value := strconv.Itoa(refused)
		send(map[string]any{"t": "done", "value": value})
	case "long":
		send(map[string]any{"t": "log", "text": "before"})
		send(map[string]any{"t": "log", "text": strings.Repeat("x", maxLine+1)})
		time.Sleep(time.Minute) // sleep: stopped by Run, not by ending
	}
}

// fake is a Runner whose runner is this test binary in mode, with no sandbox.
func fake(t *testing.T, mode string, env ...string) *Runner {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &Runner{Command: func(string) (tools.Command, func(), error) {
		return tools.Command{Argv: []string{exe, "-test.run=^$"}, Env: append([]string{fakeEnv + "=" + mode}, env...)}, func() {}, nil
	}}
}

func job(do func(Step) Reply) Job {
	return Job{Code: "x()", Limit: 20 * time.Second, Do: func(_ context.Context, s Step, _ Hold) Reply { return do(s) }}
}

func TestAScriptTakesAtMostMaxSteps(t *testing.T) {
	done := 0
	out, err := fake(t, "steps").Run(t.Context(), job(func(s Step) Reply {
		done++
		if s.N != done {
			t.Errorf("step %d numbered %d", done, s.N)
		}
		return Reply{Text: "ok"}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if done != MaxSteps {
		t.Errorf("took %d steps, want %d", done, MaxSteps)
	}
	if out.Failed() || out.value == nil || *out.value != "5" {
		t.Errorf("the runner should have been refused 5 steps: %+v", out)
	}
	if !strings.Contains(out.Text("x"), "5") {
		t.Errorf("%q", out.Text("x"))
	}
}

// A line over 1 MiB is said to be that, and not taken for the runner running out
// of memory.
func TestALineOverTheLimitIsSaidPlainly(t *testing.T) {
	start := time.Now()
	out, err := fake(t, "long").Run(t.Context(), job(func(Step) Reply { return Reply{} }))
	if err != nil {
		t.Fatal(err)
	}
	if !out.Failed() || !strings.Contains(out.err, "more than 1 MiB at once") || strings.Contains(out.err, "memory") {
		t.Errorf("error %q", out.err)
	}
	if !strings.Contains(out.Text("x"), "before") {
		t.Errorf("what came before the line was lost: %q", out.Text("x"))
	}
	if time.Since(start) > 15*time.Second {
		t.Error("the runner wasn't stopped")
	}
}

// Reserve holds the cap for as long as the runner runs, and a refusal to reserve
// is the model's to hear.
func TestTheMemoryIsReservedAndGivenBack(t *testing.T) {
	r := fake(t, "steps")
	var held, given int64
	r.Reserve = func(_ context.Context, n int64) (func(), error) {
		held = n
		return func() { given = n }, nil
	}
	if _, err := r.Run(t.Context(), job(func(Step) Reply { return Reply{Text: "ok"} })); err != nil {
		t.Fatal(err)
	}
	if held != DefaultMaxRSS || given != DefaultMaxRSS {
		t.Errorf("held %d, gave back %d", held, given)
	}
	r.Reserve = func(context.Context, int64) (func(), error) { return nil, fmt.Errorf("the budget is spent") }
	_, err := r.Run(t.Context(), job(func(Step) Reply { return Reply{} }))
	var refused *Refused
	if !errorsAs(err, &refused) || !strings.Contains(refused.Reason, "the budget is spent") {
		t.Errorf("%v", err)
	}
}

func TestScriptsThatCantRunAreRefused(t *testing.T) {
	r := fake(t, "steps")
	for code, want := range map[string]string{
		"   ":                          "no code",
		strings.Repeat("x", MaxCode+1): "at most",
	} {
		_, err := r.Run(t.Context(), Job{Code: code})
		var refused *Refused
		if !errorsAs(err, &refused) || !strings.Contains(refused.Reason, want) {
			t.Errorf("%.20q: %v", code, err)
		}
	}
}

func errorsAs(err error, target **Refused) bool {
	r, ok := err.(*Refused)
	if ok {
		*target = r
	}
	return ok
}

// The runner is written down while it runs, so that a daemon that starts after this
// one died finds it, and the record goes once the runner has.
func TestTheRunnerIsWrittenDownWhileItRuns(t *testing.T) {
	r := fake(t, "steps")
	r.Helpers = tools.NewHelpers(filepath.Join(t.TempDir(), "helpers"))
	var during []int
	if _, err := r.Run(t.Context(), job(func(Step) Reply {
		refs, err := r.Helpers.Recorded()
		if err != nil {
			t.Error(err)
		}
		for _, ref := range refs {
			if syscall.Kill(ref.PGID, 0) == nil {
				during = append(during, ref.PGID)
			}
		}
		return Reply{Text: "ok"}
	})); err != nil {
		t.Fatal(err)
	}
	if len(during) == 0 {
		t.Fatal("the running runner wasn't written down")
	}
	if refs, err := r.Helpers.Recorded(); err != nil || len(refs) != 0 {
		t.Fatalf("after the run: %v, %v", refs, err)
	}
}
