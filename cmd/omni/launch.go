package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ergonlabs-io/omni/internal/breaker"
	"github.com/ergonlabs-io/omni/internal/capacity"
	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/drift"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/identity"
	"github.com/ergonlabs-io/omni/internal/launcher"
	"github.com/ergonlabs-io/omni/internal/ledger"
	"github.com/ergonlabs-io/omni/internal/ownports"
	"github.com/ergonlabs-io/omni/internal/profile"
	"github.com/ergonlabs-io/omni/internal/project"
	"github.com/ergonlabs-io/omni/internal/provider"
	"github.com/ergonlabs-io/omni/internal/proxy"
	"github.com/ergonlabs-io/omni/internal/record"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// launch starts the proxy, then runs the agent in a PTY with its API traffic
// redirected through it. Everything that can fail is validated by the caller
// before we get here — failing after the child has started is much worse than
// failing in 5ms.
//
// h is nil for a terminal. A session a client started has one, and runs the agent in
// its headless mode instead of a PTY, on the same proxy and log.
func launch(inv *Invocation, p *profile.Profile, eff *config.Effective, binPath string, routing codexRouting, h *headlessRun) int {
	verbose := inv.Has("--verbose") || inv.Has("-v")

	upstream := p.Upstream
	if eff.Upstream.V != "" {
		upstream = eff.Upstream.V
	}
	up, err := url.Parse(upstream)
	if err != nil {
		errorf("invalid upstream %q: %v", upstream, err)
		return exitConfig
	}

	// Routing is resolved before the proxy binds, so a bad backend or a
	// missing credential fails in milliseconds rather than after the child
	// is on screen.
	router, err := resolveRouter(eff, p)
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	if err := orgDirectProvider(eff, os.Environ()); err != nil {
		errorf("%v", err)
		return exitConfig
	}
	// A limit that can't be read can't be kept to, and a session that would start
	// with none of the limits a person set is the one they set them against.
	budget := eff.Budget()
	if budget.Broken != "" {
		errorf("%s in omni.conf can't be a limit, so omni doesn't start a session until it's fixed", budget.Broken)
		return exitConfig
	}
	ledger.UseListedPrices(eff.ListedPrices)
	ledger.UseConfigPrices(eff.ModelPrices())
	if router != nil && verbose {
		router.OnRoute = func(from, to, backend string) {
			if backend == "" {
				errorf("route: %s -> %s", from, to)
				return
			}
			errorf("route: %s -> %s via %s", from, to, backend)
		}
		// Rendering lives here rather than in the proxy, on the same split
		// as OnRoute: the proxy reports the fact, cmd/omni decides how it
		// reads. The agent will print its own retry counter a moment later
		// and say nothing about where the request went — this line is the
		// only thing that names the backend.
		router.OnRouteFailure = func(f proxy.RouteFailure) {
			where := "the default upstream"
			if f.Backend != "" {
				where = fmt.Sprintf("backend %q", f.Backend)
			}
			msg := fmt.Sprintf("route: %s returned %d for %s", where, f.Status, f.To)
			if f.From != f.To {
				msg += fmt.Sprintf(" (routed from %s)", f.From)
			}
			if f.Body != "" {
				msg += ": " + f.Body
			}
			errorf("%s", msg)
		}
	}

	// Every session is on the daemon's list and reachable through its socket, and
	// neither is worth the agent. Recording is the part that's opt-in (`--record`, or
	// record.enabled in config), and it additionally requires a mode that tees
	// traffic at all. With it off the session is a log holding nothing of the
	// traffic.
	//
	// Failing to record must never become the user's outage, so a recorder
	// that cannot be created downgrades to no recording rather than aborting
	// the session.
	var rec *record.Recorder
	var reach *bridgeLaunch
	defer func() { reach.close() }()
	var taint taintWatch
	var limits []string
	var nudgeBy string
	var sessionDir string
	home, err := config.Home()
	if err != nil {
		if h != nil {
			errorf("cannot resolve omni home: %v", err)
			return exitConfig
		}
		if breakerLimits(budget).Any() {
			errorf("cannot resolve omni home, so the limits in [budget] can't be kept to: %v", err)
			return exitConfig
		}
		errorf("warning: cannot resolve omni home, this session won't be recorded or listed: %v", err)
	} else {
		if h == nil {
			tellRetentionOnTerminal(home)
			// Before this launch asks the daemon for anything, and before the agent
			// has the screen. A headless session was started by the daemon itself.
			settleDaemon(context.Background(), home)
		}
		plan := planSession(home)
		limits = limitRun(p, home, &plan, eff.Env.V, inv.AgentArgs)
		nudgeBy = nudgeAsked(inv, plan)
		reach, err = planBridge(home, p, &plan, inv, eff, h != nil)
		if err != nil {
			errorf("%v", err)
			switch source := bridgeFor(inv, plan, p); {
			case browserAsked(inv) && source == "":
				errorf("  drop what it names, or leave --browser off")
			case plan.BridgeOff:
				errorf("  leave --bridge off")
			case source == bridgeFromOrg, inv.Has("--bridge") && inv.Has("--no-bridge"):
			case source == bridgeFromSession:
				errorf("  drop what it names, or give --no-bridge in place of --bridge to start %s without the bridge and omni's taint gate", p.Name)
			default:
				errorf("  drop what it names, or add --no-bridge to start %s without the bridge and omni's taint gate", p.Name)
			}
			return exitUsage
		}
		sessions := filepath.Join(home, "sessions")
		opts := []record.Option{record.WithSessionMeta(h.fill(plan.Fill)), record.WithLogHost(hostWriter(home, plan.Notices, reach, &taint))}
		opts = append(opts, drift.Launch(home, p.Name, binPath, os.Stderr))
		if eff.Mode.V != config.ModeOff && eff.RecordEnabled.V {
			rec, err = record.New(sessions, p.Name, version, append(opts, record.WithRedaction(eff.Redact.V))...)
			if err != nil {
				errorf("warning: recording disabled: %v", err)
				rec = nil
			}
		}
		if rec != nil {
			sessionDir = rec.Dir()
		}
		if rec == nil {
			presence, err := record.NewPresence(sessions, p.Name, opts...)
			if err != nil {
				warnNoDaemon(err)
			} else {
				sessionDir = presence.Dir()
				defer func() {
					if cerr := presence.Close(); cerr != nil {
						errorf("warning: closing session: %v", cerr)
					}
				}()
			}
		}
		// After the session, which is what makes the home exist on a first run. A
		// headless session was started by the daemon, which is there.
		if h == nil {
			defer startDaemonFor(home)()
		}
	}
	if err := reach.refused(); err != nil && reach.byDefaultOnly() {
		// Nobody asked for the bridge, and a session omni can't reach can't have it or
		// its gate. An agent doesn't need the daemon to run, so it starts, and the
		// person is told what it is starting without.
		errorf("warning: omni's taint gate isn't in front of this session's tools: %v", err)
		reach.close()
		reach = nil
	} else if err != nil {
		errorf("%v", err)
		errorf("  the bridge or omni's browser is on for this session, and omni doesn't start one without it; --no-bridge starts it without the bridge")
		return exitUnavailable
	}
	if h != nil && !taint.served.Load() {
		errorf("this session can't be reached: see the warnings above")
		return exitUnavailable
	}
	if rec != nil {
		defer func() {
			if cerr := rec.Close(); cerr != nil {
				errorf("warning: closing session record: %v", cerr)
			}
			// A session that captured nothing is indistinguishable from a
			// good one from the outside: a directory, a meta.json, and a
			// zero exit status. Saying so is the difference between finding
			// out now and finding out when you go looking for the recording
			// you thought you had.
			if rec.Exchanges() == 0 {
				errorf("warning: recorded 0 exchanges — no traffic reached omni, so %s is empty", rec.Dir())
				for _, hint := range emptyRecordingHints(p, routing) {
					errorf("  %s", hint)
				}
			}
		}()
	}

	// Before the agent starts: a conversation it resumes may hold what an earlier
	// session took in.
	convs := planConversations(home, p.Name, inv.AgentArgs, taint.host.Load())
	defer convs.atExit()
	if err := convs.atLaunch(context.Background()); err != nil {
		errorf("omni couldn't taint this session with what the conversation it resumes carries: %v", err)
		return exitUnavailable
	}

	// A terminal session tells its owner when a message waits for it, and
	// reminds the agent as well if a person opted in.
	var idle *idleDelivery
	if h == nil {
		// The agent's environment before omni's steering vars, which aren't known yet
		// and set nothing that turns hooks off.
		idle = planIdle(home, taint.host.Load(), p, inv.AgentArgs, childEnv(os.Environ(), eff.Env.V, nil), nudgeBy)
		defer idle.close()
	}

	// First, so that a request a route sends elsewhere has been through it.
	extra := []proxy.RawMiddleware{proxy.ServerToolsMiddleware(taint.tainted, taint.stripped)}
	extra = append(extra, idle.middleware()...)
	if router != nil {
		extra = append(extra, proxy.RoutingMiddleware(router))
	}
	brk := planBreaker(home, sessionDir, budget, &taint, rec)
	if store := brk.store; store != nil {
		defer func() { _ = store.Forget(brk.id) }()
	}
	extra = append(extra, proxy.BreakerMiddleware(brk.Breaker))
	// Last, so it sees the model a route sends: the organization's allow-list holds
	// for whatever model the agent asks for, routed or not.
	extra = append(extra, orgModelGate(eff)...)
	extra = append(extra, orgProviderGate(eff, up)...)

	// ListenAddr is left unset: proxy.New binds 127.0.0.1 on an ephemeral
	// port, which was the only address config was ever allowed to name.
	// A pinned port exists for an agent steered by a config file the user
	// wrote by hand: that file names a URL, so the port cannot be the
	// ephemeral one omni would otherwise pick per launch. Host is never
	// configurable — see applyListenPort.
	listenAddr := ""
	if eff.ListenPort.V != 0 {
		listenAddr = fmt.Sprintf("127.0.0.1:%d", eff.ListenPort.V)
	}
	srv, err := proxy.New(proxy.Config{
		Upstream:        up,
		Recorder:        rec,
		ExtraMiddleware: extra,
		ListenAddr:      listenAddr,
		Capacity:        wrappedCapacity(home, eff, p),
	})
	if err != nil {
		errorf("cannot create proxy: %v", err)
		return exitUnavailable
	}
	if err := srv.Start(); err != nil {
		errorf("cannot start proxy: %v", err)
		return exitUnavailable
	}
	// It holds the key, so no command of omni's that a person let out to the whole
	// network may reach it. With no home there is no daemon to run one.
	if home != "" {
		release, err := holdProxyPort(home, srv.Addr())
		if err != nil {
			_ = srv.Shutdown(context.Background())
			errorf("cannot start proxy: %v", err)
			return exitUnavailable
		}
		defer release()
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()

	if verbose {
		errorf("proxy listening on %s -> %s", srv.Addr(), upstream)
		if rec != nil {
			errorf("recording to %s", rec.Dir())
		}
	}

	if routing.reason != "" {
		errorf("warning: chatgpt_routing is on but inactive: %s", routing.reason)
	}
	if routing.warning != "" {
		errorf("warning: %s", routing.warning)
	}

	// Tier 2 is not implemented yet; no CA path is injected.
	env := childEnv(omniFirst(os.Environ()), eff.Env.V, p.Env(srv.URL(), ""))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// A trip no person clears in time is final: the agent is stopped, by cancelling the
	// context it runs under, which the launcher turns into SIGTERM to the child it
	// started and then a kill. Its recording and log are closed as for any exit.
	ctx, stopAgent := context.WithCancel(ctx)
	defer stopAgent()
	var final atomic.Pointer[breaker.Trip]
	go brk.Watch(ctx, breakerTick, breakerStopAfter, func(t breaker.Trip) {
		final.Store(&t)
		brk.log(event.Notice{Level: "error", Code: event.NoticeBreakerStopped,
			Text: fmt.Sprintf("omni stopped %s, as no person cleared %s within %s", p.Name, t.Cap, breakerStopAfter), Breaker: t.Notice().Breaker})
		stopAgent()
	})
	defer func() {
		if t := final.Load(); t != nil {
			errorf("stopped %s: %s", p.Name, proxy.TrippedMessage(*t))
		}
	}()

	var diag *os.File
	if verbose {
		diag = os.Stderr
	}

	guard, err := reach.guard(ctx, taint.host.Load(), binPath, env, inv.AgentArgs, convs)
	if err != nil {
		errorf("%v", err)
		errorf("  %s", reach.withoutGate(p.Name))
		return exitUnavailable
	}
	defer guard.close()
	pinned, err := orgPinnedEnv(eff, p, srv.URL(), inv.AgentArgs)
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	own, err := profile.JoinSettings(append(append(append(append(limits, reach.restrictions()...), guard.flags()...), idle.flags()...), pinned...))
	if err != nil {
		errorf("%v", err)
		return exitSoftware
	}
	bridged, err := reach.args(routing.agentArgs(srv.URL(), inv.AgentArgs))
	if err != nil {
		errorf("%v", err)
		errorf("  the bridge is on for this session, and omni doesn't start one without it")
		return exitUnavailable
	}
	args := append(own, bridged...) // user's args stay verbatim
	if h != nil {
		return h.run(ctx, p, binPath, args, env, taint.host.Load())
	}
	res, err := launcher.Run(ctx, launcher.Spec{
		Path:        binPath,
		Args:        args,
		Env:         env,
		Diagnostics: diag,
		Input:       idle.input(),
		Started:     idle.started(ctx),
	})
	if err != nil {
		errorf("running %s: %v", p.Name, err)
		return exitSoftware
	}
	return res.ExitCode
}

// wrappedCapacity is the account limit the agent's requests count against, with
// native sessions and other wrapped ones, or nil when there is none to keep. The
// account is the provider family the agent speaks to, which is what a native session
// with no backend of its own counts against. The limit is held through files, so it
// needs no daemon, and it only ever delays a request.
func wrappedCapacity(home string, eff *config.Effective, p *profile.Profile) proxy.Capacity {
	var family string
	switch p.APIStyle {
	case profile.StyleAnthropic:
		family = provider.FamilyAnthropic
	case profile.StyleOpenAI:
		family = provider.FamilyOpenAI
	}
	if home == "" || family == "" || eff.Mode.V == config.ModeOff {
		return nil
	}
	limit := eff.NativeMaxInflight.V
	if n, ok := eff.NativeProviderMaxInflight.V[family]; ok {
		limit = n
	}
	return capacity.NewSoft(daemon.PathsFor(home).Capacity, family, limit)
}

// limitRun gives the agent the session's folders and keeps its tools out of the
// daemon's run directory, as far as that agent can be told. What it can't keep
// read-only is said now, before the agent has the terminal, and goes first in the
// session's log. Its flags go first, so what the user typed still comes last.
func limitRun(p *profile.Profile, home string, plan *daemon.WrappedPlan, userEnv map[string]string, agentArgs []string) []string {
	if p.Limit == nil || home == "" {
		return nil
	}
	// The plan has already done this. It is done again here, at the last step before
	// the agent is given the folders, as the sandbox does before each command.
	// With no home to judge by, every folder is held to read.
	userHome, _ := os.UserHomeDir()
	folders, held := project.KeepFromWriting(plan.Folders(), userHome)
	if held != "" {
		errorf("warning: %s", held)
		plan.Notice("too_broad_to_write", held)
	}
	limits, err := runLimits(p, home, folders, userEnv, agentArgs)
	if err != nil {
		errorf("warning: %s wasn't given this session's folders, and its tools can reach omni's run directory: %v", p.Name, err)
		return nil
	}
	for _, gap := range limits.Gaps {
		errorf("warning: %s", gap)
		plan.Notice("read_only_not_kept", gap)
	}
	for _, gap := range limits.Reachable {
		errorf("warning: %s", gap)
		plan.Notice("run_dir_not_denied", gap)
	}
	for _, note := range limits.Notes {
		errorf("%s", note)
		plan.Info("sandbox_chosen", note)
	}
	if slices.ContainsFunc(limits.Args, typedSettings) && slices.ContainsFunc(agentArgs, typedSettings) {
		errorf("warning: your --settings replaces the ones that give %s this session's folders, turn on its sandbox and keep its tools out of omni's run and identity directories", p.Name)
	}
	return limits.Args
}

func typedSettings(arg string) bool {
	return arg == "--settings" || strings.HasPrefix(arg, "--settings=")
}

// planSession places the session running here among the projects. What it warns
// about comes before the agent has the terminal.
func planSession(home string) daemon.WrappedPlan {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	plan := daemon.PlanWrapped(home, cwd)
	if plan.Warning != "" {
		errorf("warning: %s", plan.Warning)
	}
	return plan
}

// runLimits asks the agent's profile for the flags that give it folders and keep its
// tools out of the daemon's run directory and the device key's, under the symlink and
// the path it names.
//
// This deny is what keeps the session's writer socket, under the run directory, out
// of the agent's reach, and the identity directory's is what keeps the writer secret,
// which the daemon proves itself with there, out of it too. It is the agent's sandbox
// that enforces both: Codex's, and Claude Code's, which omni turns on (profile's
// claudeLimit). Where it has a gap into the run directory alone, the writer socket
// still takes nothing from anything but the daemon (api.Host.ExpectDaemon). An agent
// whose sandbox is off can read the secret, and the launch says so; even then, a
// proof from a process it started doesn't count as the daemon's.
func runLimits(p *profile.Profile, home string, folders []event.Folder, userEnv map[string]string, agentArgs []string) (profile.Limits, error) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	var deny []string
	for _, dir := range []string{daemon.PathsFor(home).Dir, identity.KeyDir(home)} {
		deny = append(deny, dir)
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
			deny = append(deny, real)
		}
	}
	return p.Limit(profile.Reach{Dir: cwd, Folders: folders, Deny: deny, Args: agentArgs, Env: userEnv})
}

// printLimits shows a dry run what limitRun would add and say. The session's own
// folders come from its project at launch, which a dry run doesn't create, so they
// aren't in what it shows.
func printLimits(out io.Writer, p *profile.Profile, eff *config.Effective, agentArgs []string) {
	if p.Limit == nil {
		return
	}
	home, err := config.Home()
	if err != nil {
		return
	}
	limits, err := runLimits(p, home, nil, eff.Env.V, agentArgs)
	if err != nil {
		fmt.Fprintf(out, "sandbox: %s's tools could reach omni's run directory: %v\n", p.Name, err)
		return
	}
	if len(limits.Args) > 0 {
		fmt.Fprintf(out, "sandbox args: %v (before yours; the session's folders are added at launch)\n", limits.Args)
	}
	for _, gap := range append(limits.Gaps, limits.Reachable...) {
		fmt.Fprintf(out, "sandbox warning: %s\n", gap)
	}
	for _, note := range limits.Notes {
		fmt.Fprintf(out, "sandbox: %s\n", note)
	}
}

// hostWriter makes this process the session's writer, for the daemon to reach, and
// starts the log off with notices.
//
// A session stays worth having without any of that, so what can't be set up costs
// a warning: with no socket the daemon just can't see the session, and with no host
// the recorder writes to the log itself. The daemon needn't be running, and isn't
// told: the socket is the registration, and it finds it whenever it next looks.
func hostWriter(home string, notices []event.Item, reach *bridgeLaunch, taint *taintWatch) record.LogHost {
	return func(id event.SessionID, log sessionlog.Log, lease sessionlog.Lease) sessionlog.Log {
		host, err := api.NewHostFrom(context.Background(), id, log, lease, daemon.SummaryFile(home))
		if err != nil {
			warnNoDaemon(err)
			return nil
		}
		for _, item := range notices {
			if _, err := host.Append(context.Background(), lease.Epoch(), item); err != nil {
				errorf("warning: session log: %v", err)
				break
			}
		}
		taint.host.Store(host)
		ln, err := daemon.ListenWriter(home, id)
		if err != nil {
			warnNoDaemon(err)
			return host
		}
		reach.offer(host)
		// Without the secret the daemon can't prove itself here, so it can't read
		// or write the session: a warning, as with no socket.
		if secret, err := daemon.WriterSecret(home); err != nil {
			warnNoDaemon(err)
		} else {
			host.ExpectDaemon(secret, daemon.PathsFor(home).Owner, daemon.PathsFor(home).Socket)
		}
		host.Serve(ln)
		taint.served.Store(true)
		return host
	}
}

// taintWatch is the proxy's view of the session's taint. With no host nothing can
// reach the session to taint it, as the writer is where that happens.
type taintWatch struct {
	host atomic.Pointer[api.Host]
	said sync.Once
	// served says the daemon can reach the session, which a headless one is nothing
	// without.
	served atomic.Bool
}

func (t *taintWatch) tainted() bool {
	h := t.host.Load()
	return h != nil && h.Tainted()
}

// stripped puts on the log what the proxy took out of a request, the first time. A
// recording holds what the agent asked for, so this is where it shows.
func (t *taintWatch) stripped(names []string) {
	t.said.Do(func() {
		h := t.host.Load()
		item := event.Item{ID: "server-tools-stripped", Version: event.Version, Body: event.Notice{
			Level: "warn",
			Code:  "server_tools_stripped",
			Text:  "this session is tainted, so tools that run at the provider are left out of its requests: " + strings.Join(names, ", "),
		}}
		if _, err := h.Append(context.Background(), 0, item); err != nil {
			errorf("warning: session log: %v", err)
		}
	})
}

// childEnv builds the environment for the agent process: the inherited
// environment, then the user's [env] additions, then omni's steering vars.
//
// The order is the mechanism, not a style choice. os/exec resolves a
// duplicate key to its last occurrence, so appending the steering vars last
// is the only thing keeping a user [env] entry from pointing the agent at
// something other than the proxy — which would not fail loudly, it would
// quietly produce a session omni believes it is intercepting and is not.
// omniFirst puts this omni first on the agent's PATH, so a bare `omni` the agent
// runs is the one that wrapped it: the daemon's own when the daemon started the
// session, rather than whichever the login shell finds first. A PATH the person
// sets in omni.conf's env still wins, as childEnv adds it later.
func omniFirst(environ []string) []string {
	self := config.SelfOmni()
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if path, ok := strings.CutPrefix(kv, "PATH="); ok {
			kv = "PATH=" + config.OmniFirst(path, self)
		}
		out = append(out, kv)
	}
	return out
}

func childEnv(base []string, userEnv map[string]string, steering []string) []string {
	env := make([]string, 0, len(base)+len(userEnv)+len(steering))
	env = append(env, base...)
	for k, v := range userEnv {
		env = append(env, k+"="+v)
	}
	return append(env, steering...)
}

// printCredentialSources reports where each routed backend's key comes from,
// by name and never by value.
//
// A dry run that listed the routes but not their credentials would print a
// plan that a real launch then refuses to carry out — resolveRouter treats a
// missing key as fatal once a rule targets the backend. Since a key may now
// come from either the environment or ~/.omni/credentials, "which one am I
// actually getting?" is a question --dry-run is the natural place to answer.
func printCredentialSources(out io.Writer, eff *config.Effective, rules []config.ResolvedRule) {
	seen := map[string]bool{}
	var lines []string
	for _, r := range rules {
		b := r.Backend
		if b == nil || b.APIKeyEnv == "" || seen[b.Name] {
			continue
		}
		seen[b.Name] = true
		if _, source, ok := eff.BackendSecret(*b); ok {
			// SecretFor reports "$NAME" for the environment and a path for
			// the credentials file; say which in words rather than printing
			// the variable's name twice.
			from := source
			if source == "$"+b.APIKeyEnv {
				from = "the environment"
			}
			lines = append(lines, fmt.Sprintf("  %s: $%s from %s", b.Name, b.APIKeyEnv, from))
			continue
		}
		lines = append(lines, fmt.Sprintf(
			"  %s: $%s is set neither in the environment nor in %s — this route would fail to launch",
			b.Name, b.APIKeyEnv, eff.CredentialsPathForMessage(),
		))
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(out, "credentials:\n")
	for _, l := range lines {
		fmt.Fprintln(out, l)
	}
}

// dryRun prints what would happen without launching anything.
func dryRun(inv *Invocation, p *profile.Profile, eff *config.Effective, binPath string, routing codexRouting) int {
	out := os.Stdout // requested output, not a diagnostic
	fmt.Fprintf(out, "would launch: %s\n", binPath)
	if args := routing.agentArgs("http://127.0.0.1:<ephemeral>", inv.AgentArgs); len(args) > 0 {
		fmt.Fprintf(out, "with args:    %v\n", args)
	}
	if routing.reason != "" {
		fmt.Fprintf(out, "chatgpt routing: inactive — %s\n", routing.reason)
	}
	if routing.warning != "" {
		fmt.Fprintf(out, "chatgpt routing: %s\n", routing.warning)
	}
	printLimits(out, p, eff, inv.AgentArgs)
	fmt.Fprintf(out, "with env:\n")
	for _, e := range p.Env("http://127.0.0.1:<ephemeral>", "") {
		fmt.Fprintf(out, "  %s\n", e)
	}
	fmt.Fprintf(out, "config:\n")
	for _, r := range eff.Rows() {
		fmt.Fprintf(out, "  %-22s %-24s %s\n", r.Path, r.Value, r.Source)
	}
	if len(eff.Routes.V) > 0 {
		rules, issues := eff.Resolve(string(p.APIStyle))
		if eff.Mode.V == config.ModeOff {
			fmt.Fprintf(out, "routing (inactive — mode is \"off\"):\n")
		} else {
			fmt.Fprintf(out, "routing (first match wins):\n")
		}
		for _, r := range rules {
			fmt.Fprintf(out, "  %s\n", r)
		}
		for _, is := range issues {
			fmt.Fprintf(out, "  %s: %s\n", is.Level, is.Message)
		}
		printCredentialSources(out, eff, rules)
	}
	printBridge(out, inv, p, eff)
	// Only advertise a session path when a session would actually be
	// written. Printing one unconditionally reads as a promise that this run
	// leaves a recording behind, which since recording became opt-in it does
	// not.
	switch {
	case eff.Mode.V == config.ModeOff:
		fmt.Fprintf(out, "recording: off (mode is \"off\")\n")
	case !eff.RecordEnabled.V:
		fmt.Fprintf(out, "recording: off — enable with --record, or record.enabled in config\n")
	default:
		if home, err := config.Home(); err == nil {
			fmt.Fprintf(out, "recording -> %s\n", filepath.Join(home, "sessions"))
		}
	}
	return exitOK
}

// breakerTick is how often a wrapped session's breaker looks for a person's clearance
// and its wall clock, and breakerStopAfter how long a trip stands before it is final.
// Tests shorten them.
var (
	breakerTick      = time.Second
	breakerStopAfter = breaker.StopAfter
)

// sessionBreaker is a wrapped session's circuit breaker and what it reports to.
type sessionBreaker struct {
	*breaker.Breaker
	id    string
	store *breaker.Store
	taint *taintWatch
}

// breakerLimits is [budget] as a breaker keeps it.
func breakerLimits(b config.Budget) breaker.Limits {
	return breaker.Limits{
		SessionTokens:  b.SessionTokens,
		SessionDollars: b.SessionDollars,
		DayTokens:      b.DayTokens,
		DayDollars:     b.DayDollars,
		SessionMinutes: b.SessionMinutes,
	}
}

// planBreaker gives a wrapped session its breaker. Its caps are for this process: a
// wrapped agent's own tree can't be seen into, so the session's limits cover what this
// run of it spends, and its children's calls with it, as they come through the same
// proxy. With no home there is nowhere to share a day's spending or a trip, so only
// loop detection runs, in memory: launch refuses that case when [budget] is set.
func planBreaker(home, sessionDir string, budget config.Budget, taint *taintWatch, rec *record.Recorder) *sessionBreaker {
	sb := &sessionBreaker{taint: taint, id: filepath.Base(sessionDir)}
	if sessionDir == "" {
		sb.id = fmt.Sprintf("pid-%d", os.Getpid())
	}
	cfg := breaker.Config{Session: sb.id, Kind: breaker.KindWrapped, Limits: breakerLimits(budget), PID: os.Getpid()}
	if home != "" {
		paths := daemon.PathsFor(home)
		cfg.Day, cfg.Store = breaker.OpenDay(paths.Spend), breaker.OpenStore(paths.Breakers)
		sb.store = cfg.Store
	}
	cfg.OnTrip = func(t breaker.Trip) {
		sb.log(t.Notice())
		if rec != nil {
			if err := rec.Flush(); err != nil {
				errorf("warning: flushing the recording at a trip: %v", err)
			}
		}
	}
	cfg.OnClear = func(c breaker.Clearance, t breaker.Trip) { sb.log(c.Notice(t)) }
	sb.Breaker = breaker.New(cfg)
	return sb
}

// log puts a notice on the session's log. With no host there is no log to put it on,
// and the agent shows the error it got all the same.
func (sb *sessionBreaker) log(n event.Notice) {
	h := sb.taint.host.Load()
	if h == nil {
		return
	}
	item := event.Item{ID: event.ItemID("breaker-" + rand.Text()), Version: event.Version, Body: n}
	if _, err := h.Append(context.Background(), 0, item); err != nil {
		errorf("warning: session log: %v", err)
	}
}

// orgModelGate is the proxy's hold on the models the organization's policy allows, or
// nothing when it names none.
func orgModelGate(eff *config.Effective) []proxy.RawMiddleware {
	org := eff.OrgPolicy().Policy
	if !org.Restricts("models") {
		return nil
	}
	return []proxy.RawMiddleware{proxy.ModelGateMiddleware(func(model string) bool { return org.Allowed("models", model) })}
}

// orgProviderGate is the proxy's hold on the providers the organization's policy
// allows, by where each request goes, or nothing when it names none.
func orgProviderGate(eff *config.Effective, upstream *url.URL) []proxy.RawMiddleware {
	org := eff.OrgPolicy().Policy
	if !org.Restricts("providers") {
		return nil
	}
	return []proxy.RawMiddleware{proxy.DestinationGateMiddleware(upstream, func(dest *url.URL) string {
		return org.ProviderRefusal(dest.String())
	})}
}

// orgChecksRequests says whether the org's policy checks model requests in omni's
// proxy: a provider, model or host allow-list. Any of them holds only for requests
// that pass the proxy.
func orgChecksRequests(eff *config.Effective) bool {
	p := eff.OrgPolicy().Policy
	return p.Restricts("providers") || p.Restricts("models") || p.Restricts("hosts")
}

// orgPinnedEnv keeps a wrapped Claude Code on omni's proxy whenever the org's policy
// checks requests there (orgChecksRequests).
// Its own settings files can set env too (CLAUDE_CODE_USE_BEDROCK, ANTHROPIC_BASE_URL),
// which would send it around the proxy. Settings given with --settings come ahead of
// the user's, the project's and the local ones, so omni gives its own there: the base
// URL is the proxy, and no provider is called directly. Claude Code keeps only the
// last --settings, so one the person typed would undo this, and the launch refuses.
// An organization's managed settings still come first: they are its own.
func orgPinnedEnv(eff *config.Effective, p *profile.Profile, proxyURL string, agentArgs []string) ([]string, error) {
	if p.Name != "claude" || !orgChecksRequests(eff) {
		return nil, nil
	}
	if slices.ContainsFunc(agentArgs, typedSettings) {
		return nil, errors.New("the organization's policy checks where model requests go and which models they ask for, and your --settings would replace the ones that keep Claude Code on omni's proxy: leave it off")
	}
	env := map[string]string{}
	for _, name := range directProviderEnv {
		env[name] = "0"
	}
	if p.BaseURLEnv != "" {
		env[p.BaseURLEnv] = proxyURL
	}
	data, err := json.Marshal(map[string]any{"env": env})
	if err != nil {
		return nil, err
	}
	return []string{"--settings=" + string(data)}, nil
}

// directProviderEnv are the variables that send Claude Code to a provider itself,
// around omni's proxy, where nothing can check where its requests go.
var directProviderEnv = []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"}

// orgDirectProvider refuses a launch whose agent would call a provider directly while
// the organization's policy checks requests in the proxy (orgChecksRequests): those requests never pass omni's
// proxy, and the variables that aim them (ANTHROPIC_BEDROCK_BASE_URL and the like)
// can send them anywhere. environ is omni's own environment; env from config goes on
// top of it, as it does for the agent.
func orgDirectProvider(eff *config.Effective, environ []string) error {
	if !orgChecksRequests(eff) {
		return nil
	}
	set := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			set[k] = v
		}
	}
	maps.Copy(set, eff.Env.V)
	for _, name := range directProviderEnv {
		switch v := strings.ToLower(strings.TrimSpace(set[name])); v {
		case "", "0", "false", "no", "off":
			continue
		}
		return fmt.Errorf("the organization's policy checks where model requests go and which models they ask for, and %s is set, which sends the agent's requests to its provider without passing omni, where they can't be checked: unset it, or reach that provider through omni", name)
	}
	return nil
}

// holdProxyPort notes the model proxy's port as omni's own. The note goes where the
// daemon keeps its socket, so with no run directory there, or something else in its
// place, there is no daemon to run a command that could reach the proxy, and the
// agent goes ahead, as it does with no daemon. Otherwise a port that can't be noted
// refuses the launch.
func holdProxyPort(home, addr string) (func(), error) {
	release, err := ownports.Hold(home, addr)
	if err == nil {
		return release, nil
	}
	// The daemon's socket is in the run directory, so without one there is no daemon.
	info, statErr := os.Stat(daemon.PathsFor(home).Dir)
	if statErr == nil && info.IsDir() {
		return nil, fmt.Errorf("omni's commands with full access can't be kept from it: %w", err)
	}
	return func() {}, nil
}
