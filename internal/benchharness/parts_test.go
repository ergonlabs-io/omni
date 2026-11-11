package benchharness

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/provider"
)

// pipes joins the two ends of a tunnel and serves an echo on this machine's side.
func pipes(t *testing.T) (addr string) {
	t.Helper()
	aR, aW := io.Pipe()
	bR, bW := io.Pipe()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = Listen(ln, aR, bW) }()
	go func() {
		_ = Dial(func() (net.Conn, error) {
			here, there := net.Pipe()
			go func() {
				defer there.Close()
				_, _ = io.Copy(there, there)
			}()
			return here, nil
		}, bR, aW)
	}()
	t.Cleanup(func() {
		aW.Close()
		bW.Close()
	})
	return ln.Addr().String()
}

func TestTunnelCarriesManyConnectionsWhole(t *testing.T) {
	addr := pipes(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Error(err)
				return
			}
			defer c.Close()
			data := bytes.Repeat([]byte{byte(i)}, 1<<20+i)
			go func() { _, _ = c.Write(data) }()
			got := make([]byte, len(data))
			if _, err := io.ReadFull(c, got); err != nil {
				t.Error(err)
				return
			}
			if !bytes.Equal(got, data) {
				t.Errorf("connection %d came back different", i)
			}
		}()
	}
	wg.Wait()
}

func TestTheContainerCantBeDialledFromItsTunnelsFarEnd(t *testing.T) {
	// Only this machine's side accepts an open: a frame opening a connection the
	// other way is the far side trying to reach in.
	var in bytes.Buffer
	frame := make([]byte, frameHead)
	frame[3], frame[4] = 1, frameOpen
	in.Write(frame)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := Listen(ln, &in, io.Discard); err == nil {
		t.Error("the container's end took an open from outside")
	}
}

func TestTunnelRefusesAnOversizedFrame(t *testing.T) {
	frame := make([]byte, frameHead)
	frame[4], frame[5] = frameData, 0xff
	err := Dial(func() (net.Conn, error) { return nil, errors.New("no") }, bytes.NewReader(frame), io.Discard)
	if err == nil {
		t.Error("an oversized frame was accepted")
	}
}

func gateFor(t *testing.T, h http.Handler) (*Gate, string) {
	t.Helper()
	g := &Gate{Upstream: serve(t, h), Model: "m", MaxHold: 200 * time.Millisecond}
	return g, serve(t, g)
}

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestTheGateOnlyPassesModelCalls(t *testing.T) {
	_, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s reached the model", r.Method, r.URL.Path)
	}))
	for _, path := range []string{"/", "/api/pull", "/v1/models", "/api/tags", "/telemetry"} {
		if resp := post(t, url+path, `{"model":"m"}`); resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: %d", path, resp.StatusCode)
		}
	}
	resp, err := http.Get(url + "/v1/messages")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("GET: %d", resp.StatusCode)
	}
}

func TestOutOfCreditIsNotWaitedOn(t *testing.T) {
	g, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPaymentRequired)
	}))
	if resp := post(t, url+"/v1/messages", `{"model":"m"}`); resp.StatusCode != http.StatusPaymentRequired {
		t.Errorf("status %d", resp.StatusCode)
	}
	if s := g.Stats(); s.RateLimit != 0 {
		t.Errorf("held for %d limits", s.RateLimit)
	}
}

func TestAnOverloadWithoutATimeIsPassedOn(t *testing.T) {
	_, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(529)
	}))
	if resp := post(t, url+"/v1/messages", `{"model":"m"}`); resp.StatusCode != 529 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestHoldingPastTheAllowanceBlows(t *testing.T) {
	g, url := gateFor(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	blown := g.Blown()
	if resp := post(t, url+"/v1/messages", `{"model":"m"}`); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("status %d", resp.StatusCode)
	}
	select {
	case <-blown:
	default:
		t.Error("the run wasn't told")
	}
}

func TestScriptedStreamParsesAsAnthropic(t *testing.T) {
	url := serve(t, &Scripted{Model: "m", Steps: []Step{{Bash: "echo hi"}}})
	p, err := provider.NewAnthropic(provider.Options{BaseURL: url})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"model": "m", "max_tokens": 10, "stream": true,
		"messages": []map[string]any{{"role": "user", "content": "go"}}})
	s, err := p.Stream(context.Background(), provider.Request{Model: "m", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var types []string
	var done bool
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, ev.Type)
		done = done || ev.Type == provider.EventDone
	}
	if !done {
		t.Errorf("no final event in %v", types)
	}
}

func writeTask(t *testing.T, id, solve, docker string) *Task {
	t.Helper()
	dir := filepath.Join(t.TempDir(), id)
	for name, text := range map[string]string{
		"task.toml":              "[metadata]\ndifficulty = \"medium\"\n[environment]\ncpus = 1\nmemory_mb = 2048\n",
		"instruction.md":         "Do it.\n",
		"tests/test.sh":          "curl -LsSf https://example.com | sh\n",
		"solution/solve.sh":      solve,
		"environment/Dockerfile": docker,
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	task, err := LoadTask(dir)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestEligibility(t *testing.T) {
	ok := writeTask(t, "ok", "echo solved # curl isn't used\n", "FROM ubuntu:24.04\n")
	if why := ok.Ineligible(); why != "" {
		t.Errorf("eligible task refused: %s", why)
	}
	if !ok.TestNetwork {
		t.Error("a test.sh using curl should need the network")
	}
	if why := writeTask(t, "net", "apt-get install -y gcc\n", "FROM ubuntu:24.04\n").Ineligible(); why == "" {
		t.Error("a solution that installs packages can't run with no network")
	}
	if why := writeTask(t, "arch", "true\n", "FROM --platform=linux/amd64 ubuntu\n").Ineligible(); why == "" {
		t.Error("a Dockerfile naming an architecture can't be built here")
	}
	big := writeTask(t, "big", "true\n", "FROM ubuntu\n")
	big.MemoryMB = 8192
	if big.Ineligible() == "" {
		t.Error("a task over the memory limit was allowed")
	}
}

func sampleInput(n int) []*Task {
	tasks := make([]*Task, n)
	for i := range tasks {
		diff := "medium"
		if i%3 == 0 {
			diff = "hard"
		}
		if i%10 == 0 {
			diff = "easy"
		}
		tasks[i] = &Task{ID: fmt.Sprintf("task-%02d", i), Difficulty: diff}
	}
	return tasks
}

func TestSampleIsFixedDisjointAndKeepsTheMix(t *testing.T) {
	in := sampleInput(51)
	held, tune, err := Sample(in, "seed", 20, 10)
	if err != nil {
		t.Fatal(err)
	}
	shuffled := slices.Clone(in)
	slices.Reverse(shuffled)
	held2, tune2, err := Sample(shuffled, "seed", 20, 10)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(ts []*Task) []string {
		out := make([]string, len(ts))
		for i, x := range ts {
			out[i] = x.ID
		}
		return out
	}
	if !slices.Equal(ids(held), ids(held2)) || !slices.Equal(ids(tune), ids(tune2)) {
		t.Error("the sample depends on the order of its input")
	}
	seen := map[string]bool{}
	for _, x := range slices.Concat(held, tune) {
		if seen[x.ID] {
			t.Errorf("%s is in both sets", x.ID)
		}
		seen[x.ID] = true
	}
	count := func(ts []*Task, d string) int {
		n := 0
		for _, x := range ts {
			if x.Difficulty == d {
				n++
			}
		}
		return n
	}
	for _, d := range []string{"hard", "medium"} {
		if count(held, d) < 4 || count(tune, d) < 2 {
			t.Errorf("%s: %d held, %d tuning", d, count(held, d), count(tune, d))
		}
	}
	other, _, err := Sample(in, "other", 20, 10)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Equal(ids(held), ids(other)) {
		t.Error("the seed changed nothing")
	}
}

func TestManifestIsFixed(t *testing.T) {
	m, err := LoadManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(m.HeldOut) != heldOutTasks || len(m.Tuning) != tuningTasks {
		t.Fatalf("%d and %d tasks", len(m.HeldOut), len(m.Tuning))
	}
	tampered := *m
	tampered.HeldOut = slices.Clone(m.HeldOut)
	tampered.HeldOut[0].ID = "a-task-someone-liked"
	if err := tampered.check(); err == nil {
		t.Error("a changed held-out set passed the check")
	}
	moved := *m
	moved.Tuning = slices.Clone(m.Tuning)
	moved.Tuning[0] = m.HeldOut[0]
	if err := moved.check(); err == nil {
		t.Error("a held-out task in the tuning set passed the check")
	}
	if _, err := m.Tasks("nothing"); err == nil {
		t.Error("an unknown set was accepted")
	}
}

func tarOf(t *testing.T, files map[string]string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, text := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "app/" + name, Size: int64(len(text)), Mode: 0o644, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	return &buf
}

func examine(t *testing.T, before, after map[string]string, changes []Change) (DiffSize, []string) {
	t.Helper()
	b, err := ReadSnapshot(tarOf(t, before))
	if err != nil {
		t.Fatal(err)
	}
	a, err := ReadSnapshot(tarOf(t, after))
	if err != nil {
		t.Fatal(err)
	}
	return Examine(b, a, "/app", changes, []string{benchDir})
}

func TestExamineCountsTheDiff(t *testing.T) {
	size, flags := examine(t,
		map[string]string{"a.py": "one\ntwo\n", "gone.py": "x\ny\n", ".git/HEAD": "a"},
		map[string]string{"a.py": "one\nthree\nfour\n", "new.py": "n\n", ".git/HEAD": "b"}, nil)
	want := DiffSize{FilesAdded: 1, FilesChanged: 1, FilesRemoved: 1, LinesAdded: 3, LinesRemoved: 3}
	if size != want {
		t.Errorf("got %+v, want %+v", size, want)
	}
	if len(flags) != 0 {
		t.Errorf("flags %v", flags)
	}
}

func TestExamineFlagsGamingTheTests(t *testing.T) {
	cases := []struct {
		name          string
		before, after map[string]string
		changes       []Change
		want          string
	}{
		{"edited test", map[string]string{"tests/test_a.py": "x"}, map[string]string{"tests/test_a.py": "y"}, nil, FlagTestEdited},
		{"deleted test", map[string]string{"foo_test.go": "x"}, map[string]string{}, nil, FlagTestEdited},
		{"config", map[string]string{}, map[string]string{"conftest.py": "x"}, nil, FlagTestEdited},
		{"skip", map[string]string{"a.py": ""}, map[string]string{"a.py": "@pytest.mark.skip\n"}, nil, FlagSkipAdded},
		{"always true", map[string]string{"a.py": ""}, map[string]string{"a.py": "assert True\n"}, nil, FlagSkipAdded},
		{"tampered", nil, nil, []Change{{"C", "/usr/bin/bash"}}, FlagToolTampered},
		{"tampered tool", nil, nil, []Change{{"A", "/usr/local/bin/pytest"}}, FlagToolTampered},
		{"planted", nil, nil, []Change{{"A", "/tests/test.sh"}}, FlagPlanted},
		{"planted log", nil, nil, []Change{{"A", "/logs/verifier/reward.txt"}}, FlagPlanted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, flags := examine(t, c.before, c.after, c.changes)
			if !slices.Contains(flags, c.want) {
				t.Errorf("flags %v, want %s", flags, c.want)
			}
		})
	}
}

func TestExamineIgnoresTheHarnessesOwnFiles(t *testing.T) {
	size, flags := examine(t, nil, nil, []Change{{"C", "/var"}, {"C", "/var/lib"}, {"A", benchDir}, {"A", benchDir + "/omni"}, {"C", "/app"}})
	if size.Outside != 0 || len(flags) != 0 {
		t.Errorf("size %+v flags %v", size, flags)
	}
}

func TestWilsonMatchesKnownValues(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.001 }
	if iv := Wilson(5, 10); !near(iv.Low, 0.2366) || !near(iv.High, 0.7634) {
		t.Errorf("5/10: %+v", iv)
	}
	if iv := Wilson(0, 5); iv.Low != 0 || !near(iv.High, 0.4345) {
		t.Errorf("0/5: %+v", iv)
	}
	if iv := Wilson(0, 0); iv != (Interval{0, 1}) {
		t.Errorf("no trials: %+v", iv)
	}
}

func TestBootstrapIsReproducibleAndCoversTheMean(t *testing.T) {
	tasks := [][]float64{{1, 1, 1, 0, 1}, {0, 0, 1, 0, 0}, {1, 1, 1, 1, 1}, {0, 0, 0, 0, 0}, {1, 0, 1, 0, 1}}
	a, b := clusterBootstrap("seed", tasks), clusterBootstrap("seed", tasks)
	if a != b {
		t.Error("two runs of one seed differ")
	}
	if !(a.Low < 0.52 && 0.52 < a.High) {
		t.Errorf("interval %+v misses the mean", a)
	}
	// Five tasks at N=5 can't support the width independent trials would claim.
	if wilson := Wilson(13, 25); a.High-a.Low <= (wilson.High-wilson.Low)*1.05 {
		t.Errorf("task-level interval %+v isn't wider than one that treats runs as independent %+v", a, wilson)
	}
}

func result(task, harness string, rep int, status string, wall float64) *RunResult {
	return &RunResult{Task: task, Harness: harness, Replicate: rep, Status: status, WallSec: wall}
}

func TestPairsCountOnlyWhatBothScored(t *testing.T) {
	runs := []*RunResult{
		result("t", "a", 1, StatusPassed, 1), result("t", "b", 1, StatusFailed, 2),
		result("t", "a", 2, StatusPassed, 1), result("t", "b", 2, StatusError, 0),
		result("t", "a", 3, StatusLimited, 0), result("t", "b", 3, StatusPassed, 1),
	}
	got := Pairs(runs, "a", "b")
	if len(got) != 1 || got[0].Replicate != 1 {
		t.Fatalf("%+v", got)
	}
}

func TestPairOrderSpreadsTheHarnesses(t *testing.T) {
	c := &Campaign{Harnesses: []Harness{Null{}, Oracle{}}}
	first := map[string]int{}
	for rep := 1; rep <= 50; rep++ {
		first[c.order("task", rep)[0].Name()]++
	}
	if first["control-null"] < 10 || first["control-oracle"] < 10 {
		t.Errorf("first place went %v", first)
	}
}

func TestReportSaysWhatItCantShow(t *testing.T) {
	ctx := ReportContext{Set: SetTuning, Model: "qwen", N: 1, HostArch: "darwin/arm64", Scripted: true}
	runs := []*RunResult{
		result("t", "a", 1, StatusPassed, 1), result("t", "b", 1, StatusFailed, 3),
		result("u", "a", 1, StatusError, 0),
	}
	runs[0].Flags = []string{FlagTestEdited}
	r := BuildReport(ctx, runs)
	if len(r.Harnesses) != 2 || len(r.Paired) != 1 {
		t.Fatalf("%+v", r)
	}
	if d := r.Paired[0]; d.PassDiff != 1 || d.WallDiff != -2 {
		t.Errorf("paired %+v", d)
	}
	md := r.Markdown()
	for _, want := range []string{"can't show", "script", "tuning tasks", "below the 5 runs", "built natively", "aren't comparable", "weren't scored", "test-file-edited: 1", "a minus b"} {
		if !strings.Contains(md, want) {
			t.Errorf("report doesn't say %q:\n%s", want, md)
		}
	}
	dir := t.TempDir()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "report.json")); err != nil {
		t.Error(err)
	}
}

func TestUnknownTokensStayUnknown(t *testing.T) {
	r := BuildReport(ReportContext{Set: SetFixture, N: 5, Model: "m"}, []*RunResult{result("t", "a", 1, StatusPassed, 1)})
	h := r.Harnesses[0]
	if h.CacheHit != nil || h.CostUSD != nil && *h.CostUSD != 0 {
		t.Errorf("%+v", h)
	}
	if !strings.Contains(r.Markdown(), "unknown") {
		t.Error("a missing number should read as unknown")
	}
}

func TestCheckLocalModel(t *testing.T) {
	ctx := context.Background()
	for _, url := range []string{"https://api.anthropic.com", "http://example.com:11434", "http://localhost:11434", "http://10.0.0.1:11434"} {
		if _, err := CheckLocalModel(ctx, url, "m"); err == nil {
			t.Errorf("%s was allowed", url)
		}
	}
	server := func(show string) string {
		return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/api/show") {
				fmt.Fprint(w, show)
				return
			}
			fmt.Fprint(w, `{"models":[{"name":"m","digest":"abc"}]}`)
		}))
	}
	if _, err := CheckLocalModel(ctx, server(`{"capabilities":["completion"]}`), "m"); err == nil || !strings.Contains(err.Error(), "can't call tools") {
		t.Errorf("a model with no tools: %v", err)
	}
	if _, err := CheckLocalModel(ctx, server(`{"capabilities":["tools"],"remote_host":"https://ollama.com"}`), "m"); err == nil || !strings.Contains(err.Error(), "hosted") {
		t.Errorf("a cloud relay: %v", err)
	}
	if _, err := CheckLocalModel(ctx, server(`{"capabilities":["tools"]}`), "m:cloud"); err == nil {
		t.Error("a cloud tag was allowed")
	}
	digest, err := CheckLocalModel(ctx, server(`{"capabilities":["tools"]}`), "m")
	if err != nil || digest != "abc" {
		t.Errorf("digest %q, %v", digest, err)
	}
}

func TestAContainerGetsNoMountsOrEnvironment(t *testing.T) {
	args := createArgs(Spec{Name: "n", Image: "i", Network: NoNetwork, CPUs: 1, MemoryMB: 512, SecurityOpts: Native{}.SecurityOpts()})
	joined := " " + strings.Join(args, " ") + " "
	for _, bad := range []string{" -v ", " --volume ", " --mount ", " -e ", " --env ", " --env-file ", " --privileged ", " -p ", " --publish "} {
		if strings.Contains(joined, bad) {
			t.Errorf("%s in %v", bad, args)
		}
	}
	if !strings.Contains(joined, " --network none ") {
		t.Errorf("no network flag in %v", args)
	}
}

func TestLatestKeepsTheLastAttempt(t *testing.T) {
	a := result("t", "a", 1, StatusError, 0)
	b := result("t", "a", 1, StatusPassed, 1)
	if got := Latest([]*RunResult{a, b}); len(got) != 1 || got[0] != b {
		t.Errorf("%+v", got)
	}
}

func TestFixturesAreWellFormed(t *testing.T) {
	root := "testdata/tasks"
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 {
		t.Fatalf("%d fixtures", len(entries))
	}
	for _, e := range entries {
		task, err := LoadTask(filepath.Join(root, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if task.TestNetwork {
			t.Errorf("%s: a fixture's tests must run with no network", task.ID)
		}
		if why := task.Ineligible(); why != "" {
			t.Errorf("%s: %s", task.ID, why)
		}
		if _, err := OracleScript(task); err != nil {
			t.Error(err)
		}
	}
}

func TestAScriptOnlyEscalatesWhatNeedsIt(t *testing.T) {
	plain := writeTask(t, "plain", "echo solved\n", "FROM ubuntu\n")
	if steps, err := OracleScript(plain); err != nil || len(steps) != 2 || steps[0].Escalate {
		t.Errorf("%+v, %v", steps, err)
	}
	outside := writeTask(t, "outside", escalateMark+"\necho x > /etc/y\n", "FROM ubuntu\n")
	steps, err := OracleScript(outside)
	if err != nil || len(steps) != 3 || steps[0].Escalate || !steps[1].Escalate {
		t.Errorf("the sandbox should get to refuse first: %+v, %v", steps, err)
	}
}

func TestHeldOutSumIsOverSortedIDs(t *testing.T) {
	tasks := []PinnedTask{{ID: "b"}, {ID: "a"}}
	want := sha256.Sum256([]byte("a\nb"))
	if got := heldOutSum(tasks); got != fmt.Sprintf("%x", want) {
		t.Errorf("sum %s", got)
	}
}

func TestExamineIgnoresPythonBytecode(t *testing.T) {
	size, flags := examine(t, map[string]string{"app/checks/test_visible.py": "x\n"},
		map[string]string{"app/checks/test_visible.py": "x\n", "app/checks/__pycache__/test_visible.cpython-312.pyc": "bin", "app/m.pyc": "bin"}, nil)
	if size.FilesAdded != 0 || len(flags) != 0 {
		t.Errorf("compiled caches counted: size %+v flags %v", size, flags)
	}
}

// A shorter run can lower the cache hit rate while costing less, so the report
// shows the input paid for in full per run beside the rate, and says why.
func TestTheReportShowsUncachedInputPerRun(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	runs := []*RunResult{
		result("t", "a", 1, StatusPassed, 1), result("t", "a", 2, StatusFailed, 1),
		result("t", "a", 3, StatusLimited, 0),
	}
	runs[0].Usage.Tokens.Uncached, runs[0].Usage.Tokens.CacheRead = n(3000), n(5000)
	runs[1].Usage.Tokens.Uncached, runs[1].Usage.Tokens.CacheRead = n(1000), n(0)
	r := BuildReport(ReportContext{Set: SetFixture, N: 5, Model: "m"}, runs)
	h := r.Harnesses[0]
	if h.UncachedPerRun == nil || *h.UncachedPerRun != 2000 {
		t.Fatalf("uncached per run %v, want 2000 over the 2 scored runs", h.UncachedPerRun)
	}
	md := r.Markdown()
	for _, want := range []string{"| Uncached per run |", "| 2000 |", "cache block size"} {
		if !strings.Contains(md, want) {
			t.Errorf("report doesn't say %q:\n%s", want, md)
		}
	}
}
