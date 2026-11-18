package proxy

import (
	"io"
	"net/http"
	"net/url"
)

// DestinationGateMiddleware refuses a request that would go somewhere refuse says
// no to, which is the organization's provider allow-list. It goes after routing, so
// it sees where a request will be sent: the backend a route chose, or upstream. It
// holds for every request, a model listing or a WebSocket as much as a message, as
// each carries the agent's credential to where it goes. refuse returns why, or ""
// to let the request on. Nil refuse is no gate.
func DestinationGateMiddleware(upstream *url.URL, refuse func(dest *url.URL) string) RawMiddleware {
	if refuse == nil {
		return func(next RawHandler) RawHandler { return next }
	}
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			dest := upstream
			if b := backendFor(r); b != nil {
				dest = b.URL
			}
			if dest == nil {
				refuseDestination(w, "omni can't tell where this request would go, and the organization's policy allows only some providers")
				return
			}
			if why := refuse(dest); why != "" {
				refuseDestination(w, why)
				return
			}
			next(w, r)
		}
	}
}

func refuseDestination(w http.ResponseWriter, why string) {
	w.Header().Set(OmniErrorHeader, "org-provider")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, "omni: "+why+", so nothing was sent\n")
}
