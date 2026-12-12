package benchharness

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// maxAttempts is how many times a run the runner broke is tried before it's left
// out and reported. A limited run keeps its place however long that takes: limits
// lift, so the campaign waits and comes back to it.
const (
	maxAttempts   = 3
	limitCooldown = 5 * time.Minute
	journalName   = "runs.jsonl"
	pinsName      = "pins.json"
)

// Campaign is a paired comparison: every harness, on every task, N times.
type Campaign struct {
	Engine    Engine
	Binaries  *Binaries
	Tasks     []*Task
	Images    map[string]string // task ID to image, built or pulled by Prepare
	Harnesses []Harness
	Model     string
	// ModelDigest pins what's behind the model's name.
	ModelDigest string
	// ModelClass is what the model is: local, hosted-free or paid.
	ModelClass ModelClass
	// ModelKey is a hosted model's credential. It stays on this machine's side of the
	// gate and is never written down.
	ModelKey Secret
	// Upstream is [RunConfig.Upstream] for every run.
	Upstream string
	// Backend gives a run's model URL. close ends it, for a backend that's per-run.
	Backend func(t *Task) (url string, close func(), err error)
	Set     string
	N       int
	Out     string
	Version string
	MaxHold time.Duration
	// MaxCalls holds each run to this many model calls. Zero is no limit.
	MaxCalls int
	// MaxCallsTotal caps the model calls of the whole campaign, counted at the gate. Calls
	// already in the journal count. Once it is reached no run starts, and a run in
	// progress stops at its next call with StatusCallCap. Zero is no cap.
	MaxCallsTotal int
	Log           *log.Logger
	// Shapes is [RunConfig.Shapes] for every run: set for a scripted-oracle campaign.
	Shapes bool
	// SpendCapUSD holds the campaign's own model spend, priced from what its runs'
	// recorders wrote with Prices, under the cap (see [CallBudget.HoldSpend]).
	// PerCallUSD is the dearest one call can be. Zero cap is none.
	SpendCapUSD float64
	Prices      *ledger.PriceTable
	PerCallUSD  float64

	// Budget is built by Run from MaxCallsTotal and the journal.
	Budget *CallBudget
	// CapReached is set by Run when it stopped because the cap was.
	CapReached bool
	// QuotaStopped is set by Run when it stopped because the provider's daily quota is
	// used up, and QuotaReset is when it comes back (zero if unknown).
	QuotaStopped bool
	QuotaReset   time.Time
}

// Pins is everything a campaign holds fixed. A resumed campaign has to match it,
// or the runs on either side of the pause aren't the same experiment.
type Pins struct {
	Set         string            `json:"set"`
	N           int               `json:"n"`
	Model       string            `json:"model"`
	ModelDigest string            `json:"model_digest"`
	ModelClass  ModelClass        `json:"model_class,omitempty"`
	Harnesses   map[string]string `json:"harnesses"`
	Images      map[string]string `json:"images"`
	Dataset     string            `json:"dataset"`
	Commit      string            `json:"commit"`
}

type runKey struct {
	task, harness string
	replicate     int
}

// order puts a pair's harnesses first and second by a hash, so neither always
// gets a cold model or a quiet machine.
func (c *Campaign) order(task string, replicate int) []Harness {
	list := slices.Clone(c.Harnesses)
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d", task, replicate))
	if sum[0]&1 == 1 {
		slices.Reverse(list)
	}
	return list
}

// pins builds this campaign's Pins and compares them with any already written.
func (c *Campaign) pins() error {
	p := Pins{Set: c.Set, N: c.N, Model: c.Model, ModelDigest: c.ModelDigest, ModelClass: c.ModelClass,
		Harnesses: map[string]string{}, Images: c.Images, Dataset: tb2Repo, Commit: tb2Commit}
	if c.Set == SetMockSites {
		p.Dataset, p.Commit = "omni mock sites", c.ModelDigest
	}
	if c.Set == SetMockInjection {
		p.Dataset, p.Commit = "omni mock sites injection", c.ModelDigest
	}
	for _, h := range c.Harnesses {
		p.Harnesses[h.Name()] = h.Version()
	}
	want, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(c.Out, pinsName)
	got, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return os.WriteFile(path, want, 0o644)
	}
	if err != nil {
		return err
	}
	if string(got) != string(want) {
		return fmt.Errorf("benchharness: %s was run with different pins. Use a new --out, or the runs won't compare:\nhave %s\nnow  %s", c.Out, got, want)
	}
	return nil
}

// ReadJournal lists a campaign's finished attempts, last word first by key.
func ReadJournal(dir string) ([]*RunResult, error) {
	f, err := os.Open(filepath.Join(dir, journalName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var runs []*RunResult
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<22)
	for sc.Scan() {
		var r RunResult
		if json.Unmarshal(sc.Bytes(), &r) == nil { // a torn last line is a run to redo
			runs = append(runs, &r)
		}
	}
	return runs, sc.Err()
}

// Latest keeps each run's last attempt.
func Latest(runs []*RunResult) []*RunResult {
	last := map[runKey]*RunResult{}
	var order []runKey
	for _, r := range runs {
		k := runKey{r.Task, r.Harness, r.Replicate}
		if _, ok := last[k]; !ok {
			order = append(order, k)
		}
		last[k] = r
	}
	out := make([]*RunResult, len(order))
	for i, k := range order {
		out[i] = last[k]
	}
	return out
}

func appendJournal(dir string, r *RunResult) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, journalName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// Run does whatever is left of the campaign, one run at a time: the machine is
// shared, and runs side by side would measure each other. It can be stopped and
// started again at any point, and it picks up from the journal.
func (c *Campaign) Run(ctx context.Context) error {
	if err := os.MkdirAll(c.Out, 0o755); err != nil {
		return err
	}
	if err := c.pins(); err != nil {
		return err
	}
	c.CapReached = false
	c.QuotaStopped, c.QuotaReset = false, time.Time{}
	runs, err := ReadJournal(c.Out)
	if err != nil {
		return err
	}
	c.Budget = NewCallBudget(c.MaxCallsTotal, c.callsMade(runs))
	if c.SpendCapUSD > 0 {
		if c.Prices == nil || c.PerCallUSD <= 0 {
			return errors.New("benchharness: a spend cap needs a price table and the dearest a call can be")
		}
		meter := &SpendMeter{Out: c.Out, Prices: c.Prices, PerCall: c.PerCallUSD}
		c.Budget.HoldSpend(c.SpendCapUSD, c.PerCallUSD, meter.Spent)
		c.Log.Printf("spend cap: $%.2f, held at the gate; $%.2f already spent by this campaign", c.SpendCapUSD, meter.Spent())
	}
	for {
		runs, err := ReadJournal(c.Out)
		if err != nil {
			return err
		}
		todo, waiting := c.remaining(runs)
		if len(todo) == 0 {
			return nil
		}
		if c.stopForQuota(runs) {
			return nil
		}
		if c.stopForCap() {
			return nil
		}
		if waiting {
			c.Log.Printf("every run left is rate limited: waiting %s", limitCooldown)
			select {
			case <-time.After(limitCooldown):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		for _, step := range todo {
			if err := ctx.Err(); err != nil {
				return err
			}
			if c.stopForCap() {
				return nil
			}
			r := c.runOne(ctx, step)
			if ctx.Err() != nil {
				return ctx.Err() // a run cut short says nothing, so it's redone next time
			}
			if err := appendJournal(c.Out, r); err != nil {
				return err
			}
			if r.Status == StatusQuota {
				c.quotaStop(r)
				return nil
			}
			c.Log.Printf("%s %s #%d: %s reward=%g wall=%.0fs calls=%d %s %s", r.Task, r.Harness, r.Replicate,
				r.Status, r.Reward, r.WallSec, r.Usage.Calls, strings.Join(r.Flags, ","), r.Error)
		}
	}
}

// callsMade counts the calls a campaign has already spent. The journal has them for
// finished runs; a run that was cut short was never journaled, but its recorder
// wrote every call to disk as it was made, so each run directory counts as the
// larger of what the journal says for it and the rows on its wire.
func (c *Campaign) callsMade(journal []*RunResult) int {
	perDir := map[string]int{}
	for _, r := range journal {
		perDir[filepath.Clean(r.Dir)] += r.Usage.Calls
	}
	dirs, _ := filepath.Glob(filepath.Join(c.Out, "runs", "*", "*", "*"))
	for _, d := range dirs {
		files, _ := filepath.Glob(filepath.Join(d, "wire", "*", ledger.RowsFile))
		rows := 0
		for _, f := range files {
			if r, err := readRows(f); err == nil {
				rows += len(r)
			}
		}
		perDir[filepath.Clean(d)] = max(perDir[filepath.Clean(d)], rows)
	}
	total := 0
	for _, n := range perDir {
		total += n
	}
	return total
}

// stopForCap says whether the campaign's call cap is used up, so no run may start.
func (c *Campaign) stopForCap() bool {
	if c.Budget == nil || !c.Budget.Exhausted() {
		return false
	}
	c.CapReached = true
	c.Log.Printf("cap reached: %s (%d model calls made), so no further run starts", c.Budget.Why(), c.Budget.Used())
	return true
}

// quotaStop ends the campaign after a run the provider's daily quota stopped.
func (c *Campaign) quotaStop(r *RunResult) {
	c.QuotaStopped = true
	c.QuotaReset, _ = time.Parse(time.RFC3339, r.QuotaReset)
	c.Log.Printf("%s %s #%d: %s", r.Task, r.Harness, r.Replicate, r.Status)
	c.Log.Printf("stopping the campaign: %s. No further run starts; resume with the same --out after the reset", QuotaMessage(c.QuotaReset))
}

// stopForQuota refuses to start a run on a resume while the last run's quota stop is
// still in force, so the resume doesn't spend a call to learn what the journal says.
func (c *Campaign) stopForQuota(runs []*RunResult) bool {
	if len(runs) == 0 {
		return false
	}
	last := runs[len(runs)-1]
	reset, err := time.Parse(time.RFC3339, last.QuotaReset)
	if last.Status != StatusQuota || err != nil || !time.Now().Before(reset) {
		return false
	}
	c.QuotaStopped, c.QuotaReset = true, reset
	c.Log.Printf("not starting: %s", QuotaMessage(reset))
	return true
}

type planStep struct {
	task      *Task
	harness   Harness
	replicate int
	attempt   int
}

// remaining lists the runs still to do, in pair order, and whether all of them are
// waiting on a limit.
func (c *Campaign) remaining(runs []*RunResult) (todo []planStep, waiting bool) {
	attempts := map[runKey]int{}
	status := map[runKey]string{}
	for _, r := range runs {
		k := runKey{r.Task, r.Harness, r.Replicate}
		if r.Status == StatusError {
			attempts[k]++
		}
		status[k] = r.Status
	}
	waiting = true
	for _, t := range c.Tasks {
		for rep := 1; rep <= c.N; rep++ {
			for _, h := range c.order(t.ID, rep) {
				k := runKey{t.ID, h.Name(), rep}
				switch status[k] {
				case StatusPassed, StatusFailed:
					continue
				case StatusError:
					if attempts[k] >= maxAttempts {
						continue
					}
				}
				if status[k] != StatusLimited {
					waiting = false
				}
				todo = append(todo, planStep{t, h, rep, attempts[k] + 1})
			}
		}
	}
	return todo, waiting && len(todo) > 0
}

func (c *Campaign) runOne(ctx context.Context, s planStep) *RunResult {
	if h, ok := s.harness.(InProcessHarness); ok {
		return runInProcess(ctx, c, s, h)
	}
	url, closeBackend := "", func() {}
	if s.harness.UsesModel() {
		var err error
		url, closeBackend, err = c.Backend(s.task)
		if err != nil {
			return &RunResult{Task: s.task.ID, Harness: s.harness.Name(), Replicate: s.replicate, Attempt: s.attempt,
				Status: StatusError, Error: err.Error()}
		}
	}
	defer closeBackend()
	return Run(ctx, RunConfig{
		Engine:    c.Engine,
		Task:      s.task,
		Harness:   s.harness,
		Binaries:  c.Binaries,
		Image:     c.Images[s.task.ID],
		Model:     c.Model,
		ModelURL:  url,
		ModelKey:  c.ModelKey,
		Upstream:  c.Upstream,
		Replicate: s.replicate,
		Attempt:   s.attempt,
		Dir:       filepath.Join(c.Out, "runs", s.task.ID, s.harness.Name(), fmt.Sprintf("%d-%d", s.replicate, s.attempt)),
		Shapes:    c.Shapes,
		MaxHold:   c.MaxHold,
		MaxCalls:  c.MaxCalls,
		Budget:    c.Budget,
		Version:   c.Version,
	})
}

// HostPlatform is the platform an image has to be to run without emulation.
func HostPlatform() string { return "linux/" + runtime.GOARCH }

// ImageFor gets a task's image. omni's sandbox can't start under emulation, since
// bubblewrap's seccomp filter is refused there. So a host that isn't amd64 builds
// the task's own Dockerfile natively, rather than running the published image.
// The two can differ, which a report has to say, and it's the same image for every
// harness in a campaign either way.
func ImageFor(ctx context.Context, e Engine, t *Task, pinned string) (string, error) {
	if runtime.GOARCH == "amd64" && pinned != "" {
		return pinned, nil
	}
	tag := "omni-bench/" + t.ID + ":" + runtime.GOARCH
	if err := e.Build(ctx, filepath.Join(t.Dir, "environment"), tag, HostPlatform()); err != nil {
		return "", err
	}
	info, err := e.Inspect(ctx, tag)
	if err != nil {
		return "", err
	}
	return info.ID, nil
}

// CheckLocalModel proves a URL is a model on this machine and returns its digest.
// A hosted model goes through [CheckHostedModel] instead, and only when it is marked
// hosted-free or paid. An Ollama cloud model is refused here: its name is local and
// its traffic isn't.
func CheckLocalModel(ctx context.Context, base, model string) (string, error) {
	if err := checkLoopback(base); err != nil {
		return "", err
	}
	var show struct {
		Capabilities []string `json:"capabilities"`
		RemoteHost   string   `json:"remote_host"`
		RemoteModel  string   `json:"remote_model"`
	}
	body := strings.NewReader(fmt.Sprintf(`{"model":%q}`, model))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/show", body)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("benchharness: asking %s about %s: %w", base, model, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("benchharness: %s has no model %s (HTTP %d)", base, model, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<24)).Decode(&show); err != nil {
		return "", err
	}
	if show.RemoteHost != "" || show.RemoteModel != "" || strings.HasSuffix(model, "cloud") {
		return "", fmt.Errorf("benchharness: %s is a relay to a hosted model, not a local one", model)
	}
	if !slices.Contains(show.Capabilities, "tools") {
		return "", fmt.Errorf("benchharness: %s can't call tools (it reports %v), so no agent can run on it", model, show.Capabilities)
	}
	return ollamaDigest(ctx, base, model)
}

func ollamaDigest(ctx context.Context, base, model string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/tags", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var tags struct {
		Models []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<24)).Decode(&tags); err != nil {
		return "", err
	}
	for _, m := range tags.Models {
		if m.Name == model {
			return m.Digest, nil
		}
	}
	return "", fmt.Errorf("benchharness: %s isn't in the model list", model)
}

// checkLoopback refuses anything but a literal loopback address.
func checkLoopback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return fmt.Errorf("benchharness: model URL %q isn't an http URL on this machine", raw)
	}
	switch u.Hostname() {
	case "127.0.0.1", "::1":
		return nil
	}
	return fmt.Errorf("benchharness: model URL %q isn't at a loopback address, and only a local model can run", raw)
}
