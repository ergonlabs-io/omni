//go:build unix

package sandbox

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// fakeNet is the network a box's proxy sees: a resolver that answers from a table
// and a dialer that takes every address to one upstream on loopback, which says
// where it was meant to be. Nothing reaches real DNS or leaves this machine.
type fakeNet struct {
	rules    *egress.Rules
	tainted  atomic.Bool
	upstream string

	mu      sync.Mutex
	lookups []string
	dials   []string
	marked  []string
}

// The names the fake resolver knows. The public addresses are never dialed: every
// dial goes to the upstream.
var fakeDNS = map[string][]netip.Addr{
	"registry.npmjs.org":   {netip.MustParseAddr("5.6.7.8")},
	"pypi.org":             {netip.MustParseAddr("5.6.7.9")},
	"github.com":           {netip.MustParseAddr("5.6.7.10")},
	"example.com":          {netip.MustParseAddr("5.6.7.11")},
	"private.example.org":  {netip.MustParseAddr("10.1.2.3")},
	"metadata.example.org": {netip.MustParseAddr("169.254.169.254")},
	// Names for this machine, as a real resolver gives them.
	"localhost":   {netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")},
	"x.localhost": {netip.MustParseAddr("127.0.0.1")},
}

func newFakeNet(t *testing.T) *fakeNet {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				// The dialer says first where the connection was meant for.
				r := bufio.NewReader(c)
				to, err := r.ReadString('\n')
				if err != nil {
					return
				}
				fmt.Fprintf(c, "upstream %s", to)
				_, _ = io.Copy(c, r)
			}()
		}
	}()
	return &fakeNet{rules: egress.NewRules(), upstream: l.Addr().String()}
}

func (f *fakeNet) egress() *Egress {
	return &Egress{
		Rules:   f.rules,
		Tainted: func(context.Context) (bool, error) { return f.tainted.Load(), nil },
		Mark: func(_ context.Context, host string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			// The mark is in before the dial, or the dial says otherwise.
			if len(f.dials) != 0 && f.dials[len(f.dials)-1] == "5.6.7.10:443" {
				return errors.New("github.com was dialed before the mark")
			}
			f.marked = append(f.marked, host)
			f.tainted.Store(true)
			return nil
		},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			f.mu.Lock()
			f.lookups = append(f.lookups, host)
			f.mu.Unlock()
			if a, ok := fakeDNS[host]; ok {
				return a, nil
			}
			return nil, errors.New("no such host")
		},
		Dial: func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
			f.mu.Lock()
			f.dials = append(f.dials, addr.String())
			f.mu.Unlock()
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", f.upstream)
			if err != nil {
				return nil, err
			}
			if _, err := fmt.Fprintf(c, "%s\n", addr); err != nil {
				c.Close()
				return nil, err
			}
			return c, nil
		},
	}
}

func (f *fakeNet) lookedUp(host string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.lookups, host)
}

// egressHelper is what the helper does through the proxy a command is given.
func egressHelper(op, arg string) error {
	switch op {
	case "connect":
		host, _, _ := net.SplitHostPort(arg)
		return viaHTTP(arg, host)
	case "connect-as":
		// A tunnel to one host whose TLS names another, as curl --connect-to does.
		target, name, _ := strings.Cut(arg, "\n")
		return viaHTTP(target, name)
	case "socks":
		return viaSOCKS(arg)
	case "plain-http":
		return plainHTTP(arg)
	case "env":
		for _, k := range proxyEnv {
			if v, ok := os.LookupEnv(k); ok {
				fmt.Printf("%s=%s\n", k, v)
			}
		}
		return nil
	case "connect-twice":
		// Connect, say so, wait for the go-ahead, and connect again: a command that
		// was running when its session became tainted.
		target, dir, _ := strings.Cut(arg, "\n")
		host, _, _ := net.SplitHostPort(target)
		if err := viaHTTP(target, host); err != nil {
			return fmt.Errorf("first: %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "first"), nil, 0o644); err != nil {
			return err
		}
		for range 200 {
			if _, err := os.Stat(filepath.Join(dir, "go")); err == nil {
				break
			}
			// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
			time.Sleep(50 * time.Millisecond)
		}
		if err := viaHTTP(target, host); err != nil {
			return fmt.Errorf("second: %w", err)
		}
		return nil
	}
	return errors.New("unknown op")
}

// clientHello is the first flight of a TLS client going to name. It is only made
// here, so the proxy sees what a real client sends: the fake upstream speaks no TLS.
func clientHello(name string) ([]byte, error) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _ = tls.Client(a, &tls.Config{ServerName: name}).Handshake() }()
	_ = b.SetReadDeadline(time.Now().Add(5 * time.Second))
	var hdr [5]byte
	if _, err := io.ReadFull(b, hdr[:]); err != nil {
		return nil, err
	}
	body := make([]byte, binary.BigEndian.Uint16(hdr[3:]))
	if _, err := io.ReadFull(b, body); err != nil {
		return nil, err
	}
	return append(hdr[:], body...), nil
}

// viaHTTP opens a tunnel through HTTPS_PROXY, starts TLS in it for name, and reads
// what the upstream says.
func viaHTTP(target, name string) error {
	u, err := url.Parse(os.Getenv("HTTPS_PROXY"))
	if err != nil || u.Host == "" {
		return fmt.Errorf("no HTTPS_PROXY: %q", os.Getenv("HTTPS_PROXY"))
	}
	c, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	r := bufio.NewReader(c)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	hello, err := clientHello(name)
	if err != nil {
		return err
	}
	if _, err := c.Write(hello); err != nil {
		return err
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return fmt.Errorf("after the hello: %w", err)
	}
	fmt.Print(line)
	return nil
}

// plainHTTP asks for http://target/ through HTTP_PROXY.
func plainHTTP(target string) error {
	u, err := url.Parse(os.Getenv("HTTP_PROXY"))
	if err != nil || u.Host == "" {
		return errors.New("no HTTP_PROXY")
	}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}, Timeout: 10 * time.Second}
	resp, err := client.Get("http://" + target + "/")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

// viaSOCKS connects through ALL_PROXY with SOCKS5, the name sent for the proxy to
// resolve.
func viaSOCKS(target string) error {
	u, err := url.Parse(os.Getenv("ALL_PROXY"))
	if err != nil || u.Scheme != "socks5h" {
		return fmt.Errorf("no socks5h ALL_PROXY: %q", os.Getenv("ALL_PROXY"))
	}
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return err
	}
	port, _ := strconv.Atoi(portText)
	c, err := net.DialTimeout("tcp", u.Host, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil || hello[1] != 0 {
		return fmt.Errorf("greeting: %v %v", hello, err)
	}
	req := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := c.Write(req); err != nil {
		return err
	}
	var reply [10]byte
	if _, err := io.ReadFull(c, reply[:]); err != nil {
		return err
	}
	if reply[1] != 0 {
		return fmt.Errorf("SOCKS reply %d", reply[1])
	}
	first, err := clientHello(host)
	if err != nil {
		return err
	}
	if _, err := c.Write(first); err != nil {
		return err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return err
	}
	fmt.Print(line)
	return nil
}

func wantReached(t *testing.T, out string, code int, what string) {
	t.Helper()
	if code != 0 || !strings.Contains(out, "upstream ") {
		t.Errorf("%s: didn't get through: %s", what, out)
	}
}

func wantRefused(t *testing.T, out string, code int, what string) {
	t.Helper()
	if code == 0 || strings.Contains(out, "upstream ") {
		t.Errorf("%s: got through: %s", what, out)
	}
}

// A command with network reaches a registry, is refused anything else and told
// why, and gets through on a retry once a person says yes. The name it was refused
// was never looked up.
func TestEgressRegistriesOpenOthersAsk(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	out, code := b.helper(t, tools.EscalateNetwork, "connect", "registry.npmjs.org:443")
	wantReached(t, out, code, "npm")
	out, code = b.helper(t, tools.EscalateNetwork, "connect", "example.com:443")
	wantRefused(t, out, code, "a host nothing opened")
	if !strings.Contains(out, "403") || !strings.Contains(out, "example.com:443") {
		t.Errorf("the command wasn't told why: %s", out)
	}
	if b.net.lookedUp("example.com") {
		t.Error("a host nothing opened was looked up")
	}
	if got := b.sb.Waiting(); !slices.Equal(got, []string{"example.com:443"}) {
		t.Fatalf("waiting for a person: %v", got)
	}
	if got := b.sb.RefusedSince(0); len(got) != 0 {
		t.Errorf("a host a person will be asked about needs no reason of its own: %v", got)
	}
	// The proxy counts the refusal itself, for a command's result to carry.
	if got := b.sb.Refusals(); got != 1 {
		t.Errorf("refusals counted: %d, want 1", got)
	}
	b.sb.Answer("example.com:443", true)
	out, code = b.helper(t, tools.EscalateNetwork, "connect", "example.com:443")
	wantReached(t, out, code, "after a yes")
	if got := b.sb.Refusals(); got != 1 {
		t.Errorf("a connection that got through was counted as refused: %d", got)
	}
	// A port is a host of its own.
	out, code = b.helper(t, tools.EscalateNetwork, "connect", "example.com:80")
	wantRefused(t, out, code, "another port of a host opened on 443")
	// A tunnel goes to the host it was opened for, and TLS that names another,
	// as curl --connect-to sends it, never reaches the far end.
	out, code = b.helper(t, tools.EscalateNetwork, "connect-as", "registry.npmjs.org:443\nexample.org")
	wantRefused(t, out, code, "a tunnel to a registry whose TLS names another host")
	// And plain http goes the same way.
	out, code = b.helper(t, tools.EscalateNetwork, "plain-http", "pypi.org")
	wantRefused(t, out, code, "a registry over plain http")
	// A network grant is held to the same rules as an escalation.
	b.set(func(p *Policy) { p.Network = true })
	out, code = b.helper(t, tools.EscalateNone, "socks", "pypi.org:443")
	wantReached(t, out, code, "PyPI over SOCKS with a grant")
	out, code = b.helper(t, tools.EscalateNone, "socks", "example.org:443")
	wantRefused(t, out, code, "a host nothing opened, over SOCKS")
	b.sb.Answer("example.com:80", false)
	out, code = b.helper(t, tools.EscalateNone, "connect", "example.com:80")
	if wantRefused(t, out, code, "a host a person said no to"); !strings.Contains(out, "said no") {
		t.Errorf("not told a person said no: %s", out)
	}
}

// A port the rules don't allow is said to be that, not a no to network access.
func TestEgressSaysAPortWasRefusedByARule(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.sb.Answer("example.com:8080", true)
	before := b.sb.Refusals()
	out, code := b.helper(t, tools.EscalateNetwork, "connect", "example.com:8080")
	wantRefused(t, out, code, "a port that isn't 80 or 443")
	got := strings.Join(b.sb.RefusedSince(before), "; ")
	if !strings.Contains(got, "example.com:8080: commands reach ports 80 and 443 only") || !strings.Contains(got, "not a person's no") {
		t.Errorf("said %q", got)
	}
	if after := b.sb.RefusedSince(b.sb.Refusals()); len(after) != 0 {
		t.Errorf("said again for a later call: %v", after)
	}
}

// Opening a host opens a name: an address it resolves to that is this computer, a
// private network or a cloud's metadata is refused, after it is looked up.
func TestEgressRefusesPrivateAddressesAfterDNS(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, host := range []string{"private.example.org", "metadata.example.org"} {
		b.sb.Answer(host+":443", true)
		out, code := b.helper(t, tools.EscalateNetwork, "connect", host+":443")
		wantRefused(t, out, code, host)
		if !b.net.lookedUp(host) {
			t.Errorf("%s wasn't looked up, so this proves nothing", host)
		}
	}
	for _, addr := range []string{"127.0.0.1:443", "10.0.0.1:443", "[::1]:443", "169.254.169.254:80"} {
		b.sb.Answer(addr, true)
		out, code := b.helper(t, tools.EscalateNetwork, "connect", addr)
		wantRefused(t, out, code, addr)
	}
	b.net.mu.Lock()
	defer b.net.mu.Unlock()
	if len(b.net.dials) != 0 {
		t.Errorf("dialed %v", b.net.dials)
	}
}

// Once the session is tainted a registry needs a yes too, and a command that was
// running before is held to that from its next connection.
func TestEgressFollowsTaintPerConnection(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	flags := mkdir(t, filepath.Join(b.rw, "flags"))
	done := make(chan struct{})
	var out string
	var code int
	go func() {
		defer close(done)
		out, code = b.helper(t, tools.EscalateNetwork, "connect-twice", "registry.npmjs.org:443\n"+flags)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(flags, "first")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			<-done
			t.Fatalf("the first connection never got through: %s", out)
		}
		// sleep: poll interval of a deadline-bounded poll; there is no event to wait on
		time.Sleep(20 * time.Millisecond)
	}
	b.net.tainted.Store(true)
	write(t, filepath.Join(flags, "go"), "")
	<-done
	if code == 0 || !strings.Contains(out, "second:") {
		t.Errorf("the second connection, after taint, got through: %s", out)
	}
	out, code = b.helper(t, tools.EscalateNetwork, "connect", "pypi.org:443")
	wantRefused(t, out, code, "a registry once tainted")
	b.sb.Answer("pypi.org:443", true)
	out, code = b.helper(t, tools.EscalateNetwork, "connect", "pypi.org:443")
	wantReached(t, out, code, "a registry a person opened while tainted")
}

// A registry leaves the session untainted. github.com taints it before the
// connection goes through, over HTTP and SOCKS alike, and then a registry is
// refused and waits for a person.
func TestEgressGitHubTaints(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"connect", "socks"} {
		b := newBox(t)
		out, code := b.helper(t, tools.EscalateNetwork, op, "registry.npmjs.org:443")
		wantReached(t, out, code, op+": npm")
		if b.net.tainted.Load() {
			t.Fatalf("%s: a registry tainted the session", op)
		}
		out, code = b.helper(t, tools.EscalateNetwork, op, "github.com:443")
		wantReached(t, out, code, op+": github.com")
		b.net.mu.Lock()
		marked := slices.Clone(b.net.marked)
		b.net.mu.Unlock()
		if !b.net.tainted.Load() || !slices.Equal(marked, []string{"github.com"}) {
			t.Fatalf("%s: github.com marked %v", op, marked)
		}
		out, code = b.helper(t, tools.EscalateNetwork, op, "registry.npmjs.org:443")
		wantRefused(t, out, code, op+": npm after github.com")
		if got := b.sb.Waiting(); !slices.Equal(got, []string{"registry.npmjs.org:443"}) {
			t.Errorf("%s: waiting %v", op, got)
		}
	}
}

// A command with network reaches the proxy and nothing else: not the upstream on
// loopback the proxy itself dials, not a name server, nothing over UDP.
func TestEgressRawSocketsGetNowhere(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	udp, seen := udpServer(t, func(p []byte) []byte { return p })
	dns, asked := udpServer(t, dnsAnswer)
	check := func(name string, esc tools.Escalation) {
		t.Helper()
		if out, code := b.helper(t, esc, "tcp", b.net.upstream); code == 0 {
			t.Errorf("%s: raw TCP to loopback: %s", name, out)
		}
		if out, code := b.helper(t, esc, "udp", udp); code == 0 {
			t.Errorf("%s: UDP: %s", name, out)
		}
		if out, code := b.helper(t, esc, "dns", dns); code == 0 {
			t.Errorf("%s: DNS: %s", name, out)
		}
	}
	check("escalation", tools.EscalateNetwork)
	b.set(func(p *Policy) { p.Network = true })
	check("grant", tools.EscalateNone)
	if n := seen.Load() + asked.Load(); n != 0 {
		t.Errorf("%d datagrams got out", n)
	}
}

// A command with no network isn't told of a proxy and can't reach one, and a
// command with network can't reach another sandbox's.
func TestEgressOnlyItsOwnProxy(t *testing.T) {
	t.Parallel()
	a, other := newBox(t), newBox(t)
	out, code := a.helper(t, tools.EscalateNone, "env", "x")
	if code != 0 || out != "helper: ok\n" {
		t.Errorf("a command with no network was told of a proxy: %s", out)
	}
	if out, code := a.helper(t, tools.EscalateNone, "tcp", a.sb.proxy.Addr()); code == 0 {
		t.Errorf("reached the proxy with no network: %s", out)
	}
	if out, code := a.helper(t, tools.EscalateNetwork, "tcp", other.sb.proxy.Addr()); code == 0 {
		t.Errorf("reached another sandbox's proxy port: %s", out)
	}
	if runtime.GOOS == "linux" {
		if out, code := a.helper(t, tools.EscalateNetwork, "unix", other.sb.egressSock); code == 0 {
			t.Errorf("reached another sandbox's proxy socket: %s", out)
		}
		if out, code := a.helper(t, tools.EscalateNetwork, "unix", a.sb.egressSock); code == 0 {
			t.Errorf("reached its own proxy socket where omni's home has it: %s", out)
		}
		if out, code := a.helper(t, tools.EscalateNetwork, "unix", bridgeSock); code != 0 {
			t.Errorf("the bridge's socket: %s", out)
		}
		if out, code := a.helper(t, tools.EscalateNone, "unix", bridgeSock); code == 0 {
			t.Errorf("reached the bridge's socket with no network: %s", out)
		}
	}
	// Full is the whole machine, and no proxy.
	out, code = a.helper(t, tools.EscalateFull, "env", "x")
	if code != 0 || out != "helper: ok\n" {
		t.Errorf("full was given a proxy: %s", out)
	}
}

// The bridge keeps the command's exit and its output, and ends with it.
func TestEgressCommandRunsAsBefore(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	out, code := b.shEsc(t, tools.EscalateNetwork, "echo out; echo err >&2; exit 7")
	if code != 7 || !strings.Contains(out, "out\n") || !strings.Contains(out, "err\n") {
		t.Errorf("exit %d: %s", code, out)
	}
	out, code = b.shEsc(t, tools.EscalateNetwork, "kill -TERM $$")
	if code == 0 {
		t.Errorf("a command killed by a signal exited 0: %s", out)
	}
}

// giveProxy starts an egress proxy for a sandbox a test built by hand.
func giveProxy(t *testing.T, s *Sandbox) {
	t.Helper()
	if err := s.startEgress(newFakeNet(t).egress()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.closeEgress)
}
