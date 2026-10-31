package auth

import (
	"context"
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
)

const (
	// maxDocument bounds anything read from a server during sign-in. Metadata and
	// token responses are small, and a hostile server can send forever.
	maxDocument = 1 << 20
	// requestTimeout bounds one request of the sign-in machinery.
	requestTimeout = 20 * time.Second
)

// reach is how far into a network a daemon's request may go. It is set by the
// address of the server a person named, and everything a server says after that is
// held to it, so a public server can't use its metadata to make the daemon knock on
// a machine behind the firewall, or on the daemon's own host.
type reach int

const (
	reachPublic reach = iota
	reachPrivate
	reachLoopback
)

var (
	cgnat    = netip.MustParsePrefix("100.64.0.0/10")
	nat64    = netip.MustParsePrefix("64:ff9b::/96")
	thisNet  = netip.MustParsePrefix("0.0.0.0/8")
	metadata = netip.MustParseAddr("fd00:ec2::254")
)

// classify says what kind of address this is, and false for one nothing here should
// ever talk to: link-local, which is where cloud metadata services live, multicast,
// and the wildcards.
func classify(ip netip.Addr) (reach, bool) {
	ip = ip.Unmap()
	switch {
	case !ip.IsValid(), ip.IsUnspecified(), ip.IsMulticast(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsInterfaceLocalMulticast(), ip == metadata, nat64.Contains(ip), thisNet.Contains(ip):
		return 0, false
	case ip.IsLoopback():
		return reachLoopback, true
	case ip.IsPrivate(), cgnat.Contains(ip):
		return reachPrivate, true
	}
	return reachPublic, true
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

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// reachOf is how far a server's own address goes. A name with addresses in more
// than one class counts as the most local, because that's the view this machine has.
func reachOf(ctx context.Context, host string) reach {
	if loopbackHost(host) {
		return reachLoopback
	}
	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else if found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host); err == nil {
		addrs = found
	}
	out := reachPublic
	for _, ip := range addrs {
		if class, ok := classify(ip); ok && class > out {
			out = class
		}
	}
	return out
}

// fetcher is the only way sign-in reaches the network. It takes no redirects and no
// proxy, and it checks the address at the moment of connecting, not the name
// beforehand: a name can answer differently the second time.
type fetcher struct {
	limit  reach
	client *http.Client
}

func newFetcher(limit reach) *fetcher {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, Control: limit.control}).DialContext
	return &fetcher{limit: limit, client: &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// control runs with the resolved address, just before connecting.
func (r reach) control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("can't read the address %s", address)
	}
	class, ok := classify(ap.Addr())
	if !ok || class > r {
		return refusal(fmt.Sprintf("a server on %s can't send omni to %s", r, ap.Addr()))
	}
	return nil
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
	data, err := io.ReadAll(io.LimitReader(body, maxDocument+1))
	if err != nil {
		return plain(err)
	}
	if len(data) > maxDocument {
		return errors.New("the document is over the size limit")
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
