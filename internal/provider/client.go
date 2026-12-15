package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ergonlabs-io/omni/internal/clientcert"
	"github.com/ergonlabs-io/omni/internal/ledger"
)

// DefaultIdleTimeout is how long a stream may stay silent. It is a limit on
// the model, not the socket: a high-reasoning model can think for minutes
// without sending anything. A dead connection is caught much sooner by the
// HTTP/2 pings in defaultHTTPClient.
const DefaultIdleTimeout = 10 * time.Minute

// maxErrorBody bounds what is read of a failed response.
const maxErrorBody = 1 << 20

// Options configures an adapter.
type Options struct {
	// BaseURL is the origin plus any prefix, as in a backend's base_url. The
	// API path is appended. Empty means the provider's own API.
	BaseURL string
	// APIKey is the credential. It may be empty only for a loopback URL.
	APIKey string
	// BearerToken is an Anthropic OAuth token, used instead of APIKey.
	BearerToken string
	// AuthScheme is config.AuthSchemeBearer to send APIKey or a Keys key to an
	// Anthropic-style API as a bearer token, which many gateways want. Anything else
	// is x-api-key. An OpenAI-style API takes a bearer token whatever this says.
	AuthScheme string
	// Keys is where each request gets its key, for a key that changes. It is used
	// instead of APIKey.
	Keys KeySource
	// Headers are set on every request, after the adapter's own, so they can
	// override anything but the credential.
	Headers map[string]string
	// HTTPClient replaces the default client. Its Timeout must be zero, since
	// that would cap the whole stream.
	HTTPClient *http.Client
	// TLS is the backend's own CA bundle and client certificate, used for it alone.
	// It can't be given with HTTPClient.
	TLS clientcert.Files
	// IdleTimeout replaces DefaultIdleTimeout.
	IdleTimeout time.Duration
	// VertexProject and VertexLocation are where Claude on Vertex is called. Only
	// NewAnthropicVertex reads them.
	VertexProject, VertexLocation string
}

// KeySource gives keys that change. internal/keyhelper is the real one.
type KeySource interface {
	// Key returns a key to send now. What it returns as an error goes to the log of
	// the session that asked, so it never holds a key. It may wait.
	Key(ctx context.Context) (string, error)
	// Reject says a server refused key, so that it isn't handed out again.
	Reject(key string)
}

// decoder turns one family's frames into events. It holds a single response's
// state, so each Stream has its own.
type decoder interface {
	// decode handles one frame. done means the response has ended, and it is
	// the last call. Events returned alongside an error are still delivered.
	decode(f frame) (events []StreamEvent, done bool, err error)
	// count reads a frame for its usage, before decode sees it, so a frame that
	// fails the response still counts.
	count(f frame)
	// usage reports what the response has consumed so far, nil if unknown.
	usage() *Usage
}

// client is the transport both adapters share.
type client struct {
	family     string
	host       string // the base URL's host, for an error to name
	base       string
	url        string
	secret     string
	headers    http.Header
	http       *http.Client
	idle       time.Duration
	classify   func(code, message string) Kind
	newDecoder func() decoder
	// keys and setKey are for a key each request asks for. See withKey.
	keys   KeySource
	setKey func(h http.Header, key string)
	// prepare replaces url and checkBody for an API whose address depends on the request.
	// It checks the request, and returns where to send it. It runs before a key is asked
	// for, so a request it refuses costs no helper run.
	prepare func(c *client, req Request) (string, error)
	// noList says the API has no list of models to ask for.
	noList bool
}

// newClient validates o and builds the transport. defaultBase is used when o
// names none, and path is appended to the base.
func newClient(family, defaultBase, path string, o Options, headers http.Header) (*client, error) {
	base := strings.TrimRight(o.BaseURL, "/")
	if base == "" {
		base = defaultBase
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%s: invalid base URL %q", family, base)
	}
	loopback := isLoopback(u.Hostname())
	if u.Scheme != "https" && !loopback {
		return nil, fmt.Errorf("%s: base URL %q must use https, or a credential crosses the network in clear", family, base)
	}
	secret := o.APIKey
	if secret == "" {
		secret = o.BearerToken
	}
	if secret == "" && o.Keys == nil && !loopback && !o.TLS.ClientCert() {
		return nil, fmt.Errorf("%s: no credential for %s", family, base)
	}

	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "text/event-stream")
	headers.Set("User-Agent", "omni")
	for k, v := range o.Headers {
		if !isCredentialHeader(k) {
			headers.Set(k, v)
		}
	}

	hc := o.HTTPClient
	switch {
	case o.TLS.Set() && hc != nil:
		return nil, fmt.Errorf("%s: certificates and an HTTP client of the caller's own can't both be given", family)
	case o.TLS.Set():
		var err error
		if hc, err = tlsHTTPClient(o.TLS); err != nil {
			return nil, err
		}
	case hc == nil:
		hc = defaultHTTPClient()
	default:
		c := *hc
		c.CheckRedirect = noRedirect
		hc = &c
	}
	idle := o.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	return &client{
		family:  family,
		host:    u.Hostname(),
		base:    base,
		url:     base + path,
		secret:  secret,
		headers: headers,
		http:    hc,
		idle:    idle,
		keys:    o.Keys,
	}, nil
}

func isLoopback(host string) bool {
	// ASCII only: EqualFold would take U+017F for s.
	if strings.ToLower(host) == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func isCredentialHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Authorization", "X-Api-Key":
		return true
	}
	return false
}

// noRedirect refuses to follow a redirect. Following one would resend the
// model call, and net/http keeps custom headers such as x-api-key across
// hosts, so the credential would go wherever the redirect pointed.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// defaultHTTPClient is shared so connections are reused. It has no Timeout,
// which would cap a whole stream. Compression stays off because a gzip reader
// holds frames back, and the pings are what notice a dead socket.
var defaultHTTPClient = sync.OnceValue(func() *http.Client {
	return &http.Client{Transport: newTransport(nil), CheckRedirect: noRedirect}
})

func newTransport(tc *tls.Config) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true
	t.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second}
	if tc != nil {
		t.TLSClientConfig = tc
	}
	return t
}

// tlsClients are the clients of backends that have certificates of their own, one for
// each set of files, so a backend's connections are reused as the default client's are.
// Each is kept with what its CA bundle held, and replaced when that changes: a bundle is
// read once for a client, and a rotated one counts from the next adapter built. A client
// certificate is read again at each handshake, so that needs nothing here.
var tlsClients struct {
	sync.Mutex
	m map[clientcert.Files]tlsClient
}

type tlsClient struct {
	ca string // clientcert.Fingerprint when it was built
	c  *http.Client
}

// maxTLSClients bounds what's kept. A person has a few backends, and a backend that
// changed its files leaves its old entry behind.
const maxTLSClients = 64

func tlsHTTPClient(f clientcert.Files) (*http.Client, error) {
	ca := clientcert.Fingerprint(f)
	tlsClients.Lock()
	defer tlsClients.Unlock()
	if got, ok := tlsClients.m[f]; ok && got.ca == ca {
		return got.c, nil
	}
	tc, err := clientcert.Config(f)
	if err != nil {
		return nil, err
	}
	if old, ok := tlsClients.m[f]; ok {
		old.c.CloseIdleConnections()
	}
	if tlsClients.m == nil || len(tlsClients.m) >= maxTLSClients {
		for _, old := range tlsClients.m {
			old.c.CloseIdleConnections()
		}
		tlsClients.m = map[clientcert.Files]tlsClient{}
	}
	c := &http.Client{Transport: newTransport(tc), CheckRedirect: noRedirect}
	tlsClients.m[f] = tlsClient{ca: ca, c: c}
	return c, nil
}

// stream sends req.Body as it is and returns the response as a Stream. It
// makes one attempt. net/http itself resends only what it knows the server
// never processed.
func (c *client) stream(parent context.Context, req Request) (Stream, error) {
	target := c.url
	if c.prepare != nil {
		var err error
		if target, err = c.prepare(c, req); err != nil {
			return nil, err
		}
	} else if err := c.checkBody(req); err != nil {
		return nil, err
	}
	// Before the idle timer: a helper's time isn't the model's.
	c, err := c.withKey(parent)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(parent)
	s := &stream{client: c, parent: parent, cancel: cancel, dec: c.newDecoder()}
	s.timer = time.AfterFunc(c.idle, func() {
		s.timedOut.Store(true)
		cancel()
	})

	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(req.Body))
	if err != nil {
		s.shutdown()
		return nil, &Error{Family: c.family, Host: c.host, Kind: KindInvalidRequest, Message: c.redact(err.Error()), Err: err}
	}
	hreq.Header = c.headers.Clone()

	resp, err := c.http.Do(hreq)
	if err != nil {
		s.shutdown()
		return nil, s.transportError(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer s.shutdown()
		defer resp.Body.Close()
		return nil, c.statusError(resp, req.Model)
	}
	if ct := resp.Header.Get("Content-Type"); isNotStream(ct) {
		defer s.shutdown()
		defer resp.Body.Close()
		return nil, &Error{
			Family:    c.family,
			Host:      c.host,
			Kind:      KindProtocol,
			Status:    resp.StatusCode,
			Message:   fmt.Sprintf("expected an event stream, got content type %q", ct),
			RequestID: requestID(resp.Header),
		}
	}

	s.timer.Stop()
	s.body = resp.Body
	s.requestID = requestID(resp.Header)
	s.sse = newSSEReader(&liveReader{r: resp.Body, timer: s.timer, idle: c.idle})
	return s, nil
}

// withKey is c for one request, with the key that request goes out with. The copy is
// what redacts that key from whatever comes back, and tells keys if it was refused.
func (c *client) withKey(ctx context.Context) (*client, error) {
	if c.keys == nil {
		return c, nil
	}
	key, err := c.keys.Key(ctx)
	if err != nil {
		e := &Error{Family: c.family, Host: c.host, Kind: KindAuth, Message: err.Error()}
		if ctx.Err() != nil {
			e.Kind, e.Err = KindCanceled, ctx.Err()
		}
		return nil, e
	}
	one := *c
	one.secret = key
	one.headers = c.headers.Clone()
	c.setKey(one.headers, key)
	return &one, nil
}

// isNotStream recognises a 200 that can't be an event stream, such as a
// gateway's HTML page, which would otherwise read as a truncated stream and
// invite a resend. It can't insist on text/event-stream: some Responses
// endpoints send no content type at all.
func isNotStream(contentType string) bool {
	return strings.HasPrefix(contentType, "application/json") || strings.HasPrefix(contentType, "text/html")
}

// checkBody reads the two fields the adapter depends on and leaves the bytes
// alone. A body with stream off would come back as one JSON object, after the
// money is spent. A model that disagrees with req.Model would bill and log
// different models. Neither reaches the provider.
func (c *client) checkBody(req Request) error {
	var head struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	invalid := func(format string, args ...any) error {
		return &Error{Family: c.family, Kind: KindInvalidRequest, Message: fmt.Sprintf(format, args...)}
	}
	if err := json.Unmarshal(req.Body, &head); err != nil {
		return invalid("request body: %v", err)
	}
	if !head.Stream {
		return invalid(`request body does not set "stream": true`)
	}
	if req.Model != "" && head.Model != req.Model {
		return invalid("request is for model %q but its body says %q", req.Model, head.Model)
	}
	return nil
}

// statusError builds the error for a non-200 response. Both families put a
// code and a message under a top-level "error" object.
func (c *client) statusError(resp *http.Response, model string) error {
	var wire struct {
		Error wireError `json:"error"`
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	_ = json.Unmarshal(body, &wire)

	code, message := wire.Error.code(), wire.Error.Message
	if message == "" {
		message = http.StatusText(resp.StatusCode)
	}
	e := c.providerError(code, naming(model, message))
	if k := statusKind(resp.StatusCode); e.Kind == KindUnknown {
		e.Kind = k
	}
	e.Status = resp.StatusCode
	e.RequestID = requestID(resp.Header)
	e.RetryAt = retryAt(resp.Header, time.Now())
	if c.keys != nil && resp.StatusCode == http.StatusUnauthorized {
		c.keys.Reject(c.secret)
		e.NewKey = true
	}
	return e
}

// refusedParam finds a parameter the provider says its model doesn't take, such as
// "prompt_cache_breakpoint is not supported on this model".
var refusedParam = regexp.MustCompile(`\b([a-z][a-z0-9_.]*) is not supported (?:on|by|for|with) this model`)

// naming says which model refused which parameter, when the provider's message leaves
// the model out, so a person isn't left with a bare "this model".
func naming(model, message string) string {
	m := refusedParam.FindStringSubmatch(message)
	if m == nil || model == "" {
		return message
	}
	return fmt.Sprintf("model %q refused the parameter %q: %s", model, m[1], message)
}

// providerError classifies a code and message from the provider.
func (c *client) providerError(code, message string) *Error {
	kind := c.classify(code, message)
	if kind == "" {
		kind = KindUnknown
	}
	return &Error{Family: c.family, Host: c.host, Kind: kind, Code: c.redact(code), Message: c.redact(message)}
}

// redact removes the credential from provider text. Some APIs quote part or
// all of a rejected key back, and these messages end up in logs.
func (c *client) redact(s string) string {
	if c.secret == "" {
		return s
	}
	return strings.ReplaceAll(s, c.secret, "[redacted]")
}

// wireError is the shape of a provider error, with only the fields omni reads.
type wireError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (w wireError) code() string {
	if w.Code != "" {
		return w.Code
	}
	return w.Type
}

func requestID(h http.Header) string {
	if id := h.Get("request-id"); id != "" {
		return id
	}
	return h.Get("x-request-id")
}

// retryAt turns a Retry-After header into a time, which stays right however
// long the caller takes to look at it. The zero time means no usable header.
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

// stream is a Stream over one HTTP response.
type stream struct {
	*client
	parent context.Context
	cancel context.CancelFunc
	dec    decoder
	body   io.ReadCloser
	sse    *sseReader

	requestID string

	// The idle timer runs only while Next is waiting for the network, so a
	// consumer that takes its time between events is never timed out.
	timer    *time.Timer
	timedOut atomic.Bool
	closed   atomic.Bool
	once     sync.Once

	queue []StreamEvent
	end   error // what Next returns once queue is empty: io.EOF or *Error
}

// Next returns the next event. After a failure it keeps returning that error.
// What it reads comes from outside, so a panic decoding it is that stream's
// failure, and goes no further than whoever is reading it.
func (s *stream) Next() (ev StreamEvent, err error) {
	defer func() {
		if r := recover(); r != nil {
			s.finish(&Error{Family: s.family, Kind: KindProtocol, Message: fmt.Sprintf("reading the stream panicked: %v", r)})
			ev, err = StreamEvent{}, s.end
		}
	}()
	for {
		if len(s.queue) > 0 {
			ev := s.queue[0]
			s.queue = s.queue[1:]
			return ev, nil
		}
		if s.end != nil {
			return StreamEvent{}, s.end
		}

		s.timer.Reset(s.idle)
		f, err := s.sse.next()
		s.timer.Stop()
		if err != nil {
			s.finish(s.readError(err))
			continue
		}
		s.dec.count(f)
		if len(f.data) == 0 || bytes.Equal(f.data, []byte("[DONE]")) {
			continue
		}

		events, done, err := s.dec.decode(f)
		s.queue = events
		switch {
		case err != nil:
			s.finish(err)
		case done:
			s.finish(io.EOF)
		}
	}
}

// Close ends the stream early and releases the connection. It may be called
// from another goroutine, and it unblocks a waiting Next.
func (s *stream) Close() error {
	s.closed.Store(true)
	s.shutdown()
	return nil
}

func (s *stream) finish(err error) {
	var e *Error
	if errors.As(err, &e) {
		e.Message = s.redact(e.Message)
		e.Host = s.host
		e.Usage = s.dec.usage()
		if e.RequestID == "" {
			e.RequestID = s.requestID
		}
	}
	s.end = err
	s.shutdown()
}

func (s *stream) shutdown() {
	s.once.Do(func() {
		s.timer.Stop()
		s.cancel()
		if s.body != nil {
			s.body.Close()
		}
	})
}

// readError names why reading the body stopped.
func (s *stream) readError(err error) error {
	switch {
	case errors.Is(err, io.EOF):
		return &Error{Family: s.family, Kind: KindStreamTruncated, Message: "stream ended before the response did"}
	case errors.Is(err, bufio.ErrTooLong):
		return &Error{Family: s.family, Kind: KindProtocol, Message: "stream frame exceeds the size limit", Err: err}
	}
	return s.transportError(err)
}

// transportError names a failure below HTTP. The order matters: cancelling on
// a timeout or Close also surfaces as a context error.
func (s *stream) transportError(err error) error {
	e := &Error{Family: s.family, Host: s.host, Kind: KindNetwork, Message: s.redact(err.Error()), Err: err}
	switch {
	case s.timedOut.Load():
		e.Kind = KindIdleTimeout
		e.Message = fmt.Sprintf("nothing received for %s", s.idle)
	case s.closed.Load():
		e.Kind = KindCanceled
		e.Message = "stream closed"
	case s.parent.Err() != nil:
		e.Kind = KindCanceled
		e.Err = s.parent.Err()
	}
	return e
}

// liveReader restarts the idle timer whenever bytes arrive, which counts a
// provider's keep-alive pings as life even though they yield no event.
type liveReader struct {
	r     io.Reader
	timer *time.Timer
	idle  time.Duration
}

func (l *liveReader) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	if n > 0 {
		l.timer.Reset(l.idle)
	}
	return n, err
}

// turn is the part of decoding a response that both families share.
type turn struct {
	family string
	priced string // the provider whose usage and prices these are: Claude on Vertex is priced as Anthropic
	counts *ledger.Counter
	calls  []ToolCall
	text   bool   // visible text arrived
	bad    *Error // a call that must not run, reported at the end of the stream
	// broken is a call whose arguments didn't arrive whole. Whether that is a
	// stream that broke, worth sending again, or a response that ran out of output
	// tokens, which would only run out again, is for the end of the stream to say.
	broken *Error
	ended  []CutCall // every call in the response, in the order each ended
}

func newTurn(family string) turn { return newTurnCounting(family, family) }

// newTurnCounting is newTurn for a family whose usage is read, and priced, as another's.
func newTurnCounting(family, counted string) turn {
	return turn{family: family, priced: counted, counts: ledger.NewCounter(counted)}
}

func (t *turn) count(f frame) { t.counts.Frame(f.data) }

// addCall records a finished call, or marks the response bad if its arguments
// aren't complete. The failure waits for the end of the stream so that the
// error carries the final usage.
func (t *turn) addCall(id, name string, args json.RawMessage, freeform bool) {
	switch {
	case id == "" || name == "":
		t.fail(KindProtocol, "tool call without an id or a name")
	case len(args) == 0:
		t.calls = append(t.calls, ToolCall{ID: id, Name: name, Arguments: json.RawMessage("{}"), Freeform: freeform})
		t.ended = append(t.ended, CutCall{ID: id, Name: name, Whole: true, Arguments: json.RawMessage("{}")})
	case !json.Valid(args):
		t.cutOff(id, name, fmt.Sprintf("arguments of tool call %s are not valid JSON", id))
	default:
		t.calls = append(t.calls, ToolCall{ID: id, Name: name, Arguments: args, Freeform: freeform})
		t.ended = append(t.ended, CutCall{ID: id, Name: name, Whole: true, Arguments: args})
	}
}

func (t *turn) fail(kind Kind, message string) {
	if t.bad == nil {
		t.bad = &Error{Family: t.family, Kind: kind, Message: message}
	}
}

// cutOff records a call whose arguments never arrived whole. It never runs.
func (t *turn) cutOff(id, name, message string) {
	if id == "" || name == "" {
		t.fail(KindProtocol, "tool call without an id or a name")
		return
	}
	t.ended = append(t.ended, CutCall{ID: id, Name: name})
	if t.broken == nil {
		t.broken = &Error{Family: t.family, Kind: KindTruncatedToolCall, Message: message}
	}
}

// done closes the response. Everything that decides whether a tool call may
// run is here, so both families apply the same rules.
func (t *turn) done(stop, reason string, output []json.RawMessage) ([]StreamEvent, bool, error) {
	fail := func(kind Kind, message string) ([]StreamEvent, bool, error) {
		return nil, true, &Error{Family: t.family, Kind: kind, Code: reason, Message: message}
	}
	calls := t.calls
	switch {
	case stop == StopRefusal:
		calls = nil
	case t.bad != nil:
		return nil, true, t.bad
	case stop == StopMaxTokens && len(t.ended) > 0:
		// The model ran out of room. The same request would run out again, so this
		// is an answer and not a failure: none of its calls run, and each is answered
		// as cut off, which tells the model to send less at once.
		return []StreamEvent{newEvent(EventDone, Done{
			StopReason:     stop,
			ProviderReason: reason,
			CutCalls:       t.ended,
			Output:         output,
			Usage:          t.report(),
		})}, true, nil
	case t.broken != nil:
		return nil, true, t.broken
	case reason == contextStop && !t.text && len(calls) == 0:
		// There was no room to answer in at all, so this is the same as a refusal of
		// the request, and the session can compact and ask again.
		return fail(KindContextOverflow, "the context window was full before the model could answer")
	case stop == StopEnd && len(calls) > 0:
		stop = StopToolUse
	case stop == StopEnd && !t.text:
		return fail(KindEmptyResponse, "the response has no text and no tool call")
	case stop == StopToolUse && len(calls) == 0:
		return fail(KindProtocol, "the response stopped for a tool call and has none")
	case stop != StopToolUse:
		calls = nil
	}
	return []StreamEvent{newEvent(EventDone, Done{
		StopReason:     stop,
		ProviderReason: reason,
		ToolCalls:      calls,
		Output:         output,
		Usage:          t.report(),
	})}, true, nil
}

func (t *turn) usage() *Usage {
	u := t.report()
	if !u.known() {
		return nil
	}
	return &u
}

// report is the response's usage so far.
func (t *turn) report() Usage {
	r := t.counts.Response()
	return Usage{ModelUsage: r.ModelUsage(t.priced), ContextTokens: r.Context}
}
