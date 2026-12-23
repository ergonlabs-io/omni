package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ergonlabs-io/omni/internal/egress"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Egress is what a command with network is held to. Its connections go through a
// proxy of this sandbox's own, which decides each one by the session's rules and
// its taint as of that connection, and the sandbox lets the command reach that
// proxy and nothing else on the network:
//
//   - macOS. Seatbelt allows an outbound TCP connection to the proxy's port on
//     loopback and to no other address or port. A command can bind and take
//     connections on loopback only. It gets no DNS of its own: the mDNSResponder
//     socket and its service stay shut, so a name is looked up by the proxy, after
//     the rules have allowed it, or not at all.
//   - Linux. The command has a network namespace of its own, whose only interface
//     is loopback, so there is no route out. A bridge, which is this program run
//     above the command, listens on loopback inside the namespace and passes each
//     connection to the proxy's Unix socket, which is mounted in on its own, at
//     bridgeSock.
//
// Both platforms tell a command where the proxy is in HTTP_PROXY, HTTPS_PROXY and
// ALL_PROXY, upper and lower case, with NO_PROXY taken away. A program that ignores
// them gets nowhere. Escalating in full leaves all of this out, as it did before:
// that is a person's yes to the whole machine.
type Egress struct {
	// Rules decide each host. Required.
	Rules *egress.Rules
	// Tainted reads the session's taint as of now. Required. An error refuses the
	// connection.
	Tainted func(ctx context.Context) (bool, error)
	// Mark taints the session, for a connection to one of egress.Tainting, before it
	// is let through. Nil, or an error, refuses that connection.
	Mark func(ctx context.Context, host string) error
	// Resolve and Dial are the proxy's. Nil is the system's. Tests give their own,
	// so that nothing reaches real DNS or the network.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	Dial    func(ctx context.Context, addr netip.AddrPort) (net.Conn, error)
}

// BridgeArg, as its first argument, makes this program the bridge a command with
// network runs under on Linux: BridgeArg, the proxy's Unix socket, the address to
// listen on, "--", and the command. It listens on loopback in the command's own
// network namespace, passes each connection to the proxy as it comes, and runs the
// command as its child, ending as the command does. Any program that links this
// package is one, which is how the test binaries of packages that run commands are.
const BridgeArg = "__omni-egress-bridge"

// bridgeSock is where a Linux command's sandbox has the proxy's socket: at the top of
// the root bubblewrap makes, which is the sandbox's own, so making a place for it
// there touches nothing outside.
const bridgeSock = "/.omni-egress.sock"

// bridgePort is where the Linux bridge listens, on loopback inside the command's
// own namespace, where nothing else is.
const bridgePort = 3128

// proxyEnv are the variables that point a program at a proxy. They're set for a
// command with egress, and taken from every other.
var proxyEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}

// startEgress starts the sandbox's proxy. On Linux it listens on a Unix socket
// under omni's home as well, which the floor hides from every command: one
// session's commands can't reach another's.
func (s *Sandbox) startEgress(e *Egress) error {
	if e.Rules == nil || e.Tainted == nil {
		return errors.New("sandbox: egress needs rules and a way to read taint")
	}
	policy := egress.Policy{
		Reach:     egress.ReachPublic,
		Authorize: e.Rules.Authorize(e.Tainted, e.Mark),
		// A host that is open is open by name, and a tunnel there goes to that name.
		ServerName: true,
		Tell:       true,
		// Every refusal is counted, so a command that was refused can be told from
		// the proxy and not from what it printed: see Refusals.
		Observe: func(d egress.Decision) {
			if !d.Allowed() {
				s.noteRefusal(d)
			}
		},
		Resolve: e.Resolve,
		Dial:    e.Dial,
	}
	unixPath := ""
	if _, ok := s.backend.(bubblewrap); ok {
		dir := filepath.Join(s.omniHome, "run", "egress")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("sandbox: egress: %w", err)
		}
		var name [8]byte
		if _, err := rand.Read(name[:]); err != nil {
			return err
		}
		unixPath = filepath.Join(dir, hex.EncodeToString(name[:])+".sock")
		// What a Unix socket's address can hold, less its terminator.
		if len(unixPath) > 107 {
			return fmt.Errorf("sandbox: egress: %s is too long a path for a Unix socket: move omni's home somewhere shorter", unixPath)
		}
	}
	p, err := egress.Listen(policy, unixPath)
	if err != nil {
		return fmt.Errorf("sandbox: egress: %w", err)
	}
	s.proxy, s.rules, s.egressSock = p, e.Rules, unixPath
	// Another session's command with full access can't reach this one's proxy.
	if s.releasePort, err = ownports.Hold(s.omniHome, p.Addr()); err != nil {
		s.closeEgress()
		return fmt.Errorf("sandbox: egress: %w", err)
	}
	if unixPath != "" {
		exe, err := os.Executable()
		if err == nil {
			exe, err = filepath.EvalSymlinks(exe)
		}
		if err != nil {
			s.closeEgress()
			return fmt.Errorf("sandbox: egress: the bridge is this program, which can't find itself: %w", err)
		}
		s.bridge = exe
	}
	return nil
}

func (s *Sandbox) closeEgress() {
	if s.proxy == nil {
		return
	}
	s.proxy.Close()
	if s.releasePort != nil {
		s.releasePort()
		s.releasePort = nil
	}
	if s.egressSock != "" {
		os.Remove(s.egressSock)
	}
	s.proxy = nil
}

// proxyPort is the port a command is told the proxy is on.
func (s *Sandbox) proxyPort() int {
	if s.bridge != "" {
		return bridgePort
	}
	_, port, _ := net.SplitHostPort(s.proxy.Addr())
	n, _ := strconv.Atoi(port)
	return n
}

// withProxy points a command's environment at the proxy, or at nothing.
func withProxy(env []string, port int) []string {
	env = slices.DeleteFunc(env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(proxyEnv, k)
	})
	if port == 0 {
		return env
	}
	http := "http://127.0.0.1:" + strconv.Itoa(port)
	socks := "socks5h://127.0.0.1:" + strconv.Itoa(port)
	return append(env,
		"HTTP_PROXY="+http, "HTTPS_PROXY="+http, "ALL_PROXY="+socks,
		"http_proxy="+http, "https_proxy="+http, "all_proxy="+socks)
}

var _ tools.Egress = (*Sandbox)(nil)
var _ tools.EgressRefusals = (*Sandbox)(nil)

// Refusals implements tools.EgressRefusals: the connections the proxy has refused,
// for any reason, since the sandbox started.
func (s *Sandbox) Refusals() int { return int(s.refusals.Load()) }

var _ tools.EgressReasons = (*Sandbox)(nil)

// refusal is one the proxy made, numbered as Refusals counts them.
type refusal struct {
	n     int
	words string
}

// keptRefusals is how many reasons are kept: more than one result would say.
const keptRefusals = 16

func (s *Sandbox) noteRefusal(d egress.Decision) {
	s.whyMu.Lock()
	defer s.whyMu.Unlock()
	n := int(s.refusals.Add(1))
	// A host waiting for a person is told by what follows the question instead.
	if d.Reason == egress.ReasonAsk {
		return
	}
	words := egress.Explain(d)
	switch d.Reason {
	case egress.ReasonPort, egress.ReasonPrivateName, egress.ReasonPrivateRange, egress.ReasonDenied:
		// Or the agent takes it for a no to network access, and asks for that.
		words += ". This is a rule of omni's, not a person's no, and approving network access doesn't change it"
	}
	if len(s.why) == keptRefusals {
		s.why = s.why[1:]
	}
	s.why = append(s.why, refusal{n, words})
}

// RefusedSince implements tools.EgressReasons.
func (s *Sandbox) RefusedSince(n int) []string {
	s.whyMu.Lock()
	defer s.whyMu.Unlock()
	var out []string
	for _, r := range s.why {
		if r.n > n && !slices.Contains(out, r.words) {
			out = append(out, r.words)
		}
	}
	return out
}

// Waiting implements tools.Egress.
func (s *Sandbox) Waiting() []string {
	if s.rules == nil {
		return nil
	}
	return s.rules.Waiting()
}

// Askable implements tools.EgressAsk.
func (s *Sandbox) Askable(hostport string) bool {
	return s.rules != nil && s.rules.Askable(hostport)
}

// Answer implements tools.Egress.
func (s *Sandbox) Answer(hostport string, yes bool) {
	if s.rules != nil {
		s.rules.Answer(hostport, yes)
	}
}
