package auth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/auth/authtest"
	"github.com/ergonlabs-io/omni/internal/ownports"
)

func manager(t *testing.T, opts ...func(*auth.Options)) (*auth.Manager, *authtest.Keychain) {
	t.Helper()
	k := authtest.NewKeychain()
	o := auth.Options{Keychain: k}
	for _, f := range opts {
		f(&o)
	}
	m := auth.New(o)
	t.Cleanup(m.Close)
	return m, k
}

// post sends an MCP request through a wrapped transport.
func post(t *testing.T, rt http.RoundTripper, target string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	return rt.RoundTrip(req)
}

func wrapped(m *auth.Manager, target string) http.RoundTripper {
	return m.Wrap(target, http.DefaultTransport)
}

func needs(t *testing.T, err error) *auth.NeedsSignIn {
	t.Helper()
	var n *auth.NeedsSignIn
	if !errors.As(err, &n) {
		t.Fatalf("got %v, want a needs-sign-in error", err)
	}
	return n
}

func TestCanonicalSameAndDifferent(t *testing.T) {
	same := [][2]string{
		{"https://Example.COM/mcp", "https://example.com/mcp"},
		{"HTTPS://example.com/mcp", "https://example.com/mcp"},
		{"https://example.com:443/mcp", "https://example.com/mcp"},
		{"http://localhost:80/mcp", "http://localhost/mcp"},
		{"https://example.com/", "https://example.com"},
		{"https://example.com/a/../mcp", "https://example.com/mcp"},
		{"https://example.com/./mcp", "https://example.com/mcp"},
		{"https://example.com/%6Dcp", "https://example.com/mcp"},
		{"https://example.com/a%2fb", "https://example.com/a%2Fb"},
		{"https://[::1]:443/x", "https://[::1]/x"},
	}
	for _, c := range same {
		a, err := auth.Canonical(c[0])
		if err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
		b, err := auth.Canonical(c[1])
		if err != nil {
			t.Fatalf("%s: %v", c[1], err)
		}
		if a != b {
			t.Errorf("%s and %s should be one URL: %s, %s", c[0], c[1], a, b)
		}
	}
	different := [][2]string{
		{"https://example.com/mcp", "https://example.com/mcp/"},
		{"https://example.com/mcp", "https://example.com/MCP"},
		{"https://example.com/mcp", "https://example.com/mcp?x=1"},
		{"https://example.com/mcp?a=1", "https://example.com/mcp?a=2"},
		{"https://example.com/mcp", "http://example.com/mcp"},
		{"https://example.com/mcp", "https://example.com:8443/mcp"},
		{"https://example.com/mcp", "https://sub.example.com/mcp"},
		{"https://example.com/mcp", "https://example.com./mcp"},
		{"https://example.com/a%2Fb", "https://example.com/a/b"},
	}
	for _, c := range different {
		a, _ := auth.Canonical(c[0])
		b, _ := auth.Canonical(c[1])
		if a == b {
			t.Errorf("%s and %s are different URLs", c[0], c[1])
		}
	}
	for _, bad := range []string{
		"", "example.com", "ftp://example.com/", "https://user:pw@example.com/", "https://example.com/#f", "https://example.com/#",
		"https://exa mple.com/", "https://example.com\\@evil.com/", "https://éxample.com/", "https:///mcp", "https://example.com:99999/",
	} {
		if got, err := auth.Canonical(bad); err == nil {
			t.Errorf("%q should be refused, got %s", bad, got)
		}
	}
}

func TestSecretDoesNotPrint(t *testing.T) {
	const value = "planted-secret-value"
	s := auth.NewSecret(value)
	type holder struct {
		Open   auth.Secret
		hidden auth.Secret
		ptr    *auth.Secret
	}
	h := holder{s, s, &s}
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "secret", s)
	encoded, _ := json.Marshal(h)
	for _, text := range []string{
		fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q %x %d", s, s, s, s, s, s, s),
		fmt.Sprintf("%v %+v %#v", h, h, h), fmt.Sprintf("%v %+v %#v", &h, &h, &h),
		string(encoded), logged.String(),
	} {
		if strings.Contains(text, value) {
			t.Errorf("a secret printed: %s", text)
		}
	}
	if s.Reveal() != value {
		t.Fatal("Reveal must return the value")
	}
}

func TestSignInEndToEnd(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ChallengeScope = "files:read"
	w.HeaderMetadata = true
	m, _ := manager(t)
	prompt, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()})
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(w.AS.URL, "http://")
	if prompt.AuthorizationHost != host || prompt.Issuer != w.Issuer() || prompt.Server != w.URL() {
		t.Fatalf("prompt = %+v", prompt)
	}
	// Nothing has gone to a browser, or been registered, before a person agrees.
	if len(w.Authorizes) != 0 || len(w.Registrations) != 0 {
		t.Fatal("Begin must not start anything")
	}
	opened, err := m.Open(t.Context(), prompt.SignIn)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(opened.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != prompt.AuthorizationHost {
		t.Fatalf("the browser goes to %s, and the person was shown %s", u.Host, prompt.AuthorizationHost)
	}
	if _, err := m.Open(t.Context(), prompt.SignIn); err == nil {
		t.Fatal("a sign-in opens once")
	}
	if _, err := authtest.Browser(opened.AuthorizeURL); err != nil {
		t.Fatal(err)
	}
	if p := authtest.WaitSignIn(t, m, prompt.SignIn); p.State != auth.SignInDone {
		t.Fatalf("%+v", p)
	}

	q := w.Authorizes[0]
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" {
		t.Errorf("no PKCE or state: %v", q)
	}
	if q.Get("resource") != w.URL() {
		t.Errorf("resource = %q", q.Get("resource"))
	}
	if !strings.Contains(q.Get("scope"), "files:read") || !strings.Contains(q.Get("scope"), "offline_access") {
		t.Errorf("scope = %q", q.Get("scope"))
	}
	back, _ := url.Parse(q.Get("redirect_uri"))
	if back.Hostname() != "127.0.0.1" || back.Path != "/callback" {
		t.Errorf("redirect = %s", back)
	}
	form := w.TokenForms[0]
	if form.Get("resource") != w.URL() || form.Get("code_verifier") == "" || form.Get("redirect_uri") != q.Get("redirect_uri") {
		t.Errorf("token request = %v", form)
	}
	if got := w.Registrations[0]["application_type"]; got != "native" {
		t.Errorf("application_type = %v", got)
	}

	resp, err := post(t, wrapped(m, w.URL()), w.URL())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if got := w.MCPHeaders[len(w.MCPHeaders)-1]; got != "Bearer access-0" {
		t.Fatalf("Authorization = %q", got)
	}

	// The listener went with the sign-in.
	if _, err := net.DialTimeout("tcp", back.Host, 200*time.Millisecond); err == nil {
		t.Error("the listener is still open")
	}
}

// Connecting can be open to anyone with only some calls held back. Going by the first
// request alone left a person with no way to sign in to such a server.
func TestAServerThatOnlyHoldsSomeCallsBackCanBeSignedInTo(t *testing.T) {
	w := authtest.NewWorld(t)
	w.OpenHandshake = true
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
}

func TestAServerWithNoSignInSaysSo(t *testing.T) {
	open := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(open.Close)
	m, _ := manager(t)
	_, err := m.Begin(t.Context(), auth.BeginRequest{URL: open.URL + "/mcp"})
	if err == nil || !strings.Contains(err.Error(), "doesn't need one") {
		t.Fatal(err)
	}
}

func TestListenerIsOnLoopbackOnly(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	prompt, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := m.Open(t.Context(), prompt.SignIn)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(opened.AuthorizeURL)
	back, _ := url.Parse(u.Query().Get("redirect_uri"))
	if ip := net.ParseIP(back.Hostname()); ip == nil || !ip.IsLoopback() {
		t.Fatalf("redirect host %s isn't loopback", back.Hostname())
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		ip, _, _ := net.ParseCIDR(a.String())
		if ip == nil || ip.IsLoopback() || ip.To4() == nil {
			continue
		}
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip.String(), back.Port()), 200*time.Millisecond)
		if err == nil {
			c.Close()
			t.Errorf("the listener answers on %s", ip)
		}
	}
	m.Cancel(prompt.SignIn)
}

func openSignIn(t *testing.T, w *authtest.World, m *auth.Manager) (auth.SignInPrompt, auth.SignInOpened, url.Values) {
	t.Helper()
	prompt, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := m.Open(t.Context(), prompt.SignIn)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(opened.AuthorizeURL)
	return prompt, opened, u.Query()
}

// respond visits the loopback listener as an authorization response would.
func respond(t *testing.T, redirect string, q url.Values) int {
	t.Helper()
	resp, err := http.Get(redirect + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestWrongStateIsIgnored(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	prompt, opened, q := openSignIn(t, w, m)
	redirect := q.Get("redirect_uri")
	if got := respond(t, redirect, url.Values{"code": {"stolen"}, "state": {"wrong"}, "iss": {w.Issuer()}}); got != 400 {
		t.Fatalf("status %d", got)
	}
	respond(t, redirect, url.Values{"code": {"stolen"}, "iss": {w.Issuer()}})
	if len(w.TokenForms) != 0 {
		t.Fatal("a code without the right state went to the token endpoint")
	}
	if _, err := authtest.Browser(opened.AuthorizeURL); err != nil {
		t.Fatal(err)
	}
	if p := authtest.WaitSignIn(t, m, prompt.SignIn); p.State != auth.SignInDone {
		t.Fatalf("a stray request must not end the sign-in: %+v", p)
	}
}

func TestRepeatedStraysEndTheSignIn(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	prompt, _, q := openSignIn(t, w, m)
	for range 16 {
		respond(t, q.Get("redirect_uri"), url.Values{"state": {"guess"}})
	}
	if p := authtest.WaitSignIn(t, m, prompt.SignIn); p.State != auth.SignInFailed {
		t.Fatalf("%+v", p)
	}
}

func TestCallbackChecksHost(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	_, _, q := openSignIn(t, w, m)
	req, _ := http.NewRequest(http.MethodGet, q.Get("redirect_uri")+"?"+url.Values{"code": {"c"}, "state": {q.Get("state")}, "iss": {w.Issuer()}}.Encode(), nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 || len(w.TokenForms) != 0 {
		t.Fatalf("a request for another host was served: %d", resp.StatusCode)
	}
}

func TestIssuerInResponse(t *testing.T) {
	for _, c := range []struct {
		name       string
		advertised bool
		iss        *string
		want       string
	}{
		{"advertised and right", true, ptr("right"), auth.SignInDone},
		{"advertised and absent", true, nil, auth.SignInFailed},
		{"advertised and wrong", true, ptr("https://evil.example"), auth.SignInFailed},
		{"not advertised, wrong", false, ptr("https://evil.example"), auth.SignInFailed},
		{"not advertised, right", false, ptr("right"), auth.SignInDone},
		{"not advertised, absent", false, nil, auth.SignInDone},
		{"differs only by a slash", true, ptr("trailing"), auth.SignInFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := authtest.NewWorld(t)
			w.IssAdvertised = c.advertised
			w.SendIss = c.iss != nil
			if c.iss != nil {
				switch *c.iss {
				case "right":
				case "trailing":
					w.IssValue = w.Issuer() + "/"
				default:
					w.IssValue = *c.iss
				}
			}
			m, _ := manager(t)
			prompt, opened, _ := openSignIn(t, w, m)
			if _, err := authtest.Browser(opened.AuthorizeURL); err != nil {
				t.Fatal(err)
			}
			if p := authtest.WaitSignIn(t, m, prompt.SignIn); p.State != c.want {
				t.Fatalf("%+v", p)
			}
			if c.want == auth.SignInFailed && len(w.TokenForms) != 0 {
				t.Fatal("the code went to the token endpoint")
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestErrorFromAnotherIssuerIsNotShown(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	prompt, _, q := openSignIn(t, w, m)
	respond(t, q.Get("redirect_uri"), url.Values{"state": {q.Get("state")}, "iss": {"https://evil.example"}, "error": {"access_denied_visit_evil"}})
	p := authtest.WaitSignIn(t, m, prompt.SignIn)
	if p.State != auth.SignInFailed || strings.Contains(p.Problem, "evil") {
		t.Fatalf("%+v", p)
	}
}

func TestErrorTextFromAuthorizationServerIsLimitedToACode(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	prompt, _, q := openSignIn(t, w, m)
	respond(t, q.Get("redirect_uri"), url.Values{"state": {q.Get("state")}, "iss": {w.Issuer()}, "error": {"</p><script>alert(1)</script>"}})
	p := authtest.WaitSignIn(t, m, prompt.SignIn)
	if p.State != auth.SignInFailed || strings.Contains(p.Problem, "script") {
		t.Fatalf("%+v", p)
	}
}

func TestSignInTimesOutAndClosesListener(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t, func(o *auth.Options) { o.SignInTimeout = 50 * time.Millisecond })
	prompt, _, q := openSignIn(t, w, m)
	p := authtest.WaitSignIn(t, m, prompt.SignIn)
	if p.State != auth.SignInFailed || !strings.Contains(p.Problem, "in time") {
		t.Fatalf("%+v", p)
	}
	back, _ := url.Parse(q.Get("redirect_uri"))
	if _, err := net.DialTimeout("tcp", back.Host, 200*time.Millisecond); err == nil {
		t.Fatal("the listener outlived the sign-in")
	}
}

func TestCancelClosesListener(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	prompt, _, q := openSignIn(t, w, m)
	if err := m.Cancel(prompt.SignIn); err != nil {
		t.Fatal(err)
	}
	if p := authtest.WaitSignIn(t, m, prompt.SignIn); p.State != auth.SignInFailed {
		t.Fatalf("%+v", p)
	}
	back, _ := url.Parse(q.Get("redirect_uri"))
	if _, err := net.DialTimeout("tcp", back.Host, 200*time.Millisecond); err == nil {
		t.Fatal("the listener outlived the cancel")
	}
}

func TestDiscoveryOrderFallsBackToWellKnown(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	if _, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.WellKnown, []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"}) {
		t.Fatalf("%v", w.WellKnown)
	}
}

func TestDiscoveryRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*authtest.World)
		want string
	}{
		"issuer differs": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["issuer"] = "https://honest.example" }
		}, "different issuer"},
		"no PKCE": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { delete(d, "code_challenge_methods_supported") }
		}, "PKCE"},
		"only plain PKCE": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["code_challenge_methods_supported"] = []string{"plain"} }
		}, "PKCE"},
		"no code flow": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["response_types_supported"] = []string{"token"} }
		}, "authorization code"},
		"browser sent to javascript": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["authorization_endpoint"] = "javascript:alert(1)" }
		}, "authorization endpoint"},
		"browser sent over plain http elsewhere": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["authorization_endpoint"] = "http://evil.example/a" }
		}, "isn't https"},
		"lookalike host": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["authorization_endpoint"] = "https://xn--pple-43d.com/a" }
		}, "international"},
		"unicode host": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["authorization_endpoint"] = "https://аpple.com/a" }
		}, "non-ASCII"},
		"token endpoint with a password": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["token_endpoint"] = "https://u:p@evil.example/t" }
		}, "user or password"},
		"token endpoint in plain http": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["token_endpoint"] = "http://evil.example/t" }
		}, "isn't https"},
		"revocation in plain http": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["revocation_endpoint"] = "http://evil.example/r" }
		}, "isn't https"},
		"metadata about another resource": {func(w *authtest.World) {
			w.PRM = func(d map[string]any) { d["resource"] = "https://other.example/mcp" }
		}, "different resource"},
		"metadata about a sibling path": {func(w *authtest.World) {
			w.PRM = func(d map[string]any) { d["resource"] = w.MCP.URL + "/other" }
		}, "different resource"},
		"metadata with no resource": {func(w *authtest.World) {
			w.PRM = func(d map[string]any) { delete(d, "resource") }
		}, "which resource"},
		"no authorization server": {func(w *authtest.World) {
			w.PRM = func(d map[string]any) { d["authorization_servers"] = []string{} }
		}, "no authorization server"},
		"provider issuer": {func(w *authtest.World) {
			w.PRM = func(d map[string]any) { d["authorization_servers"] = []string{"https://auth.openai.com"} }
		}, "model provider"},
		"provider authorization page": {func(w *authtest.World) {
			w.Doc = func(d map[string]any) { d["authorization_endpoint"] = "https://claude.ai/oauth/authorize" }
		}, "model provider"},
		"no way to register": {func(w *authtest.World) { w.NoRegistration = true }, "--client-id"},
	} {
		t.Run(name, func(t *testing.T) {
			w := authtest.NewWorld(t)
			c.set(w)
			m, _ := manager(t)
			_, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestParentResourceIsAllowed(t *testing.T) {
	w := authtest.NewWorld(t)
	w.PRM = func(d map[string]any) { d["resource"] = w.MCP.URL }
	m, _ := manager(t)
	prompt, opened, q := openSignIn(t, w, m)
	if q.Get("resource") != w.MCP.URL {
		t.Fatalf("resource = %q", q.Get("resource"))
	}
	authtest.Browser(opened.AuthorizeURL)
	authtest.WaitSignIn(t, m, prompt.SignIn)
	if entries, _ := m.List(); len(entries) != 1 || entries[0].URL != w.URL() {
		t.Fatalf("the binding has to stay on the URL named: %+v", entries)
	}
}

func TestMetadataOnAnotherOriginIsNotFetched(t *testing.T) {
	w := authtest.NewWorld(t)
	other := authtest.NewWorld(t)
	m, _ := manager(t)
	// A separate MCP server whose challenge points at the first world's metadata.
	srv := challengeServer(t, fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, w.MCP.URL))
	_, err := m.Begin(t.Context(), auth.BeginRequest{URL: srv})
	if err == nil || !strings.Contains(err.Error(), "another site") {
		t.Fatalf("%v", err)
	}
	if len(w.WellKnown)+len(other.WellKnown) != 0 {
		t.Fatal("it was fetched")
	}
}

func challengeServer(t *testing.T, header string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("WWW-Authenticate", header)
		rw.WriteHeader(401)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String() + "/mcp"
}

func TestServerWithoutOAuthSaysHowToGiveAToken(t *testing.T) {
	m, _ := manager(t)
	_, err := m.Begin(t.Context(), auth.BeginRequest{URL: challengeServer(t, "Basic realm=x")})
	if err == nil || !strings.Contains(err.Error(), "omni mcp token") {
		t.Fatalf("%v", err)
	}
}

func TestDiscoveryDoesNotFollowRedirects(t *testing.T) {
	var hit atomic.Int32
	target := challengeServer(t, "Bearer")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		hit.Add(1)
		http.Redirect(rw, r, target, http.StatusTemporaryRedirect)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	m, _ := manager(t)
	_, err = m.Begin(t.Context(), auth.BeginRequest{URL: "http://" + ln.Addr().String() + "/mcp"})
	if err == nil || !strings.Contains(err.Error(), "redirect") || hit.Load() != 1 {
		t.Fatalf("%v, %d", err, hit.Load())
	}
}

func TestOversizedDocumentIsRefused(t *testing.T) {
	w := authtest.NewWorld(t)
	w.Doc = func(d map[string]any) { d["padding"] = strings.Repeat("x", 2<<20) }
	m, _ := manager(t)
	if _, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()}); err == nil {
		t.Fatal("a huge document was read")
	}
}

func TestClientChoice(t *testing.T) {
	t.Run("a person's client ID comes first", func(t *testing.T) {
		w := authtest.NewWorld(t)
		m, _ := manager(t)
		p, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL(), ClientID: "mine"})
		if err != nil {
			t.Fatal(err)
		}
		opened, err := m.Open(t.Context(), p.SignIn)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(opened.AuthorizeURL)
		if u.Query().Get("client_id") != "mine" || len(w.Registrations) != 0 {
			t.Fatalf("%v", u.Query())
		}
		m.Cancel(p.SignIn)
	})
	t.Run("a live metadata document comes before registration", func(t *testing.T) {
		w := authtest.NewWorld(t)
		w.ClientDocument = true
		doc := clientDocument(t, "")
		m, _ := manager(t, func(o *auth.Options) { o.ClientMetadataURL = doc })
		p, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL()})
		if err != nil {
			t.Fatal(err)
		}
		opened, err := m.Open(t.Context(), p.SignIn)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(opened.AuthorizeURL)
		if u.Query().Get("client_id") != doc || len(w.Registrations) != 0 {
			t.Fatalf("%v", u.Query())
		}
		m.Cancel(p.SignIn)
	})
	t.Run("a dead metadata document falls back to registration", func(t *testing.T) {
		w := authtest.NewWorld(t)
		w.ClientDocument = true
		doc := clientDocument(t, "https://someone.else/doc.json")
		m, _ := manager(t, func(o *auth.Options) { o.ClientMetadataURL = doc })
		_, _, q := openSignIn(t, w, m)
		if q.Get("client_id") == doc || len(w.Registrations) != 1 {
			t.Fatalf("%v", q)
		}
	})
	t.Run("a registration is reused at its own issuer, and only there", func(t *testing.T) {
		w := authtest.NewWorld(t)
		m, k := manager(t)
		authtest.SignIn(t, m, w.URL())
		authtest.SignIn(t, m, w.URL())
		if len(w.Registrations) != 1 {
			t.Fatalf("registered %d times", len(w.Registrations))
		}
		// The same server now names a new authorization server.
		w2 := authtest.NewWorld(t)
		w.PRM = func(d map[string]any) { d["authorization_servers"] = []string{w2.AS.URL} }
		prompt, _, q := openSignIn(t, w, m)
		if q.Get("client_id") == "" || len(w2.Registrations) != 1 {
			t.Fatalf("the new server needs its own registration: %v", w2.Registrations)
		}
		m.Cancel(prompt.SignIn)
		_ = k
	})
}

func clientDocument(t *testing.T, claims string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	place := "http://" + ln.Addr().String() + "/mcp-client.json"
	if claims == "" {
		claims = place
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		json.NewEncoder(rw).Encode(map[string]any{"client_id": claims})
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return place
}

func TestTokenGoesOnlyToTheBoundURL(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())

	bare := func(target string) string {
		t.Helper()
		before := len(w.MCPHeaders)
		// The transport is built for the file's URL, and the request goes wherever
		// it goes, as with a server that sent it somewhere.
		resp, err := post(t, wrapped(m, w.URL()), target)
		if err == nil {
			resp.Body.Close()
		}
		if len(w.MCPHeaders) == before {
			t.Fatalf("%s wasn't reached", target)
		}
		return w.MCPHeaders[len(w.MCPHeaders)-1]
	}
	for _, target := range []string{w.MCP.URL + "/mcp/", w.MCP.URL + "/mcp2", w.MCP.URL + "/mcp?x=1", w.MCP.URL + "/MCP", w.MCP.URL} {
		if got := bare(target); got != "" {
			t.Errorf("%s got %q", target, got)
		}
	}

	// A file naming a changed URL gets nothing, and one spelling the same URL
	// differently gets the token.
	for target, want := range map[string]string{
		w.MCP.URL + "/mcp2":     "",
		w.MCP.URL + "/x/../mcp": "Bearer access-0",
		strings.ToUpper("http") + strings.TrimPrefix(w.MCP.URL, "http") + "/mcp": "Bearer access-0",
	} {
		before := len(w.MCPHeaders)
		resp, err := post(t, wrapped(m, target), target)
		if err == nil {
			resp.Body.Close()
		}
		if got := w.MCPHeaders[before]; got != want {
			t.Errorf("%s got %q, want %q", target, got, want)
		}
	}
}

func TestBoundTokenReplacesTheFilesHeader(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	req, _ := http.NewRequest(http.MethodPost, w.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	req.Header.Set("Authorization", "Bearer from-the-file")
	resp, err := wrapped(m, w.URL()).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := w.MCPHeaders[len(w.MCPHeaders)-1]; got != "Bearer access-0" {
		t.Fatalf("%q", got)
	}
	if req.Header.Get("Authorization") != "Bearer from-the-file" {
		t.Fatal("the caller's request must not change")
	}
}

func TestUnboundServerGetsNothingAndANeedsSignIn(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	n := needs(t, err)
	if !n.Hold || !strings.Contains(n.Error(), "omni mcp login "+w.URL()) {
		t.Fatalf("%+v: %v", n, n)
	}
	if len(w.MCPHeaders) != 1 || w.MCPHeaders[0] != "" {
		t.Fatalf("%v", w.MCPHeaders)
	}
}

func TestRefreshRotates(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ExpiresIn = 1 // inside the skew, so every token counts as run out
	m, k := manager(t)
	authtest.SignIn(t, m, w.URL())

	for i := range 3 {
		resp, err := post(t, wrapped(m, w.URL()), w.URL())
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		resp.Body.Close()
	}
	if len(w.TokenForms) != 4 {
		t.Fatalf("%d token requests", len(w.TokenForms))
	}
	for i, form := range w.TokenForms[1:] {
		if form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != fmt.Sprintf("refresh-%d", i) {
			t.Errorf("request %d: %v", i, form)
		}
		if form.Get("resource") != w.URL() {
			t.Errorf("request %d has no resource: %v", i, form)
		}
	}

	// A new daemon finds the rotated token, not the spent one.
	again := auth.New(auth.Options{Keychain: k})
	defer again.Close()
	resp, err := post(t, wrapped(again, w.URL()), w.URL())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := w.TokenForms[len(w.TokenForms)-1].Get("refresh_token"); got != "refresh-3" {
		t.Fatalf("%q", got)
	}
}

func TestConcurrentRequestsRenewOnce(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ExpiresIn = 1
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	w.Lock()
	w.ExpiresIn = 3600
	w.Unlock()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			resp, err := post(t, wrapped(m, w.URL()), w.URL())
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		})
	}
	wg.Wait()
	if got := len(w.TokenForms); got != 2 {
		t.Fatalf("%d token requests, want the sign-in and one renewal", got)
	}
}

func TestA401RenewsOnceAndRetriesOnce(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	w.Lock()
	delete(w.Valid, "access-0") // the server stopped accepting it
	before := len(w.MCPHeaders)
	w.Unlock()
	resp, err := post(t, wrapped(m, w.URL()), w.URL())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !slices.Equal(w.MCPHeaders[before:], []string{"Bearer access-0", "Bearer access-1"}) {
		t.Fatalf("%v", w.MCPHeaders)
	}
}

func TestARefusingServerIsNotALoop(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	w.Lock()
	w.RefuseAll = true
	before := len(w.MCPHeaders)
	w.Unlock()
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	n := needs(t, err)
	if !n.Hold {
		t.Fatalf("%+v", n)
	}
	if got := len(w.MCPHeaders) - before; got != 2 {
		t.Fatalf("%d requests", got)
	}
	// From here nothing is sent at all until someone signs in.
	_, err = post(t, wrapped(m, w.URL()), w.URL())
	needs(t, err)
	if got := len(w.MCPHeaders) - before; got != 2 || m.Ready(w.URL()) {
		t.Fatalf("%d requests", got)
	}
	w.Lock()
	w.RefuseAll = false
	w.Unlock()
	authtest.SignIn(t, m, w.URL())
	if !m.Ready(w.URL()) {
		t.Fatal("a new sign-in should clear that")
	}
}

func TestDeadRefreshTokenNeedsSignIn(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ExpiresIn = 1
	w.RefreshError = "invalid_grant"
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	if n := needs(t, err); !n.Hold {
		t.Fatalf("%+v", n)
	}
}

func TestAuthorizationServerDownIsNotASignInProblem(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ExpiresIn = 1
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	w.AS.Close()
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	var n *auth.NeedsSignIn
	if err == nil || errors.As(err, &n) || !m.Ready(w.URL()) {
		t.Fatalf("%v", err)
	}
}

func TestStepUp(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ToolScope = "files:write"
	w.ChallengeScope = "files:read"
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	call := func() error {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, w.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call"}`))
		resp, err := wrapped(m, w.URL()).RoundTrip(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	n := needs(t, call())
	if n.Hold || !strings.Contains(n.Reason, "more access") {
		t.Fatalf("%+v", n)
	}
	if !m.Ready(w.URL()) {
		t.Fatal("other tools still work with the token held")
	}
	before := len(w.MCPHeaders)
	if needs(t, call()); len(w.MCPHeaders) != before+1 {
		t.Fatal("step-up must not retry by itself")
	}
	prompt := authtest.SignIn(t, m, w.URL())
	// The union of what was asked for before and what the challenge wanted.
	for _, s := range []string{"files:read", "files:write", "offline_access"} {
		if !slices.Contains(prompt.Scopes, s) {
			t.Errorf("%v has no %s", prompt.Scopes, s)
		}
	}
	if err := call(); err != nil {
		t.Fatalf("after signing in again: %v", err)
	}
}

func TestStepUpStopsAskingWhenItCantHelp(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ToolScope = "unreachable"
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	var last *auth.NeedsSignIn
	for range 4 {
		req, _ := http.NewRequest(http.MethodPost, w.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call"}`))
		_, err := wrapped(m, w.URL()).RoundTrip(req)
		last = needs(t, err)
	}
	if !strings.Contains(last.Error(), "permanent") || strings.Contains(last.Error(), "omni mcp login") {
		t.Fatalf("%v", last)
	}
}

func jwt(claims map[string]any) string {
	seg := func(v any) string {
		data, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return seg(map[string]any{"alg": "none"}) + "." + seg(claims) + ".sig"
}

func TestTokenAudience(t *testing.T) {
	for name, c := range map[string]struct {
		claims func(w *authtest.World) map[string]any
		ok     bool
	}{
		"this server":    {func(w *authtest.World) map[string]any { return map[string]any{"aud": w.URL(), "iss": w.Issuer()} }, true},
		"in a list":      {func(w *authtest.World) map[string]any { return map[string]any{"aud": []string{"x", w.URL()}} }, true},
		"its origin":     {func(w *authtest.World) map[string]any { return map[string]any{"aud": w.MCP.URL + "/"} }, true},
		"no audience":    {func(w *authtest.World) map[string]any { return map[string]any{"sub": "me"} }, true},
		"elsewhere":      {func(w *authtest.World) map[string]any { return map[string]any{"aud": "https://other.example/mcp"} }, false},
		"a sibling path": {func(w *authtest.World) map[string]any { return map[string]any{"aud": w.MCP.URL + "/other"} }, false},
		"another issuer": {func(w *authtest.World) map[string]any {
			return map[string]any{"aud": w.URL(), "iss": "https://evil.example"}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := authtest.NewWorld(t)
			w.AccessTokens = []string{jwt(c.claims(w))}
			m, _ := manager(t)
			prompt, opened, _ := openSignIn(t, w, m)
			authtest.Browser(opened.AuthorizeURL)
			p := authtest.WaitSignIn(t, m, prompt.SignIn)
			if got := p.State == auth.SignInDone; got != c.ok {
				t.Fatalf("%+v", p)
			}
			if !c.ok && m.Ready(w.URL()) {
				t.Fatal("the token was kept")
			}
		})
	}
}

func TestRenewedTokenAudienceIsCheckedToo(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ExpiresIn = 1
	w.AccessTokens = []string{"opaque-first", jwt(map[string]any{"aud": "https://other.example"})}
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	needs(t, err)
	for _, h := range w.MCPHeaders {
		if h != "" {
			t.Fatalf("%q was sent", h)
		}
	}
}

func TestStaticToken(t *testing.T) {
	w := authtest.NewWorld(t)
	w.Valid["a-static-token"] = ""
	m, k := manager(t)
	if err := m.SetToken(w.URL(), "Bearer a-static-token\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := post(t, wrapped(m, w.URL()), w.URL())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := w.MCPHeaders[0]; got != "Bearer a-static-token" {
		t.Fatalf("%q", got)
	}
	// Only that URL.
	before := len(w.MCPHeaders)
	if resp, err := post(t, wrapped(m, w.MCP.URL+"/other"), w.MCP.URL+"/other"); err == nil {
		resp.Body.Close()
	}
	if w.MCPHeaders[before] != "" {
		t.Fatal("a token went to a URL it wasn't bound to")
	}
	if got := m.Describe(w.URL()); !strings.Contains(got, "token you gave") {
		t.Fatalf("%q", got)
	}

	// A server that stops accepting it says to give a new one, and tries nothing else.
	w.Lock()
	delete(w.Valid, "a-static-token")
	w.Unlock()
	_, err = post(t, wrapped(m, w.URL()), w.URL())
	if n := needs(t, err); !n.Static || !strings.Contains(n.Error(), "omni mcp token") {
		t.Fatalf("%+v", n)
	}
	if got := len(w.TokenForms); got != 0 {
		t.Fatalf("%d token requests", got)
	}
	_ = k
}

func TestProviderCredentialsCantBeBound(t *testing.T) {
	m, _ := manager(t, func(o *auth.Options) { o.KnownKeys = func() []string { return []string{"held-in-the-daemon-1234"} } })
	for _, target := range []string{
		"https://api.anthropic.com/v1/messages", "https://API.OPENAI.COM/v1", "https://chatgpt.com/backend", "https://claude.ai/mcp",
		"https://generativelanguage.googleapis.com/", "https://api.openai.com./v1", "https://bedrock-runtime.us-east-1.amazonaws.com/",
	} {
		if err := m.SetToken(target, "a-fine-looking-token"); err == nil || !strings.Contains(err.Error(), "provider") {
			t.Errorf("%s: %v", target, err)
		}
		if _, err := m.Begin(t.Context(), auth.BeginRequest{URL: target}); err == nil || !strings.Contains(err.Error(), "provider") {
			t.Errorf("%s: %v", target, err)
		}
	}
	for _, token := range []string{
		"sk-ant-api03-abcdefghijklmnop", "sk-ant-oat01-abcdefghijklmnop", "sk-proj-abcdefghijklmnop", "xai-abcdefghijklmnop",
		"gsk_abcdefghijklmnop", "AIzaSyA1234567890abcdefghijklmnopqrstu", "held-in-the-daemon-1234", "Bearer sk-ant-api03-abcdefghijklmnop",
	} {
		if err := m.SetToken("https://mcp.example.com/mcp", token); err == nil || !strings.Contains(err.Error(), "provider") {
			t.Errorf("%s: %v", token, err)
		}
	}
	if entries, _ := m.List(); len(entries) != 0 {
		t.Fatalf("%+v", entries)
	}
}

func TestAProviderCredentialFromAnAuthorizationServerIsNotKept(t *testing.T) {
	w := authtest.NewWorld(t)
	w.AccessTokens = []string{"sk-ant-oat01-abcdefghijklmnop"}
	m, _ := manager(t)
	prompt, opened, _ := openSignIn(t, w, m)
	authtest.Browser(opened.AuthorizeURL)
	if p := authtest.WaitSignIn(t, m, prompt.SignIn); p.State != auth.SignInFailed {
		t.Fatalf("%+v", p)
	}
	if m.Ready(w.URL()) {
		t.Fatal("it was kept")
	}
}

func TestBadStaticTokensAndURLs(t *testing.T) {
	m, _ := manager(t)
	for _, token := range []string{"", "short", "two words here", "line\nbreak-in-it", "café-token-value"} {
		if err := m.SetToken("https://mcp.example.com/mcp", token); err == nil {
			t.Errorf("%q was accepted", token)
		}
	}
	for _, target := range []string{"http://mcp.example.com/mcp", "https://u:p@mcp.example.com/", "mcp.example.com"} {
		if err := m.SetToken(target, "a-fine-looking-token"); err == nil {
			t.Errorf("%q was accepted", target)
		}
	}
}

func TestSignOut(t *testing.T) {
	t.Run("revokes where offered", func(t *testing.T) {
		w := authtest.NewWorld(t)
		w.Revocation = true
		m, k := manager(t)
		authtest.SignIn(t, m, w.URL())
		out, err := m.SignOut(t.Context(), w.URL())
		if err != nil || !out.Offered || !out.Revoked {
			t.Fatalf("%+v, %v", out, err)
		}
		if !slices.Equal(w.Revoked, []string{"refresh-0", "access-0"}) {
			t.Fatalf("%v", w.Revoked)
		}
		if m.Ready(w.URL()) || k.Items["head"] == "" {
			t.Fatal("the binding should be gone, and the registration stays")
		}
		resp, err := post(t, wrapped(m, w.URL()), w.URL())
		if err == nil {
			resp.Body.Close()
		}
		if got := w.MCPHeaders[len(w.MCPHeaders)-1]; got != "" {
			t.Fatalf("%q", got)
		}
	})
	t.Run("works with the authorization server down", func(t *testing.T) {
		w := authtest.NewWorld(t)
		w.Revocation = true
		m, _ := manager(t)
		authtest.SignIn(t, m, w.URL())
		w.AS.Close()
		out, err := m.SignOut(t.Context(), w.URL())
		if err != nil || !out.Offered || out.Revoked {
			t.Fatalf("%+v, %v", out, err)
		}
		if m.Ready(w.URL()) {
			t.Fatal("it should still be signed out here")
		}
	})
	t.Run("without revocation", func(t *testing.T) {
		w := authtest.NewWorld(t)
		m, _ := manager(t)
		authtest.SignIn(t, m, w.URL())
		out, err := m.SignOut(t.Context(), w.URL())
		if err != nil || out.Offered {
			t.Fatalf("%+v, %v", out, err)
		}
	})
	t.Run("nothing bound", func(t *testing.T) {
		m, _ := manager(t)
		if _, err := m.SignOut(t.Context(), "https://mcp.example.com/mcp"); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("a static token and an empty keychain", func(t *testing.T) {
		m, k := manager(t)
		if err := m.SetToken("https://mcp.example.com/mcp", "a-static-token"); err != nil {
			t.Fatal(err)
		}
		if _, err := m.SignOut(t.Context(), "https://mcp.example.com/mcp"); err != nil {
			t.Fatal(err)
		}
		if len(k.Items) != 0 {
			t.Fatalf("left behind: %v", k.Items)
		}
	})
}

func TestScrubbingAcrossReads(t *testing.T) {
	w := authtest.NewWorld(t)
	w.Echo = true
	m, _ := manager(t)
	authtest.SignIn(t, m, w.URL())
	req, _ := http.NewRequest(http.MethodPost, w.URL(), strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call"}`))
	resp, err := wrapped(m, w.URL()).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// One byte at a time, so that the token is split across every read.
	var got bytes.Buffer
	buf := make([]byte, 1)
	for {
		n, err := resp.Body.Read(buf)
		got.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if strings.Contains(got.String(), "access-0") || !strings.Contains(got.String(), "token removed") {
		t.Fatalf("%s", got.String())
	}
}

type slowBody struct {
	parts [][]byte
	done  chan struct{}
}

func (b *slowBody) Read(p []byte) (int, error) {
	if len(b.parts) == 0 {
		<-b.done
		return 0, io.EOF
	}
	n := copy(p, b.parts[0])
	b.parts = b.parts[1:]
	return n, nil
}
func (b *slowBody) Close() error { return nil }

type fixedResponse struct{ resp *http.Response }

func (f fixedResponse) RoundTrip(*http.Request) (*http.Response, error) { return f.resp, nil }

// A token cut in two by the network is still a token.
func TestScrubbingATokenSplitAcrossPackets(t *testing.T) {
	const token = "a-static-token"
	for cut := 1; cut < len(token); cut++ {
		m, _ := manager(t)
		if err := m.SetToken("https://mcp.example.com/mcp", token); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		close(done)
		body := &slowBody{parts: [][]byte{[]byte("before " + token[:cut]), []byte(token[cut:] + " after")}, done: done}
		rt := m.Wrap("https://mcp.example.com/mcp", fixedResponse{&http.Response{StatusCode: 200, Header: http.Header{}, Body: body}})
		req, _ := http.NewRequest(http.MethodPost, "https://mcp.example.com/mcp", nil)
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "before [token removed] after" {
			t.Fatalf("cut at %d: %q", cut, got)
		}
	}
}

func TestSigningInAgainKeepsWhatWasAskedFor(t *testing.T) {
	w := authtest.NewWorld(t)
	m, _ := manager(t)
	first, err := m.Begin(t.Context(), auth.BeginRequest{URL: w.URL(), Scopes: []string{"custom:one"}})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := m.Open(t.Context(), first.SignIn)
	if err != nil {
		t.Fatal(err)
	}
	authtest.Browser(opened.AuthorizeURL)
	authtest.WaitSignIn(t, m, first.SignIn)
	second := authtest.SignIn(t, m, w.URL())
	if !slices.Contains(second.Scopes, "custom:one") {
		t.Fatalf("%v", second.Scopes)
	}
}

func TestScrubbingDoesNotHoldAMessageOnALiveStream(t *testing.T) {
	m, _ := manager(t)
	if err := m.SetToken("https://mcp.example.com/mcp", "a-static-token"); err != nil {
		t.Fatal(err)
	}
	body := &slowBody{parts: [][]byte{[]byte("data: {}\n\n")}, done: make(chan struct{})}
	defer close(body.done)
	rt := m.Wrap("https://mcp.example.com/mcp", fixedResponse{&http.Response{StatusCode: 200, Header: http.Header{}, Body: body}})
	req, _ := http.NewRequest(http.MethodPost, "https://mcp.example.com/mcp", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan int, 1)
	go func() {
		buf := make([]byte, 64)
		n, _ := resp.Body.Read(buf)
		read <- n
	}()
	select {
	case n := <-read:
		if n != len("data: {}\n\n") {
			t.Fatalf("read %d", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a whole message was held back")
	}
}

func TestVaultSurvivesAFailedSave(t *testing.T) {
	long := strings.Repeat("t", 9000)
	w := authtest.NewWorld(t)
	w.AccessTokens = []string{long}
	m, k := manager(t)
	authtest.SignIn(t, m, w.URL())
	if len(k.Items) < 4 {
		t.Fatalf("%d items: a long token has to be split", len(k.Items))
	}
	for name, v := range k.Items {
		if len(v) > 1500 && name != "head" {
			t.Fatalf("%s is %d bytes", name, len(v))
		}
	}

	// A save that dies partway leaves the last whole value readable.
	k.FailAfter = k.Puts + 1
	if err := m.SetToken("https://other.example/mcp", "a-static-token"); err == nil {
		t.Fatal("no error from a failed save")
	}
	k.FailAfter = 0
	again := auth.New(auth.Options{Keychain: k})
	defer again.Close()
	entries, err := again.List()
	if err != nil || len(entries) != 1 || entries[0].URL != w.URL() {
		t.Fatalf("%+v, %v", entries, err)
	}
	if err := m.SetToken("https://other.example/mcp", "a-static-token"); err != nil {
		t.Fatal(err)
	}
	third := auth.New(auth.Options{Keychain: k})
	defer third.Close()
	if entries, err := third.List(); err != nil || len(entries) != 2 {
		t.Fatalf("%+v, %v", entries, err)
	}
	// The other slot was cleared, and the token isn't sitting there in old copies.
	slots := map[byte]bool{}
	for name := range k.Items {
		if name != "head" {
			slots[name[1]] = true
		}
	}
	if len(slots) != 1 {
		t.Fatalf("items in both slots: %v", slots)
	}
}

func TestDamagedVaultIsAnError(t *testing.T) {
	m, k := manager(t)
	if err := m.SetToken("https://mcp.example.com/mcp", "a-static-token"); err != nil {
		t.Fatal(err)
	}
	for name := range k.Items {
		if name != "head" {
			k.Items[name] = "AAAA"
		}
	}
	again := auth.New(auth.Options{Keychain: k})
	defer again.Close()
	if _, err := again.List(); err == nil {
		t.Fatal("no error")
	}
	// And nothing can be written over it.
	if err := again.SetToken("https://other.example/mcp", "a-static-token"); err == nil {
		t.Fatal("a save went over a keychain that couldn't be read")
	}
}

// A mix of two saves can be good JSON and still be wrong, so the sum is what counts.
func TestVaultChecksItsSum(t *testing.T) {
	m, k := manager(t)
	if err := m.SetToken("https://mcp.example.com/mcp", "a-static-token"); err != nil {
		t.Fatal(err)
	}
	var h struct {
		Slot, Count int
		Sum         string
	}
	if err := json.Unmarshal([]byte(k.Items["head"]), &h); err != nil {
		t.Fatal(err)
	}
	h.Sum = strings.Repeat("0", len(h.Sum))
	data, _ := json.Marshal(h)
	k.Items["head"] = string(data)
	again := auth.New(auth.Options{Keychain: k})
	defer again.Close()
	if _, err := again.List(); err == nil {
		t.Fatal("a wrong sum was accepted")
	}
}

func TestLockedKeychainDoesNotStopAServerThatNeedsNoSignIn(t *testing.T) {
	w := authtest.NewWorld(t)
	w.Valid[""] = ""
	m, k := manager(t)
	k.Broken = true
	resp, err := post(t, wrapped(m, w.URL()), w.URL())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if m.Describe(w.URL()) != "" || m.Ready(w.URL()) {
		t.Fatal("nothing should be bound")
	}
}

func TestLockedKeychainSaysSo(t *testing.T) {
	w := authtest.NewWorld(t)
	m, k := manager(t)
	k.Broken = true
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	if n := needs(t, err); !strings.Contains(n.Reason, "keychain") {
		t.Fatalf("%+v", n)
	}
	if _, err := m.List(); err == nil {
		t.Fatal("no error")
	}
}

// TestSignOutWithALockedKeychainSaysItIsStillThere: "nothing is bound" would send a
// person away with the sign-in still stored.
func TestSignOutWithALockedKeychainSaysItIsStillThere(t *testing.T) {
	const server = "https://mcp.example.com/mcp"
	m, k := manager(t)
	if err := m.SetToken(server, "a-static-token"); err != nil {
		t.Fatal(err)
	}
	stillThere := func(t *testing.T, m *auth.Manager) {
		t.Helper()
		k.Broken = true
		_, err := m.SignOut(t.Context(), server)
		k.Broken = false
		if err == nil || !strings.Contains(err.Error(), "keychain") || !strings.Contains(err.Error(), "still there") {
			t.Fatalf("said: %v", err)
		}
		again := auth.New(auth.Options{Keychain: k})
		defer again.Close()
		if !again.Ready(server) {
			t.Fatal("it isn't there")
		}
	}
	t.Run("before it was ever read", func(t *testing.T) {
		now := time.Now()
		fresh := auth.New(auth.Options{Keychain: k, Now: func() time.Time { return now }})
		defer fresh.Close()
		stillThere(t, fresh)
		now = now.Add(2 * time.Minute)
		if _, err := fresh.SignOut(t.Context(), server); err != nil {
			t.Fatalf("once it's unlocked: %v", err)
		}
		if err := m.SetToken(server, "a-static-token"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("locked since", func(t *testing.T) {
		stillThere(t, m)
		if !m.Ready(server) {
			t.Fatal("this daemon forgot it")
		}
	})
}

func TestKeychainIsLeftAloneUntilNeeded(t *testing.T) {
	k := authtest.NewKeychain()
	k.Broken = true
	logged := 0
	m := auth.New(auth.Options{Keychain: k, Logf: func(string, ...any) { logged++ }})
	m.Close()
	if logged != 0 {
		t.Fatal("the keychain was read")
	}
}

func TestTestsCantReachTheRealKeychain(t *testing.T) {
	k := auth.OSKeychain()
	if err := k.Put("x", "y"); !errors.Is(err, auth.ErrNoKeychain) {
		t.Fatalf("%v", err)
	}
	if _, err := k.Get("x"); !errors.Is(err, auth.ErrNoKeychain) {
		t.Fatalf("%v", err)
	}
}

func TestSecretToolErrorsAndArguments(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no shell")
	}
	dir := t.TempDir()
	argsFile := dir + "/args"
	stdin := dir + "/stdin"
	k := auth.FakeTool(t, dir, argsFile, stdin)
	if err := k.Put("item", "the-secret-value"); err == nil {
		t.Fatal("the fake tool fails, and that should be an error")
	} else if strings.Contains(err.Error(), "the-secret-value") || strings.Contains(err.Error(), "746865") {
		t.Fatalf("an error quoted the value: %v", err)
	}
	args, _ := os.ReadFile(argsFile)
	in, _ := os.ReadFile(stdin)
	if bytes.Contains(args, []byte("the-secret-value")) || bytes.Contains(args, []byte("746865")) {
		t.Fatalf("the value was on the command line: %s", args)
	}
	if len(in) == 0 {
		t.Fatal("the value should go by stdin")
	}
}

// TestRealKeychainRoundTrip uses a scratch keychain file, made for the test, on
// a real macOS security tool. It never touches the default keychain or the search
// list.
func TestRealKeychainRoundTrip(t *testing.T) {
	const tool = "/usr/bin/security"
	if _, err := os.Stat(tool); err != nil {
		t.Skip("not on macOS")
	}
	path := t.TempDir() + "/scratch.keychain-db"
	before, _ := exec.Command(tool, "list-keychains").Output()
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	if out, err := exec.CommandContext(ctx, tool, "create-keychain", "-p", "scratch", path).CombinedOutput(); err != nil {
		t.Skipf("no scratch keychain here: %v %s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command(tool, "delete-keychain", path).Run()
		after, _ := exec.Command(tool, "list-keychains").Output()
		if !bytes.Equal(before, after) {
			t.Errorf("the keychain search list changed:\n%s\n%s", before, after)
		}
	})
	k := auth.ScratchKeychain(tool, path)
	if _, err := k.Get("missing"); !errors.Is(err, auth.ErrNoItem) {
		t.Fatalf("%v", err)
	}
	m := auth.New(auth.Options{Keychain: k})
	defer m.Close()
	long := strings.Repeat("long-token-", 300)
	if err := m.SetToken("https://mcp.example.com/mcp", long); err != nil {
		t.Fatal(err)
	}
	if err := m.SetToken("https://mcp.example.com/mcp", long+"2"); err != nil {
		t.Fatal(err)
	}
	again := auth.New(auth.Options{Keychain: k})
	defer again.Close()
	if !again.Ready("https://mcp.example.com/mcp") {
		t.Fatal("the token didn't come back")
	}
	dump, err := exec.CommandContext(ctx, tool, "dump-keychain", "-a", path).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, dump)
	}
	text := string(dump)
	if !strings.Contains(text, "omni-mcp-auth") || strings.Contains(text, "long-token") {
		t.Fatalf("%s", text)
	}
	// What can read an item is the entry that allows decrypt. An encrypt entry open
	// to all is normal, and gives away nothing.
	entries := strings.Split(text, "entry ")
	readable := 0
	for _, entry := range entries {
		if !strings.Contains(entry, "decrypt") {
			continue
		}
		readable++
		if !strings.Contains(entry, "applications (1):") || !strings.Contains(entry, "/usr/bin/security") {
			t.Fatalf("an item others can read: %s", entry)
		}
	}
	if readable == 0 {
		t.Fatalf("no access list to check: %s", text)
	}
	if _, err := m.SignOut(t.Context(), "https://mcp.example.com/mcp"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Get("head"); !errors.Is(err, auth.ErrNoItem) {
		t.Fatalf("%v", err)
	}
}

// TestCrashOutputHasNoToken runs a real panic, with a token in the middle of being
// used, in a child process, and reads what it printed.
func TestCrashOutputHasNoToken(t *testing.T) {
	if os.Getenv("OMNI_TEST_CRASH") == "1" {
		k := authtest.NewKeychain()
		m := auth.New(auth.Options{Keychain: k})
		if err := m.SetToken("https://mcp.example.com/mcp", "planted-crash-token"); err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, "https://mcp.example.com/mcp", nil)
		_, _ = m.Wrap("https://mcp.example.com/mcp", panicking{}).RoundTrip(req)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashOutputHasNoToken$")
	cmd.Env = append(os.Environ(), "OMNI_TEST_CRASH=1", "GOTRACEBACK=all")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("the child didn't crash")
	}
	if !strings.Contains(string(out), "goroutine") {
		t.Fatalf("no traceback: %s", out)
	}
	if strings.Contains(string(out), "planted-crash-token") {
		t.Fatalf("a token in crash output:\n%s", out)
	}
}

type panicking struct{}

func (panicking) RoundTrip(r *http.Request) (*http.Response, error) {
	panic(fmt.Sprintf("crash while sending to %s", r.URL))
}

func TestTokenErrorsNeverQuoteTheServer(t *testing.T) {
	w := authtest.NewWorld(t)
	w.ExpiresIn = 1
	w.RefreshError = "temporarily_unavailable"
	w.ErrorDescription = "your refresh token refresh-0 is bad"
	var logged []string
	var mu sync.Mutex
	m, _ := manager(t, func(o *auth.Options) {
		o.Logf = func(f string, a ...any) {
			mu.Lock()
			defer mu.Unlock()
			logged = append(logged, fmt.Sprintf(f, a...))
		}
	})
	authtest.SignIn(t, m, w.URL())
	_, err := post(t, wrapped(m, w.URL()), w.URL())
	if err == nil {
		t.Fatal("no error")
	}
	text := err.Error() + strings.Join(logged, "\n")
	if strings.Contains(text, "refresh-0") {
		t.Fatalf("%s", text)
	}
}

// A sign-in's callback is omni's own port while it waits, which a command with full
// access can't reach, and stops being so when it ends.
func TestSignInCallbackIsOmnisOwnPort(t *testing.T) {
	home := t.TempDir()
	w := authtest.NewWorld(t)
	m, _ := manager(t, func(o *auth.Options) { o.Home = home })
	prompt, _, q := openSignIn(t, w, m)
	back, _ := url.Parse(q.Get("redirect_uri"))
	port, _ := strconv.Atoi(back.Port())
	if held, err := ownports.Ports(home); err != nil || !slices.Contains(held, port) {
		t.Fatalf("the callback's port %d isn't noted: %v %v", port, held, err)
	}
	if err := m.Cancel(prompt.SignIn); err != nil {
		t.Fatal(err)
	}
	authtest.WaitSignIn(t, m, prompt.SignIn)
	if held, _ := ownports.Ports(home); slices.Contains(held, port) {
		t.Fatalf("the callback's port %d is still noted: %v", port, held)
	}
}
