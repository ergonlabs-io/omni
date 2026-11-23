package proxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/glob"
	"github.com/ergonlabs-io/omni/internal/record"
)

// Backend is a resolved destination the router can send a request to: a
// parsed base URL, a credential already read from the environment, and any
// extra headers the endpoint wants.
//
// This is a plain value, not a config type. internal/proxy deliberately
// knows nothing about TOML, layering, or provenance — cmd/omni resolves
// configuration into these and hands them over.
type Backend struct {
	// Name is used only in diagnostics.
	Name string
	// URL is the destination base, e.g. https://openrouter.ai/api. The
	// client's request path is appended to it.
	URL *url.URL
	// APIKey is the credential for this backend, already read from its
	// configured environment variable. Sent as "Authorization: Bearer".
	// Empty means send no credential at all — a local inference server.
	APIKey string
	// PreserveAuth forwards the request's own credentials and provider
	// headers untouched. Set only when this backend resolves to the same
	// host the agent would have reached anyway, which is what makes
	// stripping meaningless. Never set for a third party.
	PreserveAuth bool
	// Headers are extra headers set on every request to this backend.
	Headers map[string]string
}

// Rule is one routing rule: when the agent asks for a model matching Match,
// send Model instead (or the same model, if Model is empty) to Backend (or
// to the default upstream, when Backend is nil).
type Rule struct {
	// Match is a glob against the model the agent asked for.
	Match string
	// Model replaces the requested model. Empty leaves it unchanged, which
	// is what a pure change-of-destination rule wants.
	Model string
	// Backend is the destination, or nil for the agent's default upstream.
	Backend *Backend
}

// Router holds the ordered rule list. First match wins, in list order —
// glob patterns overlap, so order is part of the meaning, not an
// implementation detail.
type Router struct {
	rules []Rule
	// OnRoute, if set, is called once per rewritten request. cmd/omni uses
	// it for --verbose diagnostics; it must not write to stdout.
	OnRoute func(from, to, backend string)
	// OnRouteFailure, if set, is called when a request this router claimed
	// comes back with an error status. Like OnRoute it is a --verbose
	// diagnostic channel and must not write to stdout.
	//
	// This exists because omni is the only component that can connect the
	// two halves of the story: the agent knows it asked for one model and
	// got a 401, and the backend knows it rejected a credential, but only
	// omni knows a rule sent the one to the other. Without it a dead key in
	// a routed backend surfaces as nothing but the agent's own retry loop.
	//
	// The failure's Body is an excerpt of what the client was sent, so the
	// callback runs as that body passes through, or when it ends or is closed,
	// and not before the status has gone: an error that stalls can't hold the
	// status back. It may run on the goroutine copying the response.
	OnRouteFailure func(RouteFailure)
}

// RouteFailure describes a request that a routing rule claimed and that the
// destination answered with an error status.
type RouteFailure struct {
	// From is the model the agent asked for; To is the model actually sent
	// (the same string when the rule only changed destination).
	From, To string
	// Backend names the destination, or is empty when the rule kept the
	// agent's default upstream.
	Backend string
	// Status is the HTTP status the destination returned.
	Status int
	// Body is a short, sanitized excerpt of the error body: whitespace
	// collapsed, non-printables dropped, the agent's and the backend's
	// credentials redacted if they were echoed back. Empty when no excerpt
	// could safely be taken (a streaming or content-encoded response).
	Body string
}

// NewRouter builds a Router from an ordered rule list. It returns nil when
// rules is empty, which callers can pass straight to RoutingMiddleware — a
// nil Router is a no-op, so "routing is off" needs no special case.
func NewRouter(rules []Rule) *Router {
	if len(rules) == 0 {
		return nil
	}
	return &Router{rules: rules}
}

// lookup returns the first rule whose pattern matches model.
func (rt *Router) lookup(model string) (Rule, bool) {
	if rt == nil {
		return Rule{}, false
	}
	for _, r := range rt.rules {
		if glob.Match(r.Match, model) {
			return r, true
		}
	}
	return Rule{}, false
}

// catchAll returns the first rule that claims every model, and whether it is
// the first rule of all. Only such a rule has an answer for a request whose
// model nobody can read.
func (rt *Router) catchAll() (r Rule, first, ok bool) {
	for i, r := range rt.rules {
		if strings.Trim(r.Match, "*") == "" {
			return r, i == 0, true
		}
	}
	return Rule{}, false, false
}

// routeKey is the context key under which a claimed request's routing
// decision travels from the routing middleware to the reverse proxy — to
// Rewrite, which needs the backend, and to ModifyResponse, which needs the
// rest to describe a failure.
//
// The failure callback rides along in the context rather than being read off
// the Router because the two ends are not connected: ModifyResponse hangs off
// the Server, which has no idea a Router exists. The request is the only
// thing both of them hold.
type routeKeyType struct{}

var routeKey routeKeyType

// routeInfo is what a matched rule records about its decision.
type routeInfo struct {
	from    string
	to      string
	backend *Backend
	onFail  func(RouteFailure)
	// secrets are the credentials the request arrived with, for keeping an
	// echo of them out of a failure's excerpt. Set only when onFail is.
	secrets []string
}

// routeFor returns the routing decision made for r, or nil when no rule
// claimed it.
func routeFor(r *http.Request) *routeInfo {
	if r == nil {
		return nil
	}
	ri, _ := r.Context().Value(routeKey).(*routeInfo)
	return ri
}

// backendFor returns the backend selected for r, or nil for the default
// upstream.
func backendFor(r *http.Request) *Backend {
	if ri := routeFor(r); ri != nil {
		return ri.backend
	}
	return nil
}

// routableRequest reports whether this request carries a model request body
// worth inspecting. Everything else — GETs, /v1/models, the OAuth endpoints,
// anything omni does not model — passes through untouched. Rewriting is
// opt-in per path, never best-effort.
func routableRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	p := strings.TrimSuffix(r.URL.Path, "/")
	// Anthropic Messages, then the OpenAI-style endpoints. Codex posts to
	// /responses (the path is relative to whatever base_url its config
	// names, so the /v1 may or may not be present) — matching on the suffix
	// covers both shapes. Verified against a recorded Codex request: a
	// 53KB body whose top-level "model" is the field routing rewrites.
	// A compaction carries the whole conversation, so it goes where the
	// conversation went.
	return strings.HasSuffix(p, "/v1/messages") ||
		strings.HasSuffix(p, "/v1/messages/count_tokens") ||
		strings.HasSuffix(p, "/responses") ||
		strings.HasSuffix(p, "/responses/compact") ||
		strings.HasSuffix(p, "/chat/completions")
}

// maxRoutedBody is the largest body routing reads to find the model. A compaction
// carries a whole conversation, images included, so it is generous. It is a variable
// for tests.
var maxRoutedBody int64 = 256 << 20

// RoutingMiddleware rewrites the model name on Anthropic Messages requests
// and, when the matched route names a backend, retargets the request to it.
//
// A nil Router is a no-op passthrough, so record-only sessions pay nothing.
//
// Ordering matters: this sits *inside* RecordingMiddleware, so the session
// on disk holds the request as the agent wrote it, not as omni rewrote it.
// That is the ordering internal-docs/02-architecture.md specifies ("record
// first out, last in") and it is the more useful of the two — the recording
// answers "what did the agent ask for", and the route diagnostic answers
// "what did omni do about it".
func RoutingMiddleware(rt *Router) RawMiddleware {
	if rt == nil {
		return func(next RawHandler) RawHandler { return next }
	}
	return func(next RawHandler) RawHandler {
		return func(w http.ResponseWriter, r *http.Request) {
			if !routableRequest(r) {
				rt.routeOther(w, r, next)
				return
			}

			orig := r.Body
			body, err := io.ReadAll(io.LimitReader(orig, maxRoutedBody+1))
			if err == nil && int64(len(body)) > maxRoutedBody {
				// Too big to hold to look for a model name: nothing local sends
				// one, and a route isn't worth the memory. What was read goes on
				// ahead of what wasn't, so the body is whole.
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(body), orig), orig}
				rt.routeUnread(w, r, next, fmt.Sprintf("request body is over %d bytes", maxRoutedBody))
				return
			}
			orig.Close()
			if err != nil {
				// Fail open, exactly as the recorder does: forward what we
				// have rather than turning a read hiccup into an outage.
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
				rt.routeUnread(w, r, next, fmt.Sprintf("reading request body: %v", err))
				return
			}

			_, _, model, err := modelField(body)
			if err != nil {
				restoreBody(r, body)
				why := ""
				if err != errNoModel {
					why = fmt.Sprintf("cannot read model from request: %v", err)
				}
				rt.routeUnread(w, r, next, why)
				return
			}

			rule, ok := rt.lookup(model)
			if !ok {
				restoreBody(r, body)
				next(w, r)
				return
			}

			target := model
			if rule.Model != "" && rule.Model != model {
				rewritten, err := replaceModel(body, rule.Model)
				if err != nil {
					// The model was readable a moment ago, so this is a bug,
					// not bad input. Forward the original: a request that
					// reaches the wrong model is worse than one that reaches
					// the right one at the wrong price.
					restoreBody(r, body)
					rt.routeUnread(w, r, next, fmt.Sprintf("rewriting model %q -> %q failed: %v", model, rule.Model, err))
					return
				}
				body = rewritten
				target = rule.Model
			}
			restoreBody(r, body)
			rt.claim(w, r, next, rule, model, target)
		}
	}
}

// claim sends r where rule says, as a request for model to rewritten as target.
func (rt *Router) claim(w http.ResponseWriter, r *http.Request, next RawHandler, rule Rule, model, target string) {
	// Taken before applyBackendAuth removes them from the request.
	var secrets []string
	if rt.OnRouteFailure != nil {
		secrets = requestSecrets(r)
	}
	if rule.Backend != nil {
		applyBackendAuth(r, rule.Backend)
	}
	// Attached for every matched rule, not only the ones naming a
	// backend: a pure model rename is still a decision omni made on
	// the agent's behalf, so a failure that follows it is still worth
	// attributing. Rewrite reads only the backend field, which stays
	// nil in that case and leaves the default upstream in place.
	r = r.WithContext(context.WithValue(r.Context(), routeKey, &routeInfo{
		from:    model,
		to:      target,
		backend: rule.Backend,
		onFail:  rt.OnRouteFailure,
		secrets: secrets,
	}))

	if rt.OnRoute != nil {
		name := ""
		if rule.Backend != nil {
			name = rule.Backend.Name
		}
		rt.OnRoute(model, target, name)
	}

	next(w, r)
}

// routeUnread decides what happens to a routable request whose model can't be
// read: a compressed body, say, which omni has no reason to decode. why is ""
// when that is not worth a warning.
//
// Rules can't be matched without a model, so such a request normally goes to
// the default upstream as it came. A catch-all rule naming a backend changes
// that: it says nothing leaves for the default upstream, and the agent's
// credential would go there too. If that rule is the first, the model made no
// difference to it, so it still applies. Otherwise omni can't tell which rule
// was meant, or can't make the rewrite the rule asks for, and refuses: that
// failure is visible, and the conversation stays on this machine.
func (rt *Router) routeUnread(w http.ResponseWriter, r *http.Request, next RawHandler, why string) {
	rule, first, ok := rt.catchAll()
	if !ok || rule.Backend == nil {
		if why != "" {
			warnf("routing: %s — forwarding unrouted", why)
		}
		next(w, r)
		return
	}
	if first && rule.Model == "" {
		rt.claim(w, r, next, rule, unreadModel, unreadModel)
		return
	}
	if why == "" {
		why = errNoModel.Error()
	}
	rt.refuse(w, why)
}

// refuse ends a request a catch-all rule keeps from the default upstream, and
// that omni can't send anywhere else.
func (rt *Router) refuse(w http.ResponseWriter, why string) {
	warnf("routing: %s — refusing the request, because a catch-all rule keeps it from the default upstream", why)
	w.Header().Set(OmniErrorHeader, "unroutable-request")
	w.WriteHeader(http.StatusUnsupportedMediaType)
}

// routeOther decides what happens to a request that is not one of the model
// requests omni reads: a GET, a WebSocket upgrade, /v1/embeddings, a models list.
// Without a catch-all rule naming a backend they go to the default upstream as
// they came, which is what every other request without a rule does.
//
// A catch-all rule that names a backend promises that nothing goes to the default
// upstream, and the agent's credential with it, so it covers every request, not
// only the ones omni can read a model from. If it is the first rule and names no
// model, the request goes to its backend, as unreadable ones do. Otherwise omni
// can't tell which rule was meant, or has no model to rewrite, and refuses.
func (rt *Router) routeOther(w http.ResponseWriter, r *http.Request, next RawHandler) {
	rule, first, ok := rt.catchAll()
	if !ok || rule.Backend == nil {
		next(w, r)
		return
	}
	if first && rule.Model == "" {
		rt.claim(w, r, next, rule, notModelRequest, notModelRequest)
		return
	}
	rt.refuse(w, fmt.Sprintf("%s %s is not a model request omni reads", r.Method, r.URL.Path))
}

// unreadModel stands in for the model in diagnostics about a request omni
// routed without reading it, and notModelRequest for one that has none to read.
const (
	unreadModel     = "(model not read)"
	notModelRequest = "(not a model request)"
)

// requestSecrets lists the credentials r arrived with, as they might be echoed
// back: whole, or as the token after "Bearer" or a cookie's value.
func requestSecrets(r *http.Request) []string {
	var out []string
	add := func(v string) {
		out = append(out, v)
		for _, f := range strings.FieldsFunc(v, func(c rune) bool { return strings.ContainsRune(" ;,=", c) }) {
			// Shorter pieces are words like "Bearer", not secrets.
			if len(f) >= minSecretPart && f != v {
				out = append(out, f)
			}
		}
	}
	for k, vs := range r.Header {
		if record.IsCredentialHeader(k) {
			for _, v := range vs {
				add(v)
			}
		}
	}
	if q, err := url.ParseQuery(r.URL.RawQuery); err == nil {
		for k, vs := range q {
			if record.IsCredentialParam(k) {
				for _, v := range vs {
					add(v)
				}
			}
		}
	}
	// Longest first, so a whole value is replaced before a part of it can
	// break it up.
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

const minSecretPart = 8

// restoreBody puts b back on r as a re-readable body with a correct length.
// Content-Length must be reset explicitly: a rewritten model name changes
// the body size, and a stale header would truncate the request or hang the
// upstream waiting for bytes that never come.
func restoreBody(r *http.Request, b []byte) {
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	if r.Header.Get("Content-Length") != "" {
		r.Header.Set("Content-Length", strconv.Itoa(len(b)))
	}
}

// stripCredentials removes every header carrying the agent's own credential,
// using the same predicate the recorder redacts by
// ([record.IsCredentialHeader]) rather than a second hand-maintained list.
//
// Claude Code sends `Authorization` today — 328 recorded requests, no other
// credential header among them — but it sends `x-api-key` instead when
// authenticated with ANTHROPIC_API_KEY rather than OAuth, and the predicate
// covers whole families of provider variants without anyone having to
// enumerate them.
func stripCredentials(h http.Header) {
	var drop []string
	for k := range h {
		if record.IsCredentialHeader(k) {
			drop = append(drop, k)
		}
	}
	for _, k := range drop {
		h.Del(k)
	}
}

// applyBackendAuth swaps the agent's credential for the backend's own.
//
// Credential headers are the *only* thing removed, and `Authorization` has to
// be rewritten regardless, since that is where the backend's key goes.
// Everything else the agent sent — anthropic-version, anthropic-beta and its
// feature gates, the x-stainless-* client telemetry, user-agent — is
// forwarded verbatim, on the same principle as the rest of the proxy: omni
// does not decide on the agent's behalf which headers a backend wants. A
// backend that rejects one says so, and a rejection you can see beats a
// header omni silently ate.
//
// A credential in the query string goes the same way as one in a header, by
// the same rule, and the rest of the query is left exactly as it was.
//
// PreserveAuth short-circuits even the credential swap: the destination is
// the same host the agent would have reached anyway, so no boundary is being
// crossed. cmd/omni is the only thing that sets it, and only after comparing
// hosts — see config.Backend.Policy.
func applyBackendAuth(r *http.Request, b *Backend) {
	if b.PreserveAuth {
		for k, v := range b.Headers {
			r.Header.Set(k, v)
		}
		return
	}
	stripCredentials(r.Header)
	r.URL.RawQuery = record.StripCredentialParams(r.URL.RawQuery)
	if b.APIKey != "" {
		r.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	for k, v := range b.Headers {
		r.Header.Set(k, v)
	}
}
