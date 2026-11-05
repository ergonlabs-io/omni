package proxy

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/ergonlabs-io/omni/internal/capacity"
)

// Capacity is a provider account's limit on model requests in flight, shared with
// every other session on the machine. For a wrapped session it is a soft limit: it
// may hold a request back briefly, and it never fails one.
type Capacity interface {
	// Enter returns once the request may go, which is always, and soon. leave is
	// called when the request is over, however it ends.
	Enter(ctx context.Context) (leave func())
	// Limited says the upstream answered 429, and when it said to come back, which
	// is zero if it didn't.
	Limited(until time.Time)
}

// CapacityMiddleware holds each model request to c for as long as it runs, the
// response included. A nil c is a pure passthrough. It goes after routing, which
// can send a request to a backend that is another account and not c's.
//
// Only a POST counts, as that is what a model request is, and never an upgrade to
// a WebSocket, which is a connection that would hold a slot for as long as it lasts.
func CapacityMiddleware(c Capacity) RawMiddleware {
	if c == nil {
		return func(next RawHandler) RawHandler { return next }
	}
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.Header.Get("Upgrade") != "" || backendFor(r) != nil {
				next(w, r)
				return
			}
			began := time.Now()
			leave := c.Enter(r.Context())
			defer leave()
			capacity.RecordWait(r.Context(), time.Since(began))
			next(w, r)
		}
	}
}

// limited tells Capacity about a 429 from the upstream it shares an account with. A
// backend a route sent the request to is another account. It never touches the
// response, and the files it writes are no reason for the agent to wait on a 429.
func (s *Server) limited(resp *http.Response) {
	if s.capacity == nil || backendFor(resp.Request) != nil {
		return
	}
	go s.capacity.Limited(retryAt(resp.Header, time.Now()))
}

// retryAt turns a Retry-After header into a time. The zero time means no usable
// header.
func retryAt(h http.Header, now time.Time) time.Time {
	v := h.Get("Retry-After")
	if v == "" {
		return time.Time{}
	}
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		return now.Add(time.Duration(secs) * time.Second)
	}
	if t, err := http.ParseTime(v); err == nil {
		return t
	}
	return time.Time{}
}
