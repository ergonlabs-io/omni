package record

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"net/http"
	"testing"
)

// The two calls benchmarked here are the only recorder work that happens
// *synchronously, on the critical path* of a proxied exchange:
//
//	Begin              runs before the request is forwarded upstream
//	Exchange.Response  runs before the client sees the response header
//
// Everything after that — the response body tee — is handed to a background
// goroutine (see asyncSink). These two are what recording actually costs an
// agent turn.

func benchRec(b *testing.B) *Recorder {
	b.Helper()
	r, err := New(b.TempDir(), "claude", "bench")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { r.Close() })
	return r
}

// BenchmarkBegin measures the request-side cost: an index line plus the request
// body's delta, both written synchronously before the request is forwarded. The
// body never changes, so this is a delta's best case.
func BenchmarkBegin(b *testing.B) {
	h := http.Header{
		"Content-Type":  []string{"application/json"},
		"Authorization": []string{"Bearer sk-ant-xxxxxxxxxxxxxxxxxxxx"},
		"User-Agent":    []string{"claude-cli/1.0"},
	}
	for _, kb := range []int{4, 64, 512} {
		body := make([]byte, kb*1024)
		b.Run(fmt.Sprintf("body=%dKB", kb), func(b *testing.B) {
			r := benchRec(b)
			b.ResetTimer()
			for range b.N {
				r.Begin("POST", "/v1/messages", h, body)
			}
		})
	}
}

// BenchmarkBeginTurn is a real conversation at a given size: each request is the
// last one with a few KB changed in the middle and the same tools after it. The
// size is held steady so that a long run measures that size.
func BenchmarkBeginTurn(b *testing.B) {
	for _, kb := range []int{64, 512} {
		b.Run(fmt.Sprintf("body=%dKB", kb), func(b *testing.B) {
			r := benchRec(b)
			base := make([]byte, kb*1024)
			at := len(base) * 3 / 4
			bodies := make([][]byte, 256)
			for i := range bodies {
				bodies[i] = bytes.Clone(base)
				for j := range 4096 {
					bodies[i][at+j] = byte(i)
				}
			}
			b.ResetTimer()
			for i := range b.N {
				r.Begin("POST", "/v1/messages", nil, bodies[i%len(bodies)])
			}
		})
	}
}

// BenchmarkBeginUnrelated is a delta's worst case: nothing in common with any
// earlier body, so the base search finds nothing and the whole body is written,
// as it was on every request before deltas.
func BenchmarkBeginUnrelated(b *testing.B) {
	for _, kb := range []int{4, 64, 512} {
		b.Run(fmt.Sprintf("body=%dKB", kb), func(b *testing.B) {
			r := benchRec(b)
			bodies := make([][]byte, 16)
			for i := range bodies {
				bodies[i] = make([]byte, kb*1024)
				rand.Read(bodies[i])
			}
			b.ResetTimer()
			for i := range b.N {
				r.Begin("POST", "/v1/messages", nil, bodies[i%len(bodies)])
			}
		})
	}
}

// BenchmarkExchangeResponseWriter measures the response-side cost: a JSON
// header file and the response file creation, both of which happen before
// the client's WriteHeader — so this lands directly in time-to-first-byte.
func BenchmarkExchangeResponseWriter(b *testing.B) {
	h := http.Header{"Content-Type": []string{"text/event-stream"}}
	r := benchRec(b)
	// One Begin, outside the timer: this benchmark is about the response
	// side alone. Re-opening the same exchange's files each iteration is
	// fine — the cost being measured is the create, not the content.
	ex := r.Begin("POST", "/v1/messages", nil, nil)
	b.ResetTimer()
	for range b.N {
		w := ex.ResponseWriter(200, h)
		w.Close()
	}
}

// BenchmarkBeginEmpty isolates Begin's fixed cost — two file creates and a
// JSON marshal — from the cost of writing the body bytes.
func BenchmarkBeginEmpty(b *testing.B) {
	r := benchRec(b)
	b.ResetTimer()
	for range b.N {
		r.Begin("POST", "/v1/messages", nil, nil)
	}
}

// BenchmarkAsyncSinkWrite measures the per-frame cost of the response tee —
// what each SSE token costs while streaming. This one is off the critical
// path in the sense that it never blocks on disk, but it does run inline in
// the proxy's copy loop, so it must stay cheap.
func BenchmarkAsyncSinkWrite(b *testing.B) {
	frame := []byte("event: content_block_delta\ndata: {\"delta\":{\"text\":\"hello\"}}\n\n")
	r := benchRec(b)
	ex := r.Begin("POST", "/v1/messages", nil, nil)
	w := ex.ResponseWriter(200, http.Header{"Content-Type": []string{"text/event-stream"}})
	defer w.Close()
	b.ResetTimer()
	for range b.N {
		w.Write(frame)
	}
}
