// Package auth holds the credentials for MCP servers: sign-ins and tokens for HTTP
// servers, and secrets for stdio servers (see stdio.go for the rules those add).
//
// A server's URL comes from a file in a repository, so the file must never be able
// to pick a secret and send it somewhere. Here a person binds a credential to one
// URL, outside the repository, by signing in or by giving a token. The daemon keeps
// it in the operating system's keychain and adds it to requests itself, which is
// possible because HTTP servers are reached from the daemon, outside the sandbox.
// The rules that follow from that:
//
//   - A credential goes only to the URL it was bound to, compared in canonical form.
//     A file naming any other URL gets nothing. Nothing in a repository is an input
//     to this package except a URL, and that only as something to look up.
//   - A session, a model and anything in the sandbox never see a credential. They
//     see a server that works, or a server that needs a person to sign in. Text
//     coming back from a server has the token taken out, in case it echoes it.
//   - Everything a server says during sign-in is untrusted. Addresses in it are held
//     to https and to the network the server itself is on, and a person sees the
//     host a browser would go to before anything opens.
//   - Provider credentials can't be bound. This package is no way around the hold
//     on real provider credentials in native sessions.
//
// Nothing here runs at daemon start, and the keychain isn't touched until something
// needs it, so a daemon with no HTTP servers never causes a keychain prompt.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// expirySkew renews a token this long before it runs out, so that it doesn't
	// run out on the way.
	expirySkew = 30 * time.Second
	// keychainRetry is how long a keychain that couldn't be read is left alone. A
	// locked one must not make every request wait on it.
	keychainRetry = time.Minute
	// minStaticToken is the shortest token accepted, and what lets an echoed one
	// be taken out of responses without mangling them.
	minStaticToken = 8
	// maxStepUps is how many times the same missing scopes get a useful answer.
	maxStepUps = 3
)

// Kinds of binding.
const (
	KindSignIn = "sign-in"
	KindToken  = "token"
)

// States of a binding.
const (
	StateReady       = "ready"
	StateNeedsSignIn = "needs-sign-in"
)

// Why a server can't be used until a person does something. These go to a session,
// and hold nothing that came from a server.
const (
	reasonNone      = "needs a sign-in, and none has been given"
	reasonExpired   = "needs a new sign-in, because the last one has run out"
	reasonRefused   = "refused the sign-in omni holds for it"
	reasonToken     = "refused the token given for it"
	reasonScope     = "needs more access than the sign-in gave"
	reasonScopeLast = "still wants more access after several sign-ins, so signing in again won't help"
	reasonKeychain  = "needs a sign-in, and the keychain holding them can't be read"
)

// NeedsSignIn is a server that can't be used without a person. A request that gets
// this never reached a tool: a 401 or a 403 is a server refusing before it acts.
type NeedsSignIn struct {
	URL    string
	Reason string
	// Hold says the server is no use to anyone until a person acts, as opposed to
	// one operation wanting more than the sign-in gave.
	Hold bool
	// Static says the way to fix it is to give a new token.
	Static bool
}

func (e *NeedsSignIn) Error() string {
	if e.Futile() {
		return fmt.Sprintf("%s %s. Treat this as a permanent refusal", e.URL, e.Reason)
	}
	command := "omni mcp login"
	if e.Static {
		command = "omni mcp token"
	}
	return fmt.Sprintf("%s %s. A person has to run `%s %s`. Trying again before then won't help.", e.URL, e.Reason, command, e.URL)
}

// Futile says nothing a person does here would change the answer.
func (e *NeedsSignIn) Futile() bool { return e.Reason == reasonScopeLast }

// Options configure a Manager.
type Options struct {
	// Keychain is where credentials live. OSKeychain is the real one.
	Keychain Keychain
	// ClientMetadataURL is where omni's client metadata document is published. It
	// is checked before each use, so a sign-in doesn't depend on it being up.
	ClientMetadataURL string
	// KnownKeys returns the provider keys this machine holds, which can't be bound.
	KnownKeys func() []string
	// Home is omni's home, where a sign-in's port on loopback is noted as omni's own
	// while it waits. "" notes it nowhere, for a test.
	Home string
	// SignInTimeout is how long a person has in the browser.
	SignInTimeout time.Duration
	// Seen is told each value a stdio server is given or bound, so that what a
	// session's tools say can be redacted of it. Nil means nobody is.
	Seen func(value string)
	Now  func() time.Time
	Logf func(format string, args ...any)
}

// DefaultClientMetadataURL is omni's client metadata document.
const DefaultClientMetadataURL = "https://ergonlabs.io/docs/omni/mcp-client.json"

// Manager holds every binding on this machine, for the daemon.
type Manager struct {
	opts    Options
	vault   vault
	network network

	loadMu sync.Mutex // one keychain read at a time
	saveMu sync.Mutex // one keychain write at a time, newest last

	mu       sync.Mutex
	loaded   bool
	failed   bool
	retryAt  time.Time
	data     contents
	signIns  map[string]*signIn
	renewing map[string]*sync.Mutex
	closed   bool
}

// New returns a Manager. It reads nothing yet.
func New(opts Options) *Manager {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	return &Manager{
		opts:     opts,
		vault:    vault{opts.Keychain},
		data:     newContents(),
		signIns:  map[string]*signIn{},
		renewing: map[string]*sync.Mutex{},
	}
}

func (m *Manager) now() time.Time { return m.opts.Now() }

func (m *Manager) known() []string {
	if m.opts.KnownKeys == nil {
		return nil
	}
	return m.opts.KnownKeys()
}

// Close ends any sign-in in progress.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	pending := make([]*signIn, 0, len(m.signIns))
	for _, s := range m.signIns {
		pending = append(pending, s)
	}
	m.mu.Unlock()
	for _, s := range pending {
		s.stop()
	}
}

// ensure reads the keychain the first time anything needs it. Failing leaves nothing
// bound, which is a server that needs a sign-in, and isn't tried again for a while.
func (m *Manager) ensure() {
	m.loadMu.Lock()
	defer m.loadMu.Unlock()
	m.mu.Lock()
	skip := m.loaded || m.now().Before(m.retryAt)
	m.mu.Unlock()
	if skip {
		return
	}
	data, err := m.vault.load()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.failed = true
		m.retryAt = m.now().Add(keychainRetry)
		m.opts.Logf("mcp sign-ins can't be read: %v", err)
		return
	}
	m.data, m.loaded, m.failed = data, true, false
}

// save writes what is held. The snapshot is taken inside saveMu, so that a later
// change is never overwritten by an earlier one. Nothing is written over a keychain
// that couldn't be read, which would lose what is in it.
func (m *Manager) save() error {
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.mu.Lock()
	loaded := m.loaded
	data := m.data.clone()
	m.mu.Unlock()
	if !loaded {
		return refusal("the keychain can't be read, so nothing was changed")
	}
	return m.vault.save(data)
}

func (m *Manager) savedClient(issuer string) (clientInfo, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.data.Clients[issuer]
	return c, ok
}

// keep stores what a finished sign-in got.
func (m *Manager) keep(s *signIn, t tokenResponse) error {
	now := m.now()
	doc := s.found.doc
	host := ""
	if u, err := url.Parse(doc.AuthorizationEndpoint); err == nil {
		host = u.Host
	}
	b := &binding{
		bindingMeta: bindingMeta{
			URL:                s.found.server,
			Kind:               KindSignIn,
			Resource:           s.found.resource,
			Issuer:             doc.Issuer,
			AuthorizationHost:  host,
			TokenEndpoint:      doc.TokenEndpoint,
			RevocationEndpoint: doc.RevocationEndpoint,
			Reach:              s.fetch.limit,
			Scopes:             s.scopes,
			Expiry:             expiry(t, now),
		},
		access:  NewSecret(t.AccessToken),
		refresh: NewSecret(t.RefreshToken),
		client:  s.client,
	}
	m.mu.Lock()
	old := m.data.Bindings[b.URL]
	oldClient, hadClient := m.data.Clients[doc.Issuer]
	if old != nil {
		b.StepKey, b.StepCount = old.StepKey, old.StepCount
	}
	m.data.Bindings[b.URL] = b
	if s.client.Kind != clientDocument {
		m.data.Clients[doc.Issuer] = s.client
	}
	m.mu.Unlock()
	if err := m.save(); err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if old == nil {
			delete(m.data.Bindings, b.URL)
		} else {
			m.data.Bindings[b.URL] = old
		}
		if hadClient {
			m.data.Clients[doc.Issuer] = oldClient
		} else {
			delete(m.data.Clients, doc.Issuer)
		}
		return fmt.Errorf("the sign-in worked, but the keychain wouldn't keep it: %w", err)
	}
	return nil
}

// SetToken binds a token a person gave to one server URL, for servers without OAuth.
func (m *Manager) SetToken(url, token string) error {
	server, err := serverURL(url)
	if err != nil {
		return err
	}
	token = strings.TrimSpace(token)
	if rest, ok := cutPrefixFold(token, "bearer "); ok {
		token = strings.TrimSpace(rest)
	}
	switch {
	case !validToken(token):
		return refusal("that token can't be used: it has spaces or control characters in it")
	case len(token) < minStaticToken:
		return refusal("that token is too short to be real")
	case providerKey(token, m.known()):
		return refusal("that's a model provider's key, and provider credentials can't be bound to an MCP server")
	}
	m.ensure()
	b := &binding{
		bindingMeta: bindingMeta{URL: server, Kind: KindToken},
		access:      NewSecret(token),
	}
	m.mu.Lock()
	old := m.data.Bindings[server]
	m.data.Bindings[server] = b
	m.mu.Unlock()
	if err := m.save(); err != nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if old == nil {
			delete(m.data.Bindings, server)
		} else {
			m.data.Bindings[server] = old
		}
		return err
	}
	return nil
}

func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// BoundServer is one binding as a person may see it. There's no field that could hold a
// credential, so no answer built from this can leak one.
type BoundServer struct {
	URL               string   `json:"url"`
	Kind              string   `json:"kind"`
	State             string   `json:"state"`
	Issuer            string   `json:"issuer,omitempty"`
	AuthorizationHost string   `json:"authorizationHost,omitempty"`
	Scopes            []string `json:"scopes,omitempty"`
	Expires           string   `json:"expires,omitempty"`
}

// List says what is bound.
func (m *Manager) List() ([]BoundServer, error) {
	m.ensure()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failed {
		return nil, refusal("the keychain can't be read")
	}
	out := []BoundServer{}
	for _, b := range m.data.Bindings {
		e := BoundServer{
			URL: b.URL, Kind: b.Kind, State: StateReady, Issuer: b.Issuer,
			AuthorizationHost: b.AuthorizationHost, Scopes: b.Scopes,
		}
		if b.Hold != "" {
			e.State = StateNeedsSignIn
		}
		if !b.Expiry.IsZero() {
			e.Expires = b.Expiry.UTC().Format(time.RFC3339)
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b BoundServer) int { return strings.Compare(a.URL, b.URL) })
	return out, nil
}

// SignOutResult says how a sign-out went at the authorization server. The binding
// is gone from this machine whichever way that went.
type SignOutResult struct {
	Offered bool `json:"offered"` // the authorization server has a way to revoke
	Revoked bool `json:"revoked"`
}

// SignOut drops a binding, and revokes its tokens where that's offered. The keychain
// comes first: a person who signs out with the authorization server down is still
// signed out here.
func (m *Manager) SignOut(ctx context.Context, url string) (SignOutResult, error) {
	server, err := Canonical(url)
	if err != nil {
		return SignOutResult{}, refusal(fmt.Sprintf("that server can't be used: %v", err))
	}
	m.ensure()
	m.mu.Lock()
	if !m.loaded {
		m.mu.Unlock()
		// Whether there's one for this server is what can't be known, and a person who
		// heard that there's nothing would leave it.
		return SignOutResult{}, refusal("the keychain can't be read, so nothing was signed out, and any sign-in for that server is still there. Unlock the keychain and try again in a minute")
	}
	b := m.data.Bindings[server]
	delete(m.data.Bindings, server)
	m.mu.Unlock()
	if b == nil {
		return SignOutResult{}, refusal("nothing is bound to that URL")
	}
	if err := m.save(); err != nil {
		m.mu.Lock()
		m.data.Bindings[server] = b
		m.mu.Unlock()
		return SignOutResult{}, fmt.Errorf("the keychain can't be changed, so the sign-in is still there: %w", err)
	}
	if b.RevocationEndpoint == "" {
		return SignOutResult{}, nil
	}
	out := SignOutResult{Offered: true, Revoked: true}
	f := newFetcher(b.reach(), m.network)
	for _, t := range []struct {
		value Secret
		hint  string
	}{{b.refresh, "refresh_token"}, {b.access, "access_token"}} {
		if t.value.Empty() {
			continue
		}
		if err := revoke(ctx, f, b, t.value, t.hint); err != nil {
			out.Revoked = false
		}
	}
	return out, nil
}

// revoke is RFC 7009.
func revoke(ctx context.Context, f *fetcher, b *binding, token Secret, hint string) error {
	if _, err := f.endpoint(b.RevocationEndpoint, "revocation endpoint"); err != nil {
		return err
	}
	form := url.Values{"token": {token.Reveal()}, "token_type_hint": {hint}}
	apply := b.client.identify(form)
	req, err := http.NewRequest(http.MethodPost, b.RevocationEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("the revocation can't be requested")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	apply(req)
	status, err := f.post(ctx, req, nil)
	if err != nil {
		return err
	}
	if status/100 != 2 {
		return fmt.Errorf("revocation refused (%d)", status)
	}
	return nil
}

// Describe says what a connection to a URL would use, for its approval, in words for
// a person. It's empty if nothing is bound.
func (m *Manager) Describe(rawURL string) string {
	server, err := Canonical(rawURL)
	if err != nil {
		return ""
	}
	m.ensure()
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.data.Bindings[server]
	switch {
	case b == nil:
		return ""
	case b.Kind == KindToken:
		return "the token you gave for this server"
	}
	return "your sign-in at " + b.AuthorizationHost
}

// Ready reports whether a URL has a binding that's worth trying.
func (m *Manager) Ready(rawURL string) bool {
	server, err := Canonical(rawURL)
	if err != nil {
		return false
	}
	m.ensure()
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.data.Bindings[server]
	return b != nil && b.Hold == ""
}

func (m *Manager) lockFor(server string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.renewing[server]
	if l == nil {
		l = &sync.Mutex{}
		m.renewing[server] = l
	}
	return l
}

// current returns a copy of a binding.
func (m *Manager) current(server string) (binding, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.data.Bindings[server]
	if b == nil {
		return binding{}, false
	}
	return *b, true
}

// token returns what to send to a server, renewing it first if it has run out. No
// token, and no error, means nothing is bound, and the request goes without.
func (m *Manager) token(ctx context.Context, server string) (Secret, error) {
	m.ensure()
	b, ok := m.current(server)
	if !ok {
		return Secret{}, nil
	}
	if b.Hold != "" {
		return Secret{}, b.needs(b.Hold)
	}
	if !b.expired(m.now()) {
		return b.access, nil
	}
	l := m.lockFor(server)
	l.Lock()
	defer l.Unlock()
	if b, ok = m.current(server); !ok {
		return Secret{}, nil
	}
	if !b.expired(m.now()) {
		return b.access, nil
	}
	return m.renew(ctx, b)
}

func (b binding) expired(now time.Time) bool {
	return !b.Expiry.IsZero() && !now.Add(expirySkew).Before(b.Expiry)
}

func (b binding) needs(reason string) *NeedsSignIn {
	return &NeedsSignIn{URL: b.URL, Reason: reason, Hold: true, Static: b.Kind == KindToken}
}

// renew trades a refresh token for new tokens. The caller holds the server's lock.
// The endpoint is the one vetted at sign-in, not one a server names now. A token
// that's rotated is on its way to the keychain before its successor is used.
func (m *Manager) renew(ctx context.Context, b binding) (Secret, error) {
	if b.refresh.Empty() {
		return Secret{}, m.hold(b, reasonExpired)
	}
	f := newFetcher(b.reach(), m.network)
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {b.refresh.Reveal()},
		"resource":      {b.Resource},
	}
	t, err := requestToken(ctx, f, b.TokenEndpoint, form, b.client)
	if err != nil {
		var refused *tokenError
		if errors.As(err, &refused) && refused.permanent() {
			return Secret{}, m.hold(b, reasonExpired)
		}
		return Secret{}, fmt.Errorf("the sign-in for %s couldn't be renewed: %w", b.URL, err)
	}
	if err := checkToken(t, b.Issuer, b.Resource, b.URL, m.known()); err != nil {
		m.opts.Logf("a renewed token for %s was refused: %v", b.URL, err)
		return Secret{}, m.hold(b, reasonExpired)
	}
	m.mu.Lock()
	live := m.data.Bindings[b.URL]
	if live == nil {
		m.mu.Unlock()
		return Secret{}, nil
	}
	live.access = NewSecret(t.AccessToken)
	live.Expiry = expiry(t, m.now())
	if t.RefreshToken != "" {
		live.refresh = NewSecret(t.RefreshToken)
	}
	access := live.access
	m.mu.Unlock()
	if err := m.save(); err != nil {
		// The new tokens work for as long as this daemon runs.
		m.opts.Logf("a renewed sign-in for %s couldn't be saved: %v", b.URL, err)
	}
	return access, nil
}

// hold marks a binding as needing a person, and says so.
func (m *Manager) hold(b binding, reason string) *NeedsSignIn {
	m.mu.Lock()
	if live := m.data.Bindings[b.URL]; live != nil {
		live.Hold = reason
		live.access, live.refresh = Secret{}, Secret{}
		live.Expiry = time.Time{}
	}
	m.mu.Unlock()
	if err := m.save(); err != nil {
		m.opts.Logf("the state of the sign-in for %s couldn't be saved: %v", b.URL, err)
	}
	return b.needs(reason)
}

// refused handles a 401 to a request that carried sent. It renews once and returns
// the token to try once more, or says why there's no point. A token that another
// request has already replaced is the answer in itself.
func (m *Manager) refused(ctx context.Context, server string, sent Secret) (Secret, error) {
	l := m.lockFor(server)
	l.Lock()
	defer l.Unlock()
	b, ok := m.current(server)
	switch {
	case !ok:
		return Secret{}, (&binding{bindingMeta: bindingMeta{URL: server}}).needs(reasonNone)
	case b.Hold != "":
		return Secret{}, b.needs(b.Hold)
	case b.access.Reveal() != sent.Reveal():
		return b.access, nil
	case b.Kind == KindToken:
		return Secret{}, m.hold(b, reasonToken)
	case b.refresh.Empty():
		return Secret{}, m.hold(b, reasonRefused)
	}
	return m.renew(ctx, b)
}

// giveUp is a server refusing a token that has just been renewed.
func (m *Manager) giveUp(server string) error {
	b, ok := m.current(server)
	if !ok {
		return (&binding{bindingMeta: bindingMeta{URL: server}}).needs(reasonNone)
	}
	return m.hold(b, reasonRefused)
}

// stepUp records that a server wants more scopes, for the next sign-in to ask for.
// It takes a person, so nothing retries here, and the count stops that person being
// sent round in a circle by a server that's never satisfied.
func (m *Manager) stepUp(server string, scopes []string) error {
	m.mu.Lock()
	b := m.data.Bindings[server]
	if b == nil {
		m.mu.Unlock()
		return &NeedsSignIn{URL: server, Reason: reasonNone, Hold: true}
	}
	key := strings.Join(slices.Sorted(slices.Values(scopes)), " ")
	if b.StepKey == key {
		b.StepCount++
	} else {
		b.StepKey, b.StepCount = key, 1
	}
	b.Pending = union(b.Pending, scopes)
	out := &NeedsSignIn{URL: server, Reason: reasonScope, Static: b.Kind == KindToken}
	if b.StepCount > maxStepUps {
		out.Reason = reasonScopeLast
	}
	m.mu.Unlock()
	if err := m.save(); err != nil {
		m.opts.Logf("the scopes wanted by %s couldn't be saved: %v", server, err)
	}
	return out
}

// noneBound is the answer for a server that wants a sign-in when nothing is bound.
func (m *Manager) noneBound(server string) error {
	m.mu.Lock()
	failed := m.failed
	m.mu.Unlock()
	reason := reasonNone
	if failed {
		reason = reasonKeychain
	}
	return &NeedsSignIn{URL: server, Reason: reason, Hold: true}
}
