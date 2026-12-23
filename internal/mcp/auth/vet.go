package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
)

const (
	// maxDocument bounds anything read from a server during sign-in. Metadata and
	// token responses are small, and a hostile server can send forever.
	maxDocument = 1 << 20
	// requestTimeout bounds one request of the sign-in machinery.
	requestTimeout = 20 * time.Second
)

// reach is how far into a network a daemon's request may go. It is set by where the
// server a person named is, and everything a server says after that is held to it, so
// a public server can't use its metadata to make the daemon knock on a machine behind
// the firewall, or on the daemon's own host. Bindings are stored with it, so the
// values stay as they are.
type reach int

const (
	reachPublic reach = iota
	reachPrivate
	reachLoopback
)

// classify says what kind of address this is, and false for one nothing here should
// ever talk to. Where an address is, is egress's to say, as it is for the connection a
// session makes to the same server.
func classify(ip netip.Addr) (reach, bool) {
	switch egress.PlaceOf(ip) {
	case egress.PlaceLoopback:
		return reachLoopback, true
	case egress.PlacePrivate:
		return reachPrivate, true
	case egress.PlacePublic:
		return reachPublic, true
	}
	return 0, false
}

func (r reach) String() string {
	switch r {
	case reachLoopback:
		return "this machine"
	case reachPrivate:
		return "a private network"
	}
	return "the internet"
}

// loopbackHost says whether a host names this machine by itself, with no lookup:
// localhost, a name under it, or an address.
func loopbackHost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// reachOf is how far the first request to a server may go. A host that says where it
// is, an address or localhost, is there. A name says nothing until something answers
// to it, and may be on the person's own network, but never on this machine: a public
// name can be made to lead here, and what is here would then be a server's to call.
// The answer to that first request settles the rest: see discover.
func reachOf(host string) reach {
	if loopbackHost(host) {
		return reachLoopback
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		class, _ := classify(ip) // one never reached is refused as it's dialed
		return class
	}
	return reachPrivate
}

// reach is how far a request about a binding may go: as far as its sign-in could. One
// kept before names were held off this machine may say further than its host can go,
// and nothing says where that server was, so it gets the internet and no more.
func (b *binding) reach() reach {
	u, err := url.Parse(b.URL)
	if err != nil || b.Reach > reachOf(u.Hostname()) {
		return reachPublic
	}
	return b.Reach
}

// network is what a fetcher connects through. The zero value is the real one, and a
// test gives its own to put a name at an address it couldn't have otherwise.
type network struct {
	dial  func(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error)
	roots *x509.CertPool
}

// fetcher is the only way sign-in reaches the network. It takes no redirects and no
// proxy, and it checks the address at the moment of connecting, not the name
// beforehand: a name can answer differently the second time.
type fetcher struct {
	limit  reach
	client *http.Client
}

func newFetcher(limit reach, through network) *fetcher {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if through.roots != nil {
		transport.TLSClientConfig = &tls.Config{RootCAs: through.roots}
	}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		d := &net.Dialer{Timeout: 10 * time.Second, Control: limit.control(host)}
		if through.dial != nil {
			return through.dial(ctx, d, network, addr)
		}
		return d.DialContext(ctx, network, addr)
	}
	return &fetcher{limit: limit, client: &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// control checks the resolved address of a connection to host, just before connecting.
func (r reach) control(host string) func(network, address string, _ syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return fmt.Errorf("can't read the address %s", address)
		}
		class, ok := classify(ap.Addr())
		if !ok || class > r {
			return refusal(fmt.Sprintf("a server on %s can't send omni to %s", r, ap.Addr()))
		}
		// Plain http is allowed to these names, so they have to be what they say.
		if loopbackHost(host) && class != reachLoopback {
			return refusal(fmt.Sprintf("%s is at %s, which isn't this machine", host, ap.Addr()))
		}
		return nil
	}
}

// endpoint checks a URL that came from a server, before anything acts on it: https,
// or plain http between two parties on this machine, with a host a person can read.
func (f *fetcher) endpoint(raw, what string) (*url.URL, error) {
	u, err := parseURL(raw)
	if err != nil {
		return nil, fmt.Errorf("the %s can't be used: %v", what, err)
	}
	for _, label := range strings.Split(u.Hostname(), ".") {
		if strings.HasPrefix(strings.ToLower(label), "xn--") {
			return nil, fmt.Errorf("the %s has an international host name, which can imitate another", what)
		}
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && f.limit == reachLoopback && loopbackHost(u.Hostname()):
	default:
		return nil, fmt.Errorf("the %s isn't https", what)
	}
	if host := providerHost(u.Hostname()); host != "" {
		return nil, refusal(fmt.Sprintf("the %s is at %s, a model provider, and provider sign-ins can't be used for an MCP server", what, host))
	}
	return u, nil
}

// get fetches a document into out. ok is false if there's no such document.
func (f *fetcher) get(ctx context.Context, raw string, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return false, plain(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, nil
	}
	if err := readJSON(resp.Body, out); err != nil {
		return false, err
	}
	return true, nil
}

// post sends a request and reads the JSON answer, whatever its status, into out.
func (f *fetcher) post(ctx context.Context, req *http.Request, out any) (int, error) {
	req = req.WithContext(ctx)
	req.Header.Set("Accept", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return 0, plain(err)
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDocument))
		return resp.StatusCode, nil
	}
	if err := readJSON(resp.Body, out); err != nil && resp.StatusCode/100 == 2 {
		return resp.StatusCode, err
	}
	return resp.StatusCode, nil
}

func readJSON(body io.Reader, out any) error {
	// Cut off, a document stops being JSON, which is the refusal for one too long.
	data, err := io.ReadAll(io.LimitReader(body, maxDocument))
	if err != nil {
		return plain(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("the document isn't the JSON it should be")
	}
	return nil
}

// plain is a network error with the URL taken out. What it says about the network
// is useful, and a URL can hold anything a server put there.
func plain(err error) error {
	var r refusal
	if errors.As(err, &r) {
		return r
	}
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err
	}
	return err
}

// clean makes a server's text fit to show: a line of printable ASCII, cut short.
func clean(s string, limit int) string {
	out := []rune(strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s))
	if len(out) > limit {
		return string(out[:limit]) + "..."
	}
	return string(out)
}
