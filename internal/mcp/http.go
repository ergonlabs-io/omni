package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// guard is every HTTP request a server gets out of omni. It runs in the daemon, so
// no sandbox stands between it and the network, and it is why an approval names the
// URL and says so. The approved origin is the one place requests go: a redirect
// isn't followed, and the older SSE transport, where a server names the address to
// POST to, can't name another. What the file gave is sent, and the file has no way
// to name a credential. A credential a person bound to this URL is added below this,
// in base, and only for that URL: see package auth.
type guard struct {
	base    http.RoundTripper
	scheme  string
	host    string
	headers map[string]string
	tasks   *follower // takes over a response that turns out to be a task handle
}

// taskRequests can come back as a task handle.
var taskRequests = map[string]bool{"tools/call": true, "prompts/get": true, "resources/read": true}

func (g *guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != g.scheme || req.URL.Host != g.host {
		return nil, fmt.Errorf("the server tried to send omni to %s, which wasn't approved", req.URL.Redacted())
	}
	req = req.Clone(req.Context())
	for k, v := range g.headers {
		req.Header.Set(k, v)
	}
	resp, err := g.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// A stream is bounded by the event. Anything else is one message.
	if kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); kind != "text/event-stream" {
		resp.Body = limitedBody{io.LimitReader(resp.Body, maxMessage), resp.Body}
	}
	var tasks *follower
	if taskRequests[req.Header.Get("Mcp-Method")] {
		tasks = g.tasks
	}
	if err := watch(req.Context(), resp, tasks); err != nil {
		return nil, err
	}
	return resp, nil
}

type limitedBody struct {
	io.Reader
	io.Closer
}

func newHTTPClient(s Server, offer offer, wrap func(http.RoundTripper) http.RoundTripper) (*http.Client, error) {
	u, err := url.Parse(s.URL)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if s.launcher == nil {
		// A configured server's: one of omni's own is reached over its own socket.
		host, place, problem := checkURL(s.URL)
		if problem != "" {
			return nil, errors.New(problem)
		}
		// No proxy: the address dialed has to be the server's, for holdTo to judge it.
		transport.Proxy = nil
		transport.DialContext = holdTo(reachFor(place, s.User), host)
	}
	var base http.RoundTripper = transport
	if wrap != nil {
		base = wrap(base)
	}
	g := &guard{base: base, scheme: u.Scheme, host: u.Host, headers: s.Headers}
	client := &http.Client{
		Transport: g,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if offer.follow != nil {
		tasks := offer.follow(httpTasks(client, s.URL, offer.options.Capabilities))
		g.tasks = &tasks
	}
	return client, nil
}

// connectHTTP reaches a server by the file's word for its transport. A server that
// has only the older SSE transport can be behind "http", and the way to find out is
// to try: the spec's fallback, on the origin that was approved either way.
func connectHTTP(ctx context.Context, s Server, offer offer, wrap func(http.RoundTripper) http.RoundTripper) (*client, error) {
	httpClient, err := newHTTPClient(s, offer, wrap)
	if err != nil {
		return nil, err
	}
	closer := func() { httpClient.CloseIdleConnections() }
	none := func() error { return nil }
	if s.Legacy {
		c, err := connectSSE(ctx, s, httpClient, offer)
		return c, explain(err)
	}
	streamable := &sdk.StreamableClientTransport{Endpoint: s.URL, HTTPClient: httpClient, MaxEventSize: maxMessage}
	c, err := connect(ctx, streamable, offer, closer, none)
	if err == nil {
		return c, nil
	}
	if !noStreamableHTTP(err) {
		return nil, explain(err)
	}
	c, sseErr := connectSSE(ctx, s, httpClient, offer)
	if sseErr != nil {
		return nil, explain(err)
	}
	return c, nil
}

// connectSSE opens the older transport, whose one GET lasts as long as the
// connection does and takes its context from the call that opens it. So that context
// has to outlast the call, and the call's limit only applies until it is open.
func connectSSE(ctx context.Context, s Server, httpClient *http.Client, offer offer) (*client, error) {
	stream, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopWatching := context.AfterFunc(ctx, cancel)
	transport := &sdk.SSEClientTransport{Endpoint: s.URL, HTTPClient: httpClient, MaxEventSize: maxMessage}
	c, err := connect(stream, transport, offer, func() {
		cancel()
		httpClient.CloseIdleConnections()
	}, func() error { return nil })
	if err == nil && !stopWatching() {
		c.close()
		return nil, ctx.Err()
	}
	return c, err
}

// noStreamableHTTP reports whether a failed connection could be a server from before
// Streamable HTTP. Those answer the POST with one of these.
func noStreamableHTTP(err error) bool {
	text := err.Error()
	for _, status := range []string{"Not Found", "Method Not Allowed", "Bad Request"} {
		if strings.Contains(text, status) {
			return true
		}
	}
	return false
}

// explain says what a person would need to know about a refused connection.
func explain(err error) error {
	if err == nil {
		return nil
	}
	for _, status := range []string{"Unauthorized", "Forbidden"} {
		if strings.Contains(err.Error(), status) {
			return fmt.Errorf("the server says %s: it wants credentials, and omni has none to give it", status)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("the server didn't answer in time")
	}
	return err
}
