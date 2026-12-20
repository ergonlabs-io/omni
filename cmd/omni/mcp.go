package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
)

const mcpHelp = `omni mcp — credentials for MCP servers

USAGE
    omni mcp login <url> [--client-id <id>] [--scope <scope>]... [--no-browser]
    omni mcp token <url>
    omni mcp secret <server> <NAME> [--project <dir>] [--yes]
    omni mcp list [--json]
    omni mcp logout <url>
    omni mcp unset <id> [NAME]

  login   sign in to an HTTP server through your browser. You're shown which
          host it goes to before anything opens.
  token   give a token for an HTTP server without OAuth. It's read from stdin,
          or from a prompt that doesn't echo, and never from the command line.
  secret  give a stdio server a secret as the variable NAME, read the same way.
          You're shown the command it's bound to first.
  list    show what's bound. No command shows a token or a secret.
  logout  forget an HTTP server's credential, and revoke it where that's offered.
  unset   forget a stdio server's secret, by the ID list shows, or all of its
          secrets with no NAME.

Everything is kept in the system keychain. An HTTP server's credential is bound to
that exact URL, used only for it, and a session never sees it. A stdio server's
secret is bound to one project and that server's exact command: change either and
it isn't given. It is given to the server inside the sandbox, on its stdin, and
taken out of what the server says, but the server has it, so give one only to a
server you trust, installed where a session can't change it. Provider keys and
provider sign-ins can't be bound.
`

// signInPoll is how often login asks how a sign-in is going.
const signInPoll = 250 * time.Millisecond

// These stand in for a person and a browser in tests.
var (
	confirmSignIn = askOnTerminal
	openBrowser   = launchBrowser
	readToken     = tokenFromInput
)

func runMCP(inv *Invocation) int {
	args := inv.SubcommandArgs
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, mcpHelp)
		return exitUsage
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprint(os.Stdout, mcpHelp)
		return exitOK
	case "login":
		return runMCPLogin(args[1:])
	case "token":
		return runMCPToken(args[1:])
	case "list":
		return runMCPList(args[1:])
	case "logout":
		return runMCPLogout(args[1:])
	case "secret":
		return runMCPSecret(args[1:])
	case "unset":
		return runMCPUnset(args[1:])
	}
	return usageErr(mcpHelp, "unknown mcp command %q", args[0])
}

func mcpUsage(format string, a ...any) int {
	return usageErr(mcpHelp, format, a...)
}

func runMCPLogin(args []string) int {
	var p api.MCPBeginParams
	browser := true
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--no-browser":
			browser = false
		case arg == "--client-id" || arg == "--scope":
			if i+1 == len(args) {
				return mcpUsage("%s needs a value", arg)
			}
			i++
			if arg == "--scope" {
				p.Scopes = append(p.Scopes, strings.Fields(args[i])...)
			} else {
				p.ClientID = args[i]
			}
		case strings.HasPrefix(arg, "-"):
			return mcpUsage("unknown login argument %q", arg)
		case p.URL == "":
			p.URL = arg
		default:
			return mcpUsage("login takes one URL")
		}
	}
	if p.URL == "" {
		return mcpUsage("login needs a server's URL")
	}

	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if err := signIn(ctx, d, p, browser); err != nil {
		return report(err)
	}
	return exitOK
}

// signIn is the whole of a sign-in, from the client's side. What a person agrees to
// comes back from the daemon with nothing opened, and what opens is checked against
// it, so a client that's asked to show one host can't end up sending someone to
// another.
func signIn(ctx context.Context, d *daemonConn, p api.MCPBeginParams, browser bool) error {
	var prompt auth.SignInPrompt
	if err := d.call(ctx, "mcpAuth.begin", p, &prompt); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Sign in to %s\n", cell(prompt.Server))
	fmt.Fprintf(os.Stderr, "  your browser will go to  %s\n", cell(prompt.AuthorizationHost))
	fmt.Fprintf(os.Stderr, "  authorization server     %s\n", cell(prompt.Issuer))
	if len(prompt.Scopes) > 0 {
		fmt.Fprintf(os.Stderr, "  access asked for         %s\n", cell(strings.Join(prompt.Scopes, " ")))
	}
	fmt.Fprintf(os.Stderr, "Sessions that connect to exactly this URL will then act as you there.\n")
	if !confirmSignIn("Continue? [y/N] ") {
		_ = d.call(ctx, "mcpAuth.cancel", api.MCPSignInRef{SignIn: prompt.SignIn}, nil)
		return &failure{code: exitUsage, msg: "not signed in: that needs a yes from a person at a terminal"}
	}

	var opened auth.SignInOpened
	if err := d.call(ctx, "mcpAuth.open", api.MCPSignInRef{SignIn: prompt.SignIn}, &opened); err != nil {
		return err
	}
	u, err := url.Parse(opened.AuthorizeURL)
	if err != nil || u.Host != prompt.AuthorizationHost || (u.Scheme != "https" && u.Scheme != "http") {
		_ = d.call(ctx, "mcpAuth.cancel", api.MCPSignInRef{SignIn: prompt.SignIn}, nil)
		return &failure{code: exitSoftware, msg: "the sign-in address isn't the host you agreed to, so it wasn't opened"}
	}
	if !browser || openBrowser(opened.AuthorizeURL) != nil {
		fmt.Fprintf(os.Stderr, "Open this in your browser:\n  %s\n", opened.AuthorizeURL)
	}
	fmt.Fprintln(os.Stderr, "Waiting for the sign-in to finish...")

	tick := time.NewTicker(signInPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			// The daemon's listener mustn't outlive the person waiting on it.
			stop, cancel := context.WithTimeout(context.Background(), connectWait)
			defer cancel()
			_ = d.call(stop, "mcpAuth.cancel", api.MCPSignInRef{SignIn: prompt.SignIn}, nil)
			return ctx.Err()
		case <-tick.C:
		}
		var progress auth.SignInProgress
		if err := d.call(ctx, "mcpAuth.status", api.MCPSignInRef{SignIn: prompt.SignIn}, &progress); err != nil {
			return err
		}
		switch progress.State {
		case auth.SignInDone:
			fmt.Fprintf(os.Stderr, "Signed in to %s\n", cell(prompt.Server))
			return nil
		case auth.SignInFailed:
			return &failure{code: exitUnavailable, msg: "not signed in: " + progress.Problem}
		}
	}
}

func askOnTerminal(question string) bool {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false
	}
	fmt.Fprint(os.Stderr, question)
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return false
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// launchBrowser hands an address to the system. It only gets one that signIn has
// checked, and it goes as one argument, with no shell involved.
func launchBrowser(address string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	cmd := exec.Command(name, address)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func tokenFromInput() (string, error) {
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		fmt.Fprint(os.Stderr, "Token: ")
		data, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(data), err
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	return string(data), err
}

func runMCPToken(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return mcpUsage("token takes a server's URL, and reads the token from stdin")
	}
	token, err := readToken()
	if err != nil {
		errorf("the token can't be read: %v", err)
		return exitUnavailable
	}
	if strings.TrimSpace(token) == "" {
		errorf("no token was given")
		return exitUsage
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if err := d.call(ctx, "mcpAuth.setToken", api.MCPTokenParams{URL: args[0], Token: token}, nil); err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stderr, "Token bound to %s\n", cell(args[0]))
	return exitOK
}

func runMCPList(args []string) int {
	asJSON := false
	for _, arg := range args {
		if arg != "--json" {
			return mcpUsage("unknown list argument %q", arg)
		}
		asJSON = true
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	var out api.MCPListResult
	if err := d.call(ctx, "mcpAuth.list", api.Empty{}, &out); err != nil {
		return report(err)
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		for _, b := range out.Bindings {
			if err := enc.Encode(b); err != nil {
				return report(err)
			}
		}
		for _, c := range out.Commands {
			if err := enc.Encode(c); err != nil {
				return report(err)
			}
		}
		return exitOK
	}
	if len(out.Bindings) == 0 && len(out.Commands) == 0 {
		fmt.Fprintln(os.Stderr, "nothing is bound yet: omni mcp login <url>, or omni mcp secret <server> <NAME>")
		return exitOK
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	if len(out.Bindings) > 0 {
		fmt.Fprintln(w, "URL\tKIND\tSTATE\tHOST\tEXPIRES")
		for _, b := range out.Bindings {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", cell(b.URL), cell(b.Kind), cell(b.State), cell(b.AuthorizationHost), cell(b.Expires))
		}
	}
	if len(out.Commands) > 0 {
		if len(out.Bindings) > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w, "ID\tPROJECT\tSERVER\tNAMES\tCOMMAND")
		for _, c := range out.Commands {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", cell(c.ID), cell(c.Project), cell(c.Server), cell(strings.Join(c.Names, ",")), cell(strings.Join(c.Command, " ")))
		}
	}
	w.Flush()
	return exitOK
}

func runMCPLogout(args []string) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return mcpUsage("logout takes a server's URL")
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	var out auth.SignOutResult
	if err := d.call(ctx, "mcpAuth.signOut", api.MCPServerRef{URL: args[0]}, &out); err != nil {
		var refused *api.Error
		if errors.As(err, &refused) {
			return report(&failure{code: exitUsage, msg: refused.Message})
		}
		return report(err)
	}
	switch {
	case out.Offered && !out.Revoked:
		fmt.Fprintln(os.Stderr, "Forgotten here, but the authorization server didn't confirm the revocation")
	case out.Revoked:
		fmt.Fprintln(os.Stderr, "Forgotten here, and revoked at the authorization server")
	default:
		fmt.Fprintln(os.Stderr, "Forgotten here. The server offers no revocation, so any token stays valid until it expires")
	}
	return exitOK
}

func runMCPSecret(args []string) int {
	var server, name, dir string
	yes := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--yes":
			yes = true
		case arg == "--project":
			if i+1 == len(args) {
				return mcpUsage("--project needs a folder")
			}
			i++
			dir = args[i]
		case strings.HasPrefix(arg, "-"):
			return mcpUsage("unknown secret argument %q", arg)
		case server == "":
			server = arg
		case name == "":
			name = arg
		default:
			return mcpUsage("secret takes a server's name and a variable's name, and reads the secret from stdin")
		}
	}
	if server == "" || name == "" {
		return mcpUsage("secret takes a server's name and a variable's name, and reads the secret from stdin")
	}
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return report(err)
		}
		dir = wd
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return report(err)
	}

	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	var found api.MCPCommand
	if err := d.call(ctx, "mcpAuth.findCommand", api.MCPCommandRef{Path: dir, Server: server}, &found); err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stderr, "Give MCP server %s a secret as %s\n", cell(found.Server), cell(name))
	fmt.Fprintf(os.Stderr, "  project  %s\n", cell(found.ProjectName))
	fmt.Fprintf(os.Stderr, "  command  %s\n", cell(strings.Join(found.Command, " ")))
	if found.Dir != "" {
		fmt.Fprintf(os.Stderr, "  in       %s\n", cell(found.Dir))
	}
	if len(found.Names) > 0 {
		fmt.Fprintf(os.Stderr, "  bound    %s\n", cell(strings.Join(found.Names, ", ")))
	}
	fmt.Fprintln(os.Stderr, "Sessions in this project that start exactly this command will give it the secret,")
	fmt.Fprintln(os.Stderr, "inside the sandbox. The server can do anything with it that the secret allows.")
	if !yes && !confirmSignIn("Continue? [y/N] ") {
		return report(&failure{code: exitUsage, msg: "nothing bound: that needs a yes from a person at a terminal, or --yes"})
	}
	value, err := readToken()
	if err != nil {
		errorf("the secret can't be read: %v", err)
		return exitUnavailable
	}
	if strings.TrimSpace(value) == "" {
		errorf("no secret was given")
		return exitUsage
	}
	var bound auth.BoundCommand
	params := api.MCPEnvParams{Path: dir, Server: server, Command: found.Command, Dir: found.Dir, Name: name, Value: value}
	if err := d.call(ctx, "mcpAuth.setEnv", params, &bound); err != nil {
		return report(err)
	}
	fmt.Fprintf(os.Stderr, "Secret bound to %s as %s (id %s)\n", cell(found.Server), cell(name), cell(bound.ID))
	return exitOK
}

func runMCPUnset(args []string) int {
	if len(args) < 1 || len(args) > 2 || strings.HasPrefix(args[0], "-") {
		return mcpUsage("unset takes the ID omni mcp list shows, and optionally a variable's name")
	}
	p := api.MCPUnsetEnvParams{ID: args[0]}
	if len(args) == 2 {
		p.Name = args[1]
	}
	ctx, stop := signalContext()
	defer stop()
	d, err := connect(ctx)
	if err != nil {
		return report(err)
	}
	defer d.close()
	if err := d.call(ctx, "mcpAuth.unsetEnv", p, nil); err != nil {
		var refused *api.Error
		if errors.As(err, &refused) {
			return report(&failure{code: exitUsage, msg: refused.Message})
		}
		return report(err)
	}
	fmt.Fprintln(os.Stderr, "Forgotten")
	return exitOK
}
