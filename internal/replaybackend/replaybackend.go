// Package replaybackend is a fake model API for tests. It serves recorded
// responses, byte for byte, to requests it recognises by fingerprint, so a test
// can drive a proxy, a provider or a whole agent loop without a real model call.
//
// A Backend is an http.Handler, and the wire format is whatever was recorded,
// so Anthropic Messages and OpenAI Responses need no code of their own. Put one
// behind httptest.NewServer and point the code under test at its URL:
//
//	b, err := replaybackend.Load("testdata/tool-loop")
//	...
//	srv := httptest.NewServer(b)
//	defer srv.Close()
//
// A request the Backend doesn't recognise is answered with an error that says
// how it differs from the nearest recording, and is kept for [Backend.Misses],
// because the code under test may well swallow the error.
//
// Recordings can hold source code and credentials: bodies are never redacted
// beyond the device and account identifiers in a request's metadata.
// Fixtures that get committed must be synthetic or scrubbed.
package replaybackend

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// MissHeader is set on a miss, with the value "replay-miss". It is the proxy's
// mark for a response omni originated, so a miss seen through the proxy can't
// be mistaken for an upstream's own error.
const MissHeader = "X-Omni-Error"

// exchangeLogName is the index a recording keeps beside its body files.
const exchangeLogName = "exchanges.jsonl"

// volatileFields are the top-level request fields that change from run to run
// without changing what is being asked: agents put their session and install
// identifiers there. Fingerprints ignore them. stream stays in, because it
// decides the shape of the response.
var volatileFields = []string{"client_metadata", "metadata", "prompt_cache_key"}

// Exchange is one recorded request and the response to serve for it.
type Exchange struct {
	Method  string
	URL     string // the path and query matter; a scheme and host are ignored
	Request []byte // the request body

	Status   int // 0 means 200
	Header   http.Header
	Response []byte // the response body, verbatim, compressed if it was recorded so
	// Stall holds the connection open after Response until the client hangs up,
	// which is a stream going quiet partway through.
	Stall bool
}

// Miss is a request no recording matched.
type Miss struct {
	Method      string
	URL         string
	Fingerprint string
	Reason      string // how it differs from the nearest recording
}

func (m Miss) Error() string {
	return fmt.Sprintf("replay: no recorded response for %s %s (fingerprint %s): %s",
		m.Method, m.URL, m.Fingerprint, m.Reason)
}

// Backend serves recorded exchanges. It is safe for concurrent use.
//
// Exchanges with the same fingerprint are served in recorded order, so a
// recorded 429 and its successful retry replay as they happened. The last one
// then repeats, which is what a test of a looping agent needs.
type Backend struct {
	all []*entry

	mu       sync.Mutex
	byKey    map[string]*queue
	misses   []Miss
	script   []*entry // see Script
	scripted bool
	requests [][]byte
	respond  func(body []byte) Exchange // see Respond
}

type entry struct {
	Exchange
	target string // normalized method and URL
	canon  []byte // normalized request body
}

type queue struct {
	entries []*entry
	next    int
}

// New returns a Backend that serves exchanges.
func New(exchanges ...Exchange) *Backend {
	b := &Backend{byKey: map[string]*queue{}}
	for _, ex := range exchanges {
		e := &entry{Exchange: ex, target: target(ex.Method, ex.URL), canon: canonical(ex.Request)}
		b.all = append(b.all, e)

		key := fingerprint(e.target, e.canon)
		q := b.byKey[key]
		if q == nil {
			q = &queue{}
			b.byKey[key] = q
		}
		q.entries = append(q.entries, e)
	}
	return b
}

// Script returns a Backend that serves exchanges in order, whatever is asked, and
// keeps what was asked for [Backend.Requests]. It is for a request a test can't
// write down ahead of time, because it holds a temporary path or a command's
// timing. Anything past the last exchange is a miss.
func Script(exchanges ...Exchange) *Backend {
	b := New()
	b.scripted = true
	for _, ex := range exchanges {
		b.script = append(b.script, &entry{Exchange: ex})
	}
	return b
}

// Respond returns a Backend that works out each response from the request, and
// keeps what was asked for [Backend.Requests]. It is for a test long enough that
// which request comes when is what's being tested, so no script could be written
// down ahead of time. respond may be called concurrently.
func Respond(respond func(body []byte) Exchange) *Backend {
	b := New()
	b.respond = respond
	return b
}

// Requests returns the bodies a Script backend has received, in order.
func (b *Backend) Requests() [][]byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.requests)
}

// Load returns a Backend serving the recordings in dirs, each a session
// directory as omni writes it. An exchange with no response, left by a session
// killed mid-request, is skipped: there is nothing to serve for it.
func Load(dirs ...string) (*Backend, error) {
	var exchanges []Exchange
	for _, dir := range dirs {
		ex, err := loadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("replay: loading %s: %w", dir, err)
		}
		exchanges = append(exchanges, ex...)
	}
	if len(exchanges) == 0 {
		return nil, errors.New("replay: no answered exchanges to serve")
	}
	return New(exchanges...), nil
}

// indexEvent is the part of an index line replay reads.
type indexEvent struct {
	Seq      int         `json:"seq"`
	Type     string      `json:"type"`
	Method   string      `json:"method"`
	URL      string      `json:"url"`
	Status   int         `json:"status"`
	Header   http.Header `json:"header"`
	BodyFile string      `json:"body_file"`
	// BodyRef names a request stored as a delta. Older recordings have a
	// BodyFile instead.
	BodyRef event.BlobRef `json:"body_ref"`
}

func loadDir(dir string) ([]Exchange, error) {
	if err := sessionlog.CheckRecording(dir); err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(dir, exchangeLogName))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	requests := map[int]indexEvent{}
	responses := map[int]indexEvent{}
	// A line is one write, so a killed session can leave only the last one torn:
	// short, with no newline. That line is skipped. Any other line that does not
	// parse is damage, and an error.
	lines := bufio.NewReader(f)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w", exchangeLogName, err)
		}
		last := errors.Is(err, io.EOF)
		if len(bytes.TrimSpace(line)) > 0 {
			var ev indexEvent
			if jsonErr := json.Unmarshal(line, &ev); jsonErr != nil {
				if last {
					break // torn by a crash
				}
				return nil, fmt.Errorf("%s: %w", exchangeLogName, jsonErr)
			}
			switch ev.Type {
			case "request":
				requests[ev.Seq] = ev
			case "response":
				responses[ev.Seq] = ev
			}
		}
		if last {
			break
		}
	}

	// Index lines land in the order they were written, which for concurrent
	// exchanges isn't the order they began.
	var seqs []int
	for seq := range responses {
		if _, ok := requests[seq]; ok {
			seqs = append(seqs, seq)
		}
	}
	slices.Sort(seqs)

	bodies := sessionlog.NewRequestReader(dir)
	out := make([]Exchange, 0, len(seqs))
	for _, seq := range seqs {
		req, resp := requests[seq], responses[seq]
		reqBody, err := requestBody(dir, bodies, req)
		if err != nil {
			return nil, err
		}
		respBody, err := os.ReadFile(filepath.Join(dir, resp.BodyFile))
		if err != nil {
			return nil, err
		}
		out = append(out, Exchange{
			Method:   req.Method,
			URL:      req.URL,
			Request:  reqBody,
			Status:   resp.Status,
			Header:   resp.Header,
			Response: respBody,
		})
	}
	return out, nil
}

// requestBody reads a request from wherever its recording keeps it. One with no
// body has no record at all.
func requestBody(dir string, bodies *sessionlog.RequestReader, req indexEvent) ([]byte, error) {
	switch {
	case req.BodyRef != "":
		return bodies.Get(req.BodyRef)
	case req.BodyFile != "":
		return os.ReadFile(filepath.Join(dir, req.BodyFile))
	}
	return nil, nil
}

// Misses returns the requests that matched nothing, in arrival order. A test
// should check it is empty when the code under test can absorb an error.
func (b *Backend) Misses() []Miss {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.misses)
}

// ServeHTTP answers r from the recordings.
func (b *Backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "replay: reading request: "+err.Error(), http.StatusBadRequest)
		return
	}

	tgt, canon := target(r.Method, r.URL.String()), canonical(body)
	key := fingerprint(tgt, canon)
	e := b.take(key, body)
	if e == nil {
		b.serveMiss(w, Miss{
			Method:      r.Method,
			URL:         r.URL.String(),
			Fingerprint: key,
			Reason:      b.diagnose(tgt, canon),
		})
		return
	}

	h := w.Header()
	for k, v := range e.Header {
		h[k] = slices.Clone(v)
	}
	// A recording that stopped early has fewer bytes than it declared.
	h.Del("Content-Length")
	// net/http would sniff a type for a response recorded without one, as the
	// Codex backend's streams are.
	if _, ok := h["Content-Type"]; !ok {
		h["Content-Type"] = nil
	}

	status := e.Status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	writeFrames(w, e.Response)
	if e.Stall {
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
}

// take returns the next exchange for key, or nil if there is none.
func (b *Backend) take(key string, body []byte) *entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.respond != nil {
		b.requests = append(b.requests, body)
		// Not under the lock: a responder can hold one session's request back to see what
		// the others do.
		b.mu.Unlock()
		defer b.mu.Lock()
		return &entry{Exchange: b.respond(body)}
	}
	if b.scripted {
		b.requests = append(b.requests, body)
		if len(b.script) == 0 {
			return nil
		}
		e := b.script[0]
		b.script = b.script[1:]
		return e
	}
	q := b.byKey[key]
	if q == nil {
		return nil
	}
	e := q.entries[min(q.next, len(q.entries)-1)]
	q.next++
	return e
}

func (b *Backend) serveMiss(w http.ResponseWriter, m Miss) {
	b.mu.Lock()
	b.misses = append(b.misses, m)
	b.mu.Unlock()

	// The shape parses as an error in both APIs, and a 4xx isn't retried, so a
	// miss fails a test at once instead of through a client's backoff.
	var body struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	body.Type = "error"
	body.Error.Type = "replay_miss"
	body.Error.Message = m.Error()
	out, err := json.Marshal(body)
	if err != nil {
		http.Error(w, m.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(MissHeader, "replay-miss")
	w.WriteHeader(http.StatusNotFound)
	w.Write(out)
}

// diagnose says how a request differs from the recording closest to it.
func (b *Backend) diagnose(tgt string, canon []byte) string {
	const context, width = 20, 60

	var nearest *entry
	shared := -1
	for _, e := range b.all {
		if e.target != tgt {
			continue
		}
		if n := commonPrefix(e.canon, canon); n > shared {
			nearest, shared = e, n
		}
	}
	if nearest == nil {
		return fmt.Sprintf("nothing was recorded for this method and URL; recorded: %q", b.targets())
	}
	start := max(0, shared-context)
	return fmt.Sprintf("body differs from the nearest recording at normalized byte %d: got %q, recorded %q",
		shared, excerpt(canon, start, width), excerpt(nearest.canon, start, width))
}

// targets lists the distinct method and URL pairs on record.
func (b *Backend) targets() []string {
	var out []string
	for _, e := range b.all {
		if !slices.Contains(out, e.target) {
			out = append(out, e.target)
		}
	}
	return out
}

func commonPrefix(a, b []byte) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

func excerpt(b []byte, start, width int) []byte {
	return b[start:min(start+width, len(b))]
}

// writeFrames writes body, flushing after each SSE frame so a client sees a
// stream arrive as frames rather than in one read. It goes by the bytes, not by
// the Content-Type, because some streams are recorded without one. A gzipped
// stream has no frames to find and arrives whole.
func writeFrames(w http.ResponseWriter, body []byte) {
	rc := http.NewResponseController(w)
	for len(body) > 0 {
		n := frameEnd(body)
		if _, err := w.Write(body[:n]); err != nil {
			return // the client went away
		}
		body = body[n:]
		if len(body) > 0 {
			rc.Flush()
		}
	}
}

// frameEnd returns the length of the first SSE frame in b, or len(b) if b holds
// no frame boundary.
func frameEnd(b []byte) int {
	end := len(b)
	if i := bytes.Index(b, []byte("\n\n")); i >= 0 {
		end = i + 2
	}
	// Only the part before the first LF boundary, or this rescans the whole
	// stream for every frame.
	if i := bytes.Index(b[:end], []byte("\r\n\r\n")); i >= 0 {
		end = i + 4
	}
	return end
}

// fingerprint identifies a normalized request. Headers are left out: they hold
// credentials and client versions, not the question being asked.
func fingerprint(target string, canon []byte) string {
	h := sha256.New()
	h.Write([]byte(target))
	h.Write([]byte{'\n'})
	h.Write(canon)
	return hex.EncodeToString(h.Sum(nil))
}

// target normalizes a method and URL: the host goes, because a replay server
// isn't where the recording was made, and query parameters are sorted.
func target(method, rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return method + " " + rawURL
	}
	s := method + " " + u.EscapedPath()
	if q := u.Query().Encode(); q != "" {
		s += "?" + q
	}
	return s
}

// canonical normalizes a request body: JSON gets sorted keys and no whitespace,
// and loses volatileFields. Numbers keep their spelling. Anything that isn't a
// single JSON value, such as a compressed body, is compared as it stands.
func canonical(body []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return body
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return body
	}
	if obj, ok := v.(map[string]any); ok {
		for _, f := range volatileFields {
			delete(obj, f)
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return body
	}
	return out
}
