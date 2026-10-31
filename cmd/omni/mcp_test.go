//go:build unix

package main

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/auth/authtest"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// mcpDaemon is the protocol on the socket the CLI looks for, with a fake keychain.
// `omni mcp` is tested in process because a daemon started from a built binary
// would have the real keychain.
func mcpDaemon(t *testing.T) *auth.Manager {
	t.Helper()
	// Short, because a socket's path has to fit in a small buffer.
	home, err := os.MkdirTemp("", "om")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("OMNI_HOME", home)
	m := auth.New(auth.Options{Keychain: authtest.NewKeychain()})
	t.Cleanup(m.Close)
	p := daemon.PathsFor(home)
	if err := os.MkdirAll(filepath.Dir(p.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	srv := api.New(api.Config{Sessions: sessionlog.NewStore(filepath.Join(home, "sessions")), MCPAuth: m, Version: "test"})
	ln, err := net.Listen("unix", p.Socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		<-done
	})
	return m
}

// mcpCommand runs `omni mcp ...`, and returns what it printed.
func mcpCommand(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	capture := func(f **os.File) func() string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		was := *f
		*f = w
		out := make(chan string, 1)
		go func() {
			data, _ := io.ReadAll(r)
			out <- string(data)
		}()
		return func() string {
			w.Close()
			*f = was
			return <-out
		}
	}
	stdout, stderr := capture(&os.Stdout), capture(&os.Stderr)
	code := runMCP(&Invocation{Subcommand: "mcp", SubcommandArgs: args})
	return code, stdout(), stderr()
}

func stubPerson(t *testing.T, yes bool, browser func(string) error) *[]string {
	t.Helper()
	asked := &[]string{}
	confirmSignIn = func(q string) bool {
		*asked = append(*asked, q)
		return yes
	}
	openBrowser = browser
	t.Cleanup(func() { confirmSignIn, openBrowser = askOnTerminal, launchBrowser })
	return asked
}

func TestLoginShowsTheHostBeforeOpeningAnything(t *testing.T) {
	world := authtest.NewWorld(t)
	mcpDaemon(t)
	opened := 0
	stubPerson(t, false, func(string) error { opened++; return nil })
	code, _, stderr := mcpCommand(t, "login", world.URL())
	if code == exitOK || opened != 0 || len(world.Authorizes) != 0 {
		t.Fatalf("code %d, opened %d: %s", code, opened, stderr)
	}
	host := strings.TrimPrefix(world.AS.URL, "http://")
	if !strings.Contains(stderr, "your browser will go to  "+host) {
		t.Fatalf("%s", stderr)
	}
}

func TestLoginThenListThenLogout(t *testing.T) {
	world := authtest.NewWorld(t)
	world.Revocation = true
	m := mcpDaemon(t)
	asked := stubPerson(t, true, func(address string) error {
		_, err := authtest.Browser(address)
		return err
	})
	code, _, stderr := mcpCommand(t, "login", world.URL())
	if code != exitOK || len(*asked) != 1 || !strings.Contains(stderr, "Signed in") {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if !m.Ready(world.URL()) {
		t.Fatal("not signed in")
	}
	code, stdout, stderr := mcpCommand(t, "list")
	if code != exitOK || !strings.Contains(stdout, world.URL()) || !strings.Contains(stdout, auth.StateReady) {
		t.Fatalf("code %d: %s %s", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "access-0") {
		t.Fatal("a token was printed")
	}
	code, stdout, _ = mcpCommand(t, "list", "--json")
	if code != exitOK || !strings.Contains(stdout, `"url":"`+world.URL()+`"`) || strings.Contains(stdout, "access-0") {
		t.Fatalf("code %d: %s", code, stdout)
	}
	code, _, stderr = mcpCommand(t, "logout", world.URL())
	if code != exitOK || !strings.Contains(stderr, "revoked") {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if m.Ready(world.URL()) {
		t.Fatal("still signed in")
	}
}

func TestLoginPrintsTheAddressIfTheBrowserWontOpen(t *testing.T) {
	world := authtest.NewWorld(t)
	mcpDaemon(t)
	stubPerson(t, true, func(address string) error {
		_, _ = authtest.Browser(address) // a person pastes it
		return errors.New("no browser here")
	})
	code, _, stderr := mcpCommand(t, "login", world.URL())
	if code != exitOK || !strings.Contains(stderr, "Open this in your browser") {
		t.Fatalf("code %d: %s", code, stderr)
	}
}

func TestLoginFailureSaysWhy(t *testing.T) {
	world := authtest.NewWorld(t)
	world.IssValue = "https://evil.example"
	mcpDaemon(t)
	stubPerson(t, true, func(address string) error {
		_, err := authtest.Browser(address)
		return err
	})
	code, _, stderr := mcpCommand(t, "login", world.URL())
	if code == exitOK || !strings.Contains(stderr, "different authorization server") {
		t.Fatalf("code %d: %s", code, stderr)
	}
}

func TestTokenComesFromInputNotArguments(t *testing.T) {
	world := authtest.NewWorld(t)
	m := mcpDaemon(t)
	readToken = func() (string, error) { return "a-static-token\n", nil }
	t.Cleanup(func() { readToken = tokenFromInput })
	code, _, stderr := mcpCommand(t, "token", world.URL())
	if code != exitOK {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if !m.Ready(world.URL()) {
		t.Fatal("not bound")
	}
	if code, _, _ := mcpCommand(t, "token", world.URL(), "a-static-token"); code != exitUsage {
		t.Fatalf("a token on the command line was accepted: %d", code)
	}
}

func TestProviderKeyIsRefusedByTheCommand(t *testing.T) {
	mcpDaemon(t)
	readToken = func() (string, error) { return "sk-ant-api03-abcdefghijklmnop", nil }
	t.Cleanup(func() { readToken = tokenFromInput })
	code, _, stderr := mcpCommand(t, "token", "https://mcp.example.com/mcp")
	if code == exitOK || !strings.Contains(stderr, "provider") {
		t.Fatalf("code %d: %s", code, stderr)
	}
}

func TestMCPCommandArguments(t *testing.T) {
	if code, stdout, _ := mcpCommand(t, "--help"); code != exitOK || !strings.Contains(stdout, "omni mcp login") {
		t.Fatalf("%d %s", code, stdout)
	}
	for _, args := range [][]string{{}, {"nope"}, {"login"}, {"login", "--nope"}, {"login", "a", "b"}, {"logout"}, {"list", "--nope"}, {"login", "x", "--scope"}} {
		if code, _, _ := mcpCommand(t, args...); code != exitUsage {
			t.Errorf("%v exited %d", args, code)
		}
	}
}
