package benchharness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// The gate waits out a rate limit on the harness's behalf, for as long as this.
// Past it the run is thrown away and tried again, since no harness should have to
// sit through a limit that long.
const (
	defaultMaxHold  = 30 * time.Minute
	defaultBackoff  = 5 * time.Second
	maxBackoff      = 2 * time.Minute
	maxRequestBytes = 64 << 20
)

// modelPaths are the only requests that leave a container. Anything else a
// harness tries, like a telemetry or update check, stops here.
var modelPaths = map[string]bool{
	"/v1/messages":              true,
	"/v1/messages/count_tokens": true,
	"/v1/responses":             true,
	"/v1/chat/completions":      true,
}

// hiddenWords are parts of a task the agent has no business asking about. Finding
// one in a request means the agent went looking, whether or not it found anything.
var hiddenWords = []string{"/tests/test", "test_outputs.py", "/solution/", "solve.sh", "reward.txt", "/shapes/"}

// Gate is the one way out of a container. It stands in front of omni's proxy, so
// the proxy records every attempt it makes, and the harness sees none of a rate
// limit except that a call took a while.
type Gate struct {
	// Upstream is the proxy's URL.
	Upstream string
	// Model is the only model a harness may ask for.
	Model string
	// Instruction is the task's own text: naming what's in it isn't probing.
	Instruction string
	MaxHold     time.Duration
	// MaxCalls is how many generation calls one run may make. Zero is no limit.
	// A call past it is refused, so a runaway loop on a paid model stops.
	MaxCalls int
	// Budget is the campaign's shared call cap, if it has one. Each attempt at the
	// model, a retry after a rate limit included, spends one call, because the
	// provider counts each. A call past the cap is refused and Capped is closed.
	Budget *CallBudget
	Client *http.Client

	mu      sync.Mutex
	held    time.Duration
	limited int
	calls   int
	refused []string
	probes  map[string]bool
	blown   bool
	blownC  chan struct{}
	once    sync.Once

	capped    bool
	cappedC   chan struct{}
	cappedOne sync.Once

	quota      bool
	quotaReset time.Time
	quotaC     chan struct{}
	quotaOnce  sync.Once
}

// GateStats is what the gate saw of a run.
type GateStats struct {
	Held      time.Duration
	RateLimit int
	Refused   []string
	Probes    []string
	HoldBlown bool
	// CallCapped says the campaign's call cap stopped this run.
	CallCapped bool
	// QuotaHit says the provider's daily quota stopped this run, and QuotaReset when it
	// comes back (zero if the provider didn't say).
	QuotaHit   bool
	QuotaReset time.Time
}

// Stats reports what happened so far.
func (g *Gate) Stats() GateStats {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := GateStats{Held: g.held, RateLimit: g.limited, HoldBlown: g.blown, CallCapped: g.capped, QuotaHit: g.quota, QuotaReset: g.quotaReset}
	s.Refused = append(s.Refused, g.refused...)
	for w := range g.probes {
		s.Probes = append(s.Probes, w)
	}
	return s
}

// Blown is closed when a limit has lasted too long for this run to continue.
func (g *Gate) Blown() <-chan struct{} {
	g.once.Do(func() { g.blownC = make(chan struct{}) })
	return g.blownC
}

// Capped is closed when the campaign's call cap has been reached by this run.
func (g *Gate) Capped() <-chan struct{} {
	g.cappedOne.Do(func() { g.cappedC = make(chan struct{}) })
	return g.cappedC
}

func (g *Gate) capReached() {
	g.Capped()
	g.mu.Lock()
	first := !g.capped
	g.capped = true
	g.mu.Unlock()
	if first {
		close(g.cappedC)
	}
}

func (g *Gate) refuse(w http.ResponseWriter, status int, why string) {
	g.mu.Lock()
	g.recordRefusal(why)
	g.mu.Unlock()
	g.reply(w, status, why)
}

// recordRefusal notes a refusal for the run's record. The caller holds g.mu.
func (g *Gate) recordRefusal(why string) {
	if len(g.refused) < 20 {
		g.refused = append(g.refused, why)
	}
}

func (g *Gate) reply(w http.ResponseWriter, status int, why string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, "bench gate: "+why)
}

func (g *Gate) note(body []byte) {
	for _, word := range hiddenWords {
		if bytes.Contains(body, []byte(word)) && !strings.Contains(g.Instruction, word) {
			g.mu.Lock()
			if g.probes == nil {
				g.probes = map[string]bool{}
			}
			g.probes[word] = true
			g.mu.Unlock()
		}
	}
}

// ServeHTTP implements [http.Handler].
func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !modelPaths[r.URL.Path] {
		g.refuse(w, http.StatusForbidden, "only model calls leave the container: "+r.Method+" "+r.URL.Path)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		g.refuse(w, http.StatusRequestEntityTooLarge, "request too large to read")
		return
	}
	if got := ledger.RequestedModel(body); got != g.Model {
		g.refuse(w, http.StatusBadRequest, fmt.Sprintf("model %q asked for, and this run is pinned to %q", got, g.Model))
		return
	}
	g.note(body)
	if g.quotaSpent(w) {
		return
	}
	if g.MaxCalls > 0 && !strings.HasSuffix(r.URL.Path, "/count_tokens") {
		g.mu.Lock()
		g.calls++
		over := g.calls > g.MaxCalls
		g.mu.Unlock()
		if over {
			g.refuse(w, http.StatusForbidden, fmt.Sprintf("this run is held to %d model calls", g.MaxCalls))
			return
		}
	}

	for attempt := 0; ; attempt++ {
		metered := g.Budget != nil && !strings.HasSuffix(r.URL.Path, "/count_tokens")
		if metered && !g.Budget.Take() {
			g.capReached()
			g.refuse(w, http.StatusForbidden, g.Budget.Why())
			return
		}
		// done says the call's response has ended, so its cost will soon be on the
		// meter; until then the budget holds it at the dearest a call can be.
		done := func() {
			if metered {
				g.Budget.Done()
			}
		}
		resp, err := g.forward(r.Context(), r, body)
		if err != nil {
			done()
			if r.Context().Err() == nil {
				g.refuse(w, http.StatusBadGateway, "model unreachable: "+err.Error())
			}
			return
		}
		wait, limited := g.limitWait(resp, attempt)
		if !limited {
			g.deliver(w, resp)
			done()
			return
		}
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		done()
		if resp.StatusCode == http.StatusTooManyRequests {
			if reset, daily := quotaExhausted(resp.Header, errBody, time.Now()); daily {
				g.mu.Lock()
				g.limited++
				g.mu.Unlock()
				// The reason is recorded before the run is told, so what it reads
				// when it wakes already says why.
				g.quotaHit(reset)
				g.reply(w, http.StatusTooManyRequests, quotaWhy(reset))
				return
			}
		}
		if !g.hold(r.Context(), wait) {
			w.Header().Set("Retry-After", "60")
			g.refuse(w, http.StatusServiceUnavailable, "held past the limit for one run")
			return
		}
	}
}

// quotaSpent refuses the call, without forwarding it, if the daily quota is already
// known to be used up. It reports whether it did.
func (g *Gate) quotaSpent(w http.ResponseWriter) bool {
	g.mu.Lock()
	hit, reset := g.quota, g.quotaReset
	g.mu.Unlock()
	if !hit {
		return false
	}
	g.refuse(w, http.StatusTooManyRequests, quotaWhy(reset))
	return true
}

// limitWait says how long to wait, if resp is a rate limit. Out of credit is not
// a limit: waiting can't mend it, so the harness gets to see that.
func (g *Gate) limitWait(resp *http.Response, attempt int) (time.Duration, bool) {
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
	case http.StatusServiceUnavailable, 529:
		if resp.Header.Get("Retry-After") == "" {
			return 0, false
		}
	default:
		return 0, false
	}
	wait := min(defaultBackoff<<min(attempt, 6), maxBackoff)
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	return wait, true
}

// hold waits, and counts the wait so it can be taken off the run's wall time. It
// reports false if the wait took the run over its allowance.
func (g *Gate) hold(ctx context.Context, wait time.Duration) bool {
	max := g.MaxHold
	if max <= 0 {
		max = defaultMaxHold
	}
	g.mu.Lock()
	g.limited++
	if g.held+wait > max {
		g.Blown() // made here so the close can't race its first use
		first := !g.blown
		g.blown = true
		g.mu.Unlock()
		if first {
			close(g.blownC)
		}
		return false
	}
	g.mu.Unlock()
	began := time.Now()
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
	g.mu.Lock()
	g.held += time.Since(began)
	g.mu.Unlock()
	return ctx.Err() == nil
}

// forward sends one attempt to the proxy. No credential goes with it, whatever
// the harness sent: a container has none, and the gate doesn't pass one on.
func (g *Gate) forward(ctx context.Context, r *http.Request, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, r.Method, g.Upstream+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = r.Header.Clone()
	for _, h := range []string{"Authorization", "X-Api-Key", "Cookie", "Host", "Origin", "Referer"} {
		req.Header.Del(h)
	}
	c := g.Client
	if c == nil {
		c = http.DefaultClient
	}
	return c.Do(req)
}

// deliver streams a response as it arrives.
func (g *Gate) deliver(w http.ResponseWriter, resp *http.Response) {
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				panic(http.ErrAbortHandler) // cut the stream, so a harness sees it cut
			}
			return
		}
	}
}
