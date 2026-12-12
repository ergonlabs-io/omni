package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ergonlabs-io/omni/internal/ownports"
)

const (
	// defaultSignInTimeout is how long a person has in the browser. The listener
	// doesn't outlive it.
	defaultSignInTimeout = 5 * time.Minute
	// pendingLife is how long a sign-in waits for its person to confirm.
	pendingLife = 10 * time.Minute
	maxPending  = 8
	// maxStrays is how many requests without the right state a listener puts up
	// with. Anything on this machine can reach it, and none of them can do harm,
	// but one that keeps trying has no business keeping it open.
	maxStrays = 16

	callbackPath = "/callback"
)

// Where a sign-in has got to.
const (
	SignInPending = "pending" // waiting for a person to confirm
	SignInOpen    = "open"    // waiting for a person in the browser
	SignInDone    = "done"
	SignInFailed  = "failed"
)

// BeginRequest starts a sign-in. Everything in it comes from a person.
type BeginRequest struct {
	URL      string
	ClientID string
	Scopes   []string
}

// SignInPrompt is what a person is shown before anything opens. The host is read from the
// address the browser would be sent to, not from anything the server calls itself.
type SignInPrompt struct {
	SignIn            string   `json:"signIn"`
	Server            string   `json:"server"`
	Issuer            string   `json:"issuer"`
	AuthorizationHost string   `json:"authorizationHost"`
	Scopes            []string `json:"scopes"`
}

// SignInOpened is what to send a browser to.
type SignInOpened struct {
	AuthorizeURL      string `json:"authorizeUrl"`
	AuthorizationHost string `json:"authorizationHost"`
}

// SignInProgress is where a sign-in has got to, and why it failed if it did.
type SignInProgress struct {
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"`
}

// signIn is one attempt.
type signIn struct {
	id        string
	found     *discovery
	fetch     *fetcher
	client    clientInfo
	scopes    []string
	state     Secret
	verifier  Secret
	created   time.Time
	listener  net.Listener
	redirect  string
	cancel    context.CancelFunc
	authorize string

	mu       sync.Mutex
	progress SignInProgress
}

func (s *signIn) status() SignInProgress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.progress
}

func (s *signIn) set(p SignInProgress) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.progress = p
}

func randomText(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeSegment(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

// challengeFor is the S256 method of RFC 7636.
func challengeFor(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Begin finds out what signing in to a server involves, and opens nothing. The
// result is for a person to read and agree to: nothing a server said reaches a
// browser until Open is called with it.
func (m *Manager) Begin(ctx context.Context, r BeginRequest) (SignInPrompt, error) {
	server, err := serverURL(r.URL)
	if err != nil {
		return SignInPrompt{}, err
	}
	u, err := url.Parse(server)
	if err != nil {
		return SignInPrompt{}, err
	}
	m.ensure()
	f := newFetcher(reachOf(ctx, u.Hostname()))
	d, err := discover(ctx, f, server)
	if err != nil {
		return SignInPrompt{}, err
	}
	client, err := m.chooseClient(ctx, f, d, r.ClientID)
	if err != nil {
		return SignInPrompt{}, err
	}
	scopes := m.scopesFor(d, r.Scopes)
	authorize, err := f.endpoint(d.doc.AuthorizationEndpoint, "authorization endpoint")
	if err != nil {
		return SignInPrompt{}, err
	}
	s := &signIn{
		id:       randomText(18),
		found:    d,
		fetch:    f,
		client:   client,
		scopes:   scopes,
		state:    NewSecret(randomText(32)),
		verifier: NewSecret(randomText(48)),
		created:  m.now(),
		progress: SignInProgress{State: SignInPending},
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return SignInPrompt{}, errors.New("the daemon is stopping")
	}
	if m.reap() >= maxPending {
		return SignInPrompt{}, refusal("too many sign-ins are waiting. Finish or cancel one first")
	}
	m.signIns[s.id] = s
	return SignInPrompt{
		SignIn:            s.id,
		Server:            server,
		Issuer:            d.doc.Issuer,
		AuthorizationHost: authorize.Host,
		Scopes:            scopes,
	}, nil
}

// scopesFor chooses what to ask for. A person's list or the server's challenge
// says, then the server's published list, and on top of that whatever earlier
// sign-ins and step-ups have needed, so that signing in again loses nothing.
func (m *Manager) scopesFor(d *discovery, asked []string) []string {
	scopes := d.scopes
	if len(asked) > 0 {
		scopes = cleanScopes(asked)
	}
	m.mu.Lock()
	if b := m.data.Bindings[d.server]; b != nil && b.Issuer == d.doc.Issuer {
		scopes = union(b.Scopes, b.Pending, scopes)
	}
	m.mu.Unlock()
	if slices.Contains(d.doc.ScopesSupported, "offline_access") {
		scopes = union(scopes, []string{"offline_access"})
	}
	return scopes
}

// reap forgets sign-ins that are old, and returns how many are still under way. The
// caller holds m.mu.
func (m *Manager) reap() int {
	active := 0
	for id, s := range m.signIns {
		state := s.status().State
		switch {
		case state == SignInOpen:
			active++
		case m.now().Sub(s.created) > pendingLife:
			s.stop()
			delete(m.signIns, id)
		case state == SignInPending:
			active++
		}
	}
	return active
}

func (m *Manager) find(id string) (*signIn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.signIns[id]
	if s == nil {
		return nil, refusal("there is no sign-in with that ID")
	}
	return s, nil
}

// Open goes ahead with a sign-in a person has agreed to. It starts the listener and
// returns the address to send a browser to. The caller opens it: this daemon may not
// be where the person's browser is, and a person chose this, not a session.
func (m *Manager) Open(ctx context.Context, id string) (SignInOpened, error) {
	s, err := m.find(id)
	if err != nil {
		return SignInOpened{}, err
	}
	s.mu.Lock()
	if s.progress.State != SignInPending {
		defer s.mu.Unlock()
		return SignInOpened{}, refusal("that sign-in has already been started")
	}
	s.progress.State = SignInOpen
	s.mu.Unlock()

	if err := m.listen(ctx, s); err != nil {
		s.set(SignInProgress{State: SignInFailed, Problem: err.Error()})
		return SignInOpened{}, err
	}
	authorize, err := buildAuthorize(s)
	if err != nil {
		s.listener.Close()
		s.set(SignInProgress{State: SignInFailed, Problem: err.Error()})
		return SignInOpened{}, err
	}
	s.authorize = authorize.String()
	limit := m.opts.SignInTimeout
	if limit == 0 {
		limit = defaultSignInTimeout
	}
	waiting, cancel := context.WithTimeout(context.Background(), limit)
	s.mu.Lock()
	s.cancel = cancel
	s.mu.Unlock()
	go m.await(waiting, s)
	return SignInOpened{AuthorizeURL: s.authorize, AuthorizationHost: authorize.Host}, nil
}

// listen starts the loopback listener, on an address the client is registered for.
// A dynamic registration names its port, so the same one is used again if it's free,
// and if it isn't, or there's no registration yet, a new one is made.
func (m *Manager) listen(ctx context.Context, s *signIn) error {
	registered := s.client.Kind == clientRegistered
	var err error
	if registered && s.client.Port != 0 && s.client.ID != "" {
		s.listener, err = net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.client.Port)))
	}
	reuse := s.listener != nil
	if !reuse {
		if s.listener, err = net.Listen("tcp4", "127.0.0.1:0"); err != nil {
			return fmt.Errorf("can't listen for the sign-in on this machine: %w", err)
		}
	}
	// A command with full access mustn't answer in the browser's place.
	if m.opts.Home != "" {
		held, err := ownports.Listener(m.opts.Home, s.listener)
		if err != nil {
			s.listener.Close()
			return fmt.Errorf("can't listen for the sign-in on this machine: %w", err)
		}
		s.listener = held
	}
	port := s.listener.Addr().(*net.TCPAddr).Port
	s.redirect = "http://127.0.0.1:" + strconv.Itoa(port) + callbackPath
	if !registered || reuse {
		return nil
	}
	client, err := register(ctx, s.fetch, s.found.doc.RegistrationEndpoint, s.redirect, port)
	if err != nil {
		s.listener.Close()
		return err
	}
	s.client = client
	return nil
}

// buildAuthorize makes the address a browser goes to. It starts from the endpoint
// that was vetted and shown, and keeps any query that came with it.
func buildAuthorize(s *signIn) (*url.URL, error) {
	u, err := s.fetch.endpoint(s.found.doc.AuthorizationEndpoint, "authorization endpoint")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", s.client.ID)
	q.Set("redirect_uri", s.redirect)
	q.Set("state", s.state.Reveal())
	q.Set("code_challenge", challengeFor(s.verifier.Reveal()))
	q.Set("code_challenge_method", "S256")
	q.Set("resource", s.found.resource)
	if len(s.scopes) > 0 {
		q.Set("scope", strings.Join(s.scopes, " "))
	}
	u.RawQuery = q.Encode()
	return u, nil
}

// callback is what came back through the browser, once it has been checked.
type callback struct {
	code string
	err  error
}

// await runs the listener until a sign-in is over, one way or the other.
func (m *Manager) await(ctx context.Context, s *signIn) {
	defer s.stop()
	result := make(chan callback, 1)
	var once sync.Once
	finish := func(c callback) { once.Do(func() { result <- c }) }
	srv := &http.Server{
		Handler:           s.handler(finish),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(s.listener) }()

	var got callback
	select {
	case got = <-result:
	case <-ctx.Done():
		got.err = refusal("the sign-in wasn't finished in time")
		if errors.Is(ctx.Err(), context.Canceled) {
			got.err = refusal("the sign-in was cancelled")
		}
	}
	// A handler may still be writing its page. The listener goes now either way.
	s.listener.Close()
	closing, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	_ = srv.Shutdown(closing)
	if got.err == nil {
		got.err = m.redeem(s, got.code)
	}
	if got.err != nil {
		s.set(SignInProgress{State: SignInFailed, Problem: got.err.Error()})
		return
	}
	s.set(SignInProgress{State: SignInDone})
}

// handler answers the browser's redirect. A page gets the same few words whatever
// happened, so nothing from a query is ever echoed into it.
func (s *signIn) handler(finish func(callback)) http.Handler {
	var mu sync.Mutex
	strays := 0
	state := []byte(s.state.Reveal())
	host := s.listener.Addr().String()
	page := func(w http.ResponseWriter, status int, text string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.WriteHeader(status)
		fmt.Fprintf(w, "<!doctype html><title>omni</title><p>%s</p>", text)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		// The host check is what stops a web page reaching this by way of a DNS
		// name that resolves here.
		if r.Method != http.MethodGet || r.URL.Path != callbackPath || r.Host != host ||
			subtle.ConstantTimeCompare([]byte(q.Get("state")), state) != 1 {
			mu.Lock()
			strays++
			over := strays >= maxStrays
			mu.Unlock()
			if over {
				finish(callback{err: refusal("the sign-in was abandoned: something kept calling its listener with the wrong state")})
			}
			page(w, http.StatusBadRequest, "This isn't the sign-in omni is waiting for.")
			return
		}
		c := s.readResponse(q)
		finish(c)
		if c.err != nil {
			page(w, http.StatusBadRequest, "The sign-in didn't work. omni has the details.")
			return
		}
		page(w, http.StatusOK, "You're signed in. You can close this window.")
	})
}

// readResponse is the RFC 9207 check, which comes before the code goes anywhere and
// before an error is believed. A response that fails it may be from another server,
// and the MCP spec says not to show what such a response says.
func (s *signIn) readResponse(q url.Values) callback {
	issuer := s.found.doc.Issuer
	present := q.Has("iss")
	switch {
	case present && q.Get("iss") != issuer:
		return callback{err: refusal("the sign-in came back from a different authorization server, so it was thrown away")}
	case !present && s.found.doc.IssInResponses:
		return callback{err: refusal("the sign-in came back without saying which authorization server sent it, so it was thrown away")}
	}
	if e := q.Get("error"); e != "" {
		return callback{err: refusal("the authorization server said no: " + code(e))}
	}
	if q.Get("code") == "" {
		return callback{err: refusal("the sign-in came back with no authorization code")}
	}
	return callback{code: q.Get("code")}
}

// redeem turns a code into tokens, and keeps them.
func (m *Manager) redeem(s *signIn, authCode string) error {
	ctx, stop := context.WithTimeout(context.Background(), requestTimeout)
	defer stop()
	doc := s.found.doc
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCode},
		"redirect_uri":  {s.redirect},
		"code_verifier": {s.verifier.Reveal()},
		"resource":      {s.found.resource},
	}
	t, err := requestToken(ctx, s.fetch, doc.TokenEndpoint, form, s.client)
	if err != nil {
		return err
	}
	if err := checkToken(t, doc.Issuer, s.found.resource, s.found.server, m.known()); err != nil {
		return err
	}
	return m.keep(s, t)
}

// requestToken posts to a token endpoint. Its error says what the server's code was
// and nothing else from the answer.
func requestToken(ctx context.Context, f *fetcher, endpoint string, form url.Values, client clientInfo) (tokenResponse, error) {
	if _, err := f.endpoint(endpoint, "token endpoint"); err != nil {
		return tokenResponse{}, err
	}
	apply := client.identify(form)
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, errors.New("the token request can't be made")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	apply(req)
	var t tokenResponse
	status, err := f.post(ctx, req, &t)
	if err != nil {
		return tokenResponse{}, fmt.Errorf("the authorization server can't be reached: %w", err)
	}
	if status/100 != 2 {
		return tokenResponse{}, &tokenError{status: status, code: code(t.Error)}
	}
	return t, nil
}

// tokenError is a token endpoint's refusal.
type tokenError struct {
	status int
	code   string
}

func (e *tokenError) Error() string {
	return fmt.Sprintf("the authorization server refused the request (%d %s)", e.status, e.code)
}

// permanent says that trying again can't help, only a new sign-in can.
func (e *tokenError) permanent() bool {
	return e.code == "invalid_grant" || e.code == "invalid_client" || e.code == "unauthorized_client"
}

// expiry reads expires_in, which servers send as a number and sometimes a string.
func expiry(t tokenResponse, now time.Time) time.Time {
	text := strings.Trim(string(t.ExpiresIn), `"`)
	seconds, err := strconv.ParseInt(text, 10, 64)
	if err != nil || seconds <= 0 || seconds > 10*365*24*3600 {
		return time.Time{}
	}
	return now.Add(time.Duration(seconds) * time.Second)
}

// Status says how a sign-in stands.
func (m *Manager) Status(id string) (SignInProgress, error) {
	s, err := m.find(id)
	if err != nil {
		return SignInProgress{}, err
	}
	return s.status(), nil
}

// Cancel ends a sign-in and closes its listener.
func (m *Manager) Cancel(id string) error {
	s, err := m.find(id)
	if err != nil {
		return err
	}
	s.stop()
	return nil
}

// stop ends a sign-in. One with a listener ends through await, and one that hasn't
// got that far just stops being pending.
func (s *signIn) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
		return
	}
	if s.progress.State == SignInPending {
		s.progress = SignInProgress{State: SignInFailed, Problem: "the sign-in was cancelled"}
	}
}
