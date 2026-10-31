package auth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// Canonical is the one spelling of a server's URL, and the only thing a credential
// is bound to. Two URLs that mean the same place get the same string: scheme and
// host in lower case, no default port, a bare root with no slash, dot segments
// resolved and percent-escapes normalised, all as RFC 3986 §6.2.2 and §6.2.3 say.
// Anything else is a different URL and gets nothing, a changed path or query
// included: a trailing slash stays significant away from the root, because nothing
// says a server treats the two alike.
func Canonical(raw string) (string, error) {
	u, err := parseURL(raw)
	if err != nil {
		return "", err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", errors.New("it isn't an http or https URL")
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	path := removeDots(normalEscapes(u.EscapedPath()))
	if path == "/" {
		path = ""
	}
	out := scheme + "://" + host + path
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out, nil
}

// parseURL reads a URL that something is going to act on. Parsers disagree about
// these forms, and a host that reads one way to a person and another to a resolver
// is how a token ends up elsewhere, so anything unusual is refused.
func parseURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("there is no URL")
	}
	for _, r := range raw {
		if r <= ' ' || r >= 0x7f || r == '\\' {
			return nil, errors.New("its URL has spaces, control characters or non-ASCII in it")
		}
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, errors.New("its URL can't be read")
	case u.Opaque != "":
		return nil, errors.New("it isn't a URL with a host")
	case u.User != nil:
		return nil, errors.New("its URL has a user or password in it")
	case strings.Contains(raw, "#"):
		return nil, errors.New("its URL has a fragment")
	case u.Hostname() == "":
		return nil, errors.New("its URL has no host")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, errors.New("its URL has a bad port")
		}
	}
	return u, nil
}

// normalEscapes upper-cases hex digits and decodes what never needed escaping.
func normalEscapes(path string) string {
	var b strings.Builder
	for i := 0; i < len(path); i++ {
		if path[i] != '%' || i+2 >= len(path) {
			b.WriteByte(path[i])
			continue
		}
		n, err := strconv.ParseUint(path[i+1:i+3], 16, 8)
		if err != nil {
			b.WriteByte(path[i])
			continue
		}
		if c := byte(n); unreserved(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
		i += 2
	}
	return b.String()
}

func unreserved(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("-._~", c) >= 0
}

// removeDots is RFC 3986 §5.2.4.
func removeDots(path string) string {
	if path == "" {
		return ""
	}
	var out []string
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		last := i == len(parts)-1
		switch part {
		case ".":
			if last {
				out = append(out, "")
			}
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, part)
		}
	}
	return "/" + strings.Join(out, "/")
}

// serverURL is a person's URL for a server, as a canonical string. A credential can
// be bound only to a place it can reach encrypted, or to this machine.
func serverURL(raw string) (string, error) {
	canon, err := Canonical(raw)
	if err != nil {
		return "", refusal(fmt.Sprintf("that server can't be used: %v", err))
	}
	u, _ := url.Parse(canon)
	if u.Scheme != "https" && !loopbackHost(u.Hostname()) {
		return "", refusal("that server's URL isn't https, and only a server on this machine can do without")
	}
	if host := providerHost(u.Hostname()); host != "" {
		return "", refusal(fmt.Sprintf("%s is a model provider, and provider credentials can't be bound to an MCP server", host))
	}
	return canon, nil
}

// refusal is something to tell the person, which is safe to show as it is.
type refusal string

func (r refusal) Error() string { return string(r) }
