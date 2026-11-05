package proxy

import "net/http"

// ActivityMiddleware tells start about each model request as it begins, and calls
// the end it returns when the request is over, the response included. It only
// watches: it never changes a request or a response. Only a POST to path counts,
// never an upgrade to a WebSocket, so the agent's side requests are left out.
func ActivityMiddleware(path string, start func() (end func())) RawMiddleware {
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			if start == nil || r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("Upgrade") != "" {
				next(w, r)
				return
			}
			end := start()
			if end != nil {
				defer end()
			}
			next(w, r)
		}
	}
}
