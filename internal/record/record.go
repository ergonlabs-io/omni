// Package record captures the request/response traffic omni's proxy forwards
// between a coding agent and its upstream API, writing it to disk as a
// session corpus for later analysis. This corpus is what adapter golden files
// and cache-regression checks are built against.
//
// Three invariants shape the whole package:
//
//   - Credential redaction is ON by default and is a positive opt-out only.
//     The corpus gets committed to testdata/; a leaked key in git history is
//     unrecoverable.
//   - Recording never breaks proxying. Every write path here is fail-open:
//     errors are logged to stderr and swallowed, never returned to a caller
//     in a way that could abort an in-flight response. Package record never
//     writes to stdout.
//   - Bodies stay verbatim, outside the index. The round-trip gate requires the
//     exact bytes off the wire, so a body is never re-encoded, and never
//     escaped into a JSON string where
//     jq, git diff, and a human reading testdata/ could no longer see it.
//     A response has its own file. A request repeats the whole conversation,
//     so it is stored as a delta and rebuilt byte for byte by
//     [sessionlog.RequestReader]. Everything *about* an exchange — headers,
//     status, timing — goes to the session's exchanges.jsonl index instead.
//     The one exception is an OAuth exchange in a redacted session, whose
//     bodies are the credential: they aren't stored at all, and the index says
//     so. A model call is always stored. Its bodies are verbatim except for
//     the device and account identifiers in its top-level metadata
//     (installation_id, metadata.user_id and the like), which a redacted
//     session replaces in place: see redactBody.
//
// Each model call also becomes a model_call item in the session log, which
// refers to those bodies and never holds them.
package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// exchangeLogName is the session's append-only index: one JSON object per
// line, two lines per exchange (a "request" event and a "response" event,
// each written as soon as its headers are known so a killed session still
// leaves an accurate partial index). It replaces the per-exchange
// NNN.request.headers.json / NNN.response.headers.json pair, which doubled
// the file count without ever being read on its own.
const exchangeLogName = "exchanges.jsonl"

// Recorder captures one agent session's traffic to a directory on disk. It is
// safe for concurrent use: multiple exchanges (HTTP requests) may be in
// flight at once, as they are for a real agent doing parallel tool calls.
type Recorder struct {
	dir         string
	agentName   string
	omniVersion string
	now         func() time.Time

	redact bool

	mu           sync.Mutex
	seq          int
	agentVersion string
	usage        usageTotals
	cache        ledger.CacheHistory
	closed       bool
	storeClosed  bool // jobs has been closed
	queuedBytes  int  // request body bytes waiting in jobs

	// logMu guards log and rows, and is deliberately separate from mu:
	// appending an index line must not contend with the sink goroutines
	// calling addUsage, and holding one lock while taking the other is what
	// would make that a deadlock rather than just contention.
	logMu    sync.Mutex
	log      *os.File
	rows     *os.File
	calls    *callLog // nil if the session log could not be opened
	requests *sessionlog.Requests
	host     LogHost
	fill     func(*event.SessionMeta)
	observe  func(string, http.Header, []byte) []event.Item

	startTime time.Time

	wg sync.WaitGroup // outstanding async response sinks, waited on by Close

	// jobs carries each request to storeRequests, the one goroutine that does
	// its disk work, in the order the requests arrived. It is closed by Close,
	// under mu. storeDone closes when the goroutine has drained it, and gaveUp if
	// Close stopped waiting for that, so a stalled store holds nothing up.
	jobs      chan storeJob
	storeDone chan struct{}
	gaveUp    chan struct{}
	giveUp    sync.Once
}

// requestQueue and requestQueueBytes bound what can wait for the store: how many
// jobs, and how many bytes of request bodies. They only fill if the disk stalls
// for a long time, and what is lost then is the request's body and index line,
// which the exchange's flags say.
const requestQueue = 4096

var requestQueueBytes = 256 << 20

// storeJob is a piece of disk work for storeRequests: a request's body, or an
// index line that has to follow it.
type storeJob func()

// Option configures a Recorder at construction time.
type Option func(*Recorder)

// WithRequestObserver observes main-thread model requests on the request store's
// goroutine, in arrival order. It must not retain or modify the body or headers.
// Returned items follow the request's model_call item in the session log.
func WithRequestObserver(observe func(string, http.Header, []byte) []event.Item) Option {
	return func(r *Recorder) { r.observe = observe }
}

// WithRedaction controls credential redaction: of recorded headers, of query
// parameters in recorded URLs, and of OAuth exchanges' bodies.
// Redaction is ON by default; this exists to let a caller turn it OFF
// explicitly. There is deliberately no way to disable redaction other than
// this explicit call: un-redaction is an explicit opt-in, never the default.
func WithRedaction(enabled bool) Option {
	return func(r *Recorder) { r.redact = enabled }
}

// WithAgentVersion records the agent's version string in the session's
// summary, when known at construction time. It can also be set later via
// [Recorder.SetAgentVersion].
func WithAgentVersion(v string) Option {
	return func(r *Recorder) { r.agentVersion = v }
}

// LogHost takes a new session's log and lease and returns the Log model calls go
// through, or nil to keep using the log as it is. The recorder goes on closing what
// it returns and then releasing the lease, whichever it was.
type LogHost func(event.SessionID, sessionlog.Log, sessionlog.Lease) sessionlog.Log

// WithLogHost puts something between the recorder and the session log, which is how
// a launch process makes itself the session's writer for anyone else who needs one.
func WithLogHost(host LogHost) Option {
	return func(r *Recorder) { r.host = host }
}

// WithSessionMeta fills in what a recorder can't know about its session. fill gets
// the meta with its ID and kind set, and may run more than once, because the ID can
// be taken.
func WithSessionMeta(fill func(*event.SessionMeta)) Option {
	return func(r *Recorder) { r.fill = fill }
}

// withClock overrides the time source, for tests.
func withClock(now func() time.Time) Option {
	return func(r *Recorder) { r.now = now }
}

// New creates a new session recording directory under baseDir and returns a
// Recorder writing into it.
//
// baseDir is taken as a parameter and used as-is: New does not resolve
// $OMNI_HOME or ~/.omni — that is internal/config's job. Callers pass
// "<omniHome>/sessions" (or an equivalent). baseDir is created if it does not
// exist.
//
// The session directory is named "<timestamp>-<agentName>", e.g.
// "2026-08-30T08-17-02-claude" (colons are filesystem-hostile, hence the
// hyphenated time format). omniVersion is recorded in the summary so a captured
// corpus can be traced back to the omni build that produced it.
func New(baseDir, agentName, omniVersion string, opts ...Option) (*Recorder, error) {
	if baseDir == "" {
		return nil, fmt.Errorf("record: baseDir must not be empty")
	}
	if agentName == "" {
		return nil, fmt.Errorf("record: agentName must not be empty")
	}

	r := &Recorder{
		agentName:   agentName,
		omniVersion: omniVersion,
		redact:      true, // on by default; see WithRedaction doc.
		now:         time.Now,
		jobs:        make(chan storeJob, requestQueue),
		storeDone:   make(chan struct{}),
		gaveUp:      make(chan struct{}),
	}
	for _, opt := range opts {
		opt(r)
	}

	r.startTime = r.now()

	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return nil, fmt.Errorf("record: creating session base directory: %w", err)
	}

	dir, requests, calls, err := createSession(baseDir, sessionDirName(r.startTime, agentName), agentName, r.fill, r.host)
	if err != nil {
		return nil, fmt.Errorf("record: creating session directory: %w", err)
	}
	r.dir, r.requests, r.calls = dir, requests, calls

	// The index is opened once and appended to for the life of the session.
	// Failing to open it is fail-open like every other write path here: the
	// bodies still land on disk, and the session loses its index rather than
	// its traffic.
	if f, ferr := os.OpenFile(filepath.Join(r.dir, exchangeLogName),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); ferr != nil {
		warnf("record: failed creating %s, exchange metadata will not be indexed: %v", exchangeLogName, ferr)
	} else {
		r.log = f
	}

	// The usage rows are fail-open in the same way: they can be rebuilt from
	// the bodies with [ledger.FromRecording].
	if f, ferr := os.OpenFile(filepath.Join(r.dir, ledger.RowsFile),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); ferr != nil {
		warnf("record: failed creating %s, usage rows will not be written: %v", ledger.RowsFile, ferr)
	} else {
		r.rows = f
	}

	// Write an initial summary immediately, so a session that crashes or is
	// killed before Close still leaves a trace of when it started and with
	// what agent. Close overwrites it with the final summary.
	if err := writeJSONFile(filepath.Join(r.dir, ledger.SummaryFile), r.meta(nil)); err != nil {
		warnf("record: failed writing initial %s: %v", ledger.SummaryFile, err)
	}

	go r.storeRequests()
	return r, nil
}

// sessionDirName formats the "<timestamp>-<agent>" directory name.
func sessionDirName(t time.Time, agent string) string {
	return t.Format("2006-01-02T15-04-05") + "-" + agent
}

// makeSessionDir creates baseDir/name, retrying with a numeric suffix on
// collision (e.g. two sessions for the same agent starting within the same
// second) rather than silently reusing an existing directory.
func makeSessionDir(baseDir, name string) (string, error) {
	path := filepath.Join(baseDir, name)
	if err := os.Mkdir(path, 0o700); err == nil {
		return path, nil
	} else if !os.IsExist(err) {
		return "", err
	}
	for i := 2; i < 1000; i++ {
		path = filepath.Join(baseDir, fmt.Sprintf("%s-%d", name, i))
		err := os.Mkdir(path, 0o700)
		if err == nil {
			return path, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("could not allocate a unique session directory under %q", baseDir)
}

// Dir returns the session's recording directory.
func (r *Recorder) Dir() string { return r.dir }

// Exchanges reports how many requests this session captured.
//
// It exists so a caller can tell the difference between a session that
// recorded a conversation and one that recorded nothing, which look
// identical from the outside: both leave a directory, a summary, and a
// zero exit status. Zero means no traffic ever reached omni.
func (r *Recorder) Exchanges() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq
}

// SetAgentVersion records the agent's version string, once known, for the
// final summary written by Close. Safe to call at any point before Close.
func (r *Recorder) SetAgentVersion(v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agentVersion = v
}

// Flush makes what the recording holds so far durable and brings its summary up to
// date, without ending it. A circuit breaker calls it when it trips, so what a session
// did up to the trip is on disk whatever happens to the process next. Responses still
// arriving go on being recorded.
func (r *Recorder) Flush() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	m := r.meta(nil)
	r.mu.Unlock()
	var errs []error
	r.logMu.Lock()
	for _, f := range []*os.File{r.log, r.rows} {
		if f != nil {
			errs = append(errs, f.Sync())
		}
	}
	r.logMu.Unlock()
	errs = append(errs, writeJSONFile(filepath.Join(r.dir, ledger.SummaryFile), m))
	return errors.Join(errs...)
}

// Exchange represents one in-flight request/response pair being recorded.
// Obtained from [Recorder.Begin].
type Exchange struct {
	r     *Recorder
	n     int
	start time.Time

	// provider is the wire format of a model call, or "" for other traffic.
	// ledgerCall holds the request so its decoding can wait for the background
	// goroutine: it is far too big to do on the way out.
	provider   string
	ledgerCall ledger.Call

	// withheld means this exchange's bodies stay off disk. See
	// [Recorder.withholdBody].
	withheld bool

	// call is this exchange's model_call item, as far as it is known when the
	// request begins. It is never written after Begin returns; BodyRef is not
	// in it, because the store has not necessarily got to the body yet.
	call event.ModelCall

	// ready closes once the store is done with the request, and ref is then
	// where its body went. See requestRef.
	ready chan struct{}
	ref   event.BlobRef
}

// requestRef is where the request's body is stored. It waits for the store, so
// it is for the goroutines that record the response, not for the proxy's path,
// and it gives up with "" if Close has.
func (e *Exchange) requestRef() event.BlobRef {
	select {
	case <-e.ready:
		return e.ref
	case <-e.r.gaveUp:
		select {
		case <-e.ready:
			return e.ref
		default:
			return ""
		}
	}
}

// Begin starts recording one request/response exchange. It returns an Exchange
// used to record the eventual response, and does nothing that waits on a disk:
// the request's body goes to the store, and its "request" line to the session's
// exchanges.jsonl, from a goroutine of the recorder's own, in arrival order, and
// a model call goes to the session log from there. A stalled or slow store
// therefore holds up recording and never the request, which Begin runs ahead of.
//
// Recording catches up when the store does. Only if the store has fallen far behind (see
// requestQueue) is one dropped, with FlagRequestDropped on its call and row and a warning.
//
// Begin is fail-open: if writing fails, it logs to
// stderr and returns an Exchange that safely no-ops for the rest of its
// lifetime. Callers never need to special-case recorder errors — recording
// failures must never affect the proxied request/response.
//
// body is the exact bytes of the request body, and must not change afterwards;
// header is the request's headers before any redaction (Begin redacts its own
// copy before writing).
func (r *Recorder) Begin(method, url string, header http.Header, body []byte) *Exchange {
	r.mu.Lock()
	r.seq++
	n := r.seq

	start := r.now()
	ex := &Exchange{r: r, n: n, start: start, provider: ledger.ProviderFor(method, url), ready: make(chan struct{})}
	if ex.provider != "" {
		ex.ledgerCall = r.cache.Track(ledger.Call{Seq: n, Session: filepath.Base(r.dir), Agent: r.agentName, Provider: ex.provider, Start: start, Request: body})
	}
	r.mu.Unlock()
	ex.withheld = r.withholdBody(ex.provider, url, body)

	chain := otherChain
	if ex.provider != "" {
		var readable bool
		ex.call.ThreadID, ex.call.ThreadKind, readable = classify(ex.provider, header, body)
		if !readable {
			ex.call.Flags = []string{ledger.FlagUnreadableRequest}
		}
		chain = chainFor(ex.call)
	}

	ev := exchangeEvent{
		Seq:      n,
		Type:     "request",
		Time:     start,
		Method:   method,
		URL:      r.redactURL(url),
		Header:   r.redactHeader(header),
		Withheld: ex.withheld && len(body) > 0,
	}
	if !r.enqueue(len(body), func() { r.storeRequest(ex, ev, body, chain) }) {
		warnf("record: exchange %03d: the request store is backed up, so this request is not recorded", n)
		ex.call.Flags = append(ex.call.Flags[:len(ex.call.Flags):len(ex.call.Flags)], ledger.FlagRequestDropped)
		close(ex.ready)
	}
	return ex
}

// enqueue hands a request to the store without waiting, and reports whether it
// was taken.
func (r *Recorder) enqueue(size int, job storeJob) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.storeClosed || r.queuedBytes+size > requestQueueBytes {
		return false
	}
	run := func() {
		defer func() {
			r.mu.Lock()
			r.queuedBytes -= size
			r.mu.Unlock()
		}()
		job()
	}
	select {
	case r.jobs <- run:
		r.queuedBytes += size
		return true
	default:
		return false
	}
}

// storeRequests does the disk work of each request, one at a time and in order,
// so that a thread's delta chain is built in the order its requests arrived.
func (r *Recorder) storeRequests() {
	defer close(r.storeDone)
	for job := range r.jobs {
		job()
	}
}

func (r *Recorder) storeRequest(ex *Exchange, ev exchangeEvent, body []byte, chain event.ThreadID) {
	defer close(ex.ready) // after ex.ref is set: that is what waiting for it means.

	var ref event.BlobRef
	if len(body) > 0 && !ex.withheld {
		var err error
		if ref, err = r.requests.PutRequest(chain, r.redactBody(body)); err != nil {
			warnf("record: exchange %03d: failed writing request body: %v", ex.n, err)
		}
	}
	ev.BodyRef = ref
	r.appendEvent(ev)

	if ex.provider != "" {
		call := ex.call
		call.BodyRef = ref
		var follow []event.Item
		if r.observe != nil && call.ThreadKind == event.ThreadMain {
			follow = r.observe(ex.provider, http.Header(ev.Header), body)
		}
		r.logCall(ex.n, call, body, follow...)
	}
	ex.ref = ref
}

// ResponseWriter returns an io.WriteCloser that records the response body as
// it streams through the proxy. status and header are the response's status
// line and headers as they are about to be sent to the client (header is
// used, among other things, to detect text/event-stream and choose the
// ".sse" vs ".json" file extension).
//
// The matching "response" line is appended to exchanges.jsonl here, when the
// headers are known rather than when the body finishes: that keeps the index
// accurate for a session killed mid-stream, and it makes the recorded
// ttfb_ms an actual time-to-first-byte for a streaming response.
//
// Writes to the returned writer never block the caller for long (they hand
// bytes to a background goroutine) and never return an error — a struggling
// or failed recorder degrades to dropping frames for this exchange, not to
// interrupting the proxied response. This is what "record in parallel with
// passthrough, never in front of it" means in practice.
//
// The caller must Close the returned writer exactly once, after the response
// body is fully copied (or the copy aborts), to flush and release resources.
// Close does not itself return interesting file errors — those are logged as
// they happen.
func (e *Exchange) ResponseWriter(status int, header http.Header) io.WriteCloser {
	r := e.r
	sse := isEventStream(header.Get("Content-Type"))
	ext := "json"
	if sse {
		ext = "sse"
	}

	bodyFile := exchangeFile(e.n, "response."+ext)
	if e.withheld {
		bodyFile = ""
	}
	at := r.now()
	line := exchangeEvent{
		Seq:      e.n,
		Type:     "response",
		Time:     at,
		Status:   status,
		TTFBMs:   at.Sub(e.start).Milliseconds(),
		Header:   r.redactHeader(header),
		BodyFile: bodyFile,
		Withheld: e.withheld,
	}
	// Behind its request's line, in the store's queue. If that is full, the
	// line is written here rather than lost, and may come first.
	if !r.enqueue(0, func() { r.appendEvent(line) }) {
		r.appendEvent(line)
	}

	var f *os.File
	if !e.withheld {
		var err error
		f, err = os.OpenFile(filepath.Join(r.dir, bodyFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			warnf("record: exchange %03d: failed creating response file: %v", e.n, err)
			f = nil // fall through: still track usage even if we can't persist bytes.
		}
	}

	call := e.ledgerCall
	call.Flags, call.Status, call.TTFB = e.call.Flags, status, at.Sub(e.start)
	call.ResponseStarted()
	var parse func(io.Reader) ledger.Response
	if e.provider != "" {
		parse = func(body io.Reader) ledger.Response { return ledger.Parse(body, e.provider, status) }
	}

	item := e.call
	item.Status = status
	if f != nil {
		item.ResponseRef = event.BlobRef(bodyFile)
	}

	r.wg.Add(1)
	return newAsyncSink(f, parse, func(res sinkResult) {
		defer r.wg.Done()
		if parse != nil {
			item.BodyRef = e.requestRef()
			row := r.finishCall(call, res)
			var todos []event.Item
			if f != nil && !res.dropped && !res.unwritten && status >= 200 && status < 300 {
				todos = todoItems(r.dir, bodyFile, e.n, e.provider)
			}
			r.logFinished(e.n, item, row, res, todos...)
		}
	}, r.now, e.n)
}

// CapacityWait records a limiter wait separately from the original request's
// arrival timestamp and headers. It is called before sending upstream, once.
// A separate additive index event also survives a response that never arrives.
func (e *Exchange) CapacityWait(wait time.Duration) {
	if e.provider == "" {
		return
	}
	e.ledgerCall.Queued = time.Duration(wait.Milliseconds()) * time.Millisecond
	e.ledgerCall.Sent = e.r.now()
	line := exchangeEvent{Seq: e.n, Type: "capacity", Time: e.ledgerCall.Sent, QueueMs: wait.Milliseconds()}
	if !e.r.enqueue(0, func() { e.r.appendEvent(line) }) {
		e.r.appendEvent(line)
	}
}

// finishCall records the usage of a model call whose response has ended, and
// returns its row.
func (r *Recorder) finishCall(call ledger.Call, res sinkResult) ledger.Row {
	r.addUsage(res.parsed.Tokens)

	latency := res.ended.Sub(call.Start)
	if res.dropped {
		call.Flags = append(call.Flags[:len(call.Flags):len(call.Flags)], ledger.FlagDroppedFrames)
	}
	row := call.Row(res.parsed, &latency)
	r.appendRow(row)
	return row
}

// logFinished updates a model call's item now its response has ended. Bytes the
// disk refused were still parsed, so the row can be right while the body on disk
// is short. The item is about the body, so it is flagged either way.
func (r *Recorder) logFinished(n int, item event.ModelCall, row ledger.Row, res sinkResult, follow ...event.Item) {
	item.Model = row.Model
	item.Flags = row.Flags
	if res.unwritten && !res.dropped {
		item.Flags = append(item.Flags[:len(item.Flags):len(item.Flags)], ledger.FlagDroppedFrames)
	}
	r.logCall(n, item, nil, follow...)
}

func (r *Recorder) addUsage(t ledger.Tokens) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.usage.InputTokens += known(t.Uncached)
	r.usage.OutputTokens += known(t.Output)
	r.usage.CacheCreationInputTokens += known(t.CacheWrite)
	r.usage.CacheReadInputTokens += known(t.CacheRead)
}

// known reads a count into a total, which can only count what it was told.
func known(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

// appendRow writes one line to usage.jsonl. Like appendEvent it is fail-open:
// a failure costs this session one row, never the proxied exchange.
func (r *Recorder) appendRow(row ledger.Row) {
	b, err := json.Marshal(row)
	if err != nil {
		warnf("record: exchange %03d: failed encoding usage row: %v", row.Seq, err)
		return
	}
	b = append(b, '\n')

	r.logMu.Lock()
	defer r.logMu.Unlock()
	if r.rows == nil {
		return // could not be opened, or the session is already closed.
	}
	if _, err := r.rows.Write(b); err != nil {
		warnf("record: exchange %03d: failed appending usage row: %v", row.Seq, err)
	}
}

// appendEvent writes one line to exchanges.jsonl. Like every other write
// here it is fail-open: an encoding or write failure costs this session one
// index line, never the proxied exchange.
func (r *Recorder) appendEvent(ev exchangeEvent) {
	b, err := json.Marshal(ev)
	if err != nil {
		warnf("record: exchange %03d: failed encoding %s event: %v", ev.Seq, ev.Type, err)
		return
	}
	b = append(b, '\n')

	r.logMu.Lock()
	defer r.logMu.Unlock()
	if r.log == nil {
		return // could not be opened, or the session is already closed.
	}
	if _, err := r.log.Write(b); err != nil {
		warnf("record: exchange %03d: failed appending %s event: %v", ev.Seq, ev.Type, err)
	}
}

// exchangeFile names an exchange's body file. It is a bare filename rather
// than a path because it is also what the index's body_file field carries,
// and that field must stay meaningful after the session directory is moved
// into testdata/.
func exchangeFile(n int, suffix string) string {
	return fmt.Sprintf("%03d.%s", n, suffix)
}

// Close finalizes the session: waits for any in-flight response recording to
// flush, closes the exchange index and usage rows, then writes the final meta.json
// (start/end time, exchange count, and the usage summary — including the
// cache_read_input_tokens totals that are our canary for prompt-cache health).
// Safe to call once; a second call is a no-op.
//
// Close should be called from the same defer that shuts down the proxy, so a
// session's corpus is guaranteed complete on process exit.
func (r *Recorder) Close() error {
	r.mu.Lock()
	if !r.storeClosed {
		r.storeClosed = true
		close(r.jobs)
	}
	r.mu.Unlock()
	// Closing runs on the way out of the agent, so a stalled store can't hold it:
	// what is still queued after callTimeout is not recorded.
	select {
	case <-r.storeDone:
	case <-time.After(callTimeout):
		r.giveUp.Do(func() {
			warnf("record: the request store did not drain in %s, so the requests still queued are not recorded", callTimeout)
			close(r.gaveUp)
		})
	}
	r.wg.Wait()

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	end := r.now()
	m := r.meta(&end)
	r.mu.Unlock()

	r.logMu.Lock()
	calls := r.calls
	r.calls = nil // later logCall calls become no-ops, like appendEvent's.
	if r.log != nil {
		if cerr := r.log.Close(); cerr != nil {
			warnf("record: closing %s: %v", exchangeLogName, cerr)
		}
		r.log = nil // later appendEvent calls become no-ops rather than panics.
	}
	if r.rows != nil {
		if cerr := r.rows.Close(); cerr != nil {
			warnf("record: closing %s: %v", ledger.RowsFile, cerr)
		}
		r.rows = nil
	}
	r.logMu.Unlock()

	calls.close()
	if cerr := r.requests.Close(); cerr != nil {
		warnf("record: closing request store: %v", cerr)
	}

	return writeJSONFile(filepath.Join(r.dir, ledger.SummaryFile), m)
}

// meta must be called with r.mu held, except from New (before any other
// goroutine can see r).
func (r *Recorder) meta(end *time.Time) sessionMeta {
	return sessionMeta{
		Format:       sessionlog.RecordingFormat,
		Agent:        r.agentName,
		AgentVersion: r.agentVersion,
		OmniVersion:  r.omniVersion,
		Redacted:     r.redact,
		StartTime:    r.startTime,
		EndTime:      end,
		Exchanges:    r.seq,
		Summary: summary{
			InputTokensTotal:              r.usage.InputTokens,
			OutputTokensTotal:             r.usage.OutputTokens,
			CacheCreationInputTokensTotal: r.usage.CacheCreationInputTokens,
			CacheReadInputTokensTotal:     r.usage.CacheReadInputTokens,
		},
	}
}

// sessionMeta is recording.json. Format comes first, so that it is what a reader
// meets first.
type sessionMeta struct {
	Format       int        `json:"format"`
	Agent        string     `json:"agent"`
	AgentVersion string     `json:"agent_version,omitempty"`
	OmniVersion  string     `json:"omni_version,omitempty"`
	Redacted     bool       `json:"redacted"`
	StartTime    time.Time  `json:"start_time"`
	EndTime      *time.Time `json:"end_time,omitempty"`
	Exchanges    int        `json:"exchanges"`
	Summary      summary    `json:"summary"`
}

// summary is the per-session usage rollup. cache_read_input_tokens is
// our canary that omni is not
// silently costing the user money: if it stays at zero across a multi-turn
// session, the prompt cache prefix is being invalidated somewhere.
//
// The classes don't overlap: as in [ledger.Tokens], input_tokens_total is
// uncached input on every provider. Calls with an unknown count add nothing,
// so usage.jsonl is where to look for a precise answer.
type summary struct {
	InputTokensTotal              int64 `json:"input_tokens_total"`
	OutputTokensTotal             int64 `json:"output_tokens_total"`
	CacheCreationInputTokensTotal int64 `json:"cache_creation_input_tokens_total"`
	CacheReadInputTokensTotal     int64 `json:"cache_read_input_tokens_total"`
}

// exchangeEvent is one line of exchanges.jsonl. Request-only and
// response-only fields share the struct and are omitempty, so a line stays
// readable and a consumer can filter on .type without a schema:
//
//	jq 'select(.type == "response" and .status != 200)' exchanges.jsonl
//
// Body bytes are deliberately absent — BodyFile and BodyRef say where they
// are. See the package doc's third invariant.
type exchangeEvent struct {
	Seq  int       `json:"seq"`
	Type string    `json:"type"` // "request" or "response"
	Time time.Time `json:"time"`

	// Request-only.
	Method string `json:"method,omitempty"`
	URL    string `json:"url,omitempty"`

	// Response-only. TTFBMs is measured from the request event, so for a
	// streamed response it is time-to-first-byte, not total duration.
	Status int   `json:"status,omitempty"`
	TTFBMs int64 `json:"ttfb_ms,omitempty"`

	Header map[string][]string `json:"header"`
	// BodyFile names a response's file, and BodyRef a request's record. A request
	// with no body has neither, and nor does a body that was withheld.
	BodyFile string        `json:"body_file,omitempty"`
	BodyRef  event.BlobRef `json:"body_ref,omitempty"`
	Withheld bool          `json:"body_withheld,omitempty"`
	QueueMs  int64         `json:"queue_ms,omitempty"`
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	// Through a temporary file and a rename, so a reader never sees the summary
	// half written: an unreadable summary then means a damaged one, not one being
	// rewritten. A folder that takes no new file still has its summary rewritten
	// in place, as recording never stops for the disk.
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return os.WriteFile(path, b, 0o600)
	}
	defer os.Remove(tmp.Name()) // gone after the rename; left only by a failure
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func warnf(format string, args ...any) {
	// stderr only. Package record must never write to stdout: any stdout byte
	// from omni corrupts the child TUI's display.
	fmt.Fprintf(os.Stderr, "omni: "+format+"\n", args...)
}
