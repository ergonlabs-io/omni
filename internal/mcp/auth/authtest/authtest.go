// Package authtest is a local world for testing MCP sign-in: a keychain in memory, a
// fake authorization server and a fake MCP server, all on loopback. Nothing in it
// talks to a real account, token, provider or server.
package authtest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ergonlabs-io/omni/internal/mcp/auth"
)

// Keychain is a keychain in memory.
type Keychain struct {
	mu    sync.Mutex
	Items map[string]string
	Puts  int
	// FailAfter makes every Put after this many fail, if it's set.
	FailAfter int
	// Broken makes every call fail, as a locked keychain does.
	Broken bool
}

func NewKeychain() *Keychain { return &Keychain{Items: map[string]string{}} }

func (k *Keychain) Get(name string) (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Broken {
		return "", errors.New("locked")
	}
	v, ok := k.Items[name]
	if !ok {
		return "", auth.ErrNoItem
	}
	return v, nil
}

func (k *Keychain) Put(name, value string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Broken || (k.FailAfter > 0 && k.Puts >= k.FailAfter) {
		return errors.New("locked")
	}
	k.Puts++
	k.Items[name] = value
	return nil
}

func (k *Keychain) Delete(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Broken {
		return errors.New("locked")
	}
	if _, ok := k.Items[name]; !ok {
		return auth.ErrNoItem
	}
	delete(k.Items, name)
	return nil
}

// World is one fake MCP server and one fake authorization server. Fields are set
// before use, and changed under Lock.
type World struct {
	t   *testing.T
	AS  *httptest.Server
	MCP *httptest.Server

	sync.Mutex
	// Tokens handed out, in order. Past the end they're numbered.
	AccessTokens  []string
	RefreshTokens []string
	ExpiresIn     int // 0 sends none
	// Registration settings.
	NoRegistration bool
	ClientDocument bool // advertise metadata documents
	// OpenHandshake answers a request with no token, as a server does that only holds
	// some calls back.
	OpenHandshake bool
	// Scope the MCP server challenges for, and the scope a tool also needs.
	ChallengeScope string
	ToolScope      string
	// Revocation turns on the revocation endpoint.
	Revocation bool
	// Iss is how authorization responses say who they're from.
	IssAdvertised bool   // metadata says iss is sent
	IssValue      string // what's sent, if SendIss
	SendIss       bool
	// Doc changes the metadata before it's sent.
	Doc func(map[string]any)
	// PRM changes the resource metadata before it's sent.
	PRM func(map[string]any)
	// HeaderMetadata names the metadata in the challenge.
	HeaderMetadata bool
	// Echo makes tool results and errors quote the Authorization header.
	Echo bool
	// RefuseAll makes the MCP server refuse every token.
	RefuseAll bool
	// RefreshError is what the token endpoint answers a refresh with, if set.
	RefreshError string
	// ErrorDescription goes in a token error, to see if it's shown.
	ErrorDescription string

	// What happened.
	Authorizes    []url.Values
	TokenForms    []url.Values
	Registrations []map[string]any
	Revoked       []string
	MCPHeaders    []string // Authorization on each request to the MCP server
	WellKnown     []string
	Valid         map[string]string // access token -> scopes
	refreshes     map[string]bool
	verifiers     map[string]string // code -> challenge
	codes         int
	tokens        int
}

// NewWorld starts both servers.
func NewWorld(t *testing.T) *World {
	t.Helper()
	w := &World{
		t: t, Valid: map[string]string{}, refreshes: map[string]bool{}, verifiers: map[string]string{},
		SendIss: true, IssAdvertised: true,
	}
	w.AS = httptest.NewServer(http.HandlerFunc(w.as))
	w.MCP = httptest.NewServer(http.HandlerFunc(w.mcp))
	t.Cleanup(w.AS.Close)
	t.Cleanup(w.MCP.Close)
	return w
}

// URL is the MCP server's address.
func (w *World) URL() string { return w.MCP.URL + "/mcp" }

// Issuer is the authorization server's identifier.
func (w *World) Issuer() string { return w.AS.URL }

func (w *World) nextAccess() string {
	i := w.tokens
	w.tokens++
	if i < len(w.AccessTokens) {
		return w.AccessTokens[i]
	}
	return "access-" + strconv.Itoa(i)
}

func (w *World) nextRefresh() string {
	i := len(w.refreshes)
	if i < len(w.RefreshTokens) {
		return w.RefreshTokens[i]
	}
	return "refresh-" + strconv.Itoa(i)
}

func (w *World) as(rw http.ResponseWriter, r *http.Request) {
	w.Lock()
	defer w.Unlock()
	switch r.URL.Path {
	case "/.well-known/oauth-authorization-server", "/.well-known/openid-configuration":
		w.WellKnown = append(w.WellKnown, r.URL.Path)
		doc := map[string]any{
			"issuer":                           w.AS.URL,
			"authorization_endpoint":           w.AS.URL + "/authorize",
			"token_endpoint":                   w.AS.URL + "/token",
			"code_challenge_methods_supported": []string{"S256"},
			"response_types_supported":         []string{"code"},
			"scopes_supported":                 []string{"files:read", "files:write", "offline_access"},
			"authorization_response_iss_parameter_supported": w.IssAdvertised,
		}
		if !w.NoRegistration {
			doc["registration_endpoint"] = w.AS.URL + "/register"
		}
		if w.ClientDocument {
			doc["client_id_metadata_document_supported"] = true
		}
		if w.Revocation {
			doc["revocation_endpoint"] = w.AS.URL + "/revoke"
		}
		if w.Doc != nil {
			w.Doc(doc)
		}
		writeJSON(rw, 200, doc)
	case "/register":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Registrations = append(w.Registrations, body)
		writeJSON(rw, 201, map[string]any{"client_id": "client-" + strconv.Itoa(len(w.Registrations)), "token_endpoint_auth_method": "none"})
	case "/authorize":
		q := r.URL.Query()
		w.Authorizes = append(w.Authorizes, q)
		w.codes++
		code := "code-" + strconv.Itoa(w.codes)
		w.verifiers[code] = q.Get("code_challenge") + "|" + q.Get("scope")
		back, err := url.Parse(q.Get("redirect_uri"))
		if err != nil {
			http.Error(rw, "bad redirect", 400)
			return
		}
		out := back.Query()
		out.Set("code", code)
		out.Set("state", q.Get("state"))
		if w.SendIss {
			iss := w.IssValue
			if iss == "" {
				iss = w.AS.URL
			}
			out.Set("iss", iss)
		}
		back.RawQuery = out.Encode()
		http.Redirect(rw, r, back.String(), http.StatusFound)
	case "/token":
		_ = r.ParseForm()
		w.TokenForms = append(w.TokenForms, r.PostForm)
		w.token(rw, r.PostForm)
	case "/revoke":
		_ = r.ParseForm()
		w.Revoked = append(w.Revoked, r.PostForm.Get("token"))
	default:
		http.NotFound(rw, r)
	}
}

func (w *World) token(rw http.ResponseWriter, form url.Values) {
	refuse := func(code string) {
		writeJSON(rw, 400, map[string]any{"error": code, "error_description": w.ErrorDescription})
	}
	scope := ""
	switch form.Get("grant_type") {
	case "authorization_code":
		parts := strings.SplitN(w.verifiers[form.Get("code")], "|", 2)
		delete(w.verifiers, form.Get("code"))
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if len(parts) != 2 || base64.RawURLEncoding.EncodeToString(sum[:]) != parts[0] {
			refuse("invalid_grant")
			return
		}
		scope = parts[1]
	case "refresh_token":
		if w.RefreshError != "" {
			refuse(w.RefreshError)
			return
		}
		if !w.refreshes[form.Get("refresh_token")] {
			refuse("invalid_grant")
			return
		}
		// Rotation: a refresh token works once.
		w.refreshes[form.Get("refresh_token")] = false
		scope = "files:read"
	default:
		refuse("unsupported_grant_type")
		return
	}
	access := w.nextAccess()
	w.Valid[access] = scope
	out := map[string]any{"access_token": access, "token_type": "Bearer", "scope": scope}
	refresh := w.nextRefresh()
	w.refreshes[refresh] = true
	out["refresh_token"] = refresh
	if w.ExpiresIn != 0 {
		out["expires_in"] = w.ExpiresIn
	}
	writeJSON(rw, 200, out)
}

func (w *World) mcp(rw http.ResponseWriter, r *http.Request) {
	w.Lock()
	defer w.Unlock()
	if strings.HasPrefix(r.URL.Path, "/.well-known/oauth-protected-resource") {
		w.WellKnown = append(w.WellKnown, r.URL.Path)
		doc := map[string]any{"resource": w.URL(), "authorization_servers": []string{w.AS.URL}}
		if w.PRM != nil {
			w.PRM(doc)
		}
		writeJSON(rw, 200, doc)
		return
	}
	header := r.Header.Get("Authorization")
	w.MCPHeaders = append(w.MCPHeaders, header)
	if r.Method == http.MethodDelete {
		return
	}
	if w.OpenHandshake && header == "" {
		writeJSON(rw, 200, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})
		return
	}
	token := strings.TrimPrefix(header, "Bearer ")
	scopes, ok := w.Valid[token]
	if !ok || w.RefuseAll {
		challenge := `Bearer error="invalid_token"`
		if w.HeaderMetadata {
			challenge += fmt.Sprintf(`, resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, w.MCP.URL)
		}
		if w.ChallengeScope != "" {
			challenge += fmt.Sprintf(`, scope=%q`, w.ChallengeScope)
		}
		rw.Header().Set("WWW-Authenticate", challenge)
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	data, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(data, &req); err != nil || req.ID == nil {
		rw.WriteHeader(http.StatusAccepted)
		return
	}
	if (req.Method == "tools/call" || req.Method == "resources/read" || req.Method == "prompts/get") && w.ToolScope != "" && !strings.Contains(scopes, w.ToolScope) {
		rw.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer error="insufficient_scope", scope=%q`, w.ToolScope))
		rw.WriteHeader(http.StatusForbidden)
		return
	}
	result := `{}`
	switch req.Method {
	case "initialize":
		result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{},"prompts":{}}}`
	case "tools/list":
		result = `{"tools":[{"name":"lookup","description":"Looks things up","inputSchema":{"type":"object"}}]}`
	case "prompts/list":
		result = `{"prompts":[{"name":"summary"}]}`
	case "tools/call":
		text := "the answer"
		if w.Echo {
			text = "you sent " + header
		}
		quoted, _ := json.Marshal(text)
		result = fmt.Sprintf(`{"content":[{"type":"text","text":%s}]}`, quoted)
	}
	rw.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(rw, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
}

func writeJSON(rw http.ResponseWriter, status int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(v)
}

// Browser plays a person's browser: it goes to an authorization address and follows
// the redirect back to the loopback listener.
func Browser(authorizeURL string) (int, error) {
	resp, err := http.Get(authorizeURL)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// SignIn goes through a whole sign-in, as a person agreeing to everything would.
func SignIn(t *testing.T, m *auth.Manager, server string) auth.SignInPrompt {
	t.Helper()
	ctx := t.Context()
	prompt, err := m.Begin(ctx, auth.BeginRequest{URL: server})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	opened, err := m.Open(ctx, prompt.SignIn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := Browser(opened.AuthorizeURL); err != nil {
		t.Fatalf("browser: %v", err)
	}
	if p := WaitSignIn(t, m, prompt.SignIn); p.State != auth.SignInDone {
		t.Fatalf("sign-in ended %+v", p)
	}
	return prompt
}

// WaitSignIn waits for a sign-in to end.
func WaitSignIn(t *testing.T, m *auth.Manager, id string) auth.SignInProgress {
	t.Helper()
	for range 20000 {
		p, err := m.Status(id)
		if err != nil {
			t.Fatal(err)
		}
		if p.State == auth.SignInDone || p.State == auth.SignInFailed {
			return p
		}
		sleep()
	}
	t.Fatal("the sign-in never ended")
	return auth.SignInProgress{}
}
