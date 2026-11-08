package config

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Relay is omni.conf's [relay] table: the relays this device keeps a connection to,
// so its paired devices can reach it. It is global only, and off by default: with no
// urls, the daemon connects to nothing.
type Relay struct {
	// Source is where the urls were read from; empty when omni.conf sets none.
	Source string
	// URLs are the relays, in order. Each is a relay's origin, exactly as that relay
	// is configured, like wss://relay.example.com. The daemon receives on every one of
	// them and sends on the first that is connected.
	URLs []string
}

// MaxRelays caps relay.urls. Each is a connection the daemon holds open.
const MaxRelays = 8

const relayURLsKey = "relay.urls"

// applyRelay overlays [relay] onto e. A list with any bad url in it is refused whole
// and reported, and the daemon connects to none: a device that reaches some other
// relay than the ones a person listed is worse than one that reaches none.
func applyRelay(e *Effective, r rawRelay, loc locator, issues *[]Issue) {
	if r.URLs == nil {
		return
	}
	refuse := func(why string) {
		*issues = append(*issues, Issue{Path: relayURLsKey, Message: why + ", so the daemon connects to no relay", Source: loc(relayURLsKey), Level: LevelError})
	}
	if len(r.URLs) > MaxRelays {
		refuse(fmt.Sprintf("%d relays is more than the %d omni connects to", len(r.URLs), MaxRelays))
		return
	}
	seen := map[string]bool{}
	var urls []string
	for _, raw := range r.URLs {
		origin, err := CheckRelayURL(raw)
		if err != nil {
			refuse(err.Error())
			return
		}
		if seen[origin] {
			refuse(fmt.Sprintf("%s is listed twice", origin))
			return
		}
		seen[origin] = true
		urls = append(urls, origin)
	}
	e.Relay = Relay{Source: loc(relayURLsKey), URLs: urls}
}

// CheckRelayURL refuses what isn't a relay origin a device should dial: anything but
// wss://host[:port][/path], or one with a user name, password, query or fragment. It
// returns the url as the relay names itself: scheme and host in lower case, no :443,
// no trailing slash. So two spellings of one relay are the same, and the device signs
// the origin the relay expects, which must be written that way too.
func CheckRelayURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	switch {
	case err != nil || u.Host == "" || u.Hostname() == "":
		return "", fmt.Errorf("relay url %q isn't a wss://host address", raw)
	case u.User != nil:
		return "", fmt.Errorf("relay url %q holds a user name or password, which omni.conf is no place for", u.Redacted())
	case u.Scheme != "wss":
		return "", fmt.Errorf("relay url %q isn't wss://: omni reaches relays over TLS only", raw)
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "", fmt.Errorf("relay url %q has a query or fragment; want wss://host[:port][/path]", raw)
	}
	host := strings.ToLower(u.Hostname())
	switch port := u.Port(); {
	case port != "" && port != "443":
		host = net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		host = "[" + host + "]"
	}
	return "wss://" + host + u.EscapedPath(), nil
}
