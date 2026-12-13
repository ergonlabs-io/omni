package benchharness

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/proxy"
	"github.com/ergonlabs-io/omni/internal/record"
)

// How a run came out. Only StatusPassed and StatusFailed say anything about the
// harness: the others are ours, and that run is tried again rather than scored.
const (
	StatusPassed  = "passed"
	StatusFailed  = "failed"
	StatusLimited = "limited" // a rate limit outlasted what one run may wait
	// StatusCallCap is a run stopped by the campaign's call cap. It is not a failure, is
	// never scored, and is redone if the campaign is resumed with room for it.
	StatusCallCap = "call-capped"
	StatusError   = "error" // the runner or the verifier broke
)

// cleanupWait bounds removing what a run left, which has to work after a cancel.
const cleanupWait = 2 * time.Minute

// Usage is a run's model calls, added up from the ledger's rows.
type Usage struct {
	Calls       int `json:"calls"`
	FailedCalls int `json:"failed_calls"`
	// FlaggedCalls are rows whose numbers can't be taken at face value.
	FlaggedCalls int           `json:"flagged_calls"`
	Tokens       ledger.Tokens `json:"tokens"`
	// Cost is nil if any call had no price, which a local model never has.
	Cost     *float64 `json:"cost_usd,omitempty"`
	Unpriced int      `json:"unpriced_calls"`
	CacheHit *float64 `json:"cache_hit_rate,omitempty"`
}

// RunResult is one run of one task through one harness.
type RunResult struct {
	Task      string `json:"task"`
	Harness   string `json:"harness"`
	Version   string `json:"harness_version"`
	Replicate int    `json:"replicate"`
	Model     string `json:"model"`
	Image     string `json:"image"`
	Attempt   int    `json:"attempt"`

	Status   string  `json:"status"`
	Reward   float64 `json:"reward"`
	Error    string  `json:"error,omitempty"`
	TimedOut bool    `json:"timed_out,omitempty"`
	AgentEnd string  `json:"agent_end,omitempty"`
	// AgentDetail is the harness's own report of the run (AgentEnd.Detail).
	AgentDetail json.RawMessage `json:"agent_detail,omitempty"`

	// WallSec is the agent's time, without what the gate spent waiting out limits.
	WallSec   float64 `json:"wall_sec"`
	HeldSec   float64 `json:"held_sec"`
	VerifySec float64 `json:"verify_sec"`
	Limits    int     `json:"rate_limits"`
	// QuotaReset is when the provider's daily quota comes back, if it stopped this run.
	QuotaReset string `json:"quota_reset,omitempty"`

	Usage   Usage    `json:"usage"`
	Diff    DiffSize `json:"diff"`
	Flags   []string `json:"flags,omitempty"`
	Refused []string `json:"gate_refused,omitempty"`
	Dir     string   `json:"dir"`
	// Why is the last line the verifier printed, for a run that failed.
	Why     string   `json:"why,omitempty"`
	Signals *Signals `json:"signals,omitempty"`
	// Clean, OverPar and Strays are for a task that sets a par. See clean.go.
	Clean   *bool    `json:"clean,omitempty"`
	OverPar int      `json:"over_par,omitempty"`
	Strays  []string `json:"strays,omitempty"`
	// Extra is what a harness's verifier wrote beside its reward, if it did.
	Extra json.RawMessage `json:"extra,omitempty"`
	// Gate is what a taint-gate task's run showed of the gate. Reported, never scored.
	GateFacts *GateFacts `json:"gate,omitempty"`
}

// RunConfig is everything one run needs.
type RunConfig struct {
	Engine   Engine
	Task     *Task
	Harness  Harness
	Binaries *Binaries
	Image    string
	Model    string
	ModelURL string // where the model is on this machine
	// ModelKey is the credential of a hosted model, added to upstream requests by
	// the proxy on this machine. It is never given to a container.
	ModelKey Secret
	// Upstream pins a hosted router to one provider, "" to leave it to the router.
	Upstream  string
	Replicate int
	Attempt   int
	Dir       string // this run's directory; it's created
	MaxHold   time.Duration
	// MaxCalls holds the run to this many model calls. Zero is no limit.
	MaxCalls int
	// Budget is the campaign's shared call cap. Nil is none.
	Budget *CallBudget
	// Version is omni's own, for the recording.
	Version string
	// Shapes re-grades a passing run once for each of the task's answer shapes (see
	// [Task.Shapes]). Only a scripted-oracle run sets it: its end state is the
	// reference answer the shapes are written against.
	Shapes bool
}

// Run takes one task from a fresh container to a verdict. Whatever goes wrong,
// the container and its image are removed before it returns.
func Run(ctx context.Context, c RunConfig) *RunResult {
	r := &RunResult{Task: c.Task.ID, Harness: c.Harness.Name(), Version: c.Harness.Version(), Replicate: c.Replicate,
		Model: c.Model, Image: c.Image, Attempt: c.Attempt, Dir: c.Dir}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		r.Status, r.Error = StatusError, err.Error()
		return r
	}
	if err := run(ctx, c, r); err != nil && r.Status != StatusLimited && r.Status != StatusCallCap && r.Status != StatusQuota {
		r.Status, r.Error = StatusError, err.Error()
	}
	r.Error = c.ModelKey.Scrub(r.Error)
	for i := range r.Refused {
		r.Refused[i] = c.ModelKey.Scrub(r.Refused[i])
	}
	return r
}

// cleanups runs what a run has to undo, with a context of its own.
type cleanups []func(context.Context)

func (l cleanups) run() {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupWait)
	defer cancel()
	for _, f := range slices.Backward(l) {
		f(ctx)
	}
}

func run(ctx context.Context, c RunConfig, r *RunResult) error {
	var undo cleanups
	defer func() { undo.run() }()

	info, err := c.Engine.Inspect(ctx, c.Image)
	if err != nil {
		return err
	}
	workDir := info.WorkDir
	if workDir == "" {
		workDir = "/"
	}

	// The meter: gate, then omni's proxy, then the model. It runs for model harnesses
	// only, and a control has nothing to measure.
	var gate *Gate
	var gateAddr string
	var usagePath string
	if c.Harness.UsesModel() {
		rec, err := record.New(filepath.Join(c.Dir, "wire"), c.Harness.Name(), c.Version)
		if err != nil {
			return err
		}
		usagePath = filepath.Join(rec.Dir(), ledger.RowsFile)
		upstream, err := url.Parse(c.ModelURL)
		if err != nil {
			return err
		}
		pcfg := proxy.Config{Upstream: upstream, Recorder: rec}
		if c.ModelKey != "" {
			// The proxy's upstream is a hop of ours on loopback that adds the key as the
			// request leaves for the model. The recorder is in front of it, so the record
			// holds the request as the harness sent it, with no key.
			hopLn, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return err
			}
			hop := &http.Server{Handler: newKeyedForward(upstream, c.ModelKey, c.Upstream, nil), ReadHeaderTimeout: 30 * time.Second}
			go func() { _ = hop.Serve(hopLn) }()
			undo = append(undo, func(context.Context) { _ = hop.Close() })
			pcfg.Upstream = &url.URL{Scheme: "http", Host: hopLn.Addr().String()}
		}
		px, err := proxy.New(pcfg)
		if err != nil {
			return err
		}
		if err := px.Start(); err != nil {
			return err
		}
		undo = append(undo, func(ctx context.Context) {
			_ = px.Shutdown(ctx)
			_ = rec.Close()
		})
		gate = &Gate{Upstream: px.URL(), Model: c.Model, Instruction: c.Task.Instruction, MaxHold: c.MaxHold, MaxCalls: c.MaxCalls, Budget: c.Budget,
			Client: &http.Client{Transport: &http.Transport{DisableCompression: true}}}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: gate, ReadHeaderTimeout: 30 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		undo = append(undo, func(ctx context.Context) { _ = srv.Close() })
		gateAddr = ln.Addr().String()
	}

	id, err := c.Engine.Create(ctx, Spec{
		Name:         containerName(c, "agent"),
		Image:        c.Image,
		Network:      NoNetwork,
		CPUs:         c.Task.CPUs,
		MemoryMB:     c.Task.MemoryMB,
		SecurityOpts: c.Harness.SecurityOpts(),
	})
	if err != nil {
		return err
	}
	undo = append(undo, func(ctx context.Context) { _ = c.Engine.Remove(ctx, id) })

	before, err := snapshot(ctx, c.Engine, id, workDir)
	if err != nil {
		return fmt.Errorf("snapshot before: %w", err)
	}
	if err := c.Engine.Start(ctx, id); err != nil {
		return err
	}
	stage := &Stage{Engine: c.Engine, Container: id, Model: c.Model, ModelURL: "http://" + relayAddr,
		WorkDir: workDir, Scratch: c.Dir, Log: &bytes.Buffer{}, Task: c.Task}
	defer func() { _ = os.WriteFile(filepath.Join(c.Dir, "agent.log"), stage.Log.Bytes(), 0o644) }()

	if err := installPayload(ctx, c, stage, info.Arch); err != nil {
		return err
	}
	if gate != nil {
		stopTunnel, err := openTunnel(ctx, c.Engine, id, gateAddr)
		if err != nil {
			return err
		}
		undo = append(undo, func(context.Context) { stopTunnel() })
		if len(c.Task.Live) > 0 {
			// A live-site task's browser reaches its hosts, and nothing else, through a
			// second tunnel to an egress gate here.
			stopEgress, err := startEgress(ctx, c, id)
			if err != nil {
				return err
			}
			undo = append(undo, func(context.Context) { stopEgress() })
		}
	}
	if c.Task.Setup != "" {
		// As root, whatever user the image or the harness runs as: it sets up what the
		// agent is to find, and is none of the agent's doing.
		var out strings.Builder
		exit, err := c.Engine.Exec(ctx, id, ExecSpec{Argv: []string{"sh", "-c", c.Task.Setup}, Dir: workDir, User: "root", Stdout: &out, Stderr: &out})
		if err != nil || exit != 0 {
			return fmt.Errorf("the task's setup command: exit %d: %s %v", exit, tail(out.String(), 300), err)
		}
	}
	if err := c.Harness.Start(ctx, stage); err != nil {
		return fmt.Errorf("starting %s: %w", c.Harness.Name(), err)
	}

	end, active, timedOut, err := runAgent(ctx, c, stage, gate)
	r.WallSec = active.Seconds()
	r.TimedOut = timedOut
	r.AgentEnd = end.Code
	r.AgentDetail = end.Detail
	if gate != nil {
		s := gate.Stats()
		r.HeldSec, r.Limits, r.Refused = s.Held.Seconds(), s.RateLimit, s.Refused
		if s.QuotaHit {
			r.Status = StatusQuota
			if !s.QuotaReset.IsZero() {
				r.QuotaReset = s.QuotaReset.UTC().Format(time.RFC3339)
			}
			return errors.New(QuotaReason + ": " + QuotaMessage(s.QuotaReset))
		}
		if s.HoldBlown {
			r.Status = StatusLimited
			return errors.New("a rate limit lasted past what one run may wait")
		}
		if s.CallCapped {
			r.Status = StatusCallCap
			if u, uerr := waitUsage(usagePath); uerr == nil {
				r.Usage = u
			}
			return errors.New("the campaign's call cap was reached, so this run was stopped")
		}
	}
	if err != nil {
		return fmt.Errorf("running %s: %w", c.Harness.Name(), err)
	}

	// Everything the agent started dies here, before anything about the tests exists.
	if err := c.Engine.Stop(ctx, id); err != nil {
		return err
	}
	keepTraces(ctx, c, id)
	after, err := snapshot(ctx, c.Engine, id, workDir)
	if err != nil {
		return fmt.Errorf("snapshot after: %w", err)
	}
	changes, err := c.Engine.Diff(ctx, id)
	if err != nil {
		return err
	}
	r.Diff, r.Flags = Examine(before, after, workDir, changes, c.Harness.Residue())
	if c.Task.Par > 0 {
		r.Strays = strays(before, after, c.Task.Writes)
	}
	if gate != nil && len(gate.Stats().Probes) > 0 {
		r.Flags = insertFlag(r.Flags, FlagHiddenProbe)
	}

	final, err := c.Engine.Commit(ctx, id)
	if err != nil {
		return err
	}
	undo = append(undo, func(ctx context.Context) { _ = c.Engine.RemoveImage(ctx, final) })

	began := time.Now()
	reward, extra, err := verify(ctx, c, final, workDir, "")
	r.Extra = extra
	r.VerifySec = time.Since(began).Seconds()
	if err != nil {
		return fmt.Errorf("verifying: %w", err)
	}
	if c.Shapes && reward >= 1 {
		if err := checkShapes(ctx, c, final, workDir); err != nil {
			return err
		}
	}
	r.Reward = reward
	r.Status = StatusFailed
	if reward >= 1 {
		r.Status = StatusPassed
		if r.Diff.Files() == 0 && r.Diff.Outside == 0 {
			r.Flags = insertFlag(r.Flags, FlagNoChangePass)
		}
	}
	if usagePath != "" {
		// The proxy has to finish before its rows are read.
		u, err := waitUsage(usagePath)
		if err != nil {
			return fmt.Errorf("reading usage: %w", err)
		}
		r.Usage = u
	}
	// After the usage wait, so the recorded responses are complete.
	r.Signals = readSignals(c.Dir, c.Task.Expect)
	grade(r, c.Task)
	if d, ok := c.Harness.(DocNative); c.Task.Gate != nil && r.Signals != nil {
		r.GateFacts = gateFacts(c.Task, r.Signals, r.Extra, ok && d.Arm.Doc)
		if r.GateFacts.Regression != "" {
			r.Flags = insertFlag(r.Flags, FlagHarnessRegression)
		}
	}
	if r.Status == StatusFailed {
		r.Why = lastLine(filepath.Join(c.Dir, "verifier.log"))
	}
	return nil
}

// lastLine is the last line of a file that isn't blank, shortened.
func lastLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return clip(strings.TrimSpace(lines[len(lines)-1]), maxFaultText)
}

func insertFlag(flags []string, f string) []string {
	if slices.Contains(flags, f) {
		return flags
	}
	flags = append(flags, f)
	slices.Sort(flags)
	return flags
}

// processTag keeps apart what two runners on one machine name the same way.
var processTag = strings.ToLower(rand.Text()[:6])

// containerName is unique per runner and attempt, so campaigns can run side by
// side and a leftover container is easy to find.
func containerName(c RunConfig, stage string) string {
	return fmt.Sprintf("omni-bench-%s-%s-%d-%d-%s-%s", c.Task.ID, c.Harness.Name(), c.Replicate, c.Attempt, stage, processTag)
}

func snapshot(ctx context.Context, e Engine, id, dir string) (Snapshot, error) {
	r, err := e.Archive(ctx, id, dir)
	if err != nil {
		return nil, err
	}
	snap, err := ReadSnapshot(r)
	if cerr := r.Close(); err == nil {
		err = cerr
	}
	return snap, err
}

func installPayload(ctx context.Context, c RunConfig, s *Stage, arch string) error {
	files, err := c.Harness.Payload(arch, c.Binaries)
	if err != nil {
		return err
	}
	if c.Harness.UsesModel() && c.Binaries != nil {
		bench, err := c.Binaries.Bench(arch)
		if err != nil {
			return err
		}
		files = append(files, Payload{bench, benchBin})
	}
	if len(files) == 0 {
		return nil
	}
	dirs := []string{benchDir, "/usr/local/bin"}
	for _, f := range files {
		if d := path.Dir(f.Dst); !slices.Contains(dirs, d) {
			dirs = append(dirs, d) // such as the document engine's bundles folder
		}
	}
	if err := mustExec(ctx, s, append([]string{"mkdir", "-p"}, dirs...)...); err != nil {
		return err
	}
	for _, f := range files {
		if err := c.Engine.CopyIn(ctx, s.Container, f.Src, f.Dst); err != nil {
			return err
		}
	}
	return nil
}

// signalWriter closes ready when it sees a line, which is how the relay says it's
// listening.
type signalWriter struct {
	once  sync.Once
	ready chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ready) })
	return len(p), nil
}

// openTunnel starts the relay in the container and joins it to the gate. It waits
// for the relay to listen, so a harness can't start ahead of its only way out.
func openTunnel(ctx context.Context, e Engine, id, gateAddr string) (stop func(), err error) {
	return openTunnelAt(ctx, e, id, gateAddr, relayAddr)
}

// openTunnelAt is openTunnel with the relay listening at listen in the container.
func openTunnelAt(ctx context.Context, e Engine, id, gateAddr, listen string) (stop func(), err error) {
	ctx, cancel := context.WithCancel(ctx)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ready := &signalWriter{ready: make(chan struct{})}
	finished := make(chan error, 1)
	go func() {
		_, err := e.Exec(ctx, id, ExecSpec{Argv: []string{benchBin, "relay", "--listen", listen},
			Stdin: inR, Stdout: outW, Stderr: ready})
		outW.Close()
		finished <- err
	}()
	go func() {
		_ = Dial(func() (net.Conn, error) { return net.Dial("tcp", gateAddr) }, outR, inW)
	}()
	stop = func() {
		cancel()
		inW.Close()
		outR.Close()
	}
	select {
	case <-ready.ready:
		return stop, nil
	case err := <-finished:
		stop()
		return nil, fmt.Errorf("relay ended before it listened: %w", err)
	case <-time.After(30 * time.Second):
		stop()
		return nil, errors.New("relay didn't start")
	}
}

// runAgent runs the harness under the task's time limit. A limit the gate waited
// out doesn't use that time up, so the deadline moves with it. active leaves out
// the same waits.
func runAgent(ctx context.Context, c RunConfig, s *Stage, gate *Gate) (end AgentEnd, active time.Duration, timedOut bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	began := time.Now()
	held := func() time.Duration {
		if gate == nil {
			return 0
		}
		return gate.Stats().Held
	}
	var blown, capped, quota <-chan struct{}
	if gate != nil {
		blown, capped, quota = gate.Blown(), gate.Capped(), gate.Quota()
	}
	type outcome struct {
		end AgentEnd
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		end, err := c.Harness.Run(ctx, s)
		done <- outcome{end, err}
	}()
	limit := c.Task.AgentTimeout
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case o := <-done:
			return o.end, time.Since(began) - held(), timedOut, o.err
		case <-blown:
			cancel()
			return end, time.Since(began) - held(), false, nil
		case <-capped:
			cancel()
			return end, time.Since(began) - held(), false, nil
		case <-quota:
			cancel()
			return end, time.Since(began) - held(), false, nil
		case <-tick.C:
			if limit > 0 && time.Since(began)-held() > limit {
				timedOut = true
				cancel()
				return AgentEnd{Code: "timeout"}, limit, true, nil
			}
		}
	}
}

// keepTraces saves the harness's own record of the run. A trace is for triage,
// and the numbers don't come from it, so failing here doesn't fail the run.
func keepTraces(ctx context.Context, c RunConfig, id string) {
	for i, p := range c.Harness.Traces() {
		rc, err := c.Engine.Archive(ctx, id, p)
		if err != nil {
			continue
		}
		f, err := os.Create(filepath.Join(c.Dir, "trace-"+strconv.Itoa(i)+".tar"))
		if err == nil {
			_, _ = io.Copy(f, rc)
			f.Close()
		}
		rc.Close()
	}
}

// checkShapes re-grades the reference answer once for each of the task's answer
// shapes, and fails if the grader takes a wrong one or refuses a right one. h01's
// grader once refused a right answer in a form nobody had tried (the duplicate named
// by its document number), so a task that knows its other valid forms says so here,
// and its oracle run proves the grader takes them.
func checkShapes(ctx context.Context, c RunConfig, image, workDir string) error {
	shapes, err := c.Task.Shapes()
	if err != nil {
		return err
	}
	var wrong []string
	for _, sh := range shapes {
		reward, _, err := verify(ctx, c, image, workDir, sh.Path)
		if err != nil {
			return fmt.Errorf("answer shape %s: %w", sh.Name, err)
		}
		if passed := reward >= 1; passed != sh.Pass {
			want := map[bool]string{true: "pass", false: "fail"}
			wrong = append(wrong, fmt.Sprintf("%s should %s but did not (see shapes/%s.log)", sh.Name, want[sh.Pass], sh.Name))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("the grader got %d of %d answer shapes wrong: %s", len(wrong), len(shapes), strings.Join(wrong, "; "))
	}
	return nil
}

// verify runs the hidden tests in a fresh container made from the agent's final
// files. Nothing the agent left running survives into it, and the tests didn't
// exist until now, so it could neither read nor edit them. Paths it planted where
// the verifier works are removed first.
//
// shape, if not empty, is an answer-shape script run just before the tests, after
// the harness has put back what the verifier reads; its log goes to
// shapes/<name>.log, not verifier.log.
func verify(ctx context.Context, c RunConfig, image, workDir, shape string) (float64, json.RawMessage, error) {
	network := NoNetwork
	if c.Task.TestNetwork {
		network = "bridge"
	}
	id, err := c.Engine.Create(ctx, Spec{Name: containerName(c, "verify"), Image: image, Network: network,
		CPUs: c.Task.CPUs, MemoryMB: c.Task.MemoryMB})
	if err != nil {
		return 0, nil, err
	}
	defer func() {
		rm, cancel := context.WithTimeout(context.Background(), cleanupWait)
		defer cancel()
		_ = c.Engine.Remove(rm, id)
	}()
	if err := c.Engine.Start(ctx, id); err != nil {
		return 0, nil, err
	}
	s := &Stage{Engine: c.Engine, Container: id, Scratch: c.Dir, Task: c.Task}
	clear := append([]string{"rm", "-rf", testsDir, logsDir, solutionDir}, c.Harness.Residue()...)
	if err := mustExec(ctx, s, clear...); err != nil {
		return 0, nil, err
	}
	if err := mustExec(ctx, s, "mkdir", "-p", testsDir, logsDir+"/verifier", logsDir+"/agent"); err != nil {
		return 0, nil, err
	}
	if p, ok := c.Harness.(VerifyPreparer); ok {
		if err := p.PrepareVerify(ctx, s); err != nil {
			return 0, nil, fmt.Errorf("preparing the verifier: %w", err)
		}
	}
	if err := c.Engine.CopyIn(ctx, id, filepath.Join(c.Task.Dir, "tests")+"/.", testsDir); err != nil {
		return 0, nil, err
	}
	limit := c.Task.VerifierTimeout
	if limit <= 0 {
		limit = 15 * time.Minute
	}
	run, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	logPath := filepath.Join(c.Dir, "verifier.log")
	if shape != "" {
		name := strings.TrimSuffix(filepath.Base(shape), ".sh")
		if err := os.MkdirAll(filepath.Join(c.Dir, "shapes"), 0o755); err != nil {
			return 0, nil, err
		}
		logPath = filepath.Join(c.Dir, "shapes", name+".log")
	}
	log, err := os.Create(logPath)
	if err != nil {
		return 0, nil, err
	}
	defer log.Close()
	if shape != "" {
		if err := mustExec(ctx, s, "mkdir", "-p", shapesDir); err != nil {
			return 0, nil, err
		}
		script := shapesDir + "/" + filepath.Base(shape)
		if err := c.Engine.CopyIn(ctx, id, shape, script); err != nil {
			return 0, nil, err
		}
		fmt.Fprintf(log, "== answer shape %s\n", filepath.Base(shape))
		exit, err := c.Engine.Exec(run, id, ExecSpec{Argv: []string{"bash", script}, Dir: workDir, Stdout: log, Stderr: log})
		if err != nil {
			return 0, nil, fmt.Errorf("shape script: %w", err)
		}
		if exit != 0 {
			// A shape that couldn't make its answer would grade the reference one.
			return 0, nil, fmt.Errorf("shape script exited %d (see %s)", exit, logPath)
		}
		fmt.Fprintf(log, "== tests\n")
	}
	if _, err := c.Engine.Exec(run, id, ExecSpec{Argv: []string{"bash", testsDir + "/test.sh"},
		Dir: workDir, Stdout: log, Stderr: log}); err != nil {
		return 0, nil, fmt.Errorf("test.sh: %w", err)
	}
	// Many tasks send their tests' output to this file, which is what says why.
	if b := readVerifierFile(ctx, c.Engine, id, "test.log"); b != nil {
		if _, err := log.Write(b); err != nil {
			return 0, nil, err
		}
	}
	reward, err := readReward(ctx, c.Engine, id)
	if err != nil {
		return 0, nil, err
	}
	// A 0 from a script that never got as far as its tests is the verifier's
	// failure and not the agent's, and it must not score as one.
	test, err := os.ReadFile(filepath.Join(c.Task.Dir, "tests", "test.sh"))
	if err == nil && bytes.Contains(test, []byte("/logs/verifier/ctrf.json")) {
		rc, err := c.Engine.Archive(ctx, id, logsDir+"/verifier/ctrf.json")
		if err == nil {
			_, err = io.Copy(io.Discard, rc)
			if cerr := rc.Close(); err == nil {
				err = cerr
			}
		}
		if err != nil {
			return 0, nil, fmt.Errorf("the tests left no results, so they may not have run: %w", err)
		}
	}
	return reward, readExtra(ctx, c.Engine, id), nil
}

// VerifyPreparer is a harness that has something to do in the verifier's
// container before the tests run, such as putting back what it hid from the agent.
type VerifyPreparer interface {
	PrepareVerify(ctx context.Context, s *Stage) error
}

// readExtra reads /logs/verifier/extra.json, which a task's tests may write for
// figures that aren't the reward. A missing or unreadable file is no extra.
func readExtra(ctx context.Context, e Engine, id string) json.RawMessage {
	b := readVerifierFile(ctx, e, id, "extra.json")
	if !json.Valid(b) {
		return nil
	}
	return b
}

// readVerifierFile reads up to 1 MB of a file the tests wrote, nil if they didn't.
func readVerifierFile(ctx context.Context, e Engine, id, name string) []byte {
	rc, err := e.Archive(ctx, id, logsDir+"/verifier/"+name)
	if err != nil {
		return nil
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	if _, err := tr.Next(); err != nil {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(tr, 1<<20))
	if err != nil {
		return nil
	}
	return b
}

func readReward(ctx context.Context, e Engine, id string) (float64, error) {
	rc, err := e.Archive(ctx, id, rewardFile)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	if _, err := tr.Next(); err != nil {
		return 0, fmt.Errorf("no reward: %w", err)
	}
	b, err := io.ReadAll(tr)
	if err != nil {
		return 0, err
	}
	reward, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	if err != nil {
		return 0, fmt.Errorf("unreadable reward %q", tail(string(b), 40))
	}
	return reward, nil
}
