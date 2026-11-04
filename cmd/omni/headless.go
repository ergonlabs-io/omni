package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/ergonlabs-io/omni/internal/config"
	"github.com/ergonlabs-io/omni/internal/daemon"
	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/headless"
	"github.com/ergonlabs-io/omni/internal/profile"
)

// headlessRun is a session a client started, which this process runs for the daemon:
// the same proxy, recording and log as `omni claude` in a terminal, with the agent in
// its own headless mode and the log in place of the terminal. This process is the
// session's single writer, as a terminal launch is (D30).
type headlessRun struct {
	agent   headless.Kind
	session event.SessionID
	request string
	// ready tells the daemon the session is there, once.
	ready sync.Once
	out   io.Writer
}

// runHeadless is `omni <HeadlessArg> --agent claude --session ID --request HASH`,
// which only the daemon runs, in the folder the session is for. Until the session is
// ready what this prints goes to the daemon, which shows it to the client if the
// session doesn't start; after that nothing more is printed, so a daemon that has
// gone can't take this session down with it.
func runHeadless(argv []string) int {
	out := os.Stdout
	quiet := headlessOutput()
	fs := flag.NewFlagSet(daemon.HeadlessArg, flag.ContinueOnError)
	fs.SetOutput(out)
	agent := fs.String("agent", "", "")
	session := fs.String("session", "", "")
	request := fs.String("request", "", "")
	if err := fs.Parse(argv); err != nil {
		return exitUsage
	}
	p := profile.Lookup(*agent)
	if p == nil || p.Status == nil || *session == "" {
		errorf("%s takes --agent claude or codex, and --session", daemon.HeadlessArg)
		return exitUsage
	}
	eff, err := config.Load(p.Name, agentDefaults(p.Name))
	if err != nil {
		errorf("%v", err)
		return exitConfig
	}
	binPath := eff.Binary.V
	if binPath == "" {
		if binPath, err = p.Resolve(); err != nil {
			errorf("%v: install %s, or set `binary` under [agents.%s] in ~/.omni/omni.conf", err, p.Binary, p.Name)
			return exitUnavailable
		}
	}
	routing := planCodexRouting(p, eff)
	if eff.HasErrors() {
		for _, is := range eff.Check() {
			errorf("%s: %s (%s)", is.Path, is.Message, is.Source)
		}
		return exitConfig
	}
	h := &headlessRun{agent: headless.Kind(p.Name), session: event.SessionID(*session), request: *request, out: readyWriter{out, quiet}}
	return launch(&Invocation{Agent: p.Name}, p, eff, binPath, routing, h)
}

// readyWriter says the session is ready, and then stops this process printing.
type readyWriter struct {
	w     io.Writer
	quiet func()
}

func (r readyWriter) Write(p []byte) (int, error) {
	n, err := r.w.Write(p)
	r.quiet()
	return n, err
}

// fill is what goes in the session's meta, after the plan: the ID the daemon gave
// it, the fingerprint of what the client asked for, so a retry finds it, and that it
// takes input from the log. A terminal launch has no headlessRun, and keeps the plan.
func (h *headlessRun) fill(plan func(*event.SessionMeta)) func(*event.SessionMeta) {
	if h == nil {
		return plan
	}
	return func(meta *event.SessionMeta) {
		plan(meta)
		meta.ID, meta.Request, meta.Headless = h.session, h.request, true
	}
}

// run runs the agent until the session is cancelled or the agent exits.
func (h *headlessRun) run(ctx context.Context, p *profile.Profile, binPath string, launchArgs, env []string, host *api.Host) int {
	args, err := headless.Args(h.agent, launchArgs)
	if err != nil {
		errorf("%v", err)
		return exitSoftware
	}
	dir, err := os.Getwd()
	if err != nil {
		errorf("%v", err)
		return exitSoftware
	}
	host.Drive()
	err = headless.Run(ctx, h.agent, headless.Spec{
		Path: binPath, Args: args, Env: env, Dir: dir, Log: host,
		Label: p.Desc, Login: p.Login, Version: version,
		Ready: func() {
			h.ready.Do(func() { fmt.Fprintln(h.out, daemon.HeadlessReady) })
		},
	})
	if err != nil {
		errorf("%v", err)
		return exitSoftware
	}
	return exitOK
}
