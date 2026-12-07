package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// DefaultMaxRequestBytes is the largest request body the proxy takes. Several
// middlewares hold a whole body in memory, and this is well above what a model API
// accepts in one request.
const DefaultMaxRequestBytes = 128 << 20

// limitBody refuses a body over limit, and reports whether the request goes on. A
// body that says its length is judged by that, and is not read here. One that doesn't
// is read here, up to the limit, so that nothing further on can be handed part of it
// as if it were the whole.
func limitBody(w http.ResponseWriter, r *http.Request, limit int64) bool {
	if r.ContentLength > limit {
		refuseTooLarge(w, limit)
		return false
	}
	if r.ContentLength >= 0 || r.Body == nil || r.Body == http.NoBody || r.Header.Get("Upgrade") != "" {
		return true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	r.Body.Close()
	if err != nil {
		warnf("proxy: failed reading a request body: %v", err)
		w.Header().Set(OmniErrorHeader, "unreadable-request")
		w.WriteHeader(http.StatusBadRequest)
		return false
	}
	if int64(len(body)) > limit {
		refuseTooLarge(w, limit)
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	return true
}

// refuseTooLarge answers in the shape both model APIs put an error in, so the agent
// can show why.
func refuseTooLarge(w http.ResponseWriter, limit int64) {
	why := fmt.Sprintf("omni's proxy takes requests of up to %d MB, and this one is larger. Nothing was sent", limit>>20)
	body, _ := json.Marshal(map[string]any{
		"type":  "error",
		"error": map[string]string{"type": "request_too_large", "message": why},
	})
	w.Header().Set(OmniErrorHeader, "request-too-large")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusRequestEntityTooLarge)
	_, _ = w.Write(body)
}
