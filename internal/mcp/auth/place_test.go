package auth

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// pretend is a network where names are at addresses a test chose. A connection is
// checked against that address and then made to a TLS server on loopback, which stands
// for whatever is there. The names are ones httptest's certificate is good for.
type pretend struct {
	names map[string][]string
	srv   *httptest.Server

	mu     sync.Mutex
	dialed []string // the addresses that were let through
}

// at is a connection that says it's to the address it stands for.
type at struct {
	net.Conn
	remote net.Addr
}

func (c at) RemoteAddr() net.Addr { return c.remote }

func (p *pretend) network() network {
	roots := x509.NewCertPool()
	roots.AddCert(p.srv.Certificate())
	return network{roots: roots, dial: func(ctx context.Context, d *net.Dialer, _, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		addrs := p.names[host]
		if _, err := netip.ParseAddr(host); err == nil {
			addrs = []string{host}
		}
		first := errors.New("no such host")
		for i, ip := range addrs {
			to := net.JoinHostPort(ip, port)
			if err := d.Control("tcp", to, nil); err != nil {
				if i == 0 {
					first = err
				}
				continue
			}
			p.mu.Lock()
			p.dialed = append(p.dialed, ip)
			p.mu.Unlock()
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", p.srv.Listener.Addr().String())
			if err != nil {
				return nil, err
			}
			return at{conn, net.TCPAddrFromAddrPort(netip.MustParseAddrPort(to))}, nil
		}
		return nil, first
	}}
}

const placedServer = "https://example.com/mcp"

// provider is an MCP server and its authorization server in one. doc changes the
// authorization server's metadata, and issuer is where the server says that is.
type provider struct {
	issuer string
	doc    func(map[string]any)

	mu    sync.Mutex
	posts []string
}

func (s *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.URL.Path == "/mcp":
		w.WriteHeader(http.StatusUnauthorized)
	case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource"):
		send(map[string]any{"resource": placedServer, "authorization_servers": []string{s.issuer}})
	case strings.HasPrefix(r.URL.Path, "/.well-known/oauth-authorization-server"):
		doc := map[string]any{
			"issuer": s.issuer, "authorization_endpoint": s.issuer + "/authorize", "token_endpoint": s.issuer + "/token",
			"registration_endpoint": s.issuer + "/register", "revocation_endpoint": s.issuer + "/revoke",
			"code_challenge_methods_supported": []string{"S256"},
		}
		if s.doc != nil {
			s.doc(doc)
		}
		send(doc)
	default:
		s.mu.Lock()
		s.posts = append(s.posts, r.URL.Path)
		s.mu.Unlock()
		switch r.URL.Path {
		case "/register":
			w.WriteHeader(http.StatusCreated)
			send(map[string]any{"client_id": "client"})
		case "/token":
			send(map[string]any{"access_token": "access-token", "refresh_token": "refresh-token", "token_type": "Bearer", "expires_in": 60})
		}
	}
}

func (s *provider) posted() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.posts, " ")
}

// memory is a keychain in memory. authtest's can't be used here: it imports auth.
type memory map[string]string

func (m memory) Get(name string) (string, error) {
	if v, ok := m[name]; ok {
		return v, nil
	}
	return "", ErrNoItem
}

func (m memory) Put(name, value string) error { m[name] = value; return nil }

func (m memory) Delete(name string) error {
	if _, ok := m[name]; !ok {
		return ErrNoItem
	}
	delete(m, name)
	return nil
}

func placed(t *testing.T, s *provider, names map[string][]string) (*Manager, *pretend) {
	t.Helper()
	p := &pretend{names: names, srv: httptest.NewTLSServer(s)}
	t.Cleanup(p.srv.Close)
	m := New(Options{Keychain: memory{}})
	m.network = p.network()
	t.Cleanup(m.Close)
	return m, p
}

// victim is something on this machine that counts who reached it.
func victim(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

// signInTo goes through a whole sign-in, with the browser's part played.
func signInTo(t *testing.T, m *Manager) error {
	t.Helper()
	prompt, err := m.Begin(t.Context(), BeginRequest{URL: placedServer})
	if err != nil {
		return err
	}
	opened, err := m.Open(t.Context(), prompt.SignIn)
	if err != nil {
		return err
	}
	u, err := url.Parse(opened.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	back := u.Query().Get("redirect_uri") + "?" + url.Values{"code": {"code"}, "state": {u.Query().Get("state")}}.Encode()
	resp, err := http.Get(back)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		p, err := m.Status(prompt.SignIn)
		if err != nil {
			t.Fatal(err)
		}
		switch p.State {
		case SignInDone:
			return nil
		case SignInFailed:
			return errors.New(p.Problem)
		}
		time.Sleep(time.Millisecond) // sleep: a sign-in has a status to ask for and no event
	}
	t.Fatal("the sign-in never ended")
	return nil
}

// TestANameThatAlsoAnswersThisMachineReachesNothingOnIt: a public name can answer with
// this machine's address or a private one as well, and what its server says still goes
// no further than the internet.
func TestANameThatAlsoAnswersThisMachineReachesNothingOnIt(t *testing.T) {
	for name, c := range map[string]struct {
		also string
		at   string
	}{
		"plain http on this machine": {"127.0.0.1", "http://127.0.0.1:3000"},
		"https on this machine":      {"127.0.0.1", "https://127.0.0.1:3000"},
		"localhost":                  {"127.0.0.1", "https://localhost:3000"},
		"a private network":          {"10.0.0.5", "https://10.0.0.5"},
	} {
		for _, field := range []string{"token_endpoint", "registration_endpoint", "issuer"} {
			t.Run(name+" "+field, func(t *testing.T) {
				s := &provider{issuer: "https://example.com"}
				if field == "issuer" {
					s.issuer = c.at
				} else {
					s.doc = func(doc map[string]any) { doc[field] = c.at + "/x" }
				}
				// The other address comes second, so the server that answers is the public one.
				m, p := placed(t, s, map[string][]string{"example.com": {"8.8.8.8", c.also}, "localhost": {"127.0.0.1"}})
				if err := signInTo(t, m); err == nil {
					t.Fatal("it signed in")
				}
				for _, ip := range p.dialed {
					if ip != "8.8.8.8" {
						t.Fatalf("it connected to %s", ip)
					}
				}
			})
		}
	}
}

// TestANameOnlyOnThisMachineIsRefused, and told how to name a server that is.
func TestANameOnlyOnThisMachineIsRefused(t *testing.T) {
	m, p := placed(t, &provider{issuer: "https://example.com"}, map[string][]string{"example.com": {"127.0.0.1"}})
	err := signInTo(t, m)
	if err == nil || !strings.Contains(err.Error(), "has to be named by localhost") {
		t.Fatalf("%v", err)
	}
	if len(p.dialed) != 0 {
		t.Fatalf("it connected to %v", p.dialed)
	}
}

// TestAServerOnThePersonsOwnNetworkSignsIn: by name, with its authorization server
// there too, through renewal and sign-out. A name with a public address as well is
// where it answered.
func TestAServerOnThePersonsOwnNetworkSignsIn(t *testing.T) {
	for name, addrs := range map[string][]string{
		"private": {"10.0.0.5"}, "private and public": {"10.0.0.5", "8.8.8.8"}, "private and never": {"169.254.1.1", "10.0.0.5"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &provider{issuer: "https://auth.example.com"}
			m, _ := placed(t, s, map[string][]string{"example.com": addrs, "auth.example.com": {"10.0.0.6"}})
			if err := signInTo(t, m); err != nil {
				t.Fatal(err)
			}
			now := time.Now().Add(time.Hour)
			m.opts.Now = func() time.Time { return now }
			if _, err := m.token(t.Context(), placedServer); err != nil {
				t.Fatal(err)
			}
			if out, err := m.SignOut(t.Context(), placedServer); err != nil || !out.Revoked {
				t.Fatalf("%+v, %v", out, err)
			}
			if got := s.posted(); got != "/register /token /token /revoke /revoke" {
				t.Fatal(got)
			}
		})
	}
}

// TestAnOldBindingIsHeldToItsHost: a sign-in kept before names were held off this
// machine says it may go there, and its renewal and revocation don't.
func TestAnOldBindingIsHeldToItsHost(t *testing.T) {
	target, hits := victim(t)
	for _, scheme := range []string{"http://", "https://"} {
		place := scheme + strings.TrimPrefix(target, "http://") + "/x"
		m := New(Options{Keychain: memory{}})
		defer m.Close()
		m.ensure()
		m.data.Bindings[placedServer] = &binding{
			bindingMeta: bindingMeta{
				URL: placedServer, Kind: KindSignIn, TokenEndpoint: place, RevocationEndpoint: place,
				Reach: reachLoopback, Expiry: time.Now().Add(-time.Hour),
			},
			access: NewSecret("access-token"), refresh: NewSecret("refresh-token"),
		}
		if _, err := m.token(t.Context(), placedServer); err == nil {
			t.Error("it was renewed")
		}
		out, err := m.SignOut(t.Context(), placedServer)
		if err != nil || out.Revoked {
			t.Errorf("%+v, %v", out, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("something on this machine was reached %d times", n)
	}
}

// TestLocalhostIsThisMachine: plain http is allowed to it, so it can't be a name that
// some resolver puts elsewhere.
func TestLocalhostIsThisMachine(t *testing.T) {
	for _, host := range []string{"localhost", "app.localhost"} {
		for ip, ok := range map[string]bool{"127.0.0.1": true, "::1": true, "10.0.0.5": false, "8.8.8.8": false} {
			err := reachLoopback.control(host)("tcp", net.JoinHostPort(ip, strconv.Itoa(80)), nil)
			if (err == nil) != ok {
				t.Errorf("%s at %s: %v", host, ip, err)
			}
		}
	}
}
