package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// BreakerMiddleware keeps a wrapped agent's model calls to b. A call b refuses never
// leaves the machine: the agent gets an error in its provider's own shape, which it
// shows and doesn't retry. A call b admits is metered as its response passes through,
// by the counting rule native sessions use. A nil b is a pure passthrough.
//
// It goes after routing, so it sees the model a call is sent to, and inside the
// recorder, so a refusal is in the recording as the agent saw it.
func BreakerMiddleware(b *breaker.Breaker) RawMiddleware {
	if b == nil {
		return func(next RawHandler) RawHandler { return next }
	}
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			provider := ledger.ProviderFor(r.Method, r.URL.String())
			if provider == "" || r.Header.Get("Upgrade") != "" {
				next(w, r)
				return
			}
			var body []byte
			if r.Body != nil && r.Body != http.NoBody {
				var err error
				body, err = io.ReadAll(r.Body)
				r.Body.Close()
				if err != nil {
					warnf("proxy: failed reading request body for the circuit breaker: %v", err)
				}
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
			}
			ticket, trip := b.Admit(breaker.Request{Model: ledger.RequestedModel(body), Body: body})
			if trip != nil {
				writeTripped(w, provider, *trip)
				return
			}
			mw := &meterWriter{ResponseWriter: w, provider: provider}
			defer func() {
				resp, status := mw.finish()
				ticket.Done(status, resp, provider)
			}()
			next(mw, r)
		}
	}
}

// TrippedMessage is what a trip says to the agent, and so to the person reading it.
func TrippedMessage(t breaker.Trip) string {
	return fmt.Sprintf("omni circuit breaker: %s. Nothing was sent to the model. A person can let the session go on with `omni breaker clear %s`", t.Text, t.Session)
}

// writeTripped answers a refused call as its provider would refuse one, so each
// agent shows it as it shows any error. 400 is what neither Claude Code nor Codex
// retries, and x-should-retry says so to an SDK that reads it.
func writeTripped(w http.ResponseWriter, provider string, t breaker.Trip) {
	msg := TrippedMessage(t)
	var body any
	switch provider {
	case ledger.ProviderOpenAI:
		body = map[string]any{"error": map[string]any{
			"message": msg, "type": "invalid_request_error", "param": nil, "code": "omni_circuit_breaker",
		}}
	default:
		body = map[string]any{"type": "error", "error": map[string]any{
			"type": "invalid_request_error", "message": msg,
		}}
	}
	data, _ := json.Marshal(body)
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", fmt.Sprint(len(data)))
	h.Set(OmniErrorHeader, "circuit-breaker")
	h.Set("X-Should-Retry", "false")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write(data)
}

// meterWriter passes a response through to the agent and reads its usage on the
// side. The reading never holds up the agent: bytes go to the client first, and a
// reader that falls behind loses what it can't take, which makes the call one that
// can't be measured.
type meterWriter struct {
	http.ResponseWriter
	provider string

	status int
	feed   *usageFeed
}

func (m *meterWriter) WriteHeader(status int) {
	if m.status == 0 && status >= http.StatusOK {
		m.status = status
		if status < 300 {
			m.feed = newUsageFeed(m.provider, status)
		}
	}
	m.ResponseWriter.WriteHeader(status)
}

func (m *meterWriter) Write(p []byte) (int, error) {
	if m.status == 0 {
		m.WriteHeader(http.StatusOK)
	}
	n, err := m.ResponseWriter.Write(p)
	if m.feed != nil && n > 0 {
		m.feed.write(p[:n])
	}
	return n, err
}

func (m *meterWriter) Flush() {
	if f, ok := m.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (m *meterWriter) Unwrap() http.ResponseWriter { return m.ResponseWriter }

// finish is what the response said it used, and its status: 0 if none was sent.
func (m *meterWriter) finish() (ledger.Response, int) {
	if m.feed == nil {
		return ledger.Response{}, m.status
	}
	return m.feed.close(), m.status
}

// feedQueue is how many writes can wait for the usage reader.
const feedQueue = 1024

// usageFeed runs ledger.Parse over a response as it is written.
type usageFeed struct {
	ch      chan []byte
	done    chan ledger.Response
	once    sync.Once
	dropped bool
}

func newUsageFeed(provider string, status int) *usageFeed {
	f := &usageFeed{ch: make(chan []byte, feedQueue), done: make(chan ledger.Response, 1)}
	pr, pw := io.Pipe()
	go func() {
		for p := range f.ch {
			if _, err := pw.Write(p); err != nil {
				break
			}
		}
		pw.Close()
		for range f.ch {
		}
	}()
	go func() {
		resp := ledger.Parse(pr, provider, status)
		_, _ = io.Copy(io.Discard, pr)
		pr.Close()
		f.done <- resp
	}()
	return f
}

func (f *usageFeed) write(p []byte) {
	select {
	case f.ch <- slices.Clone(p):
	default:
		f.dropped = true
	}
}

func (f *usageFeed) close() ledger.Response {
	f.once.Do(func() { close(f.ch) })
	resp := <-f.done
	if f.dropped {
		// Some of what it said was lost, so what it used is a floor at best.
		resp.Flags = append(resp.Flags, ledger.FlagDroppedFrames)
		if resp.Tokens == (ledger.Tokens{}) {
			resp.Flags = append(resp.Flags, ledger.FlagNoUsage)
		}
	}
	return resp
}
