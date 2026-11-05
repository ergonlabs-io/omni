package egress

import (
	"context"
	"slices"
	"sync"
)

// Registries are the hosts a session's commands reach on port 443 with nobody
// asked, for as long as the session isn't tainted: npm, PyPI, the Go module proxy,
// crates.io and github.com. Each is an exact name, not a suffix. A name a service
// also uses that isn't here, such as sum.golang.org or a github.com subdomain, asks
// like any other host.
var Registries = []string{
	"registry.npmjs.org",     // npm
	"pypi.org",               // PyPI's index
	"files.pythonhosted.org", // PyPI's packages
	"proxy.golang.org",       // the Go module proxy
	"crates.io",              // crates.io
	"index.crates.io",        // crates.io's index
	"static.crates.io",       // crates.io's packages
	"github.com",             // github.com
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
	case !tainted && port == 443 && slices.Contains(Registries, host):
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

// Authorize is a Policy.Authorize that holds a session to its rules, reading its
// taint for every connection, so a command started before the session was tainted
// follows the tainted rules from its next connection. If the taint can't be read,
// nothing goes.
func (r *Rules) Authorize(tainted func(ctx context.Context) (bool, error)) func(ctx context.Context, host string, port int) Reason {
	return func(ctx context.Context, host string, port int) Reason {
		t, err := tainted(ctx)
		if err != nil {
			return ReasonTaint
		}
		return r.Decide(host, port, t)
	}
}
