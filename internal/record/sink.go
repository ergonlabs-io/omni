package record

import (
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/ledger"
)

// usageTotals holds the session-wide token counts for the session summary.
// cache_read_input_tokens is the field internal-docs/05-constraints.md §1
// calls "our canary that omni is not silently costing the user money."
type usageTotals struct {
	InputTokens              int64
	OutputTokens             int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
}

// sinkResult is what an asyncSink knows once its response has been processed.
type sinkResult struct {
	parsed  ledger.Response
	dropped bool // bytes were lost, so parsed may be wrong
	// unwritten means the disk refused bytes after they reached the parser, so
	// parsed is right but the body on disk is short.
	unwritten bool
	ended     time.Time // when the caller finished copying the response
}

// asyncSink is an io.WriteCloser that records response bytes to disk on a
// background goroutine, so a slow or failing disk never adds latency to (or
// aborts) the proxied response copy in front of it.
//
// Write never blocks meaningfully and never returns an error: bytes are
// handed to a buffered channel and, if the background goroutine is falling
// behind, dropped (with a single rate-limited warning) rather than applying
// backpressure to the caller. This is the concrete shape of "record in
// parallel with passthrough, never in front of it" (internal-docs/05 §2) and
// of the fail-open failure policy for record-only mode (internal-docs/05 §5).
type asyncSink struct {
	ch   chan []byte
	done chan struct{}
	now  func() time.Time

	dropped atomic.Bool
	ended   time.Time // set by Close before ch closes, read after

	warnOnce sync.Once
	exchange int
}

// newAsyncSink starts the background writer. f may be nil (e.g. the file
// could not be created) — bytes are then discarded on disk but usage parsing
// still runs, so the cache-hit canary keeps working even under a broken
// filesystem. parse may be nil if the response isn't worth reading. onDone is
// called exactly once, from a background goroutine, after parse has finished.
func newAsyncSink(f *os.File, parse func(io.Reader) ledger.Response, onDone func(sinkResult), now func() time.Time, exchange int) *asyncSink {
	s := &asyncSink{
		ch:       make(chan []byte, 64),
		done:     make(chan struct{}),
		now:      now,
		exchange: exchange,
	}
	go s.run(f, parse, onDone, exchange)
	return s
}

func (s *asyncSink) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	cp := append([]byte(nil), p...)
	select {
	case s.ch <- cp:
	default:
		s.dropped.Store(true)
		s.warnOnce.Do(func() {
			warnf("record: exchange %03d: recorder falling behind, dropping response bytes for this exchange", s.exchange)
		})
	}
	return len(p), nil
}

// Close signals no more writes are coming and blocks until the background
// goroutine has drained everything already queued and closed the file. It
// doesn't wait for parsing, because the client is still waiting on the end of
// the response at this point.
func (s *asyncSink) Close() error {
	s.ended = s.now()
	close(s.ch)
	<-s.done
	return nil
}

func (s *asyncSink) run(f *os.File, parse func(io.Reader) ledger.Response, onDone func(sinkResult), exchange int) {
	// Parsing pulls from a pipe on its own goroutine, because gzip is a
	// pull-based reader and the bytes here are pushed. A pipe write waits for
	// the parser, so a slow parse backs up into the channel, and then into
	// dropped and flagged bytes, never into the proxied response.
	var body *io.PipeWriter
	parsed := make(chan ledger.Response, 1)
	if parse != nil {
		pr, pw := io.Pipe()
		body = pw
		go func() {
			resp := parse(pr)
			pr.Close() // later writes fail fast, if parse stopped early
			parsed <- resp
		}()
	}

	writeErrored := false
	for b := range s.ch {
		if f != nil && !writeErrored {
			if _, err := f.Write(b); err != nil {
				warnf("record: exchange %03d: response write failed, dropping remaining bytes for this exchange: %v", exchange, err)
				writeErrored = true
			}
		}
		if body != nil {
			body.Write(b)
		}
	}
	if body != nil {
		body.Close()
	}

	if f != nil {
		if err := f.Close(); err != nil {
			warnf("record: exchange %03d: failed closing response file: %v", exchange, err)
		}
	}
	close(s.done)

	res := sinkResult{dropped: s.dropped.Load(), unwritten: writeErrored, ended: s.ended}
	if parse != nil {
		res.parsed = <-parsed
	}
	onDone(res)
}
