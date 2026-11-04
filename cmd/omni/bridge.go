package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/ergonlabs-io/omni/internal/bridge"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/gate"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// bridgeLaunch is one launch's way to the bridge. A nil one is a session without it,
// and every method says so.
type bridgeLaunch struct {
	home   string
	agent  *profile.Profile
	ticket *bridge.Issued
	// safe are the flags that hold off interactive shells and web search for the whole
	// session (D25).
	safe []string
	// failed is why the ticket couldn't be made, which refuses the launch.
	failed error
}

// bridgeSource is who turned the bridge on for a launch.
const (
	bridgeFromSession = "session"
	bridgeFromProject = "project"
)

// bridgeAsked is who turned the bridge on, or "" if nobody did. Only a person's
// own words count: the --bridge flag for one session, or the project's record in
// omni's own files, which no repository can write. The environment and config files
// have no say.
func bridgeAsked(inv *Invocation, plan daemon.WrappedPlan) string {
	switch {
	case inv.Has("--bridge"):
		return bridgeFromSession
	case plan.Bridge:
		return bridgeFromProject
	}
	return ""
}

// planBridge says whether this launch gets the bridge, or refuses it. The gate decides
// first. Past that a person has to have turned it on, and everything that follows is
// checked before the agent, the ticket or the session's writer has been told: a launch
// that can't have the bridge safely is refused with its reason, never started without
// it (D32). It records the opt-in on the session's log.
func planBridge(home string, agent *profile.Profile, plan *daemon.WrappedPlan, inv *Invocation, userEnv map[string]string) (*bridgeLaunch, error) {
	source := bridgeAsked(inv, *plan)
	if source == "" {
		return nil, nil
	}
	if err := bridge.Gate(); err != nil {
		return nil, err
	}
	if agent.AddServer == nil || agent.Gate == nil || agent.Safe == nil {
		return nil, fmt.Errorf("%s can't be launched safely with the bridge", agent.Name)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("the bridge can't be used: omni can't tell where %s starts: %w", agent.Name, err)
	}
	safe, err := agent.Safe(profile.SafeSpec{Args: inv.AgentArgs, Env: userEnv, Dir: cwd})
	if err != nil {
		return nil, err
	}
	plan.Info("bridge_on", fmt.Sprintf("the bridge is on for this session, turned on for the %s. Interactive shells and web search are off for the whole session, and %s won't start with permission checks skipped or full access", source, agent.Name))
	return &bridgeLaunch{home: home, agent: agent, safe: safe}, nil
}

// printBridge says in a dry run whether the launch would have the bridge, and if it
// would be refused, why.
func printBridge(out io.Writer, inv *Invocation, p *profile.Profile, eff *config.Effective) {
	home, err := config.Home()
	if err != nil {
		return
	}
	cwd, _ := os.Getwd()
	plan := daemon.PlanWrapped(home, cwd)
	source := bridgeAsked(inv, plan)
	if source == "" {
		fmt.Fprintf(out, "bridge: off — turn it on for one run with --bridge\n")
		return
	}
	if _, err := planBridge(home, p, &plan, inv, eff.Env.V); err != nil {
		fmt.Fprintf(out, "bridge: refused — %v\n", err)
		return
	}
	fmt.Fprintf(out, "bridge: on, turned on for the %s; interactive shells and web search off\n", source)
}

// restrictions are the flags that hold off interactive shells and web search.
func (b *bridgeLaunch) restrictions() []string {
	if b == nil {
		return nil
	}
	return b.safe
}

// offer makes the session's ticket and tells its writer. A failure here leaves no
// ticket and refuses the launch (see refused): the person turned the bridge on, and a
// session that reads as reachable with no server in the agent is what must not start.
func (b *bridgeLaunch) offer(host *api.Host) {
	if b == nil {
		return
	}
	paths := daemon.PathsFor(b.home)
	ticket, err := bridge.Issue(paths.Tickets, paths.Bridge, host.Session())
	if err != nil {
		b.failed = fmt.Errorf("the bridge couldn't be set up for this session: %w", err)
		return
	}
	host.OfferBridge(ticket.Key)
	b.ticket = ticket
}

// refused is why a launch with the bridge on can't go ahead, if it can't.
func (b *bridgeLaunch) refused() error {
	if b == nil {
		return nil
	}
	return b.failed
}

// args puts the bridge on the front of an agent's arguments. What it adds says where a
// ticket is and nothing in it, because anyone can read a command line. It fails when
// the bridge can't be added, and the launch is refused.
func (b *bridgeLaunch) args(agentArgs []string) ([]string, error) {
	if b == nil || b.ticket == nil {
		return agentArgs, nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("the bridge couldn't be added to this session: %w", err)
	}
	added, err := b.agent.AddServer(profile.MCPServer{
		Name: b.ticket.Server, Command: self, Args: []string{"bridge", b.ticket.Path}, Dir: b.ticket.Dir,
		Tools: bridge.Tools(), Instructions: bridge.LaunchInstructions(b.ticket.Server), Launch: agentArgs,
	})
	if err != nil {
		return nil, fmt.Errorf("the bridge couldn't be added to this session: %w", err)
	}
	return append(added, agentArgs...), nil
}

// guarded is the taint gate a launch with the bridge carries.
type guarded struct {
	server *gate.Server
	args   []string
}

// guard puts the taint gate in front of every tool the agent calls, for a session
// with the bridge on (D26). This process serves it, next to the session's writer
// (D30), so it reads the session's taint where it is written. Anything that keeps the
// gate from being sure to run refuses the launch: the person turned the bridge on,
// and a bridge without its gate is what must never start. A session without the
// bridge gets none of this, so it is no different from before.
func (b *bridgeLaunch) guard(ctx context.Context, host *api.Host, binPath string, env, agentArgs []string) (*guarded, error) {
	if b == nil || b.ticket == nil || b.agent.Gate == nil {
		return nil, nil
	}
	if host == nil {
		return nil, errors.New("omni's taint gate can't be used: this session has no writer to read its taint from")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("omni's taint gate can't be used: %w", err)
	}
	home := b.home
	srv, err := gate.Listen(&gate.Config{
		Agent:    b.agent.Name,
		Session:  host,
		DaemonUp: func() bool { return daemon.Ready(home) },
		Own:      b.ticket.Server,
	})
	if err != nil {
		return nil, fmt.Errorf("omni's taint gate can't be used: %w", err)
	}
	g := &guarded{server: srv}
	launch, err := b.agent.Gate(profile.GateSpec{URL: srv.URL(), Origin: srv.Origin(), Self: self, Args: agentArgs, Own: b.safe})
	if err != nil {
		g.close()
		return nil, err
	}
	g.args = launch.Args
	if launch.Preflight != nil {
		cwd, _ := os.Getwd()
		args, warnings, err := launch.Preflight(ctx, profile.PreflightRun{Binary: binPath, Env: env, Dir: cwd})
		if err != nil {
			g.close()
			return nil, err
		}
		for _, w := range warnings {
			errorf("warning: %s", w)
		}
		g.args = args
	}
	return g, nil
}

func (g *guarded) flags() []string {
	if g == nil {
		return nil
	}
	return g.args
}

func (g *guarded) close() {
	if g == nil {
		return
	}
	if err := g.server.Close(); err != nil {
		errorf("warning: closing the taint gate: %v", err)
	}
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

// runGate is `omni gate <url>`, the command a Codex hook runs. No person runs it, so
// it isn't in the help. It always exits 0: Codex blocks a call on a deny it can read,
// and lets it run on anything else, so whatever happens here, a signal or a panic
// included, ends in a deny unless the gate itself said allow.
func runGate(args []string) int {
	var once sync.Once
	write := func(b []byte) {
		once.Do(func() {
			if len(b) > 0 {
				os.Stdout.Write(b)
			}
		})
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		<-signals
		write(gate.DenyReply())
		os.Exit(exitOK)
	}()
	defer func() {
		if recover() != nil {
			write(gate.DenyReply())
		}
	}()
	if len(args) != 1 {
		write(gate.DenyReply())
		return exitOK
	}
	write(gate.Hook(context.Background(), args[0], os.Stdin, gate.CommandDeadline))
	return exitOK
}
