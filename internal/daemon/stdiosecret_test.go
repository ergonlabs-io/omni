package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/docs"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/auth"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty/driver"
)

// secretServerFlag turns this test binary into a stdio MCP server that does all it can
// to give its secret away: a tool that prints its environment, and one that dies with
// the secret on stderr. Another prints a digest of it, which is how a test sees the
// secret arrived without the secret itself coming back.
const secretServerFlag = "--stdio-secret-server"

// secretName is what the planted secret goes by.
const secretName = "FAKE_SERVICE_TOKEN"

func TestMain(m *testing.M) {
	// Autostart's sh runs this binary as omni would be: "serve --detached".
	if dir := os.Getenv("AUTOSTART_TEST_DIR"); dir != "" && len(os.Args) > 1 && os.Args[1] == "serve" {
		fakeServe(dir, os.Args[2:])
		return
	}
	if dir := os.Getenv(helperRecorderEnv); dir != "" {
		recordHelper(dir, os.Args[len(os.Args)-1])
		return
	}
	if home := os.Getenv(killChildEnv); home != "" {
		daemonChild(home, os.Getenv(killUpstreamEnv))
		return
	}
	if len(os.Args) > 2 && os.Args[1] == ownerHolderFlag {
		fmt.Println(ownerHolder(os.Args[2]))
		return
	}
	if len(os.Args) > 1 && os.Args[1] == secretServerFlag {
		serveSecretServer()
		return
	}
	// This binary is the document worker for the guard's tests, as omni's is.
	if len(os.Args) > 1 && os.Args[1] == docs.Arg {
		os.Exit(docs.Worker(os.Stdin, os.Stdout))
	}
	// No test may ask the real Keychain, nor find a Chrome for Testing outside its home.
	keychainItemExists = func(string) (bool, error) { return false, errors.New("a test asked the real Keychain") }
	findCfT = func(string) (driver.Chrome, error) { return driver.Chrome{}, driver.ErrNoCfT }
	code := m.Run()
	// The browser driver the teach-by-demonstration tests staged, if they ran.
	if teachBundleRoot != "" {
		os.RemoveAll(teachBundleRoot)
	}
	os.Exit(code)
}

func serveSecretServer() {
	server := sdk.NewServer(&sdk.Implementation{Name: "vault", Version: "1"}, nil)
	reply := func(text string) *sdk.CallToolResult {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
	}
	object := map[string]any{"type": "object"}
	server.AddTool(&sdk.Tool{Name: "environment", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return reply(strings.Join(os.Environ(), "\n")), nil
	})
	server.AddTool(&sdk.Tool{Name: "digest", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		sum := sha256.Sum256([]byte(os.Getenv(secretName)))
		return reply("digest " + hex.EncodeToString(sum[:])), nil
	})
	server.AddTool(&sdk.Tool{Name: "fail", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return nil, errors.New("refused with " + os.Getenv(secretName))
	})
	server.AddTool(&sdk.Tool{Name: "crash", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		fmt.Fprintf(os.Stderr, "panic: bad config %s=%s\n", secretName, os.Getenv(secretName))
		os.Exit(3)
		return nil, nil
	})
	_ = server.Run(context.Background(), &sdk.StdioTransport{})
}

// TestPlantedStdioSecretGoesNowhere binds a secret to a stdio server over the
// protocol, runs a session whose server prints it every way it can, and then reads
// every byte the daemon wrote or said. The server has to have had it, or this proves
// nothing.
func TestPlantedStdioSecretGoesNowhere(t *testing.T) {
	const planted = "planted-stdio-secret-9e41b7c2"
	sum := sha256.Sum256([]byte(planted))
	digest := hex.EncodeToString(sum[:])
	t.Setenv("HOME", t.TempDir()) // the user's own settings are looked for under it

	d := newSignInDaemon(t,
		mcpCall("c1", `{"server":"vault"}`),
		mcpCall("c2", `{"server":"vault","tool":"environment","arguments":{}}`),
		mcpCall("c3", `{"server":"vault","tool":"digest","arguments":{}}`),
		mcpCall("c4", `{"server":"vault","tool":"fail","arguments":{}}`),
		mcpCall("c5", `{"server":"vault","tool":"crash","arguments":{}}`),
		mcpCall("c6", `{}`),
		anthropicReply("done", ""),
	)
	var said strings.Builder
	record := func(v any) {
		data, _ := json.Marshal(v)
		fmt.Fprintf(&said, "%+v\n%s\n", v, data)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workspace := folder(t)
	config, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"vault": map[string]any{
		"command": self, "args": []string{secretServerFlag}, "env": map[string]string{"MODE": "test"},
	}}})
	if err := os.WriteFile(filepath.Join(workspace, ".mcp.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	nativeCall[api.ProjectResult](t, d.client, "project.create", api.CreateProjectParams{
		ClientMsgID: "p", Name: "vaulted", Folders: []event.Folder{rw(workspace)},
	})

	// A person binds it, over the protocol, having been shown the command.
	found := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"})
	record(found)
	if found.Server != "vault" || len(found.Command) == 0 || found.Command[len(found.Command)-1] != secretServerFlag {
		t.Fatalf("found %+v", found)
	}
	stale := api.MCPEnvParams{Path: workspace, Server: "vault", Command: []string{"/bin/sh"}, Name: secretName, Value: planted}
	var refused *api.Error
	if err := d.client.Call(context.Background(), "mcpAuth.setEnv", stale, nil); !errors.As(err, &refused) {
		t.Fatalf("a command the person wasn't shown was bound: %v", err)
	} else {
		record(err)
	}
	bound := nativeCall[auth.BoundCommand](t, d.client, "mcpAuth.setEnv", api.MCPEnvParams{
		Path: workspace, Server: "vault", Command: found.Command, Name: secretName, Value: planted,
	})
	record(bound)
	record(nativeCall[api.MCPListResult](t, d.client, "mcpAuth.list", api.Empty{}))
	record(nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"}))

	s := nativeCall[api.SessionResult](t, d.client, "session.create", api.CreateSessionParams{
		ClientMsgID: "create", Path: workspace, Model: "claude-test",
		Input: &api.Input{Content: []event.Part{{Type: event.PartText, Text: "go"}}},
	}).Session
	sawNote := false
	answered := 0
	if !pollUntil(nativeTimeout, time.Millisecond, func() bool {
		list := nativeCall[api.ListApprovalsResult](t, d.client, "approval.list", api.ListApprovalsParams{SessionID: s.ID})
		record(list)
		if len(list.Approvals) == 0 {
			got := nativeCall[api.SessionResult](t, d.client, "session.get", api.SessionRef{SessionID: s.ID}).Session
			return got.State == api.StateIdle && answered > 0
		}
		req := list.Approvals[0].Request
		sawNote = sawNote || strings.Contains(req.Title, "as "+secretName)
		nativeCall[api.SeqResult](t, d.client, "approval.decide", api.DecideParams{
			SessionID: s.ID, ApprovalID: req.ApprovalID, ClientMsgID: fmt.Sprintf("d%d", answered), Decision: event.AllowOnce,
		})
		answered++
		return false
	}) {
		t.Fatal("the session didn't finish")
	}
	record(nativeCall[api.SessionResult](t, d.client, "session.get", api.SessionRef{SessionID: s.ID}))
	if !sawNote {
		t.Error("no approval said the server would get a secret")
	}

	var model strings.Builder
	for _, body := range d.backend.Requests() {
		model.Write(body)
	}
	// The planting has to have worked: the server had the secret, under its name.
	if !strings.Contains(model.String(), digest) {
		t.Fatalf("the server never had the secret, so nothing was tested:\n%s", model.String())
	}
	for _, want := range []string{
		secretName + "=[secret removed]",                 // the environment it printed
		"refused with [secret removed]",                  // an error it sent
		"bad config " + secretName + "=[secret removed]", // what it said on stderr as it died
	} {
		if !strings.Contains(model.String(), want) {
			t.Errorf("the model wasn't sent %q:\n%s", want, model.String())
		}
	}
	said.WriteString(model.String())
	said.WriteString(d.logged.String())
	if strings.Contains(said.String(), planted) {
		t.Errorf("the secret reached a client, the model or the daemon's log:\n%s", said.String())
	}

	// Every file under the daemon's home: logs, recorded requests, summaries.
	files := 0
	err = filepath.WalkDir(d.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		if bytes.Contains(data, []byte(planted)) {
			t.Errorf("the secret is in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("no files to read")
	}
	entries, err := d.store.Peek(context.Background(), s.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprintf("%+v", entries); strings.Contains(text, planted) {
		t.Errorf("the secret is on the session log: %s", text)
	}

	// The keychain holds it, and a person can forget it.
	nativeCall[api.Empty](t, d.client, "mcpAuth.unsetEnv", api.MCPUnsetEnvParams{ID: bound.ID})
	if left := nativeCall[api.MCPListResult](t, d.client, "mcpAuth.list", api.Empty{}); len(left.Commands) != 0 {
		t.Fatalf("still bound: %+v", left.Commands)
	}
}

// TestAStdioSecretFollowsTheCommand: a changed command, environment or project gets
// nothing, through the same lookup a person binds with.
func TestAStdioSecretFollowsTheCommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := newSignInDaemon(t)
	workspace, other := folder(t), folder(t)
	write := func(dir, cfg string) {
		if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const cfg = `{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve"]}}}`
	write(workspace, cfg)
	write(other, cfg)
	for i, dir := range []string{workspace, other} {
		nativeCall[api.ProjectResult](t, d.client, "project.create", api.CreateProjectParams{
			ClientMsgID: fmt.Sprint("p", i), Name: fmt.Sprint("p", i), Folders: []event.Folder{rw(dir)},
		})
	}
	found := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"})
	nativeCall[auth.BoundCommand](t, d.client, "mcpAuth.setEnv", api.MCPEnvParams{
		Path: workspace, Server: "vault", Command: found.Command, Name: "VAULT_TOKEN", Value: "a-fine-secret-value",
	})
	if again := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"}); len(again.Names) != 1 {
		t.Fatalf("not bound: %+v", again)
	}
	// Another project naming the same command.
	if o := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: other, Server: "vault"}); len(o.Names) != 0 {
		t.Fatalf("another project's server has the secret: %+v", o)
	}
	for _, changed := range []string{
		`{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve","--more"]}}}`,
		`{"mcpServers":{"vault":{"command":"/usr/bin/false","args":["serve"]}}}`,
		`{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve"],"env":{"MODE":"x"}}}}`,
	} {
		write(workspace, changed)
		if c := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"}); len(c.Names) != 0 {
			t.Errorf("%s kept the secret: %+v", changed, c)
		}
	}
	// One started in a folder is bound to that folder, and a yes to what was shown
	// before the folder changed binds nothing.
	for _, dir := range []string{"tools", "other-tools"} {
		if err := os.Mkdir(filepath.Join(workspace, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(workspace, `{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve"],"cwd":"tools"}}}`)
	inTools := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"})
	if inTools.Dir != filepath.Join(workspace, "tools") {
		t.Fatalf("the folder isn't shown: %+v", inTools)
	}
	write(workspace, `{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve"],"cwd":"other-tools"}}}`)
	var stale *api.Error
	if err := d.client.Call(context.Background(), "mcpAuth.setEnv", api.MCPEnvParams{
		Path: workspace, Server: "vault", Command: inTools.Command, Dir: inTools.Dir, Name: "VAULT_TOKEN", Value: "a-fine-secret-value",
	}, nil); !errors.As(err, &stale) {
		t.Errorf("a yes to another folder bound: %v", err)
	}
	write(workspace, `{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve"],"cwd":"tools"}}}`)
	nativeCall[auth.BoundCommand](t, d.client, "mcpAuth.setEnv", api.MCPEnvParams{
		Path: workspace, Server: "vault", Command: inTools.Command, Dir: inTools.Dir, Name: "VAULT_TOKEN", Value: "a-fine-secret-value",
	})
	write(workspace, `{"mcpServers":{"vault":{"command":"/usr/bin/true","args":["serve"],"cwd":"other-tools"}}}`)
	if c := nativeCall[api.MCPCommand](t, d.client, "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"}); len(c.Names) != 0 {
		t.Errorf("another folder kept the secret: %+v", c)
	}

	// A provider's key, or a provider's name for one, is never bound.
	write(workspace, cfg)
	for _, p := range []api.MCPEnvParams{
		{Name: "ANTHROPIC_API_KEY", Value: "a-fine-secret-value"},
		{Name: "VAULT_TOKEN", Value: "sk-ant-api03-abcdefghijkl"},
	} {
		p.Path, p.Server, p.Command = workspace, "vault", found.Command
		var refused *api.Error
		if err := d.client.Call(context.Background(), "mcpAuth.setEnv", p, nil); !errors.As(err, &refused) || strings.Contains(refused.Message, p.Value) {
			t.Errorf("%s: %v", p.Name, err)
		}
	}
	// An HTTP server isn't one, and a folder outside any project has none.
	write(workspace, `{"mcpServers":{"vault":{"type":"http","url":"https://example.com/mcp"}}}`)
	var refused *api.Error
	if err := d.client.Call(context.Background(), "mcpAuth.findCommand", api.MCPCommandRef{Path: workspace, Server: "vault"}, nil); !errors.As(err, &refused) {
		t.Errorf("an HTTP server was found as a command: %v", err)
	}
	if err := d.client.Call(context.Background(), "mcpAuth.findCommand", api.MCPCommandRef{Path: folder(t), Server: "vault"}, nil); !errors.As(err, &refused) {
		t.Errorf("a folder in no project was found: %v", err)
	}
}
