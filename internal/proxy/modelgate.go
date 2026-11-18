package proxy

import (
	"fmt"
	"io"
	"net/http"
	"strings"
)

// ModelGateMiddleware refuses a request for a model allowed says no to, which is the
// organization's allow-list. It goes after routing, so it sees the model a request
// will be sent for, and refuses what it can't read a model from rather than guess:
// a request with a body that isn't JSON or has no model, or two, and a WebSocket,
// whose messages it doesn't read. A request with no body names no model, and goes on.
// Nil allowed is no gate.
func ModelGateMiddleware(allowed func(model string) bool) RawMiddleware {
	if allowed == nil {
		return func(next RawHandler) RawHandler { return next }
	}
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				refuseModel(w, "the organization's policy allows only some models, and omni can't tell which model a WebSocket asks for")
				return
			}
			if r.Body == nil || r.Body == http.NoBody || r.Method == http.MethodGet || r.Method == http.MethodHead {
				next(w, r)
				return
			}
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				refuseModel(w, "omni couldn't read the request, so it can't tell which model it asks for")
				return
			}
			if len(body) == 0 {
				restoreBody(r, body)
				next(w, r)
				return
			}
			// A body with no model in it is refused too: the model can be somewhere omni
			// doesn't read, such as the path, and a gate that guesses isn't one.
			_, _, model, err := modelField(body)
			switch {
			case err != nil:
				refuseModel(w, "the organization's policy allows only some models, and omni can't read which one this request asks for")
				return
			case !allowed(model):
				refuseModel(w, fmt.Sprintf("the organization's policy doesn't allow the model %s", model))
				return
			}
			restoreBody(r, body)
			next(w, r)
		}
	}
}

func refuseModel(w http.ResponseWriter, why string) {
	w.Header().Set(OmniErrorHeader, "org-model")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = io.WriteString(w, "omni: "+why+"\n")
}
