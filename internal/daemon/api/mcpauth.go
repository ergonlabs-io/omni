package api

import (
	"context"
	"slices"
	"time"

	"github.com/ergonlabs-io/omni/internal/mcp/auth"
)

// mcpAuthWait bounds one sign-in call. A client's requests are handled one at a
// time, so a call that waits on a slow server holds up the rest of that client's.
const mcpAuthWait = 60 * time.Second

// MCPAuth is what a person can do with the credentials for MCP servers. No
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

	// The secrets bound to stdio servers. A value only ever goes in, as with a token.
	SetEnv(c auth.Command, server, name, value string) (auth.BoundCommand, error)
	EnvFor(c auth.Command) (auth.BoundCommand, bool)
	ListEnv() ([]auth.BoundCommand, error)
	UnsetEnv(id, name string) error
}

// MCPCommands finds a stdio server the way a session in a folder would launch it,
// which is what a secret for one is bound to.
type MCPCommands interface {
	FindCommand(path, server string) (MCPCommand, error)
}

// MCPCommand is a stdio server as a person binding a secret to it sees it first.
type MCPCommand struct {
	Project     string   `json:"project"`
	ProjectName string   `json:"projectName"`
	Server      string   `json:"server"`
	Command     []string `json:"command"`
	// Names are the secrets already bound to exactly this command.
	Names []string `json:"names"`
}

// MCPCommandRef names a stdio server by a folder of its project and its name there.
type MCPCommandRef struct {
	Path   string `json:"path"`
	Server string `json:"server"`
}

// MCPEnvParams binds a secret to a stdio server, under one name. Command is what the
// person was shown: if the server's command has changed since, nothing is bound.
type MCPEnvParams struct {
	Path    string   `json:"path"`
	Server  string   `json:"server"`
	Command []string `json:"command"`
	Name    string   `json:"name"`
	Value   string   `json:"value"`
}

// MCPUnsetEnvParams forgets a stdio server's secret, or all of them with no name.
type MCPUnsetEnvParams struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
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
	// Commands are the stdio servers with secrets, by name: never a value.
	Commands []auth.BoundCommand `json:"commands"`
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
	if err != nil {
		return MCPListResult{}, signInErr(err)
	}
	commands, err := a.ListEnv()
	return MCPListResult{Bindings: out, Commands: commands}, signInErr(err)
}

// mcpCommand finds a stdio server, and what's bound to it already.
func (c *call) mcpCommand(a MCPAuth, path, server string) (MCPCommand, auth.Command, error) {
	if c.s.cfg.MCPCommands == nil {
		return MCPCommand{}, auth.Command{}, fail(rpcServerError, CodeSignInFailed, "this daemon doesn't keep secrets for stdio MCP servers")
	}
	found, err := c.s.cfg.MCPCommands.FindCommand(path, server)
	if err != nil {
		return MCPCommand{}, auth.Command{}, signInErr(err)
	}
	cmd := auth.Command{Project: found.Project, Argv: found.Command}
	found.Names = []string{}
	if bound, ok := a.EnvFor(cmd); ok {
		found.Names = bound.Names
	}
	return found, cmd, nil
}

func (c *call) mcpAuthFindCommand(p MCPCommandRef) (MCPCommand, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return MCPCommand{}, err
	}
	found, _, err := c.mcpCommand(a, p.Path, p.Server)
	return found, err
}

func (c *call) mcpAuthSetEnv(p MCPEnvParams) (auth.BoundCommand, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return auth.BoundCommand{}, err
	}
	found, cmd, err := c.mcpCommand(a, p.Path, p.Server)
	if err != nil {
		return auth.BoundCommand{}, err
	}
	if !slices.Equal(found.Command, p.Command) {
		return auth.BoundCommand{}, fail(rpcServerError, CodeSignInFailed, "%s", "that server's command isn't the one you were shown any more, so nothing was bound: look at it again")
	}
	out, err := a.SetEnv(cmd, found.Server, p.Name, p.Value)
	return out, signInErr(err)
}

func (c *call) mcpAuthUnsetEnv(p MCPUnsetEnvParams) (Empty, error) {
	a, err := c.mcpAuth()
	if err != nil {
		return Empty{}, err
	}
	return Empty{}, signInErr(a.UnsetEnv(p.ID, p.Name))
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
