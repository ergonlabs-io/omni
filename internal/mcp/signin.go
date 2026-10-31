package mcp

import (
	"errors"
	"net/http"
	"sync"

	"github.com/ergonlabs-io/omni/internal/mcp/auth"
)

// Auth is what a session can ask of the sign-ins the daemon holds. None of it hands
// over a credential: Wrap adds one to a request on the way out, and the others say
// whether there is one. A session has no way to get at one, and neither does a
// server's file, which can only name a URL.
type Auth interface {
	// Wrap returns a transport that adds what was bound to exactly this URL.
	Wrap(url string, base http.RoundTripper) http.RoundTripper
	// Describe says, for an approval, what connecting to a URL would use.
	Describe(url string) string
	// Ready says whether a URL has something worth trying.
	Ready(url string) bool
}

// signInTrap notes that a server wants a sign-in. An SDK between here and the
// transport is free to reword an error, so this is taken at the transport and
// doesn't rely on one surviving the trip back.
type signInTrap struct {
	next http.RoundTripper

	mu   sync.Mutex
	last *auth.NeedsSignIn
}

func (t *signInTrap) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	var needs *auth.NeedsSignIn
	if errors.As(err, &needs) {
		t.mu.Lock()
		t.last = needs
		t.mu.Unlock()
	}
	return resp, err
}

// take returns what was noted since it last asked.
func (t *signInTrap) take() *auth.NeedsSignIn {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	needs := t.last
	t.last = nil
	return needs
}

// authTransport is the transport under the guard for one server, and the trap on
// it. Neither exists without sign-ins to use.
func (m *Servers) authTransport(s Server) (func(http.RoundTripper) http.RoundTripper, *signInTrap) {
	if m.opts.Auth == nil {
		return nil, nil
	}
	trap := &signInTrap{}
	return func(base http.RoundTripper) http.RoundTripper {
		trap.next = m.opts.Auth.Wrap(s.URL, base)
		return trap
	}, trap
}

// awaitsSignIn is the answer for a server known to need a person, for as long as it
// does. Asking again would mean another approval for a connection that can't work,
// which is what a model trying again would turn into a loop.
func (m *Servers) awaitsSignIn(s *server) error {
	m.mu.Lock()
	waiting := s.signIn
	m.mu.Unlock()
	if waiting == "" {
		return nil
	}
	// This can reach the keychain, so nothing else waits on it.
	if m.opts.Auth == nil || !m.opts.Auth.Ready(s.URL) {
		return refusal(waiting)
	}
	m.mu.Lock()
	s.signIn = ""
	m.mu.Unlock()
	return nil
}

// signInNeeded records a server's need for a person, and is the model's answer. A
// server refused before it did anything, so this is a definite no, not an unknown.
func (m *Servers) signInNeeded(s *server, needs *auth.NeedsSignIn) error {
	if needs.Hold {
		m.mu.Lock()
		s.signIn = needs.Error()
		m.mu.Unlock()
	}
	return refusal(needs.Error())
}

// signInFor is the answer for a request that failed because a server wants a
// person. It's nil for any other outcome, which the caller goes on to deal with.
func (m *Servers) signInFor(s *server, conn *connection, err error) error {
	if err == nil {
		return nil
	}
	if needs := conn.trap.take(); needs != nil {
		return m.signInNeeded(s, needs)
	}
	return nil
}
