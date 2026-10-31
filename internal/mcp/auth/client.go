package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// How omni came by its client identity at an authorization server.
const (
	clientGiven      = "given"      // a person registered one and gave it
	clientDocument   = "document"   // omni's published metadata document
	clientRegistered = "registered" // dynamic registration, for servers without documents
)

// clientInfo is omni's identity at one authorization server. A registration is
// good only there, so these are kept by issuer and never tried anywhere else.
type clientInfo struct {
	ID     string
	Secret Secret
	Method string // how to authenticate at the token endpoint; empty for none
	Kind   string
	Port   int // the redirect port a dynamic registration was made for
}

// validClientID keeps a server's or a person's text out of a form and a URL.
var validClientID = regexp.MustCompile(`^[\x21-\x7E]{1,512}$`)

// chooseClient picks an identity in the order the MCP spec gives: one a person
// provided, then a metadata document, then dynamic registration. A registration
// needs the redirect address, so it's made later, once a person has said to go on.
func (m *Manager) chooseClient(ctx context.Context, f *fetcher, d *discovery, given string) (clientInfo, error) {
	issuer := d.doc.Issuer
	if given != "" {
		if !validClientID.MatchString(given) {
			return clientInfo{}, refusal("that client ID can't be used")
		}
		return clientInfo{ID: given, Kind: clientGiven}, nil
	}
	saved, ok := m.savedClient(issuer)
	if ok && saved.Kind == clientGiven {
		return saved, nil
	}
	if d.doc.ClientDocuments && m.documentLive(ctx, f) {
		return clientInfo{ID: m.opts.ClientMetadataURL, Kind: clientDocument}, nil
	}
	if d.doc.RegistrationEndpoint != "" {
		if !ok || saved.Kind != clientRegistered {
			saved = clientInfo{Kind: clientRegistered}
		}
		return saved, nil
	}
	return clientInfo{}, refusal("that authorization server has no way to register omni. Register a client there and pass its ID with --client-id")
}

// documentLive checks that the metadata document can be fetched and is the right
// one. An authorization server told to fetch a missing document fails in the
// person's browser, where nothing can fall back to anything.
func (m *Manager) documentLive(ctx context.Context, f *fetcher) bool {
	place := m.opts.ClientMetadataURL
	if place == "" {
		return false
	}
	var doc struct {
		ClientID string `json:"client_id"`
	}
	ok, err := f.get(ctx, place, &doc)
	return err == nil && ok && doc.ClientID == place
}

// register is RFC 7591, as a native application with a loopback redirect.
func register(ctx context.Context, f *fetcher, endpoint, redirect string, port int) (clientInfo, error) {
	body, err := json.Marshal(map[string]any{
		"client_name":                "omni",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"application_type":           "native",
	})
	if err != nil {
		return clientInfo{}, err
	}
	if _, err := f.endpoint(endpoint, "registration endpoint"); err != nil {
		return clientInfo{}, err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return clientInfo{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		Method       string `json:"token_endpoint_auth_method"`
		Error        string `json:"error"`
	}
	status, err := f.post(ctx, req, &out)
	if err != nil {
		return clientInfo{}, fmt.Errorf("registering omni with the authorization server failed: %w", err)
	}
	if status/100 != 2 || !validClientID.MatchString(out.ClientID) {
		return clientInfo{}, fmt.Errorf("the authorization server refused to register omni (%d %s). Register a client there and pass its ID with --client-id", status, code(out.Error))
	}
	info := clientInfo{ID: out.ClientID, Secret: NewSecret(out.ClientSecret), Kind: clientRegistered, Port: port}
	if !info.Secret.Empty() {
		info.Method = "client_secret_basic"
		if out.Method == "client_secret_post" {
			info.Method = out.Method
		}
	}
	return info, nil
}

// identify says who is asking, on a token, refresh or revocation request.
func (c clientInfo) identify(form url.Values) func(*http.Request) {
	if c.Method != "client_secret_basic" {
		form.Set("client_id", c.ID)
	}
	if c.Method == "client_secret_post" {
		form.Set("client_secret", c.Secret.Reveal())
	}
	return func(req *http.Request) {
		if c.Method == "client_secret_basic" {
			req.SetBasicAuth(url.QueryEscape(c.ID), url.QueryEscape(c.Secret.Reveal()))
		}
	}
}

// code is an OAuth error code, the one thing of an error response that's shown. An
// error's description can hold anything, a request's own token included.
func code(s string) string {
	if !errorCode.MatchString(s) {
		return "with no reason given"
	}
	return s
}

var errorCode = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// tokenResponse is what a token endpoint sends.
type tokenResponse struct {
	AccessToken  string          `json:"access_token"`
	TokenType    string          `json:"token_type"`
	ExpiresIn    json.RawMessage `json:"expires_in"`
	RefreshToken string          `json:"refresh_token"`
	Scope        string          `json:"scope"`
	Error        string          `json:"error"`
}

// checkToken decides if a token is fit to send to the server, before it goes
// anywhere. A token this client can't read has to be taken on trust, as the server
// is what checks an audience in the end. One it can read is held to what it says.
func checkToken(t tokenResponse, issuer, resource, server string, known []string) error {
	if t.AccessToken == "" || !strings.EqualFold(t.TokenType, "bearer") || !validToken(t.AccessToken) {
		return errors.New("the authorization server didn't send a usable bearer token")
	}
	if providerKey(t.AccessToken, known) || providerKey(t.RefreshToken, known) {
		return refusal("the authorization server sent a model provider's credential, which can't be bound to an MCP server")
	}
	claims, ok := readClaims(t.AccessToken)
	if !ok {
		return nil
	}
	if claims.Issuer != "" && claims.Issuer != issuer {
		return errors.New("the token was issued by someone other than the authorization server that sent it")
	}
	if len(claims.Audience) == 0 {
		return nil
	}
	for _, aud := range claims.Audience {
		if audienceMatches(aud, resource, server) {
			return nil
		}
	}
	return errors.New("the token was issued for another audience, so it wasn't kept")
}

type tokenClaims struct {
	Issuer   string
	Audience []string
}

// readClaims reads a JWT's payload, if the token is one. Nothing here relies on its
// signature, which is the server's to check: this only catches an authorization
// server that says outright that a token is for somewhere else.
func readClaims(token string) (tokenClaims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return tokenClaims{}, false
	}
	data, err := decodeSegment(parts[1])
	if err != nil {
		return tokenClaims{}, false
	}
	var raw struct {
		Iss string          `json:"iss"`
		Aud json.RawMessage `json:"aud"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return tokenClaims{}, false
	}
	out := tokenClaims{Issuer: raw.Iss}
	var one string
	if json.Unmarshal(raw.Aud, &one) == nil && one != "" {
		out.Audience = []string{one}
	} else {
		_ = json.Unmarshal(raw.Aud, &out.Audience)
	}
	return out, true
}

// audienceMatches accepts the resource indicator that was asked for, the server's
// own URL or its origin, in any spelling that means the same.
func audienceMatches(aud, resource, server string) bool {
	canon, err := Canonical(aud)
	if err != nil {
		return false
	}
	u, err := url.Parse(server)
	if err != nil {
		return false
	}
	return slices.Contains([]string{resource, server, u.Scheme + "://" + u.Host}, canon)
}

// validToken is the b64token of RFC 6750 §2.1, which also keeps a header in one line.
func validToken(s string) bool {
	if s == "" || len(s) > 64<<10 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c <= ' ' || c >= 0x7f {
			return false
		}
	}
	return true
}
