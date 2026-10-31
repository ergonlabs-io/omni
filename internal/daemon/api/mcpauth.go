package api

import (
	"context"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/auth"
)

// mcpAuthWait bounds one sign-in call. A client's requests are handled one at a
// time, so a call that waits on a slow server holds up the rest of that client's.
const mcpAuthWait = 60 * time.Second

// MCPAuth is what a person can do with the credentials for HTTP MCP servers. No
// answer holds one: what comes back has fields for a server's URL and the state of
// its sign-in, and a token only ever travels the other way.
type MCPAuth interface {
	Begin(ctx context.Context, r auth.BeginRequest) (auth.SignInPrompt, error)
	Open(ctx context.Context, id string) (auth.SignInOpened, error)
	Status(id string) (auth.SignInProgress, error)
	Cancel(id string) error
	SetToken(url, token string) error
	List() ([]auth.BoundServer, error)
	SignOut(ctx context.Context, url string) (auth.SignOutResult, error)
}

// MCPBeginParams starts a sign-in. Nothing opens until mcpAuth.open.
type MCPBeginParams struct {
	URL      string   `json:"url"`
	ClientID string   `json:"clientId,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
}

// MCPSignInRef names a sign-in in progress.
type MCPSignInRef struct {
	SignIn string `json:"signIn"`
}

// MCPTokenParams binds a token to one server URL.
type MCPTokenParams struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// MCPServerRef names a server by its URL.
type MCPServerRef struct {
	URL string `json:"url"`
}

// MCPListResult is every binding on this machine.
type MCPListResult struct {
	Bindings []auth.BoundServer `json:"bindings"`
}

// mcpAuth returns the daemon's sign-ins, or the error for having none.
func (c *call) mcpAuth() (MCPAuth, error) {
	if c.s.cfg.MCPAuth == nil {
		return nil, fail(rpcServerError, CodeSignInFailed, "this daemon doesn't keep MCP sign-ins")
	}
	return c.s.cfg.MCPAuth, nil
}

// signInErr wraps an error from sign-in. All of these are written to be shown.
func signInErr(err error) error {
	if err == nil {
		return nil
	}
	return fail(rpcServerError, CodeSignInFailed, "%s", err.Error())
}

func (c *call) mcpAuthBegin(p MCPBeginParams) (auth.SignInPrompt, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return auth.SignInPrompt{}, err
	}
	ctx, stop := context.WithTimeout(c.ctx, mcpAuthWait)
	defer stop()
	out, err := a.Begin(ctx, auth.BeginRequest{URL: p.URL, ClientID: p.ClientID, Scopes: p.Scopes})
	return out, signInErr(err)
}

func (c *call) mcpAuthOpen(p MCPSignInRef) (auth.SignInOpened, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return auth.SignInOpened{}, err
	}
	ctx, stop := context.WithTimeout(c.ctx, mcpAuthWait)
	defer stop()
	out, err := a.Open(ctx, p.SignIn)
	return out, signInErr(err)
}

func (c *call) mcpAuthStatus(p MCPSignInRef) (auth.SignInProgress, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return auth.SignInProgress{}, err
	}
	out, err := a.Status(p.SignIn)
	return out, signInErr(err)
}

func (c *call) mcpAuthCancel(p MCPSignInRef) (Empty, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return Empty{}, err
	}
	return Empty{}, signInErr(a.Cancel(p.SignIn))
}

func (c *call) mcpAuthSetToken(p MCPTokenParams) (Empty, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return Empty{}, err
	}
	return Empty{}, signInErr(a.SetToken(p.URL, p.Token))
}

func (c *call) mcpAuthList(Empty) (MCPListResult, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return MCPListResult{}, err
	}
	out, err := a.List()
	return MCPListResult{Bindings: out}, signInErr(err)
}

func (c *call) mcpAuthSignOut(p MCPServerRef) (auth.SignOutResult, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return auth.SignOutResult{}, err
	}
	ctx, stop := context.WithTimeout(c.ctx, mcpAuthWait)
	defer stop()
	out, err := a.SignOut(ctx, p.URL)
	return out, signInErr(err)
}
