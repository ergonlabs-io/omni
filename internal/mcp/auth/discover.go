package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const (
	maxHeader = 8 << 10
	maxScopes = 64
)

// scopeToken is RFC 6749 §3.3. A scope from a server goes in a request and in front
// of a person, so it is held to that.
var scopeToken = regexp.MustCompile(`^[\x21\x23-\x5B\x5D-\x7E]{1,256}$`)

// challenge is what a server's WWW-Authenticate says.
type challenge struct {
	resourceMetadata string
	scopes           []string
	err              string
	open             bool // there was no challenge: it answered with no token
}

// parseChallenge finds the Bearer challenge in a response's WWW-Authenticate fields.
// The header's syntax can't be split on commas alone: a comma can be in a quoted
// value, and a new challenge starts without any marker but its scheme.
func parseChallenge(fields []string) challenge {
	var out challenge
	bearer, seen := false, false
	for _, field := range fields {
		for _, item := range splitParams(cutString(field, maxHeader)) {
			name, value, isParam := param(item)
			if !isParam {
				scheme, rest, _ := strings.Cut(item, " ")
				if bearer {
					return out // that was the end of the Bearer challenge
				}
				bearer = strings.EqualFold(scheme, "Bearer") && !seen
				seen = seen || bearer
				if !bearer {
					continue
				}
				if name, value, isParam = param(strings.TrimSpace(rest)); !isParam {
					continue
				}
			}
			if !bearer {
				continue
			}
			switch strings.ToLower(name) {
			case "resource_metadata":
				out.resourceMetadata = value
			case "scope":
				out.scopes = cleanScopes(strings.Fields(value))
			case "error":
				out.err = value
			}
		}
	}
	return out
}

func cutString(s string, limit int) string {
	if len(s) > limit {
		return s[:limit]
	}
	return s
}

// splitParams splits on commas outside quotes.
func splitParams(s string) []string {
	var out []string
	start, quoted := 0, false
	for i := 0; i < len(s); i++ {
		switch {
		case quoted && s[i] == '\\':
			i++
		case s[i] == '"':
			quoted = !quoted
		case s[i] == ',' && !quoted:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

// param reads name=value. An item that starts with a scheme and a space isn't one,
// even with a parameter after the space.
func param(item string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(item, "=")
	if !ok || strings.ContainsAny(strings.TrimSpace(name), " \t") {
		return "", "", false
	}
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		var b strings.Builder
		for i := 1; i < len(value)-1; i++ {
			if value[i] == '\\' && i+1 < len(value)-1 {
				i++
			}
			b.WriteByte(value[i])
		}
		value = b.String()
	}
	return name, value, true
}

// cleanScopes keeps what is a scope, once each. A server has no reason to ask for
// more than maxScopes, and the rest would only make a list to scroll past.
func cleanScopes(scopes []string) []string {
	var out []string
	for _, s := range scopes {
		if scopeToken.MatchString(s) && !slices.Contains(out, s) && len(out) < maxScopes {
			out = append(out, s)
		}
	}
	return out
}

func union(sets ...[]string) []string {
	var all []string
	for _, set := range sets {
		all = append(all, set...)
	}
	return cleanScopes(all)
}

// resourceDoc is RFC 9728 protected resource metadata.
type resourceDoc struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

// serverDoc is RFC 8414 authorization server metadata, or an OpenID configuration.
type serverDoc struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	RevocationEndpoint    string   `json:"revocation_endpoint"`
	ChallengeMethods      []string `json:"code_challenge_methods_supported"`
	ResponseTypes         []string `json:"response_types_supported"`
	ScopesSupported       []string `json:"scopes_supported"`
	IssInResponses        bool     `json:"authorization_response_iss_parameter_supported"`
	ClientDocuments       bool     `json:"client_id_metadata_document_supported"`
}

// discovery is everything learned about a server before anyone signs in.
type discovery struct {
	server   string // the canonical URL a person named
	resource string // what the server calls itself, sent as the resource indicator
	doc      serverDoc
	scopes   []string
	hasScope bool // the challenge said which, so it wins over any list
}

// discover goes from a server's URL to an authorization server it's fair to use, and
// returns the fetcher the rest of the sign-in goes through. All of what comes back is
// the server's word, and is checked on the way.
//
// The first request settles how far the others may go. A name is where the server
// that answered to it is, by the address that was connected to, once its certificate
// was good for that name. So one that leads to several places, or to another each
// time it's looked up, gets no further than the place its answers came from.
func discover(ctx context.Context, through network, server string) (*discovery, *fetcher, error) {
	u, err := url.Parse(server)
	if err != nil {
		return nil, nil, err
	}
	c, at, err := probe(ctx, newFetcher(reachOf(u.Hostname()), through), server)
	if err != nil {
		return nil, nil, err
	}
	f := newFetcher(at, through)
	d, err := discoverFrom(ctx, f, server, c)
	return d, f, err
}

// discoverFrom reads the metadata that a server's challenge leads to.
func discoverFrom(ctx context.Context, f *fetcher, server string, c challenge) (*discovery, error) {
	res, err := findResource(ctx, f, server, c.resourceMetadata)
	if errors.Is(err, noOAuth) && c.open {
		return nil, refusal("that server answers without a sign-in, so it doesn't need one")
	}
	if err != nil {
		return nil, err
	}
	resource, err := matchResource(res.Resource, server)
	if err != nil {
		return nil, err
	}
	if len(res.AuthorizationServers) == 0 {
		return nil, refusal("that server names no authorization server")
	}
	var problems []error
	for _, issuer := range res.AuthorizationServers {
		doc, err := findIssuer(ctx, f, issuer)
		if err != nil {
			var r refusal
			if errors.As(err, &r) {
				return nil, r
			}
			problems = append(problems, err)
			continue
		}
		d := &discovery{server: server, resource: resource, doc: doc}
		d.scopes, d.hasScope = c.scopes, len(c.scopes) > 0
		if !d.hasScope {
			d.scopes = cleanScopes(res.ScopesSupported)
		}
		return d, nil
	}
	return nil, fmt.Errorf("none of that server's authorization servers can be used: %w", errors.Join(problems...))
}

// probe asks without a token, which is how a server says what it wants. The request
// is an ordinary one, since a server only has to answer MCP with a 401. The reach is
// where the server that answered is.
func probe(ctx context.Context, f *fetcher, server string) (challenge, reach, error) {
	var remote net.Addr
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(got httptrace.GotConnInfo) { remote = got.Conn.RemoteAddr() },
	})
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"omni","version":"1"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server, bytes.NewReader([]byte(body)))
	if err != nil {
		return challenge{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := f.client.Do(req)
	if err != nil {
		err = plain(err)
		var r refusal
		if errors.As(err, &r) && f.limit == reachPrivate {
			err = refusal(fmt.Sprintf("%s is on this machine, or somewhere omni never connects to. A server on this machine has to be named by localhost or its address", req.URL.Hostname()))
		}
		return challenge{}, 0, fmt.Errorf("that server can't be reached: %w", err)
	}
	defer resp.Body.Close()
	at, err := reached(remote)
	if err != nil {
		return challenge{}, 0, err
	}
	switch {
	case resp.StatusCode/100 == 2:
		// Connecting may be open to anyone with only some calls held back, and its
		// metadata is what tells those apart from a server with no sign-in at all.
		return challenge{open: true}, at, nil
	case resp.StatusCode/100 == 3:
		return challenge{}, 0, refusal("that server redirected the request, which omni doesn't follow")
	}
	return parseChallenge(resp.Header.Values("WWW-Authenticate")), at, nil
}

// reached is where the other end of a connection is.
func reached(remote net.Addr) (reach, error) {
	if remote != nil {
		if ap, err := netip.ParseAddrPort(remote.String()); err == nil {
			if class, ok := classify(ap.Addr()); ok {
				return class, nil
			}
		}
	}
	return 0, errors.New("omni can't tell where that server is")
}

// findResource reads protected resource metadata, from where the challenge said or
// else from the well-known places. A server's metadata has to be its own: the
// address in a challenge is server text, so anywhere but the server's own origin is
// refused rather than fetched.
func findResource(ctx context.Context, f *fetcher, server, named string) (resourceDoc, error) {
	u, err := url.Parse(server)
	if err != nil {
		return resourceDoc{}, err
	}
	origin := u.Scheme + "://" + u.Host
	var places []string
	if named != "" {
		place, err := f.endpoint(named, "server's metadata address")
		if err != nil {
			return resourceDoc{}, err
		}
		if !sameOrigin(place, u) {
			return resourceDoc{}, refusal("that server names metadata on another site, which omni doesn't fetch")
		}
		places = []string{place.String()}
	} else {
		if u.Path != "" {
			places = append(places, origin+"/.well-known/oauth-protected-resource"+u.EscapedPath())
		}
		places = append(places, origin+"/.well-known/oauth-protected-resource")
	}
	for _, place := range places {
		var doc resourceDoc
		ok, err := f.get(ctx, place, &doc)
		if err != nil {
			return resourceDoc{}, fmt.Errorf("that server's metadata can't be read: %w", err)
		}
		if ok {
			return doc, nil
		}
	}
	return resourceDoc{}, noOAuth
}

// noOAuth is a server with no sign-in to offer.
const noOAuth = refusal("that server doesn't offer OAuth sign-in. If it takes a token, give it with omni mcp token")

func sameOrigin(a, b *url.URL) bool {
	x, errX := Canonical(a.Scheme + "://" + a.Host)
	y, errY := Canonical(b.Scheme + "://" + b.Host)
	return errX == nil && errY == nil && x == y
}

// matchResource checks that metadata is about this server, and returns the resource
// indicator to use. RFC 9728 asks for an exact match. A resource at a parent path on
// the same origin is allowed as well, because a server there is one service with
// several paths, and RFC 8707 lets an indicator be that broad. What a token is bound
// to doesn't change: that stays the URL a person named.
func matchResource(doc, server string) (string, error) {
	if doc == "" {
		return "", refusal("that server's metadata doesn't say which resource it describes")
	}
	canon, err := Canonical(doc)
	if err != nil {
		return "", refusal("that server's metadata names a resource that can't be read")
	}
	if canon == server {
		return canon, nil
	}
	d, _ := url.Parse(canon)
	s, _ := url.Parse(server)
	if sameOrigin(d, s) && d.RawQuery == "" && (d.Path == "" || strings.HasPrefix(s.Path, strings.TrimSuffix(d.Path, "/")+"/")) {
		return canon, nil
	}
	return "", refusal("that server's metadata describes a different resource, so it wasn't used")
}

// findIssuer reads an authorization server's metadata and decides if it can be used.
func findIssuer(ctx context.Context, f *fetcher, issuer string) (serverDoc, error) {
	u, err := f.endpoint(issuer, "authorization server")
	if err != nil {
		return serverDoc{}, err
	}
	if u.RawQuery != "" {
		return serverDoc{}, errors.New("the authorization server's identifier has a query in it")
	}
	for _, place := range issuerPlaces(u) {
		var doc serverDoc
		ok, err := f.get(ctx, place, &doc)
		if err != nil {
			return serverDoc{}, fmt.Errorf("the authorization server's metadata can't be read: %w", err)
		}
		if !ok {
			continue
		}
		// Byte for byte, as the specs say: anything looser lets one site speak for
		// another.
		if doc.Issuer != issuer {
			return serverDoc{}, errors.New("the authorization server's metadata names a different issuer, so it wasn't used")
		}
		return doc, checkDoc(f, doc)
	}
	return serverDoc{}, errors.New("the authorization server publishes no metadata")
}

// issuerPlaces lists where metadata may be, in the order the MCP spec gives.
func issuerPlaces(u *url.URL) []string {
	origin := u.Scheme + "://" + u.Host
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if path == "" {
		return []string{
			origin + "/.well-known/oauth-authorization-server",
			origin + "/.well-known/openid-configuration",
		}
	}
	return []string{
		origin + "/.well-known/oauth-authorization-server" + path,
		origin + "/.well-known/openid-configuration" + path,
		origin + path + "/.well-known/openid-configuration",
	}
}

// checkDoc holds an authorization server to what this client needs. Each address in
// it is a place a browser or a token could be sent.
func checkDoc(f *fetcher, doc serverDoc) error {
	if !slices.Contains(doc.ChallengeMethods, "S256") {
		return errors.New("the authorization server doesn't offer PKCE with S256, which sign-in requires")
	}
	if len(doc.ResponseTypes) > 0 && !slices.Contains(doc.ResponseTypes, "code") {
		return errors.New("the authorization server doesn't offer the authorization code flow")
	}
	authorize, err := f.endpoint(doc.AuthorizationEndpoint, "authorization endpoint")
	if err != nil {
		return err
	}
	if authorize.Fragment != "" {
		return errors.New("the authorization endpoint has a fragment")
	}
	if _, err := f.endpoint(doc.TokenEndpoint, "token endpoint"); err != nil {
		return err
	}
	for what, place := range map[string]string{"registration endpoint": doc.RegistrationEndpoint, "revocation endpoint": doc.RevocationEndpoint} {
		if place == "" {
			continue
		}
		if _, err := f.endpoint(place, what); err != nil {
			return err
		}
	}
	return nil
}
