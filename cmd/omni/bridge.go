package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// bridgeLaunch is one launch's way to the bridge. A nil one is a session without it,
// and every method says so.
type bridgeLaunch struct {
	home   string
	agent  *profile.Profile
	ticket *bridge.Issued
}

// planBridge says whether this launch gets the bridge. The gate decides first, and
// nothing about the command line, the environment or a config file reaches it. Past
// that a person has to have turned it on for the project, in omni's own records, which
// no repository can write.
func planBridge(home string, agent *profile.Profile, plan daemon.WrappedPlan) *bridgeLaunch {
	if bridge.Gate() != nil || !plan.Bridge || agent.AddServer == nil {
		return nil
	}
	return &bridgeLaunch{home: home, agent: agent}
}

// offer makes the session's ticket and tells its writer. Before the agent starts, a
// session that can't have the bridge goes without it and says so, as a bridge is never
// worth an agent. Any failure here leaves no ticket, so nothing is added to the launch.
func (b *bridgeLaunch) offer(host *api.Host) {
	if b == nil {
		return
	}
	paths := daemon.PathsFor(b.home)
	ticket, err := bridge.Issue(paths.Tickets, paths.Bridge, host.Session())
	if err != nil {
		errorf("warning: this session has no bridge: %v", err)
		return
	}
	host.OfferBridge(ticket.Key)
	b.ticket = ticket
}

// args puts the bridge on the front of an agent's arguments. What it adds says where a
// ticket is and nothing in it, because anyone can read a command line.
func (b *bridgeLaunch) args(agentArgs []string) []string {
	if b == nil || b.ticket == nil {
		return agentArgs
	}
	self, err := os.Executable()
	if err != nil {
		errorf("warning: this session has no bridge: %v", err)
		return agentArgs
	}
	added, err := b.agent.AddServer(profile.MCPServer{
		Name: b.ticket.Server, Command: self, Args: []string{"bridge", b.ticket.Path}, Dir: b.ticket.Dir,
	})
	if err != nil {
		errorf("warning: this session has no bridge: %v", err)
		return agentArgs
	}
	return append(added, agentArgs...)
}

func (b *bridgeLaunch) close() {
	if b == nil || b.ticket == nil {
		return
	}
	if err := b.ticket.Close(); err != nil {
		errorf("warning: removing this session's bridge ticket: %v", err)
	}
}

// runBridge is `omni bridge <ticket>`, the relay an agent starts as its MCP server. No
// person runs it, so it isn't in the help.
func runBridge(args []string) int {
	if err := bridge.Gate(); err != nil {
		errorf("%v", err)
		return exitUnavailable
	}
	if len(args) != 1 {
		errorf("usage: omni bridge <ticket>")
		return exitUsage
	}
	ticket, err := bridge.ReadTicket(args[0])
	if err != nil {
		errorf("%v", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := bridge.Relay(ctx, ticket, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitSoftware
	}
	return exitOK
}
