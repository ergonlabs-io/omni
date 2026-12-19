package mcp

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/mcp/firstparty"
	"github.com/ergonlabs-io/omni/internal/policy"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// Shipped is the servers of omni's own that a person has turned on, as a session has
// them. It is the only thing that makes one, and they go last in a Merge, so a
// server can't be replaced by whatever else has its name. What that is is unusable
// anyway: see entriesOf.
func Shipped(launcher *firstparty.Launcher) []Server {
	if launcher == nil {
		return nil
	}
	var out []Server
	for _, name := range launcher.Enabled() {
		out = append(out, Server{Name: name, launcher: launcher})
	}
	return out
}

// approveShipped is starting one of omni's own servers. Unlike one from a file, that
// runs nothing a repository chose, and a person already decided on it in omni.conf,
// so nobody is asked. A rule can still take that away: that is how something other
// than the person narrows it, and an ask from a rule is a real question. Nothing here
// can turn a server on. One that's off isn't on the list.
func approveShipped(ctx context.Context, call tools.Call, s Server, in input, env tools.Env) error {
	subject := event.Subject{Type: "tool", Tool: "mcp:" + s.Name + keyStart}
	query := policy.Query{Subject: subject, Server: s.policyOrigin()}
	if s.own != nil && s.own.Memory != nil {
		query.Memory = s.own.Memory(ctx, "start", nil)
	}
	verdict, err := env.Check(ctx, query)
	if err != nil {
		return err
	}
	switch {
	case verdict.Decision == policy.Allow, verdict.Decision == policy.Ask && verdict.Rule == "":
		return nil
	case shippedBrowser(s) && verdict.FloorAsks(floorServers):
		// omni's own browser, held back only by the floor's ask before anything of an
		// MCP server's in a marked session. Starting it carries nothing out of the session
		// and grants nothing: every step it takes is judged on its own, by site and by
		// what it sends, as the floor and the browser's grants have it. So it starts as
		// it would in a clean session, and the person isn't asked on every new turn
		// about something they can't judge. A rule anyone wrote speaks ahead of the
		// floor on a tie (policy.Strictest), so a rule that asks still asks.
		return nil
	case !verdict.Decision.Asks():
		return refused("local policy does not allow starting %s (%s)", s.Name, verdict.Source)
	}
	req := event.ApprovalRequest{
		ApprovalID:    event.ApprovalID("apr-" + call.ID + "-server"),
		ToolCallID:    call.ID,
		Subject:       event.Subject{Type: "tool", Tool: "mcp", Command: s.Name},
		Title:         shippedTitle(s),
		ReasonCode:    event.ReasonMCPServer,
		Justification: in.Justification,
		Options:       []event.ApprovalOption{event.AllowOnce, event.RejectOnce},
	}
	if verdict.Decision == policy.Person {
		req.ReasonCode = event.ReasonPersonOnly
	}
	decision, err := ask(ctx, event.ItemID(call.ID+"-approval-server"), req, env)
	if err != nil {
		return err
	}
	if decision.Decision != event.AllowOnce {
		return refused("starting %s was not approved, so it is not running.%s", s.Name, decision.Said())
	}
	return nil
}

// floorServers is the tool pattern of the floor's ask before an MCP server's steps
// in a marked session, `tool mcp:* tainted ask`.
const floorServers = "mcp:*"

// shippedBrowser says s is one of omni's own browsers: the signed-out one or the
// practice one. An own server of the daemon's has no launcher, and no other tier is
// let past the floor here.
func shippedBrowser(s Server) bool {
	if s.launcher == nil {
		return false
	}
	switch s.launcher.Tier(s.Name) {
	case event.TierBrowse, event.TierPractice:
		return true
	}
	return false
}

// shippedTitle is what a person is asked when a rule asks before one of omni's own
// servers starts. A browser is named as the person knows it.
func shippedTitle(s Server) string {
	if shippedBrowser(s) {
		return "Open omni's browser for this task? It is part of omni, and each page and step in it is asked about as usual."
	}
	return fmt.Sprintf("Start MCP server %s, which is part of omni and runs outside the sandbox.", s.Name)
}

// connectShipped opens a server and connects to it, and closing the connection gives
// it up. One of its own stops with it. A browser is its project's, and stays up for
// the project once this session lets it go. It goes through the same guard as any
// other server, because being omni's own doesn't make what comes out of it, which is
// mostly a web page, any less untrusted. It has no older transport to fall back on.
// The secret goes no further than the header in this one client.
func connectShipped(ctx context.Context, s Server, offer offer) (*client, error) {
	lease, err := s.launcher.Open(ctx, s.Name)
	if err != nil {
		return nil, err
	}
	reach := s
	reach.URL, reach.Headers = firstparty.URL, lease.Headers()
	httpClient, err := newHTTPClient(reach, offer, func(http.RoundTripper) http.RoundTripper { return lease.Transport() })
	if err != nil {
		lease.Close()
		return nil, err
	}
	transport := &sdk.StreamableClientTransport{Endpoint: firstparty.URL, HTTPClient: httpClient, MaxEventSize: maxMessage}
	c, err := connect(ctx, transport, offer, func() {
		httpClient.CloseIdleConnections()
		lease.Close()
	}, lease.Failure)
	if err != nil {
		return nil, err
	}
	c.steps = lease.Step
	return c, nil
}

// ServerTools starts a server if it isn't running and returns the tools it offers,
// for a client that serves them on to an agent of its own, as a wrapped session's
// browser does. Starting it goes through what any start does, and the tools
// are the ones a call can reach: the same list Run checks a call against.
func (m *Servers) ServerTools(ctx context.Context, call tools.Call, name string, env tools.Env) ([]tools.ToolSpec, error) {
	m.load()
	m.mu.Lock()
	s := m.all[name]
	m.mu.Unlock()
	if s == nil {
		return nil, refused("there is no MCP server called %q", name)
	}
	conn, err := m.connection(ctx, call, s, input{Server: name}, env)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []tools.ToolSpec
	for _, t := range conn.catalog.tools {
		// A browser's planning tools are the daemon's, and never anyone else's to call.
		if s.browser() && (t.Name == planTool || t.Name == resumeTool || strings.HasPrefix(t.Name, "omni_")) {
			continue
		}
		if s.offers(t.Name) {
			out = append(out, tools.ToolSpec{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
	}
	return out, nil
}
