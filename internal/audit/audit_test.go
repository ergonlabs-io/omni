package audit

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

var ctx = context.Background()

const (
	bodyText   = "MERGE-THE-SECRET-PLAN-PLEASE"
	titleText  = "run rm -rf TOPSECRETDIR"
	reasonText = "the agent says it needs TOPSECRETDIR"
	fakeKey    = "sk-ant-api03-FAKEFAKEFAKEFAKE1234"
)

// collector is a test OTLP endpoint.
type collector struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
	status int
	hit    chan struct{} // one token per request, whatever the answer
}

func newCollector(t *testing.T) *collector {
	c := &collector{status: 200, hit: make(chan struct{}, 1000)}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		if r.Header.Get("Content-Type") != "application/json" || r.URL.Path != "/v1/logs" {
			c.status = 400
		}
		if c.status == 200 {
			c.bodies = append(c.bodies, string(b))
		}
		w.WriteHeader(c.status)
		select {
		case c.hit <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(c.Close)
	return c
}

func (c *collector) url() string { return c.URL + "/v1/logs" }
func (c *collector) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.bodies, "\n")
}

// waitHit returns once the collector has been asked for something.
func (c *collector) waitHit(t *testing.T) {
	t.Helper()
	select {
	case <-c.hit:
	case <-time.After(10 * time.Second):
		t.Fatal("the collector was never asked")
	}
}
func (c *collector) set(status int) { c.mu.Lock(); c.status = status; c.mu.Unlock() }

type otlpRequest struct {
	ResourceLogs []struct {
		Resource struct {
			Attributes []attr `json:"attributes"`
		} `json:"resource"`
		ScopeLogs []struct {
			LogRecords []struct {
				Body       struct{ StringValue string } `json:"body"`
				Attributes []attr                       `json:"attributes"`
			} `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}
type attr struct {
	Key   string         `json:"key"`
	Value map[string]any `json:"value"`
}

// records reads every log record the collector got, as kind -> attributes.
func (c *collector) records(t *testing.T) []map[string]any {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []map[string]any
	for _, b := range c.bodies {
		var req otlpRequest
		if err := json.Unmarshal([]byte(b), &req); err != nil {
			t.Fatalf("collector got %q: %v", b, err)
		}
		for _, rl := range req.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, r := range sl.LogRecords {
					m := map[string]any{"kind": r.Body.StringValue}
					for _, a := range r.Attributes {
						for _, v := range a.Value {
							m[a.Key] = v
						}
					}
					out = append(out, m)
				}
			}
		}
	}
	return out
}

func i64(n int64) *int64 { return &n }

// world is a store with two sessions that talked, and everything the trail covers
// on their logs.
type world struct {
	store sessionlog.Store
	root  string
}

func newWorld(t *testing.T) *world {
	root := t.TempDir()
	w := &world{store: sessionlog.NewStore(root), root: root}
	return w
}

func (w *world) session(t *testing.T, id string, items ...event.Body) {
	t.Helper()
	l, lease, err := w.store.Create(ctx, event.SessionMeta{ID: event.SessionID(id), Kind: "native", ProjectID: "prj_shop"})
	if err != nil {
		t.Fatal(err)
	}
	for n, b := range items {
		if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: event.ItemID(id + "-" + string(rune('a'+n))), Version: event.Version, Body: b}); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	lease.Release()
}

func trailItems() []event.Body {
	body := json.RawMessage(`{"text":"` + bodyText + `"}`)
	return []event.Body{
		event.PeerMessage{From: "ses_a", Type: "ask", Body: body, Authority: "session", Hop: 1},
		event.ApprovalRequest{ApprovalID: "apr_1", Title: titleText, Justification: reasonText, Subject: event.Subject{Type: "tool", Tool: "bash", Command: "rm -rf TOPSECRETDIR"}, ReasonCode: "policy"},
		event.ApprovalDecision{ApprovalID: "apr_1", Decision: event.AllowOnce, By: "7:omni-cli:ab12"},
		event.ApprovalDecision{ApprovalID: "apr_2", Decision: event.RejectOnce, By: "omni", IsAutomatic: true},
		event.Taint{Reason: "read a page that said " + reasonText, Source: "https://example.test/p?token=hunter2", By: event.TaintPage},
		event.Notice{Level: "error", Code: "message_refused", Text: "message refused: hop 9 " + bodyText},
		event.Usage{Scope: "turn", Models: []event.ModelUsage{{Provider: "anthropic", Model: "claude-test", InputTokens: i64(1200), OutputTokens: i64(30)}},
			Cost: &event.Cost{Amount: 0.04, Currency: "USD", Basis: "list"}},
	}
}

// freshState is a state file for a trail that began before anything in the test.
func freshState(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(p, []byte(`{"sinceMs":1,"seqs":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func runTap(t *testing.T, w *world, x *Exporter, content bool, state string, ids ...string) {
	t.Helper()
	tap := NewTap(w.store, x, content, state, t.Logf, nil)
	idle := tapIdle(tap)
	for _, id := range ids {
		tap.Touched(event.SessionID(id))
	}
	rctx, cancel := context.WithCancel(ctx)
	go tap.Run(rctx)
	waitIdle(t, idle)
	cancel()
	tap.Wait()
}

// tapIdle makes the tap say, on the returned channel, that it has read everything it was
// told about. Call it before the tap runs, and touch the sessions before Run starts, so
// that a read can't finish between two touches.
func tapIdle(tap *Tap) <-chan struct{} {
	ch := make(chan struct{}, 1)
	tap.drained = func() {
		tap.mu.Lock()
		n := len(tap.dirty)
		tap.mu.Unlock()
		if n == 0 {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	return ch
}

func waitIdle(t *testing.T, idle <-chan struct{}) {
	t.Helper()
	select {
	case <-idle:
	case <-time.After(10 * time.Second):
		t.Fatal("the tap never finished reading")
	}
}

func newExporter(t *testing.T, o Options) *Exporter {
	t.Helper()
	if o.Backoff == 0 {
		o.Backoff = time.Millisecond
	}
	if o.MaxBackoff == 0 {
		o.MaxBackoff = 5 * time.Millisecond
	}
	if o.FlushEvery == 0 {
		o.FlushEvery = 10 * time.Millisecond
	}
	if o.Logf == nil {
		o.Logf = func(f string, a ...any) { t.Logf(f, a...) }
	}
	x, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func readFiles(t *testing.T, dir string) (string, []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	var names []string
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
		names = append(names, e.Name())
	}
	return all.String(), names
}

func TestEventsReachACollectorAndJSONLFiles(t *testing.T) {
	w := newWorld(t)
	w.session(t, "ses_b", trailItems()...)
	c := newCollector(t)
	dir := filepath.Join(t.TempDir(), "audit")
	x := newExporter(t, Options{Settings: Settings{OTLPEndpoint: c.url(), JSONLDir: dir}, Device: "priya-mac"})
	runTap(t, w, x, false, freshState(t), "ses_b")
	if err := x.Close(ctx); err != nil {
		t.Fatal(err)
	}

	got := map[string]map[string]any{}
	for _, r := range c.records(t) {
		got[r["kind"].(string)] = r
	}
	for _, kind := range []Kind{MessageSent, MessageDelivered, MessageRefused, ApprovalAsked, ApprovalGranted, ApprovalDenied, SessionTainted, ModelCost} {
		r, ok := got[string(kind)]
		if !ok {
			t.Fatalf("no %s at the collector; got %v", kind, got)
		}
		if r["omni.device"] != "priya-mac" {
			t.Errorf("%s: device %v", kind, r["omni.device"])
		}
	}
	if d := got["message.delivered"]; d["omni.session"] != "ses_b" || d["omni.peer"] != "ses_a" || d["omni.project"] != "prj_shop" || d["omni.bytes"] == nil {
		t.Errorf("delivered = %v", d)
	}
	if s := got["message.sent"]; s["omni.session"] != "ses_a" || s["omni.peer"] != "ses_b" || s["omni.channel"] != "ses_a~ses_b" {
		t.Errorf("sent = %v", s)
	}
	cost := got["model.cost"]
	if cost["omni.cost.amount"] != 0.04 || cost["gen_ai.usage.input_tokens"] != "1200" || cost["gen_ai.request.model"] != "claude-test" {
		t.Errorf("cost = %v", cost)
	}
	if got["session.tainted"]["omni.taint.kind"] != "page" {
		t.Errorf("taint = %v", got["session.tainted"])
	}
	if d := got["approval.denied"]; d["omni.automatic"] != true {
		t.Errorf("denied = %v", d)
	}

	text, names := readFiles(t, dir)
	if len(names) != 1 || !strings.HasSuffix(names[0], ".jsonl") {
		t.Fatalf("files %v", names)
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 8 {
		t.Fatalf("%d lines in the file, want 8:\n%s", len(lines), text)
	}
	for _, l := range lines {
		var ev Event
		if err := json.Unmarshal([]byte(l), &ev); err != nil || ev.Kind == "" || ev.TimeMs == 0 || ev.Device != "priya-mac" {
			t.Errorf("bad line %q: %v", l, err)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, names[0])); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
}

func TestContentIsExcludedUnlessTheOrgOptsIn(t *testing.T) {
	words := []string{bodyText, "TOPSECRETDIR", reasonText, "hunter2"}
	for _, include := range []bool{false, true} {
		w := newWorld(t)
		w.session(t, "ses_b", trailItems()...)
		c := newCollector(t)
		dir := t.TempDir()
		x := newExporter(t, Options{Settings: Settings{OTLPEndpoint: c.url(), JSONLDir: dir, IncludeContent: include}})
		runTap(t, w, x, include, freshState(t), "ses_b")
		x.Close(ctx)
		files, _ := readFiles(t, dir)
		sinks := map[string]string{"collector": c.all(), "file": files}
		if sinks["collector"] == "" || sinks["file"] == "" {
			t.Fatal("a sink got nothing")
		}
		for name, text := range sinks {
			for _, word := range words[:3] {
				if has := strings.Contains(text, word); has != include {
					t.Errorf("include=%v: %s holds %q: %v", include, name, word, has)
				}
			}
			// A secret in a URL is gone either way.
			if strings.Contains(text, "hunter2") {
				t.Errorf("include=%v: %s holds a token from a URL", include, name)
			}
		}
	}
}

func TestExporterEmptiesContentItWasNotAskedFor(t *testing.T) {
	dir := t.TempDir()
	x := newExporter(t, Options{Settings: Settings{JSONLDir: dir}})
	x.Emit(Event{TimeMs: 1, Kind: MessageSent, Session: "s", Content: bodyText})
	x.Close(ctx)
	if text, _ := readFiles(t, dir); strings.Contains(text, bodyText) || !strings.Contains(text, "message.sent") {
		t.Errorf("file = %q", text)
	}
}

func TestSecretsAreRedactedFromEveryField(t *testing.T) {
	dir := t.TempDir()
	x := newExporter(t, Options{Settings: Settings{JSONLDir: dir, IncludeContent: true},
		Redact: func(s string) string { return strings.ReplaceAll(s, "KNOWN-FAKE-SECRET", "[REDACTED]") }})
	x.Emit(Event{TimeMs: 1, Kind: SessionTainted, Session: "s", TaintSource: "https://u:pw@example.test/x?api_key=abc123&page=2",
		Content: "key " + fakeKey + " and KNOWN-FAKE-SECRET and Authorization: Bearer abcdefgh12345678", Peer: "KNOWN-FAKE-SECRET"})
	x.Close(ctx)
	text, _ := readFiles(t, dir)
	for _, leak := range []string{fakeKey, "KNOWN-FAKE-SECRET", "abc123", "u:pw", "abcdefgh12345678"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q leaked: %s", leak, text)
		}
	}
	if !strings.Contains(text, "page=2") || !strings.Contains(text, "example.test") {
		t.Errorf("redacted more than it had to: %s", text)
	}
}

func TestADownCollectorNeitherBlocksNorGoesUncounted(t *testing.T) {
	c := newCollector(t)
	c.set(503)
	var mu sync.Mutex
	var logs []string
	x := newExporter(t, Options{Settings: Settings{OTLPEndpoint: c.url(), BufferEvents: 5}, Attempts: 3,
		Logf: func(f string, a ...any) { mu.Lock(); logs = append(logs, strings.TrimSpace(f)); mu.Unlock() }})
	start := time.Now()
	for i := range 20000 {
		x.Emit(Event{TimeMs: int64(i + 1), Kind: ModelCost, Session: "s"})
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("20000 Emits took %v with the collector down", d)
	}
	for deadline := time.Now().Add(5 * time.Second); x.Dropped() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	if x.Dropped() == 0 {
		t.Fatal("nothing counted as dropped")
	}
	x.Close(ctx)
	if x.Exported() != 0 {
		t.Errorf("exported %d to a collector that refused them", x.Exported())
	}
	if x.Dropped()+x.Exported() != 20000 {
		t.Errorf("dropped %d + exported %d != 20000", x.Dropped(), x.Exported())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) == 0 || !strings.Contains(logs[0], "dropped") {
		t.Errorf("no warning logged: %v", logs)
	}
}

func TestACollectorThatComesBackGetsTheBacklog(t *testing.T) {
	c := newCollector(t)
	c.set(503)
	x := newExporter(t, Options{Settings: Settings{OTLPEndpoint: c.url()}, Attempts: 1000})
	x.Emit(Event{TimeMs: 1, Kind: ModelCost, Session: "s"})
	c.waitHit(t) // the first attempt has failed
	c.set(200)
	deadline := time.Now().Add(5 * time.Second)
	for x.Exported() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond) // sleep: poll interval inside a deadline-bounded loop
	}
	x.Close(ctx)
	if x.Exported() != 1 || x.Dropped() != 0 {
		t.Errorf("exported %d dropped %d", x.Exported(), x.Dropped())
	}
}

func TestClosingFlushesWhatIsQueued(t *testing.T) {
	c := newCollector(t)
	x := newExporter(t, Options{Settings: Settings{OTLPEndpoint: c.url()}, FlushEvery: time.Hour})
	for i := range 7 {
		x.Emit(Event{TimeMs: int64(i + 1), Kind: ModelCost, Session: "s"})
	}
	x.Close(ctx)
	if n := len(c.records(t)); n != 7 {
		t.Errorf("%d records at the collector", n)
	}
	x.Emit(Event{TimeMs: 1, Kind: ModelCost, Session: "s"}) // after Close: counted, no panic
	if x.Dropped() != 1 {
		t.Errorf("dropped %d", x.Dropped())
	}
}

func TestClosingWithTheCollectorDownReturnsInTime(t *testing.T) {
	c := newCollector(t)
	c.set(503)
	x := newExporter(t, Options{Settings: Settings{OTLPEndpoint: c.url()}, Attempts: 1000, Backoff: time.Hour, MaxBackoff: time.Hour})
	x.Emit(Event{TimeMs: 1, Kind: ModelCost, Session: "s"})
	c.waitHit(t) // the first attempt has failed, and the next is an hour away
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	x.Close(short)
	if time.Since(start) > 3*time.Second {
		t.Errorf("Close took %v", time.Since(start))
	}
	if x.Dropped() != 1 {
		t.Errorf("dropped %d", x.Dropped())
	}
}

func TestFilesRotateBySizeAndByDay(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	now := time.Date(2026, 11, 1, 23, 0, 0, 0, time.UTC)
	x := newExporter(t, Options{Settings: Settings{JSONLDir: dir, JSONLRotateBytes: 100, JSONLDaily: true}, Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }})
	for i := range 6 {
		x.Emit(Event{TimeMs: int64(i + 1), Kind: ModelCost, Session: "s"})
		for deadline := time.Now().Add(5 * time.Second); x.Exported() < uint64(i+1) && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond) // sleep: poll interval inside a deadline-bounded loop; one batch each
		}
	}
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	x.Emit(Event{TimeMs: 9, Kind: ModelCost, Session: "s"})
	x.Close(ctx)
	_, names := readFiles(t, dir)
	var day1, day2 int
	for _, n := range names {
		switch {
		case strings.HasPrefix(n, "audit-2026-11-01."):
			day1++
		case strings.HasPrefix(n, "audit-2026-11-02."):
			day2++
		}
	}
	if day1 < 2 || day2 != 1 {
		t.Errorf("files %v", names)
	}
	text, _ := readFiles(t, dir)
	if n := strings.Count(text, "\n"); n != 7 {
		t.Errorf("%d lines", n)
	}
}

func TestARestartExportsNothingTwiceAndCatchesUp(t *testing.T) {
	w := newWorld(t)
	w.session(t, "ses_b", trailItems()...)
	state := freshState(t)
	dir := t.TempDir()
	run := func(first bool) {
		x := newExporter(t, Options{Settings: Settings{JSONLDir: dir}})
		tap := NewTap(w.store, x, false, state, t.Logf, nil)
		idle := tapIdle(tap)
		if first {
			tap.Touched("ses_b")
		}
		rctx, cancel := context.WithCancel(ctx)
		go tap.Run(rctx)
		if first {
			waitIdle(t, idle)
		}
		cancel()
		tap.Wait()
		x.Close(ctx)
	}
	run(true)
	run(false)
	text, _ := readFiles(t, dir)
	if n := strings.Count(text, "\n"); n != 8 {
		t.Errorf("%d lines after a restart, want 8", n)
	}
	// While the daemon was down, the session went on.
	l, err := w.store.Open(ctx, "ses_b")
	if err != nil {
		t.Fatal(err)
	}
	lease, err := w.store.Acquire(ctx, "ses_b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(ctx, lease.Epoch(), event.Item{ID: "later", Version: event.Version, Body: event.Taint{Source: "x", By: event.TaintFile}}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	lease.Release()
	run(false)
	text, _ = readFiles(t, dir)
	if n := strings.Count(text, "\n"); n != 9 || strings.Count(text, `"taintedBy":"file"`) != 1 {
		t.Errorf("%d lines after catching up, want 9", n)
	}
}

func TestSessionsFromBeforeTheTrailBeganAreNotBackfilled(t *testing.T) {
	w := newWorld(t)
	w.session(t, "ses_old", trailItems()...)
	dir := t.TempDir()
	x := newExporter(t, Options{Settings: Settings{JSONLDir: dir}})
	// The trail begins a minute from now by the tap's clock, after the session was made.
	later := func() time.Time { return time.Now().Add(time.Minute) }
	tap := NewTap(w.store, x, false, filepath.Join(t.TempDir(), "state"), t.Logf, later)
	idle := tapIdle(tap)
	tap.Touched("ses_old")
	rctx, cancel := context.WithCancel(ctx)
	go tap.Run(rctx)
	waitIdle(t, idle) // the tap has looked at the session and decided
	cancel()
	tap.Wait()
	x.Close(ctx)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		text, _ := readFiles(t, dir)
		t.Errorf("history was exported: %s", text)
	}
}

func TestADirectoryThatCantBeUsedIsReportedAtStart(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, []byte("x"), 0o600)
	if _, err := New(Options{Settings: Settings{JSONLDir: filepath.Join(f, "sub")}}); err == nil {
		t.Error("a directory under a file was accepted")
	}
}

// A touch that arrives with the stop is read, not lost. Both are ready when Run starts,
// and select takes either first, so this runs it many times: with the touch read under
// the stopped context, which fails every read, about half the runs export nothing.
func TestATouchThatArrivesWithTheStopIsStillRead(t *testing.T) {
	w := newWorld(t)
	w.session(t, "ses_b", trailItems()...)
	for i := range 40 {
		dir := t.TempDir()
		x := newExporter(t, Options{Settings: Settings{JSONLDir: dir}})
		tap := NewTap(w.store, x, false, freshState(t), t.Logf, nil)
		tap.Touched("ses_b")
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		tap.Run(stopped)
		x.Close(ctx)
		if text, _ := readFiles(t, dir); text == "" {
			t.Fatalf("run %d: a touch that came with the stop was never read", i)
		}
	}
}

// cancelOnGet is a store that stops the run the first time a session is looked up: the
// stop lands while the tap is in the middle of reading what was touched.
type cancelOnGet struct {
	sessionlog.Store
	cancel func()
	once   sync.Once
}

func (s *cancelOnGet) Get(ctx context.Context, id event.SessionID) (event.SessionMeta, error) {
	s.once.Do(s.cancel)
	return s.Store.Get(ctx, id)
}

func TestAStopInTheMiddleOfAReadLosesNothing(t *testing.T) {
	w := newWorld(t)
	w.session(t, "ses_b", trailItems()...)
	w.session(t, "ses_c", trailItems()...)
	dir := t.TempDir()
	x := newExporter(t, Options{Settings: Settings{JSONLDir: dir}})
	rctx, cancel := context.WithCancel(ctx)
	store := &cancelOnGet{Store: w.store, cancel: cancel}
	tap := NewTap(store, x, false, freshState(t), t.Logf, nil)
	tap.Touched("ses_b")
	tap.Touched("ses_c")
	tap.Run(rctx)
	x.Close(ctx)
	text, _ := readFiles(t, dir)
	for _, id := range []string{"ses_b", "ses_c"} {
		if !strings.Contains(text, id) {
			t.Errorf("%s's events were lost to a stop in the middle of a read", id)
		}
	}
}
