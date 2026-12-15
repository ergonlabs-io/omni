package egress

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Registries are the package registries a session's commands reach on port 443
// with nobody asked, for as long as the session isn't tainted: npm, PyPI, the Go
// module proxy and crates.io. Reaching one doesn't taint the session. Each is an
// exact name, not a suffix. A name a service also uses that isn't here, such as
// sum.golang.org, asks like any other host.
//
// Neither a person nor an organization can add to it, on purpose: a host here is
// open before any taint, so a longer list would change what an untainted session can
// reach without anyone being asked, and what the taint gate means. A host anyone
// needs beyond these is approved in the session, which taints it. The variables a
// command inherits are the other such list, and there a person can add names
// ([sandbox.env] inherit) and an organization can narrow them, as a name carries no
// one else's content in.
var Registries = []string{
	"registry.npmjs.org",     // npm
	"pypi.org",               // PyPI's index
	"files.pythonhosted.org", // PyPI's packages
	"proxy.golang.org",       // the Go module proxy
	"crates.io",              // crates.io
	"index.crates.io",        // crates.io's index
	"static.crates.io",       // crates.io's packages
}

// Tainting are hosts open on port 443 before taint like Registries, except that
// anyone can put anything there, so a connection to one marks the session tainted
// before it is let through. After that the tainted rules hold, for it as for
// everything: the next connection needs a person's yes. Exact names: a subdomain
// asks like any other host.
var Tainting = []string{
	"github.com",
}

// maxWaiting bounds the hosts waiting to be put to a person, so a command trying
// one name after another can't grow the list without end. One past it is still
// refused, and asked about after a retry.
const maxWaiting = 32

// Rules are what a session's commands are held to, host by host. Every other host
// is refused and waits for a person, who opens it or shuts it for the session. A
// person's yes counts in a tainted session too: whoever asks for one marks the
// session first, as what comes back from the host is outside content.
//
// A Rules is a session's, and lasts as long as the daemon does: a new run of the
// session keeps its answers, and a restart forgets them, which only means asking
// again.
type Rules struct {
	mu      sync.Mutex
	open    map[string]bool
	shut    map[string]bool
	waiting []string
}

// NewRules returns rules with nothing opened yet.
func NewRules() *Rules {
	return &Rules{open: map[string]bool{}, shut: map[string]bool{}}
}

// Decide says whether a command may connect to host on port, with the session
// tainted or not as of this connection. A host that only a person could open waits
// for one, and is refused meanwhile.
func (r *Rules) Decide(host string, port int, tainted bool) Reason {
	hp := hostPort(host, port)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.shut[hp]:
		return ReasonRefused
	case r.open[hp]:
		return ""
	case !tainted && port == 443 && (slices.Contains(Registries, host) || slices.Contains(Tainting, host)):
		return ""
	}
	if !slices.Contains(r.waiting, hp) && len(r.waiting) < maxWaiting {
		r.waiting = append(r.waiting, hp)
	}
	return ReasonAsk
}

// Waiting takes the hosts that are waiting for a person, as host:port, oldest
// first. Each is taken once: one refused again later waits again.
func (r *Rules) Waiting() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.waiting
	r.waiting = nil
	return w
}

// Answer records a person's answer for a host:port, for the rest of the session.
func (r *Rules) Answer(hostport string, yes bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if yes {
		r.open[hostport] = true
		delete(r.shut, hostport)
	} else {
		r.shut[hostport] = true
		delete(r.open, hostport)
	}
	r.waiting = slices.DeleteFunc(r.waiting, func(w string) bool { return w == hostport })
}

// Askable says whether hostport is one a person may be asked to open before any
// command has tried it: a name spelled as the proxy spells one (lower case, never an
// address, never this machine's own), on a port, that no one has shut for the session
// and that isn't open already. Anything else is left for the proxy to refuse, and the
// person to be asked about after, as before.
func (r *Rules) Askable(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || !validHost(host) {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 || strconv.Itoa(n) != port {
		return false
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || !strings.Contains(host, ".") {
		return false
	}
	// A name whose last label starts with a digit reads as an address to some
	// resolvers (0x7f.1 is 127.0.0.1): no top-level domain does.
	if last := host[strings.LastIndex(host, ".")+1:]; last == "" || last[0] >= '0' && last[0] <= '9' {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.shut[hostport] && !r.open[hostport]
}

// marks says whether a connection Decide let through has to mark the session first:
// one to a Tainting host in a clean session that a person hasn't opened. A host a
// person opened was marked when they did.
func (r *Rules) marks(host string, port int, tainted bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !tainted && port == 443 && slices.Contains(Tainting, host) && !r.open[hostPort(host, port)]
}

// Authorize is a Policy.Authorize that holds a session to its rules, reading its
// taint for every connection, so a command started before the session was tainted
// follows the tainted rules from its next connection. mark taints the session for a
// connection to a Tainting host, before it is let through; nil, or a mark that
// fails, refuses it. If the taint can't be read, nothing goes.
func (r *Rules) Authorize(tainted func(ctx context.Context) (bool, error), mark func(ctx context.Context, host string) error) func(ctx context.Context, host string, port int) Reason {
	return func(ctx context.Context, host string, port int) Reason {
		t, err := tainted(ctx)
		if err != nil {
			return ReasonTaint
		}
		reason := r.Decide(host, port, t)
		if reason != "" || !r.marks(host, port, t) {
			return reason
		}
		if mark == nil || mark(ctx, host) != nil {
			return ReasonTaint
		}
		return ""
	}
}
