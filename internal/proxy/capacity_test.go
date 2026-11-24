package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
)

// countingCapacity is a Capacity that notes what the proxy asks of it.
type countingCapacity struct {
	mu      sync.Mutex
	entered int
	running int
	limited []time.Time
	changed chan struct{}
}

func newCountingCapacity() *countingCapacity {
	return &countingCapacity{changed: make(chan struct{}, 64)}
}

func (c *countingCapacity) Enter(context.Context) func() {
	c.mu.Lock()
	c.entered++
	c.running++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.running--
		c.mu.Unlock()
		c.changed <- struct{}{}
	}
}

func (c *countingCapacity) Limited(until time.Time) {
	c.mu.Lock()
	c.limited = append(c.limited, until)
	c.mu.Unlock()
	c.changed <- struct{}{}
}

func (c *countingCapacity) counts() (entered, running int, limited []time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.entered, c.running, append([]time.Time(nil), c.limited...)
}

func (c *countingCapacity) wait(t *testing.T) {
	t.Helper()
	select {
	case <-c.changed:
	case <-time.After(10 * time.Second):
		t.Fatal("the proxy never told capacity")
	}
}

func startCapacityProxy(t *testing.T, upstream string, c Capacity, extra ...RawMiddleware) *Server {
	t.Helper()
	u, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Upstream: u, Capacity: c, ExtraMiddleware: extra})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})
	return s
}

// A request holds its slot until the last byte of a streamed response has gone to
// the agent, not just until the headers have.
func TestASlotLastsTheWholeStream(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "data: two\n\n")
	}))
	defer up.Close()
	c := newCountingCapacity()
	s := startCapacityProxy(t, up.URL, c)

	resp, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, len("data: one\n\n"))
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}
	if _, running, _ := c.counts(); running != 1 {
		t.Fatalf("%d running mid-stream, want 1", running)
	}
	close(release)
	rest, _ := io.ReadAll(resp.Body)
	if got := string(buf) + string(rest); got != "data: one\n\ndata: two\n\n" {
		t.Fatalf("the agent got %q", got)
	}
	c.wait(t)
	if entered, running, _ := c.counts(); entered != 1 || running != 0 {
		t.Fatalf("entered %d, running %d after the stream", entered, running)
	}
}

func TestOnlyModelRequestsCount(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer up.Close()
	c := newCountingCapacity()
	s := startCapacityProxy(t, up.URL, c)

	get, err := http.Get(s.URL() + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	get.Body.Close()
	req, _ := http.NewRequest(http.MethodPost, s.URL()+"/v1/responses", nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	if entered, _, _ := c.counts(); entered != 0 {
		t.Fatalf("a GET or an upgrade counted: %d", entered)
	}
	post, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	post.Body.Close()
	c.wait(t)
	if entered, _, _ := c.counts(); entered != 1 {
		t.Fatalf("a POST counted %d times", entered)
	}
}

// A request a route sends to a backend of its own is another account's.
func TestARoutedRequestIsAnotherAccount(t *testing.T) {
	backend := failingUpstream(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "5"}, `{"error":"slow down"}`)
	def := failingUpstream(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "7"}, `{}`)
	c := newCountingCapacity()
	s := startCapacityProxy(t, def.String(), c, RoutingMiddleware(NewRouter(openrouterRule(backend, "sk-test"))))

	resp, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(haikuRequest))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status %d", resp.StatusCode)
	}
	// What capacity is told of a 429 is told in the background, so there is nothing to
	// wait on for it not to be. A request to the default upstream, which is capacity's
	// own account and answers 429 too, is told after the routed one's would have been;
	// once it has been heard, the routed one's would have been heard with it.
	sentinel, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	sentinel.Body.Close()
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, _, limited := c.counts(); len(limited) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the proxy never told capacity of the default upstream's 429")
		}
		c.wait(t)
	}
	entered, _, limited := c.counts()
	if entered != 1 || len(limited) != 1 {
		t.Fatalf("a routed request counted: entered %d (only the default upstream's should), limited %v", entered, limited)
	}
	// The one 429 told is the default upstream's (come back in 7 s), not the routed
	// backend's (5 s): each is told from a goroutine of its own, so a count of one
	// could be either.
	if wait := time.Until(limited[0]); wait < 6*time.Second || wait > 7*time.Second {
		t.Fatalf("capacity was told to wait %v, which isn't the default upstream's 7 s", wait)
	}
}

// A 429 reaches the agent exactly as upstream sent it, and tells capacity when
// upstream said to come back.
func TestA429IsPassedOnAndReported(t *testing.T) {
	const body = `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`
	up := failingUpstream(t, http.StatusTooManyRequests, map[string]string{"Retry-After": "30", "Content-Type": "application/json"}, body)
	c := newCountingCapacity()
	s := startCapacityProxy(t, up.String(), c)

	before := time.Now()
	resp, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests || string(got) != body || resp.Header.Get("Retry-After") != "30" {
		t.Fatalf("the agent got %d %q, Retry-After %q", resp.StatusCode, got, resp.Header.Get("Retry-After"))
	}
	if resp.Header.Get(OmniErrorHeader) != "" {
		t.Fatal("upstream's 429 was marked as omni's")
	}
	for {
		if _, _, limited := c.counts(); len(limited) > 0 {
			if d := limited[0].Sub(before); d < 29*time.Second || d > 31*time.Second+time.Since(before) {
				t.Fatalf("limited until %v from the request, want 30s", d)
			}
			return
		}
		c.wait(t)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Time{
		"":                              {},
		"7":                             now.Add(7 * time.Second),
		"-1":                            {},
		"soon":                          {},
		"Tue, 03 Nov 2026 12:01:00 GMT": now.Add(time.Minute),
	} {
		h := http.Header{}
		if v != "" {
			h.Set("Retry-After", v)
		}
		if got := retryAt(h, now); !got.Equal(want) {
			t.Errorf("%q: %v, want %v", v, got, want)
		}
	}
}

// Over the limit, with every slot held by someone else for good, a request is held
// back at most briefly and then goes, and gets its whole answer.
func TestOverTheLimitARequestStillGoes(t *testing.T) {
	up := failingUpstream(t, http.StatusOK, nil, `{"ok":true}`)
	dir := t.TempDir()
	held, err := capacity.New(capacity.Options{Shared: dir}).Account("anthropic", 1).Acquire(context.Background(), capacity.Ticket{Tree: "native"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	s := startCapacityProxy(t, up.String(), capacity.NewSoft(dir, "anthropic", 1))

	began := time.Now()
	resp, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	waited := time.Since(began)
	if resp.StatusCode != http.StatusOK || string(got) != `{"ok":true}` {
		t.Fatalf("the agent got %d %q", resp.StatusCode, got)
	}
	if waited < capacity.SoftWait/2 || waited > capacity.SoftWait+5*time.Second {
		t.Fatalf("an over-limit request took %v, want about %v", waited, capacity.SoftWait)
	}
}

// With nowhere to keep count, as with an omni home that can't be written, the proxy
// goes on as if there were no limit at all.
func TestCapacityWithNoFilesDoesNotStopTheProxy(t *testing.T) {
	up := failingUpstream(t, http.StatusOK, nil, `{}`)
	s := startCapacityProxy(t, up.String(), capacity.NewSoft("/dev/null/capacity", "acct", 1))
	for range 3 {
		resp, err := http.Post(s.URL()+"/v1/messages", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
}

type delayedCapacity struct{}

func (delayedCapacity) Enter(context.Context) func() {
	time.Sleep(20 * time.Millisecond) // sleep: slow capacity enter is what this fake models
	return func() {}
}
func (delayedCapacity) Limited(time.Time) {}

func TestCapacityWaitReachesRecorder(t *testing.T) {
	rec := newRecorder(t)
	handler := RecordingMiddleware(rec)(CapacityMiddleware(delayedCapacity{})(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Omni-Queue-Ms") != "" {
			t.Error("internal timing leaked into headers")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	handler(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"synthetic","messages":[]}`)))
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(rec.Dir(), "exchanges.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		var ev struct {
			Type    string `json:"type"`
			QueueMs int64  `json:"queue_ms"`
		}
		if json.Unmarshal(line, &ev) == nil && ev.Type == "capacity" {
			found = true
			if ev.QueueMs < 20 {
				t.Fatalf("wait=%d", ev.QueueMs)
			}
		}
	}
	if !found {
		t.Fatal("missing capacity event")
	}
}
